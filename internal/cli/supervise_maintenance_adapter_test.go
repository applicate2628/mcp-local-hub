package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

func TestMaintenanceStateAdapter_PreservesTrackerStateAcrossMaintenanceWrite(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	statePath := filepath.Join(stateDir, "supervisor-state.json")

	tracker := NewDaemonRuntimeTracker()
	started := time.Date(2026, 5, 17, 4, 0, 0, 0, time.UTC)
	tracker.MarkSpawned(`\mcp-local-hub-memory-default`, 4242, started)
	if err := tracker.PersistTo(statePath); err != nil {
		t.Fatalf("seed tracker state: %v", err)
	}

	adapter := newMaintenanceStateAdapter(statePath, nil)
	adapter.SetMaintenanceFiredAt("workspace-weekly-refresh", "2026-05-17T04:00:00Z")
	adapter.AddTransientPID(api.TransientPID{
		PID:       7777,
		Kind:      "workspace-weekly-refresh",
		StartedAt: "2026-05-17T04:00:00Z",
	})

	got, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if got.MaintenanceFiredAt["workspace-weekly-refresh"] != "2026-05-17T04:00:00Z" {
		t.Fatalf("maintenance_fired_at not persisted: %+v", got.MaintenanceFiredAt)
	}
	if len(got.TransientPIDs) != 1 || got.TransientPIDs[0].PID != 7777 {
		t.Fatalf("transient_pids not persisted: %+v", got.TransientPIDs)
	}
	if got.Daemons[`\mcp-local-hub-memory-default`].CurrentPID != 4242 {
		t.Fatalf("daemon runtime state was clobbered: %+v", got.Daemons)
	}
}

func TestMaintenanceStateAdapter_TrackerPersistPreservesMaintenanceState(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	statePath := filepath.Join(stateDir, "supervisor-state.json")

	adapter := newMaintenanceStateAdapter(statePath, nil)
	adapter.SetMaintenanceFiredAt("server-weekly-refresh", "2026-05-17T04:00:00Z")
	adapter.AddTransientPID(api.TransientPID{
		PID:       8888,
		Kind:      "server-weekly-refresh",
		StartedAt: "2026-05-17T04:00:00Z",
	})

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(`\mcp-local-hub-serena-default`, 5252, time.Date(2026, 5, 17, 4, 5, 0, 0, time.UTC))
	if err := tracker.PersistTo(statePath); err != nil {
		t.Fatalf("persist tracker state: %v", err)
	}

	got, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if got.MaintenanceFiredAt["server-weekly-refresh"] != "2026-05-17T04:00:00Z" {
		t.Fatalf("tracker persist lost maintenance_fired_at: %+v", got.MaintenanceFiredAt)
	}
	if len(got.TransientPIDs) != 1 || got.TransientPIDs[0].PID != 8888 {
		t.Fatalf("tracker persist lost transient_pids: %+v", got.TransientPIDs)
	}
	if got.Daemons[`\mcp-local-hub-serena-default`].CurrentPID != 5252 {
		t.Fatalf("tracker daemon state missing: %+v", got.Daemons)
	}
}

