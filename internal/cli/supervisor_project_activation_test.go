package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

// Receiver input only. This fixture does not publish a definition.
func demandProxyFixture(t *testing.T, name string, port int) api.SupervisorDaemon {
	t.Helper()
	ws := filepath.Join(t.TempDir(), name, "project")
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := api.BuildSupervisorDaemonForLSP(api.WorkspaceEntry{WorkspaceKey: api.WorkspaceKey(ws), WorkspacePath: ws, Language: "go", Port: port, LSPRegistrationID: "reg-" + name}, exe)
	if err := json.Unmarshal([]byte(`{"project_demand":"route-only-v1"}`), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSupervisorProjectDemandStartupIsCold(t *testing.T) {
	a, b := demandProxyFixture(t, "A", 9131), demandProxyFixture(t, "B", 9132)
	direct := lspProxyDaemonForTest("legacy", "legacy", "go", 9133)
	shared := api.SupervisorDaemon{TaskName: "shared", Server: "fetch", Daemon: "default"}
	intent := &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{a, b, direct, shared}}
	started := map[string]int{}
	r := NewReconciler(func(d api.SupervisorDaemon) error { started[d.TaskName]++; return nil }, func(api.SupervisorDaemon) error { t.Fatal("unexpected stop"); return nil })
	r.LSPRegistryHasRow = func(api.SupervisorDaemon) bool { return true }
	r.Reconcile(intent, nil, map[string]bool{}, time.Now().UTC())
	if started[a.TaskName] != 0 || started[b.TaskName] != 0 || started[direct.TaskName] != 1 || started[shared.TaskName] != 1 {
		t.Fatalf("startup without demand launched %d inactive projects, direct=%d shared=%d", started[a.TaskName]+started[b.TaskName], started[direct.TaskName], started[shared.TaskName])
	}
}

// The real event loop and state machine use the existing tracker fixture
// in place of native process creation and exit.
func TestSupervisorProjectDemandControllerLifetime(t *testing.T) {
	a, b := demandProxyFixture(t, "A", 9131), demandProxyFixture(t, "B", 9132)
	h := newLoopStaleExitHarness(t, a.TaskName)
	h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{a, b}})
	for _, ev := range []api.SMEvent{api.EvStart, api.EvIntentUpdate, api.EvManualRestart} {
		h.post(api.LoopEvent{Kind: ev, TaskName: a.TaskName})
	}
	if st, _ := h.ctrl.GetSMState(a.TaskName); st != api.StIdle || h.spawnCalls.Load() != 0 {
		t.Fatalf("cold state=%s launches=%d", st, h.spawnCalls.Load())
	}
	key, ok := projectDemandKeyFor(&a)
	if !ok {
		t.Fatal("missing bound demand identity")
	}
	consumer, activate, err := h.ctrl.projectDemand.acquireWithRoute(t.Context(), key, projectDemandConsumer, func() error { return nil })
	if err != nil || activate == nil {
		t.Fatal("first acquisition", err)
	}
	second, next, err := h.ctrl.projectDemand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || next != nil {
		t.Fatal("duplicate activation", err)
	}
	h.post(api.LoopEvent{Kind: api.EvStart, TaskName: a.TaskName})
	if h.spawnCalls.Load() != 0 {
		t.Fatal("generic restart borrowed a pending claim")
	}
	postDemandFixture(t, h, a, activate)
	h.post(api.LoopEvent{Kind: api.EvStart, TaskName: b.TaskName})
	first, _ := h.tracker.Get(a.TaskName)
	if state, _ := h.ctrl.GetSMState(a.TaskName); state != api.StRunning || first.CurrentPID == 0 || h.spawnCalls.Load() != 1 {
		t.Fatalf("first start = %s, launches=%d", state, h.spawnCalls.Load())
	}
	if activate.complete(nil, false) != nil || second.wait(t.Context()) != nil {
		t.Fatal("readiness not shared")
	}
	call, again, err := h.ctrl.projectDemand.acquire(t.Context(), key, projectDemandOperation)
	if err != nil || again != nil {
		t.Fatal("operation", err)
	}
	if consumer.release() != nil || second.release() != nil || h.ctrl.projectDemand.dormant(&a) {
		t.Fatal("terminated with call in flight")
	}
	if !h.ctrl.projectDemand.dormant(&b) {
		t.Fatal("other project awakened")
	}
	moved := a
	moved.Port++
	if !h.ctrl.projectDemand.dormant(&moved) {
		t.Fatal("changed descriptor borrowed old demand")
	}
	drain := call.release()
	if drain == nil {
		t.Fatal("missing final drain")
	}
	h.post(api.LoopEvent{Kind: api.EvManualRestart, TaskName: a.TaskName})
	if state, _ := h.ctrl.GetSMState(a.TaskName); state != api.StRunning {
		t.Fatalf("dormancy restarted borrowed listener: %s", state)
	}
	h.tracker.MarkExited(a.TaskName)
	h.post(api.LoopEvent{Kind: api.EvChildExit, TaskName: a.TaskName, Body: map[string]any{"pid": first.CurrentPID, "pid_generation": first.PIDGeneration, "exit_code": 1}})
	if state, _ := h.ctrl.GetSMState(a.TaskName); state != api.StIdle || h.spawnCalls.Load() != 1 {
		t.Fatalf("dormant crash retried: state=%s launches=%d", state, h.spawnCalls.Load())
	}
	drain.complete(nil)
}

