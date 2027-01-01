//go:build windows

package cli

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

const nativeProjectDemandSelectorFile = "demand-selector"

func TestRouteProjectDemandNativeWindows(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativeProjectDemand)
}

type nativeProjectDemandFixture struct {
	h          *loopStaleExitHarness
	active     string
	dormant    string
	terminated atomic.Int32
}

func newNativeProjectDemandFixture(t *testing.T, fixtureDir, stateDir, exe string) *nativeProjectDemandFixture {
	t.Helper()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	localAppData := filepath.Join(fixtureDir, "local-app-data")
	t.Setenv("LOCALAPPDATA", localAppData)
	registryPath, err := api.DefaultRegistryPath()
	if err != nil || registryPath != filepath.Join(localAppData, "mcp-local-hub", "workspaces.yaml") {
		t.Fatalf("workspace registry did not resolve inside the fixture: %v", err)
	}
	apitest.HardenedDir(t, filepath.Dir(registryPath))
	registry := api.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	var descriptors []api.SupervisorDaemon
	var selector string
	for i, name := range []string{"active", "dormant"} {
		dir := filepath.Join(fixtureDir, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := api.CanonicalWorkspacePath(dir)
		if err != nil {
			t.Fatal(err)
		}
		id, err := api.ProjectBindingSelector(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.BlessDefaultTrustedRoot(root); err != nil {
			t.Fatal(err)
		}
		row := api.WorkspaceEntry{
			WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: id,
			Language: "go", Backend: "gopls-mcp", Port: 9131 + i, LSPRegistrationID: "native-" + name,
		}
		row.TaskName = api.LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
		registry.Put(row)
		descriptor := api.BuildSupervisorDaemonForLSP(row, exe)
		descriptor.ProjectDemand = api.ProjectDemandRouteOnly
		descriptors = append(descriptors, descriptor)
		if i == 0 {
			selector = id
		}
	}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	intent := &api.SupervisorIntentFile{Version: 1, Daemons: descriptors}
	intentPath, err := api.DefaultSupervisorIntentPathReadOnly()
	if err != nil || intentPath != filepath.Join(stateDir, "supervisor-intent.json") {
		t.Fatalf("supervisor intent did not resolve inside the fixture: %v", err)
	}
	if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtureDir, nativeProjectDemandSelectorFile), []byte(selector), 0o600); err != nil {
		t.Fatal(err)
	}

	f := &nativeProjectDemandFixture{active: descriptors[0].TaskName, dormant: descriptors[1].TaskName}
	h := newLoopStaleExitHarness(t, f.active)
	f.h = h
	t.Cleanup(h.ctrl.projectDemandWorkers.join)
	h.ctrl.intentCache.Refresh(intent)
	h.ctrl.portOwnerFn = func(port int) (int, bool, error) {
		if port != descriptors[0].Port {
			return 0, false, nil
		}
		child, _ := h.tracker.Get(f.active)
		return child.CurrentPID, child.CurrentPID > 0, nil
	}
	h.ctrl.targetLivenessProbe = func(_ context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
		if d.TaskName != f.active || entry.CurrentPID == 0 {
			t.Errorf("unexpected fixture liveness probe for %s", d.TaskName)
			return supervisorLivenessVerdict{}
		}
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	h.ctrl.terminateOutcome = func(d api.SupervisorDaemon, child terminationExpectedTuple) terminationOutcome {
		f.terminated.Add(1)
		if d.TaskName != f.active || child != terminationExpectedTupleForTask(h.tracker, f.active) {
			t.Errorf("unexpected fixture termination: %s, %+v", d.TaskName, child)
		}
		h.tracker.MarkExited(d.TaskName)
		if !h.loop.PostSelf(boundProjectTestExit(evOwnedChildWaitExit, child)) {
			t.Error("could not post fixture project exit")
		}
		return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: child}
	}
	for _, task := range []string{f.active, f.dormant} {
		h.post(api.LoopEvent{Kind: api.EvStart, TaskName: task})
	}
	if h.spawnCalls.Load() != 0 {
		t.Fatal("project spawned before native Route demand")
	}
	return f
}

func (f *nativeProjectDemandFixture) verify(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	awaitNativeProjectDemandPhase(t, ctx, dir, "operation-released")
	demand := &f.h.ctrl.projectDemand
	demand.mu.Lock()
	generation := demand.byTask[f.active]
	held := generation != nil && generation.phase == projectDemandReady &&
		len(generation.consumers) == 1 && len(generation.operations) == 0
	dormant := demand.byTask[f.dormant] != nil
	demand.mu.Unlock()
	if !held || dormant || f.h.spawnCalls.Load() != 1 || f.terminated.Load() != 0 {
		t.Fatalf("operation release did not leave one live consumer: held=%t dormant=%t launches=%d terminations=%d",
			held, dormant, f.h.spawnCalls.Load(), f.terminated.Load())
	}
	publishNativeProjectDemandPhase(t, dir, "release-consumer")
	awaitNativeProjectDemandPhase(t, ctx, dir, "consumer-released")
	state, _ := f.h.ctrl.GetSMState(f.active)
	if state != api.StIdle || demand.current(f.active) != nil || f.h.spawnCalls.Load() != 1 || f.terminated.Load() != 1 {
		t.Fatalf("last release did not settle project custody: state=%s launches=%d terminations=%d",
			state, f.h.spawnCalls.Load(), f.terminated.Load())
	}
}

func runNativeProjectDemandChild(t *testing.T, ctx context.Context, launch api.RouteAggregateLaunch, dir, selector string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", filepath.Join(dir, "local-app-data"))
	t.Cleanup(api.SetDaemonStateRootForTest(launch.StateDir))
	row, err := api.ResolveProjectDemandBinding(ctx, selector, "go")
	if err != nil {
		t.Fatal(err)
	}
	acquire := func(consumer bool) func(context.Context) error {
		t.Helper()
		release, err := routeProjectDemand(ctx, row, consumer)
		if err != nil {
			t.Fatalf("acquire native project hold (consumer=%t): %v", consumer, err)
		}
		if release == nil {
			t.Fatalf("fixture intent did not select route-only demand (consumer=%t)", consumer)
		}
		t.Cleanup(func() {
			releaseCtx, cancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
			defer cancel()
			if err := release(releaseCtx); err != nil {
				t.Error(err)
			}
		})
		return release
	}
	releaseConsumer := acquire(true)
	releaseOperation := acquire(false)
	if err := releaseOperation(ctx); err != nil {
		t.Fatal(err)
	}
	publishNativeProjectDemandPhase(t, dir, "operation-released")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release-consumer")
	if err := releaseConsumer(ctx); err != nil {
		t.Fatal(err)
	}
	publishNativeProjectDemandPhase(t, dir, "consumer-released")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release")
}

func publishNativeProjectDemandPhase(t *testing.T, dir, phase string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, phase), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func awaitNativeProjectDemandPhase(t *testing.T, ctx context.Context, dir, phase string) {
	t.Helper()
	if _, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(dir, phase)); err != nil {
		t.Fatalf("wait for native project demand phase %s: %v", phase, err)
	}
}