// TestMaintenanceStateAdapter_RemoveTransientClaimRemovesOnlyMatching
// covers PR #243 bot P2#4. Two maintenance kinds can each hold a PID=0
// claim simultaneously (the single-run guard is per-kind). Removing one
// kind's claim must NOT erase the other kind's still-valid claim, and
// must NOT touch real-PID entries. The old behaviour
// (RemoveTransientPID(0) removing ALL PID=0 entries) is the bug; the
// scheduler now removes claims by (PID==0, Kind, StartedAt) identity.
func TestMaintenanceStateAdapter_RemoveTransientClaimRemovesOnlyMatching(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	statePath := filepath.Join(stateDir, "supervisor-state.json")
	adapter := newMaintenanceStateAdapter(statePath, nil)

	const startedA = "2026-05-17T04:00:00Z"
	const startedB = "2026-05-17T04:00:01Z"
	for _, p := range []api.TransientPID{
		{PID: 0, Kind: "workspace-weekly-refresh", StartedAt: startedA},
		{PID: 0, Kind: "server-weekly-refresh", StartedAt: startedB},
		{PID: 9999, Kind: "server-weekly-refresh", StartedAt: "2026-05-17T04:00:02Z"},
	} {
		if err := adapter.AddTransientPID(p); err != nil {
			t.Fatalf("AddTransientPID(%+v): %v", p, err)
		}
	}

	// Remove only kind A's claim.
	adapter.RemoveTransientClaim("workspace-weekly-refresh", startedA)

	got, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if len(got.TransientPIDs) != 2 {
		t.Fatalf("RemoveTransientClaim must remove ONLY the matching claim; got %+v", got.TransientPIDs)
	}
	var sawClaimB, sawReal bool
	for _, p := range got.TransientPIDs {
		if p.PID == 0 && p.Kind == "server-weekly-refresh" && p.StartedAt == startedB {
			sawClaimB = true
		}
		if p.PID == 9999 {
			sawReal = true
		}
	}
	if !sawClaimB || !sawReal {
		t.Fatalf("kind B's claim AND the real PID must survive; got %+v", got.TransientPIDs)
	}

	// A non-matching identity is a no-op.
	adapter.RemoveTransientClaim("server-weekly-refresh", "no-such-startedat")
	if got, _ := api.ReadSupervisorState(statePath); len(got.TransientPIDs) != 2 {
		t.Fatalf("non-matching RemoveTransientClaim must be a no-op; got %+v", got.TransientPIDs)
	}

	// Real-PID drain still removes the real entry.
	adapter.RemoveTransientPID(api.TransientPID{PID: 9999, Kind: "server-weekly-refresh", StartedAt: "2026-05-17T04:00:02Z"})
	got, err = api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if len(got.TransientPIDs) != 1 || got.TransientPIDs[0].PID != 0 {
		t.Fatalf("RemoveTransientPID(real) must leave only kind B's claim; got %+v", got.TransientPIDs)
	}
}