func TestSupervisorProjectDemandDriftDoesNotClaimOperatorsOrBorrowers(t *testing.T) {
	d := demandProxyFixture(t, "A", 9131)
	c, _, _ := newStaleExitController(t, d.TaskName)
	deps := ipcDispatchDeps{controllerProvider: func() *supervisorController { return c }}
	drift := func(state api.SMState, desired string, old, next *api.SupervisorDaemon) string {
		return classifyProjectDrift(deps, "", false, desired, state, old, next)
	}
	older := d
	older.Port++
	if a := drift(api.StIdle, api.ReconcileIntentDesiredRunning, nil, &d); a != api.ReconcileActionNoOp {
		t.Fatal(a)
	}
	if a := drift(api.StRunning, api.ReconcileIntentDesiredRunning, &older, &d); a != api.ReconcileActionNoOp {
		t.Fatal(a)
	}
	if a := drift(api.StRunning, api.ReconcileIntentDesiredStopped, &d, &d); a != api.ReconcileActionPostEvIntentUpdate {
		t.Fatal(a)
	}
	if a := drift(api.StQuarantined, api.ReconcileIntentDesiredRunning, &d, &d); a != api.ReconcileActionNeedsManualReview {
		t.Fatal(a)
	}
	key, ok := projectDemandKeyFor(&d)
	if !ok {
		t.Fatal("identity")
	}
	claim, start, err := c.projectDemand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || start == nil {
		t.Fatal(err)
	}
	if a := drift(api.StIdle, api.ReconcileIntentDesiredRunning, nil, &d); a != api.ReconcileActionPostEvIntentUpdate {
		t.Fatal(a)
	}
	if claim.release() != nil {
		t.Fatal("early drain")
	}
	drain := start.complete(nil, false)
	if drain == nil {
		t.Fatal("lost drain after late completion")
	}
	drain.complete(nil)
}

