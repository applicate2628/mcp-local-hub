package api

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/scheduler"
)

func TestUnregisterRetainsUnverifiedRegistration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		observe func(int) (int, bool, error)
	}{
		{"workspace B on A's former port", func(int) (int, bool, error) { return 222, true, nil }},
		{"failed port observation", func(int) (int, bool, error) { return 0, false, errors.New("synthetic port observation error") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
			defer restoreState()

			canonical, err := CanonicalWorkspacePath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			wsKey := WorkspaceKey(canonical)
			entry := WorkspaceEntry{WorkspaceKey: wsKey, WorkspacePath: canonical, Language: "go", Backend: "gopls-mcp",
				Port: 33042, TaskName: LSPTaskNameForWorkspaceLanguage(wsKey, "go"), Lifecycle: LifecycleConfigured}
			reg := NewRegistry(h.regPath)
			if err := reg.PutLSP(entry); err != nil {
				t.Fatal(err)
			}
			if err := reg.Save(); err != nil {
				t.Fatal(err)
			}

			oldObserve, oldKill := stopPortPIDProbe, forceKillByPortFn
			t.Cleanup(func() { stopPortPIDProbe, forceKillByPortFn = oldObserve, oldKill })
			stopPortPIDProbe = tc.observe
			unboundKill := false
			forceKillByPortFn = func(port int, _ time.Duration) (portKillOutcome, error) {
				unboundKill = true
				if _, _, err := tc.observe(port); err != nil {
					return portKillNoListener, err
				}
				return portKillKilled, nil
			}

			report, err := mustNewAPI(t).unregisterWithManifest(nineLanguageManifest(), canonical, []string{"go"}, &bytes.Buffer{})
			if err == nil || unboundKill {
				t.Errorf("unregister removed an unverified registration or requested an unbound kill: report=%+v err=%v kill=%t", report, err, unboundKill)
			}
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			if _, ok := reg.Get(wsKey, "go"); !ok {
				t.Error("registry row was removed without stop proof")
			}
			if len(h.fakeSch.deleteNames) != 0 {
				t.Errorf("scheduler tasks were removed without stop proof: %v", h.fakeSch.deleteNames)
			}
		})
	}
}

func TestSerenaUnregisterRetainsUnverifiedDescriptor(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()
	workspace, err := CanonicalWorkspacePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	taskName := SerenaTaskNameForWorkspace(workspace)
	descriptor := SupervisorDaemon{TaskName: taskName, Server: "serena", Daemon: WorkspaceKey(workspace), Workspace: workspace, Port: 9123}
	path, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{descriptor}}); err != nil {
		t.Fatal(err)
	}

	oldObserve, oldKill, oldReconcile := stopPortPIDProbe, forceKillByPortFn, registerSupervisorReconcileFn
	t.Cleanup(func() {
		stopPortPIDProbe, forceKillByPortFn, registerSupervisorReconcileFn = oldObserve, oldKill, oldReconcile
	})
	probeErr := errors.New("synthetic port observation error")
	stopPortPIDProbe = func(int) (int, bool, error) { return 0, false, probeErr }
	unboundKill := false
	forceKillByPortFn = func(int, time.Duration) (portKillOutcome, error) {
		unboundKill = true
		return portKillNoListener, probeErr
	}
	registerSupervisorReconcileFn = func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }

	removed, err := mustNewAPI(t).RemoveSerenaSupervisorIntentForWorkspace(workspace)
	if removed || !errors.Is(err, probeErr) || unboundKill {
		t.Errorf("Serena retired unverified descriptor or requested unbound kill: removed=%t err=%v kill=%t", removed, err, unboundKill)
	}
	intent, err := ReadSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	if intent.FindSupervisorDaemonByTaskName(taskName) == nil {
		t.Error("Serena descriptor was removed without stop proof")
	}
}