// TestMaintenanceStateAdapter_ReconcileTransientPIDsRemovesDeadAndClaims
// covers PR #243 bot P2#2 + the dual-entry crash-window the consultant
// flagged. After the spawner drains/kills in-flight children at
// shutdown, the supervisor reconciles on-disk transient_pids by
// removing every entry whose PID is not alive. A PID=0 claim and a real
// PID for the SAME kind can legitimately coexist in a crash window;
// this proves the reconcile (with the production isPIDAlive) drops the
// claim and any dead PID, retains the live one, and never treats PID 0
// as a kill target.
func TestMaintenanceStateAdapter_ReconcileTransientPIDsRemovesDeadAndClaims(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	statePath := filepath.Join(stateDir, "supervisor-state.json")
	adapter := newMaintenanceStateAdapter(statePath, nil)

	live := os.Getpid() // the test process is always alive
	for _, p := range []api.TransientPID{
		{PID: 0, Kind: "workspace-weekly-refresh", StartedAt: "2026-05-17T04:00:00Z"},    // claim
		{PID: live, Kind: "workspace-weekly-refresh", StartedAt: "2026-05-17T04:00:01Z"}, // real, alive
	} {
		if err := adapter.AddTransientPID(p); err != nil {
			t.Fatalf("AddTransientPID(%+v): %v", p, err)
		}
	}

	// isPIDAlive is the production probe; isPIDAlive(0) is false (guard),
	// isPIDAlive(live) is true.
	removed, err := adapter.ReconcileTransientPIDs(context.Background(), process.QueryPIDState, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(removed) != 1 || removed[0] != 0 {
		t.Fatalf("reconcile must remove the PID=0 claim only (live PID retained); removed=%v", removed)
	}
	got, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if len(got.TransientPIDs) != 1 || got.TransientPIDs[0].PID != live {
		t.Fatalf("only the live real PID must remain; got %+v", got.TransientPIDs)
	}
}

// TestMaintenanceSpawner_StartAbortsWhenGracefulInProgress covers PR
// #243 bot P1#2. When a supervisor graceful-exit is already in
// progress, Start must refuse to launch the child (so Shutdown cannot
// snapshot zero processes and exit while a fresh child is launching).
func TestMaintenanceSpawner_StartAbortsWhenGracefulInProgress(t *testing.T) {
	var graceful gracefulCounter
	graceful.Enter() // simulate an in-progress graceful exit
	sp := newMaintenanceSpawner(nil, &graceful)

	run, err := sp.Start(api.MaintenanceTimer{
		Name:    `\mcp-local-hub-maintenance-graceful-abort-test`,
		Kind:    "workspace-weekly-refresh",
		Command: shellPathForExitCodeTest(),
		Args:    shellArgsForExitCodeTest(0),
	}, func(api.TransientPID) error { return nil })
	if err == nil {
		t.Fatal("Start must abort when graceful-exit is in progress")
	}
	if run != nil {
		t.Fatalf("aborted Start returned a live run: %+v", run)
	}
	if len(sp.snapshotProcesses()) != 0 {
		t.Fatalf("aborted Start must not register a process; got %+v", sp.snapshotProcesses())
	}
}

func TestMaintenanceSpawner_WaitTreatsExitCodeAsCleanProcessExit(t *testing.T) {
	sp := newMaintenanceSpawner(nil, nil)
	timer := api.MaintenanceTimer{
		Name:    `\mcp-local-hub-maintenance-exit-code-test`,
		Kind:    "workspace-weekly-refresh",
		Command: shellPathForExitCodeTest(),
		Args:    shellArgsForExitCodeTest(7),
	}

	run, err := sp.Start(timer, func(api.TransientPID) error { return nil })
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run == nil || run.pid <= 0 {
		t.Fatalf("Start returned no positive PID: %+v", run)
	}
	if err := run.wait(); err != nil {
		t.Fatalf("Wait must return nil for an observed nonzero process exit code; got %v", err)
	}
}

func TestMaintenanceSpawner_StartFailureEmitsWarnAuditEvent(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	eventsPath := filepath.Join(stateDir, "supervisor-events.log")
	events, err := api.OpenSupervisorEventLog(eventsPath)
	if err != nil {
		t.Fatalf("open event log: %v", err)
	}
	defer events.Close()

	sp := newMaintenanceSpawner(events, nil)
	_, err = sp.Start(api.MaintenanceTimer{
		Name:    `\mcp-local-hub-maintenance-missing-command-test`,
		Kind:    "workspace-weekly-refresh",
		Command: filepath.Join(stateDir, "definitely-missing-maintenance-command.exe"),
	}, func(api.TransientPID) error { return nil })
	if err == nil {
		t.Fatal("Start returned nil for missing command")
	}

	raw, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatalf("read event log: %v", err)
	}
	if !strings.Contains(string(raw), `"event":"maintenance-spawn-failed"`) {
		t.Fatalf("maintenance-spawn-failed event missing from log:\n%s", raw)
	}
	if !strings.Contains(string(raw), `"severity":"warn"`) {
		t.Fatalf("spawn failure must be warn severity:\n%s", raw)
	}
}

func shellPathForExitCodeTest() string {
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "sh"
}

func shellArgsForExitCodeTest(code int) []string {
	if runtime.GOOS == "windows" {
		return []string{"/c", "exit", strconv.Itoa(code)}
	}
	return []string{"-c", "exit " + strconv.Itoa(code)}
}