func TestSupervisorProjectDemandProtectsLiveGeneration(t *testing.T) {
	d := demandProxyFixture(t, "A", 9131)
	h := newLoopStaleExitHarness(t, d.TaskName)
	h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{d}})
	key, _ := projectDemandKeyFor(&d)
	claim, start, err := h.ctrl.projectDemand.acquireWithRoute(t.Context(), key, projectDemandOperation, func() error { return nil })
	if err != nil || start == nil {
		t.Fatal(err)
	}
	postDemandFixture(t, h, d, start)
	if h.spawnCalls.Load() != 1 {
		t.Fatal("fixture did not start")
	}
	if start.complete(nil, false) != nil || claim.wait(t.Context()) != nil {
		t.Fatal("fixture readiness")
	}
	deps := ipcDispatchDeps{controllerProvider: func() *supervisorController { return h.ctrl }}
	next := d
	next.ProjectDemand = ""
	next.Port++
	if act := classifyProjectDrift(deps, "", false, api.ReconcileIntentDesiredRunning, api.StRunning, &d, &next); act != api.ReconcileActionNoOp {
		t.Errorf("replacement interrupted live claim: %s", act)
	}
	if !h.ctrl.projectDemand.dormant(&next) {
		t.Error("unmarked successor can start over retained generation")
	}
	child, _ := h.tracker.Get(d.TaskName)
	exit := func(birth string) api.LoopEvent {
		return api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: d.TaskName, Body: map[string]any{"pid": child.CurrentPID, "pid_generation": child.PIDGeneration, "started_at": birth}}
	}
	h.tracker.MarkExited(d.TaskName)
	h.post(exit(child.StartedAt.UTC().Format(time.RFC3339Nano)))
	if err := claim.wait(t.Context()); err == nil {
		t.Error("lost child still reported ready")
	}
	if !h.ctrl.projectDemand.dormant(&d) {
		t.Error("stale readiness retained demand")
	}
	if h.spawnCalls.Load() != 1 {
		t.Error("unrequested replacement")
	}
	if drain := claim.release(); drain != nil {
		drain.complete(nil)
	}
}

func TestSupervisorProjectDemandUncertainDrainNeedsExactExit(t *testing.T) {
	d := demandProxyFixture(t, "A", 9131)
	h := newLoopStaleExitHarness(t, d.TaskName)
	h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{d}})
	key, _ := projectDemandKeyFor(&d)
	claim, start, err := h.ctrl.projectDemand.acquireWithRoute(t.Context(), key, projectDemandConsumer, func() error { return nil })
	if err != nil || start == nil {
		t.Fatal(err)
	}
	postDemandFixture(t, h, d, start)
	child, _ := h.tracker.Get(d.TaskName)
	if child.CurrentPID == 0 || start.complete(nil, false) != nil {
		t.Fatal("fixture")
	}
	drain := claim.release()
	if drain == nil {
		t.Fatal("no drain")
	}
	failed := errors.New("exit not yet observed")
	drain.complete(failed)
	exit := func(pid int) api.LoopEvent {
		return api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: d.TaskName, Body: map[string]any{"pid": pid, "pid_generation": child.PIDGeneration, "started_at": child.StartedAt.UTC().Format(time.RFC3339Nano)}}
	}
	h.post(exit(child.CurrentPID + 1))
	if _, _, err = h.ctrl.projectDemand.acquire(t.Context(), key, projectDemandConsumer); !errors.Is(err, failed) {
		t.Fatal("unrelated exit settled custody", err)
	}
	h.tracker.MarkExited(d.TaskName)
	h.post(exit(child.CurrentPID))
	next, ticket, err := h.ctrl.projectDemand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || ticket == nil {
		t.Fatal("matching late exit left demand permanently blocked", err)
	}
	next.release()
	ticket.complete(errors.New("test did not launch another child"), false)
}