func TestSerenaUnregisterSettlesExactOwnerAndPreservesReplacement(t *testing.T) {
	for _, tc := range []struct {
		name           string
		replacement    bool
		wrongWorkspace bool
	}{
		{name: "owned A closes and port becomes vacant"},
		{name: "B takes the port after A closes", replacement: true},
		{name: "descriptor belongs to B", wrongWorkspace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
			defer restoreState()
			workspace, err := CanonicalWorkspacePath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			neighbor, err := CanonicalWorkspacePath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			controlWorkspace, err := CanonicalWorkspacePath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			task := SerenaTaskNameForWorkspace(workspace)
			const port = 9123
			descriptor := SupervisorDaemon{TaskName: task, Server: "serena", Workspace: workspace, Args: []string{"daemon", "serena-proxy", "--workspace", workspace, "--port", "9123"}}
			if tc.wrongWorkspace {
				descriptor.Args = append(descriptor.Args, "--workspace="+neighbor)
			}
			control := SupervisorDaemon{TaskName: SerenaTaskNameForWorkspace(controlWorkspace), Server: "serena", Workspace: controlWorkspace, Port: 9124}
			path, err := DefaultSupervisorIntentPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{descriptor, control}}); err != nil {
				t.Fatal(err)
			}
			observe, owner, reconcile := stopPortPIDProbe, installSupervisorRunningProbeFn, registerSupervisorReconcileFn
			defer func() {
				stopPortPIDProbe, installSupervisorRunningProbeFn, registerSupervisorReconcileFn = observe, owner, reconcile
			}()
			installSupervisorRunningProbeFn = func(string) (bool, int, error) { return true, 7991, nil }
			registerSupervisorReconcileFn = func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }
			ownedStops := 0
			stopPortPIDProbe = func(got int) (int, bool, error) {
				if got != port {
					t.Fatalf("observed port %d, want %d", got, port)
				}
				if ownedStops == 0 {
					return 111, true, nil
				}
				if tc.replacement {
					return 222, true, nil
				}
				return 0, false, nil
			}
			defer setSupervisorStopBatchHookForTest(func(_ context.Context, cmd StopBatchCommandV1) (StopBatchResultV1, error) {
				ownedStops++
				if len(cmd.Targets) != 1 || cmd.Targets[0] != (StopBatchTargetV1{TaskName: task, ExpectedPort: port}) {
					t.Fatalf("stop request widened beyond intended A: %+v", cmd.Targets)
				}
				current, err := ReadSupervisorIntent(path)
				if err != nil {
					t.Fatal(err)
				}
				if current.IntentGeneration != cmd.IntentGeneration || current.Stops[task].Desired != IntentDesiredStopped {
					t.Fatalf("owner did not receive durable stopped generation: %+v", cmd)
				}
				batch := stopBatchResultForTest(cmd, []StoppedSettlement{{TaskName: task, State: StoppedSettlementStopped, Reason: StoppedSettlementReasonStopped}})
				batch.IntentGeneration, batch.SupervisorIntent, batch.UnifiedStops = cmd.IntentGeneration, cmd.SupervisorIntent, cmd.UnifiedStops
				return batch, nil
			})()
			removed, err := mustNewAPI(t).RemoveSerenaSupervisorIntentForWorkspace(workspace)
			wantRemoved := !tc.replacement && !tc.wrongWorkspace
			if removed != wantRemoved || (err == nil) != wantRemoved {
				t.Fatalf("removed=%t err=%v wantRemoved=%t", removed, err, wantRemoved)
			}
			if (ownedStops == 0) != tc.wrongWorkspace {
				t.Fatalf("unexpected number of stop requests: %d", ownedStops)
			}
			current, err := ReadSupervisorIntent(path)
			if err != nil {
				t.Fatal(err)
			}
			if (current.FindSupervisorDaemonByTaskName(task) == nil) != wantRemoved {
				t.Fatal("retirement does not match the stop result")
			}
			if _, present := current.Stops[task]; present {
				t.Fatal("temporary stop intent leaked")
			}
			if got := current.FindSupervisorDaemonByTaskName(control.TaskName); supervisorIntentTargetFingerprint(got) != supervisorIntentTargetFingerprint(&control) {
				t.Fatal("control workspace descriptor changed")
			}
		})
	}
}

func TestStopWithoutOwnerRequiresSuccessfulVacancyObservation(t *testing.T) {
	observe, kill := stopPortPIDProbe, forceKillByPortFn
	defer func() { stopPortPIDProbe, forceKillByPortFn = observe, kill }()
	forceKillByPortFn = func(int, time.Duration) (portKillOutcome, error) {
		t.Fatal("port selected a kill target")
		return portKillLookupUnavailable, nil
	}
	for _, tc := range []struct {
		name  string
		pid   int
		found bool
		err   error
	}{
		{name: "known vacancy"},
		{name: "same-image neighbor may own the port", pid: 455, found: true},
		{name: "probe failed", err: errors.New("synthetic probe failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopPortPIDProbe = func(int) (int, bool, error) { return tc.pid, tc.found, tc.err }
			got := forceKillOneSupervisorTarget(SupervisorDaemon{TaskName: "workspace-a", Port: 9123}, nil)
			if (got.Err == "") != (!tc.found && tc.err == nil) {
				t.Fatalf("unexpected stop result: %+v", got)
			}
		})
	}
}