func TestMaintenanceSpawner_ShutdownDuringLaunchRetainsOriginalWaiter(t *testing.T) {
	var graceful gracefulCounter
	sp := newMaintenanceSpawner(nil, &graceful)
	created := make(chan struct{})
	resumeAdmission := make(chan struct{})
	killAttempt := make(chan struct{})
	exited := make(chan struct{})
	var waits atomic.Int32
	var kills atomic.Int32
	sp.launch = func(timer api.MaintenanceTimer, admit func(api.TransientPID) error) (*maintenanceProcess, error) {
		close(created)
		<-resumeAdmission
		entry := &maintenanceProcess{
			pid: 42,
			wait: func() (int, error) {
				waits.Add(1)
				<-exited
				return 0, nil
			},
			kill: func(context.Context) error {
				if kills.Add(1) == 1 {
					close(killAttempt)
				}
				return errors.New("synthetic failed terminate")
			},
		}
		return entry, admit(api.TransientPID{PID: 42, Kind: timer.Kind})
	}

	started := make(chan *maintenanceRun, 1)
	admitted := make(chan int, 1)
	go func() {
		run, err := sp.Start(api.MaintenanceTimer{Kind: "workspace-weekly-refresh", Command: "synthetic"},
			func(row api.TransientPID) error { admitted <- row.PID; return nil })
		if !errors.Is(err, errMaintenanceShutdownInProgress) {
			t.Errorf("Start error = %v; want shutdown in progress", err)
		}
		started <- run
	}()
	select {
	case <-created:
	case <-time.After(time.Second):
		t.Fatal("launch did not reach the barrier")
	}
	graceful.Enter()
	defer graceful.Exit()

	shutdown := make(chan maintenanceShutdownResult, 1)
	go func() { shutdown <- sp.Shutdown(time.Now()) }()
	close(resumeAdmission)
	var exitOnce sync.Once
	signalExit := func() { exitOnce.Do(func() { close(exited) }) }
	defer signalExit()

	var run *maintenanceRun
	select {
	case run = <-started:
		if run == nil || run.pid != 42 || len(admitted) != 1 {
			t.Fatalf("original launch lost during the shutdown race: %+v", run)
		}
	case <-time.After(time.Second):
		t.Fatal("launch did not settle registration")
	}
	select {
	case <-killAttempt:
	case <-time.After(time.Second):
		t.Fatal("shutdown missed the registered original")
	}
	if len(sp.snapshotProcesses()) != 1 {
		t.Fatal("failed kill lost the original process")
	}
	select {
	case result := <-shutdown:
		t.Fatalf("shutdown returned before the original waiter finished: %+v", result)
	default:
	}

	// Release the original only after observing the failed kill and retained registration.
	signalExit()
	select {
	case result := <-shutdown:
		if result.Drained != 1 || len(result.StillRunning) != 0 || waits.Load() != 1 || kills.Load() != 1 {
			t.Fatalf("shutdown=%+v, waits=%d, kill calls=%d", result, waits.Load(), kills.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not receive the original exit")
	}
	if err := run.wait(); err != nil || len(sp.snapshotProcesses()) != 0 {
		t.Fatalf("scheduler did not receive original exit: %v", err)
	}
}

func TestMaintenanceStateAdapter_ReconcileRetainsUnconfirmedPIDAndClaim(t *testing.T) {
	statePath := filepath.Join(apitest.HardenedTempDir(t), "supervisor-state.json")
	adapter := newMaintenanceStateAdapter(statePath, nil)
	makeRow := func(pid int) api.TransientPID {
		return api.TransientPID{PID: pid, Kind: "workspace-weekly-refresh", StartedAt: "2026-05-17T04:00:00Z"}
	}
	want := []api.TransientPID{makeRow(0), makeRow(1), makeRow(3)}
	for _, row := range append(slices.Clone(want), makeRow(2)) {
		if err := adapter.AddTransientPID(row); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := adapter.ReconcileTransientPIDs(context.Background(), func(pid int) (process.PIDState, error) {
		if pid == 1 {
			return process.PIDStateDead, errors.New("synthetic wait failure")
		}
		if pid == 3 {
			t.Errorf("reopened PID %d despite the original owner's unconfirmed outcome", pid)
		}
		return process.PIDStateDead, nil
	}, []int{3})
	if err != nil {
		t.Fatal(err)
	}
	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []int{2}) || !slices.Equal(state.TransientPIDs, want) {
		t.Fatalf("removed=%v state=%+v want=%+v", removed, state.TransientPIDs, want)
	}
}

func TestMaintenanceSpawner_ShutdownSharesForceBudgetAcrossChildren(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sp := newMaintenanceSpawner(nil, nil)
		entered := make(chan time.Time, 2)
		for _, pid := range []int{41, 42} {
			entry := &maintenanceProcess{pid: pid, done: make(chan struct{}), killGate: make(chan struct{}, 1)}
			entry.kill = func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Error("force request has no deadline")
				}
				entered <- deadline
				<-ctx.Done()
				return ctx.Err()
			}
			sp.procs[entry] = struct{}{}
		}
		start := time.Now()
		result := sp.Shutdown(start)
		if elapsed := time.Since(start); elapsed != maintenanceForcedExitAllowance {
			t.Fatalf("forced settlement took %v, want one %v allowance", elapsed, maintenanceForcedExitAllowance)
		}
		if len(entered) != 2 {
			t.Fatalf("both children must receive a termination request, got %d", len(entered))
		}
		for range 2 {
			if deadline := <-entered; !deadline.Equal(start.Add(maintenanceForcedExitAllowance)) {
				t.Fatalf("per-child deadline %v differs from common deadline", deadline)
			}
		}
		slices.Sort(result.StillRunning)
		if !slices.Equal(result.StillRunning, []int{41, 42}) || len(result.Killed) != 0 {
			t.Fatalf("timed out requests reported settled: %+v", result)
		}
	})
}