func TestSupervisorProjectDemandCommitAndReleaseOrdering(t *testing.T) {
	active := demandProxyFixture(t, "A", 9131)
	key, ok := projectDemandKeyFor(&active)
	if !ok {
		t.Fatal("missing key")
	}
	t.Run("cancellation before launch", func(t *testing.T) {
		var demand projectDemand
		claim, start, err := demand.acquire(t.Context(), key, projectDemandConsumer)
		if err != nil {
			t.Fatal(err)
		}
		claim.release()
		cold, done := demand.guardTransition(&active)
		if done != nil {
			done()
		}
		if !cold {
			t.Fatal("launch survived final release")
		}
		if start.complete(errors.New("cancelled"), false) != nil {
			t.Fatal("no launch to drain")
		}
	})
	t.Run("unmarked launch already admitted", func(t *testing.T) {
		var demand projectDemand
		prior := active
		prior.ProjectDemand = ""
		cold, done := demand.guardTransition(&prior)
		if cold {
			t.Fatal("legacy launch suppressed")
		}
		if done != nil {
			defer done()
		}
		if c, a, err := demand.acquire(t.Context(), key, projectDemandConsumer); err == nil || c != nil || a != nil {
			t.Fatal("claimed an in-progress legacy launch")
		}
	})
	t.Run("late completion and release", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var demand projectDemand
			claim, start, err := demand.acquire(t.Context(), key, projectDemandOperation)
			if err != nil {
				t.Fatal(err)
			}
			cold, finish := demand.guardTransition(&active)
			if cold || finish == nil {
				t.Fatal("missing admission")
			}
			result := make(chan *projectDemandDrain, 2)
			go func() { result <- start.complete(errors.New("readiness failed"), false) }()
			go func() { result <- claim.release() }()
			synctest.Wait()
			early := len(result)
			child := terminationExpectedTuple{CanonicalTaskName: key.taskName, PID: 1, PIDGeneration: 1, StartedAt: "fixture", Valid: true}
			demand.recordLaunch(&active, child)
			finish()
			one, two := <-result, <-result
			if early != 0 || (one == nil) == (two == nil) {
				t.Fatal("in-flight launch lost ownership", early)
			}
			if one == nil {
				one = two
			}
			one.complete(nil)
		})
	})
}

func TestSupervisorProjectDemandRequiresControllerLaunch(t *testing.T) {
	active := demandProxyFixture(t, "first", 9192)
	unrelated := demandProxyFixture(t, "second", 9193)
	otherKey, ok := projectDemandKeyFor(&unrelated)
	if !ok {
		t.Fatal("other task")
	}
	var demand projectDemand
	key, _ := projectDemandKeyFor(&active)
	claim, start, err := demand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || start == nil {
		t.Fatal(err)
	}
	never := func(api.SupervisorDaemon) error { t.Fatal("direct launch without the controller"); return nil }
	if err := demand.spawnLegacyWithoutLoop(active, never); err == nil {
		t.Fatal("demand bypassed controller")
	}
	cold, done := demand.guardTransition(&active)
	if cold || done == nil {
		t.Fatal("admission")
	}
	other, begin, err := demand.acquire(t.Context(), otherKey, projectDemandConsumer)
	if err != nil || begin == nil {
		t.Fatal("unrelated task blocked", err)
	}
	other.release()
	begin.complete(errors.New("unrelated cancellation"), false)
	done()
	claim.release()
	start.complete(errors.New("caller cancelled"), false)
}

func postDemandFixture(t *testing.T, h *loopStaleExitHarness, d api.SupervisorDaemon, start *projectDemandActivation) {
	t.Helper()
	h.ctrl.portOwnerFn = func(int) (int, bool, error) { return 0, false, nil }
	req := claimedProjectLaunchFixture(t, d, start)
	h.post(api.LoopEvent{Kind: api.EvStart, TaskName: d.TaskName, Body: map[string]any{projectDemandAcquireBodyKey: req}})
}

func claimedProjectLaunchFixture(t *testing.T, d api.SupervisorDaemon, start *projectDemandActivation) projectDemandAcquireRequest {
	t.Helper()
	ticket := &projectDemandLaunchTicket{activation: start}
	ticket.state.Store(projectDemandLaunchClaimed)
	return projectDemandAcquireRequest{ctx: t.Context(), descriptor: d, activation: start, generation: start.generation, launch: ticket, reply: make(chan error, 1)}
}