func TestSerenaUnregisterReconcileFailurePreservesNewDescriptor(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()
	workspace := t.TempDir()
	task := SerenaTaskNameForWorkspace(workspace)
	old := SupervisorDaemon{TaskName: task, Server: "serena", Workspace: workspace, Port: 9123}
	replacement := SupervisorDaemon{TaskName: task, Server: "serena", Workspace: t.TempDir(), Port: 9124}
	path, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{old}}); err != nil {
		t.Fatal(err)
	}
	oldReconcile := registerSupervisorReconcileFn
	defer func() { registerSupervisorReconcileFn = oldReconcile }()
	cause := errors.New("synthetic reconcile error")
	registerSupervisorReconcileFn = func(context.Context, bool) (ReconcileResponse, error) {
		if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{replacement}}); err != nil {
			t.Fatal(err)
		}
		return ReconcileResponse{}, cause
	}
	_, err = mustNewAPI(t).RemoveSerenaSupervisorIntentForWorkspace(workspace)
	if !errors.Is(err, cause) || !errors.Is(err, errRegistrationProxyUnsettled) {
		t.Fatalf("missing reconcile or rollback conflict: %v", err)
	}
	current, err := ReadSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := current.FindSupervisorDaemonByTaskName(task); supervisorIntentTargetFingerprint(got) != supervisorIntentTargetFingerprint(&replacement) {
		t.Fatalf("rollback replaced newer descriptor: %+v", got)
	}
}

func TestWaitPortReleasedAfterPIDKill_UnsupportedProbeReportsWarning(t *testing.T) {
	original := stopPortPIDProbe
	defer func() { stopPortPIDProbe = original }()
	stopPortPIDProbe = func(int) (int, bool, error) { return 0, false, errPortOwnerUnsupported }
	warning, err := waitPortReleasedAfterPIDKill(9123, 521, 0)
	if err != nil || warning == "" {
		t.Fatalf("warning=%q err=%v", warning, err)
	}
}

type ownedLegacyStopFixture struct {
	*fakeScheduler
	stop func(scheduler.TaskSpec) error
}

func (s ownedLegacyStopFixture) StopOwnedWorkspaceTask(_ context.Context, expected scheduler.TaskSpec) error {
	return s.stop(expected)
}

func TestLegacyUnregisterUsesExactSchedulerOwnerForOccupiedPort(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()
	workspace, err := CanonicalWorkspacePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := WorkspaceKey(workspace)
	task := LSPTaskNameForWorkspaceLanguage(key, "go")
	const port = 9123
	reg := NewRegistry(h.regPath)
	if err := reg.PutLSP(WorkspaceEntry{WorkspaceKey: key, WorkspacePath: workspace, TaskName: task, Language: "go", Port: port}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	stops := 0
	legacy := ownedLegacyStopFixture{h.fakeSch, func(want scheduler.TaskSpec) error {
		stops++
		wantArgs := []string{"daemon", "workspace-proxy", "--port", "9123", "--workspace", workspace, "--language", "go"}
		if want.Name != task || want.WorkingDir != workspace || want.Command != testCanonicalMcphubPathOverride || !slices.Equal(want.Args, wantArgs) {
			t.Fatalf("legacy owner received wrong target %+v", want)
		}
		return nil
	}}
	oldScheduler, oldProbe, oldKill := testSchedulerFactory, stopPortPIDProbe, forceKillByPortFn
	defer func() { testSchedulerFactory, stopPortPIDProbe, forceKillByPortFn = oldScheduler, oldProbe, oldKill }()
	testSchedulerFactory = func() (testScheduler, error) { return legacy, nil }
	stopPortPIDProbe = func(int) (int, bool, error) {
		if stops == 0 {
			return 771, true, nil
		}
		return 0, false, nil
	}
	forceKillByPortFn = func(int, time.Duration) (portKillOutcome, error) {
		t.Fatal("port selected process")
		return portKillLookupUnavailable, nil
	}
	report, err := mustNewAPI(t).Unregister(workspace, []string{"go"})
	if err != nil || report == nil || len(report.Removed) != 1 || stops != 1 {
		t.Fatalf("legacy stop=%d report=%+v err=%v", stops, report, err)
	}
}

func TestWindowsForceStopDoesNotTerminateReportedPID(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows force-stop owner")
	}
	stopSupervisorTestSetup(t, stopSupervisorTestIntent(), nil)
	pinOwnerSIDMatch(t)
	status, identity, kill := supervisorIPCStatusFn, processIdentityByPID, stopForceKillPIDFn
	defer func() { supervisorIPCStatusFn, processIdentityByPID, stopForceKillPIDFn = status, identity, kill }()
	supervisorIPCStatusFn = func(context.Context) ([]DaemonStatus, error) {
		return []DaemonStatus{{TaskName: stopSupervisorTestTask, PID: 876}}, nil
	}
	processIdentityByPID = func(int) (string, string, bool) { return mcphubProcessImageName, mcphubProcessImageName, true }
	killed := false
	stopForceKillPIDFn = func(int) error { killed = true; return nil }
	_, _, _ = stopForceKillSupervisorOwned(context.Background(), "time", "")
	if killed {
		t.Fatal("force stop used the snapshot PID without a retained creator")
	}
}