func TestMaintenanceSpawner_SettlementPrecedesBlockedEvent(t *testing.T) {
	events, err := api.OpenSupervisorEventLog(filepath.Join(t.TempDir(), "supervisor-events.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	entered, released, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
	restore := api.SetSupervisorEventWriteFnForTest(func(*api.SupervisorEventLog, []byte) error {
		close(entered)
		<-released
		return nil
	})
	defer restore()
	spawner := newMaintenanceSpawner(events, nil)
	entry := &maintenanceProcess{pid: 42, done: make(chan struct{}), wait: func() (int, error) { return 0, nil }}
	go func() {
		defer close(joined)
		spawner.waitAndRecord(entry.pid, entry)
	}()
	defer func() {
		close(released)
		<-joined
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("exit event observer did not reach the write barrier")
	}
	select {
	case <-entry.done:
		if entry.waitErr != nil || entry.exitCode != 0 {
			t.Fatalf("original settlement changed: exit=%d err=%v", entry.exitCode, entry.waitErr)
		}
	default:
		t.Fatal("a blocked event write hid the original settlement")
	}
}

func TestMaintenanceSpawner_ShutdownWithBlockedEventSink(t *testing.T) {
	events, err := api.OpenSupervisorEventLog(filepath.Join(t.TempDir(), "supervisor-events.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	entered, released, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
	notifyEntered := sync.OnceFunc(func() { close(entered) })
	restore := api.SetSupervisorEventWriteFnForTest(func(*api.SupervisorEventLog, []byte) error {
		notifyEntered()
		<-released
		return nil
	})
	defer restore()
	go func() {
		defer close(joined)
		_ = events.Emit(api.SupervisorEvent{Severity: "info", Source: "maintenance", Event: "synthetic-held-event"})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(released)
		<-joined
		t.Fatal("event sink did not reach the write barrier")
	}

	spawner := newMaintenanceSpawner(events, nil)
	entry := &maintenanceProcess{pid: 42, done: make(chan struct{}), killGate: make(chan struct{}, 1)}
	entry.kill = func(context.Context) error {
		return errors.New("synthetic termination refusal")
	}
	spawner.procs[entry] = struct{}{}
	const remaining = 75 * time.Millisecond
	shutdown := make(chan maintenanceShutdownResult, 1)
	shutdownJoined := make(chan struct{})
	defer func() {
		close(released)
		<-joined
		<-shutdownJoined
	}()
	go func() {
		defer close(shutdownJoined)
		shutdown <- spawner.Shutdown(time.Now().Add(remaining - maintenanceForcedExitAllowance))
	}()
	select {
	case result := <-shutdown:
		if !slices.Equal(result.StillRunning, []int{entry.pid}) {
			t.Fatalf("shutdown lost the unresolved original: %+v", result)
		}
		if result.AuditError == nil || !strings.Contains(result.AuditError.Error(), "synthetic termination refusal") {
			t.Fatalf("shutdown lost both the audit and its cause: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("event contention extended the shared shutdown budget")
	}
}