func TestWindowsForceStopUsesExactCreatorResult(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows force-stop owner")
	}
	stopSupervisorTestSetup(t, stopSupervisorTestIntent(), nil)
	owner, kill := supervisorForceStopOwnerFn, stopForceKillPIDFn
	defer func() { supervisorForceStopOwnerFn, stopForceKillPIDFn = owner, kill }()
	stopForceKillPIDFn = func(int) error { t.Fatal("force creator result invoked a raw PID kill"); return nil }
	for _, tc := range []struct {
		name        string
		ownerErr    error
		portState   string
		wantError   bool
		wantWarning bool
	}{
		{name: "creator closed", portState: "free"},
		{name: "different listener", portState: "occupied", wantWarning: true},
		{name: "receipt followed by transport loss", portState: "free", ownerErr: ErrSupervisorIPCUnavailable, wantError: true},
		{name: "different listener and late cancellation", portState: "occupied", ownerErr: context.Canceled, wantWarning: true, wantError: true},
		{name: "probe failed after closure", portState: "unknown", wantError: true},
		{name: "ambiguous response", ownerErr: errors.New("synthetic response timeout"), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			supervisorForceStopOwnerFn = func(_ context.Context, d SupervisorDaemon) (ForceStopResultV1, error) {
				calls++
				if d.TaskName != stopSupervisorTestTask || d.Port != 9128 {
					t.Fatalf("wrong force target: %+v", d)
				}
				if tc.ownerErr != nil && tc.portState == "" {
					return ForceStopResultV1{}, tc.ownerErr
				}
				reply := forceStopClosedFixture(d.TaskName, d.Port)
				reply.Target.DescriptorFingerprint = supervisorIntentTargetFingerprint(&d)
				reply.PortState = tc.portState
				switch tc.portState {
				case "unknown":
					reply.PortError = "synthetic probe failure"
				case "occupied":
					reply.PortOwnerPID = 77
				}
				if err := validateForceStopResult(ForceStopCommandV1{ProtocolVersion: 1, Target: reply.Target}, reply); err != nil {
					t.Fatal(err)
				}
				return reply, tc.ownerErr
			}
			results, handled, err := stopForceKillSupervisorOwned(context.Background(), "time", "")
			if calls != 1 {
				t.Fatalf("original owner called %d times", calls)
			}
			if err != nil || !handled || len(results) != 1 {
				t.Fatalf("result=%+v handled=%v err=%v", results, handled, err)
			}
			if got := results[0]; (got.Err != "") != tc.wantError || (got.Warning != "") != tc.wantWarning {
				t.Fatalf("unexpected force result %+v", got)
			}
			if tc.portState != "" && tc.ownerErr != nil && (!strings.Contains(results[0].Err, tc.ownerErr.Error()) || !strings.Contains(results[0].Err, "original tree closed")) {
				t.Fatalf("lost closure or trailing error: %+v", results[0])
			}
		})
	}
}
