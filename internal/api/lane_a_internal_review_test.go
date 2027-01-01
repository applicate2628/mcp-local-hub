package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/scheduler"
)

func setupLaneAState(t *testing.T) string {
	t.Helper()
	stateDir := apitest.HardenedTempDir(t)
	restoreState := SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restoreState)
	t.Setenv("LOCALAPPDATA", stateDir)
	t.Setenv("XDG_STATE_HOME", stateDir)
	if err := WriteSupervisorIntent(filepath.Join(stateDir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatalf("seed empty supervisor-intent.json: %v", err)
	}
	return stateDir
}

func TestRestartAllSkipsHubInfrastructureSchedulerTasks(t *testing.T) {
	setupLaneAState(t)

	const daemonTask = `\mcp-local-hub-laneatest-default`
	fake := &restartAllFakeScheduler{tasks: []scheduler.TaskStatus{
		{Name: daemonTask},
		{Name: `\mcp-local-hub-supervisor`},
		{Name: `\mcp-local-hub-liveness`},
		{Name: `\mcp-local-hub-workspace-weekly-refresh`},
	}}

	origFactory := restartSchedulerFactory
	restartSchedulerFactory = func() (scheduler.Scheduler, error) { return fake, nil }
	t.Cleanup(func() { restartSchedulerFactory = origFactory })

	results, err := NewAPI().RestartAll()
	if err != nil {
		t.Fatalf("RestartAll: %v", err)
	}
	if len(fake.stopNames) != 1 || fake.stopNames[0] != daemonTask {
		t.Fatalf("scheduler Stop calls = %v, want only [%s]", fake.stopNames, daemonTask)
	}
	if len(fake.runNames) != 1 || fake.runNames[0] != daemonTask {
		t.Fatalf("scheduler Run calls = %v, want only [%s]", fake.runNames, daemonTask)
	}
	if len(results) != 1 || results[0].TaskName != daemonTask || results[0].Err != "" {
		t.Fatalf("results = %+v, want one daemon success row", results)
	}
}

func TestStopAllSkipsHubInfrastructureSchedulerTasks(t *testing.T) {
	setupLaneAState(t)
	installRecordingAudit(t, &recordingAuditWriter{})

	const daemonTask = `\mcp-local-hub-laneatest-default`
	fake := &restartAllFakeScheduler{tasks: []scheduler.TaskStatus{
		{Name: daemonTask},
		{Name: `\mcp-local-hub-supervisor`},
		{Name: `\mcp-local-hub-liveness`},
		{Name: `\mcp-local-hub-workspace-weekly-refresh`},
	}}

	origFactory := stopSchedulerFactory
	stopSchedulerFactory = func() (scheduler.Scheduler, error) { return fake, nil }
	t.Cleanup(func() { stopSchedulerFactory = origFactory })

	var killPorts []int
	origKill := killByPortFn
	killByPortFn = func(port int, timeout time.Duration) error {
		killPorts = append(killPorts, port)
		return nil
	}
	t.Cleanup(func() { killByPortFn = origKill })

	results, err := NewAPI().StopAll()
	if err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if len(killPorts) != 1 {
		t.Fatalf("killByPortFn calls = %d ports=%v, want one daemon kill only", len(killPorts), killPorts)
	}
	if len(fake.stopNames) != 1 || fake.stopNames[0] != daemonTask {
		t.Fatalf("scheduler Stop calls = %v, want only [%s]", fake.stopNames, daemonTask)
	}
	if len(results) != 1 || results[0].TaskName != daemonTask || results[0].Err != "" {
		t.Fatalf("results = %+v, want one daemon success row", results)
	}
}

func TestLegacySchedulerStopRefusalBlocksRestartAndAppearsInResults(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*API) ([]RestartResult, error)
	}{
		{"stop", func(a *API) ([]RestartResult, error) { return a.Stop("laneatest", "default") }},
		{"stop-all", (*API).StopAll},
		{"restart", func(a *API) ([]RestartResult, error) { return a.Restart("laneatest", "default") }},
		{"restart-all", (*API).RestartAll},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupLaneAState(t)
			installRecordingAudit(t, &recordingAuditWriter{})
			seedManifestsWithDaemons(t, map[string]map[string]int{"laneatest": {"default": 9302}})
			const taskName = `\mcp-local-hub-laneatest-default`
			fake := &restartAllFakeScheduler{
				tasks:   []scheduler.TaskStatus{{Name: taskName}},
				stopErr: errors.New("controlled scheduler Stop refusal"),
			}
			oldStop, oldRestart := stopSchedulerFactory, restartSchedulerFactory
			stopSchedulerFactory = func() (scheduler.Scheduler, error) { return fake, nil }
			restartSchedulerFactory = func() (scheduler.Scheduler, error) { return fake, nil }
			t.Cleanup(func() { stopSchedulerFactory, restartSchedulerFactory = oldStop, oldRestart })
			oldKill, oldWait := killByPortFn, waitForPortFreeFn
			killByPortFn = func(int, time.Duration) error { return nil }
			waitForPortFreeFn = func(int, time.Duration) error { return nil }
			t.Cleanup(func() { killByPortFn, waitForPortFreeFn = oldKill, oldWait })

			result, err := tc.run(NewAPI())
			if err != nil || len(result) != 1 || result[0].TaskName != taskName ||
				!strings.Contains(result[0].Err, fake.stopErr.Error()) {
				t.Errorf("result=%+v error=%v; want per-task Stop refusal", result, err)
			}
			if len(fake.stopNames) != 1 || len(fake.runNames) != 0 {
				t.Errorf("Stop calls=%v Run calls=%v; want one Stop and no Run", fake.stopNames, fake.runNames)
			}
		})
	}
}

func TestPreflight_AllowsSupervisorIntentNativeHTTPInternalPortAndRejectsRowlessPort(t *testing.T) {
	stateDir := daemonIntentTestHelper(t)
	preparePreflightBinaryChecks(t)

	const (
		externalPort = 33001
		internalPort = externalPort + config.NativeHTTPInternalPortOffset
		internalPID  = 61001
		daemonPID    = 61002
	)
	const taskName = `\mcp-local-hub-lanehttp-alpha`
	m := &config.ServerManifest{
		Name:      "lanehttp",
		Kind:      config.KindGlobal,
		Transport: config.TransportNativeHTTP,
		Command:   "go",
		Daemons:   []config.DaemonSpec{{Name: "alpha", Port: externalPort}},
	}

	origPortInUse := preflightPortInUse
	origParent := processNameAndParentByPID
	origIdent := processIdentityByPID
	origSched := schedulerStatusForOwnPort
	origStatus := supervisorIPCStatusFn
	t.Cleanup(func() {
		preflightPortInUse = origPortInUse
		processNameAndParentByPID = origParent
		processIdentityByPID = origIdent
		schedulerStatusForOwnPort = origSched
		supervisorIPCStatusFn = origStatus
	})

	preflightPortInUse = func(port int) bool { return port == internalPort }
	stubLegacyPortObservation(t, func(port int) (int, bool, error) {
		if port == internalPort {
			return internalPID, true, nil
		}
		return 0, false, nil
	})
	processNameAndParentByPID = fakeProcessNameAndParent(map[int]struct {
		image  string
		parent int
	}{
		internalPID: {image: "python.exe", parent: daemonPID},
	})
	processIdentityByPID = func(pid int) (string, string, bool) {
		if pid == internalPID {
			return "python.exe", "mcphub.exe", true
		}
		return "", "", false
	}
	schedulerStatusForOwnPort = func(string) (scheduler.TaskStatus, error) {
		return scheduler.TaskStatus{}, scheduler.ErrTaskNotFound
	}
	supervisorIPCStatusFn = func(context.Context) ([]DaemonStatus, error) {
		return []DaemonStatus{{TaskName: taskName, PID: daemonPID, State: "Running"}}, nil
	}

	intentPath := filepath.Join(stateDir, supervisorIntentFileLeaf)
	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{
		Version: 1,
		Daemons: []SupervisorDaemon{{
			TaskName: taskName,
			Server:   "lanehttp",
			Daemon:   "alpha",
			Command:  "go",
			Port:     externalPort,
		}},
	}); err != nil {
		t.Fatalf("seed supervisor intent: %v", err)
	}
	if err := Preflight(m, "alpha"); err != nil {
		t.Fatalf("Preflight should accept native-http internal port from matching supervisor intent row: %v", err)
	}

	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatalf("clear supervisor intent: %v", err)
	}
	err := Preflight(m, "alpha")
	if err == nil {
		t.Fatal("Preflight accepted a rowless native-http internal port; want collision")
	}
	if !strings.Contains(err.Error(), "internal port 43001 already in use") {
		t.Fatalf("Preflight error = %v, want rowless internal-port collision", err)
	}
}

func TestStopForceUsesSupervisorPIDThenWaitsOnDescriptorPort(t *testing.T) {
	const taskName = `\mcp-local-hub-laneatest-default`
	pinOwnerSIDMatch(t) // SEC-F3: same-user owner; this test asserts the PID/port path.

	origIdent := processIdentityByPID
	origForcePort := forceKillByPortFn
	origPIDKill := stopForceKillPIDFn
	origLookup := stopPortPIDProbe
	t.Cleanup(func() {
		processIdentityByPID = origIdent
		forceKillByPortFn = origForcePort
		stopForceKillPIDFn = origPIDKill
		stopPortPIDProbe = origLookup
	})

	processIdentityByPID = func(pid int) (string, string, bool) {
		if pid == 62001 {
			return "mcphub.exe", "svchost.exe", true
		}
		return "", "", false
	}
	var portKills []int
	forceKillByPortFn = func(port int, timeout time.Duration) (portKillOutcome, error) {
		portKills = append(portKills, port)
		t.Fatalf("forceKillByPortFn called for port %d after successful PID kill", port)
		return portKillNoListener, nil
	}
	var portLookups int
	stopPortPIDProbe = func(port int) (int, bool, error) {
		portLookups++
		if port != 33002 {
			t.Fatalf("stopPortPIDProbe port = %d, want 33002", port)
		}
		return 0, false, nil
	}
	var pidKills []int
	stopForceKillPIDFn = func(pid int) error {
		pidKills = append(pidKills, pid)
		return nil
	}

	result := forceKillOneSupervisorTarget(
		SupervisorDaemon{TaskName: taskName, Port: 33002},
		map[string]int{strings.TrimPrefix(taskName, `\`): 62001},
	)
	if result.Err != "" {
		t.Fatalf("forceKillOneSupervisorTarget error = %q, want success", result.Err)
	}
	if len(pidKills) != 1 || pidKills[0] != 62001 {
		t.Fatalf("PID kills = %v, want [62001]", pidKills)
	}
	if portLookups == 0 {
		t.Fatal("stopPortPIDProbe was not consulted to wait for descriptor-port release after PID kill")
	}
	if len(portKills) != 0 {
		t.Fatalf("port kills = %v, want none after successful PID kill", portKills)
	}
}

// TestStopForceAlreadyGonePIDKillShortCircuitsToSuccess pins the bot PR #288
// r35-1 (site 2) fix: when the trusted PID kill reports the process ALREADY GONE
// ("already gone"/"no such process"/etc), the daemon is confirmed dead, so the
// force-stop goal already holds and the already-gone branch returns clean success
// UNCONDITIONALLY — regardless of d.Port — WITHOUT consulting the port classifier.
//
// This inverts the prior entrenching assertion (the old
// TestStopForcePIDKillErrorFallsThroughToPortClassifier), which required the
// already-gone case with d.Port != 0 to fall through to the port classifier
// (portLookups > 0). That fall-through was exactly the POSIX bug: on non-Windows
// lookupProcess is nil, so killDaemonByPortOutcome returns portKillLookupUnavailable
// and the caller turned a confirmed-dead daemon into a "no usable port-release
// proof" FAILED row. The identity-refusal fall-through (a PID that was NEVER
// killed) is a DISTINCT, still-correct case covered by
// TestStopForcePIDIdentityRefusalFallsThroughToPortClassifier above.
func TestStopForceAlreadyGonePIDKillShortCircuitsToSuccess(t *testing.T) {
	const taskName = `\mcp-local-hub-laneatest-default`
	const bareTask = "mcp-local-hub-laneatest-default"
	const pid = 62201
	const port = 33007
	pinOwnerSIDMatch(t) // SEC-F3: same-user owner; this test asserts the already-gone short-circuit.

	origLookup := lookupProcess
	origIdent := processIdentityByPID
	origForcePort := forceKillByPortFn
	origPIDKill := stopForceKillPIDFn
	t.Cleanup(func() {
		lookupProcess = origLookup
		processIdentityByPID = origIdent
		forceKillByPortFn = origForcePort
		stopForceKillPIDFn = origPIDKill
	})

	forceKillByPortFn = func(p int, _ time.Duration) (portKillOutcome, error) {
		t.Fatalf("forceKillByPortFn called for port %d after an already-gone PID kill; the daemon is confirmed dead", p)
		return portKillNoListener, nil
	}
	processIdentityByPID = func(gotPID int) (string, string, bool) {
		if gotPID != pid {
			t.Fatalf("processIdentityByPID pid = %d, want %d", gotPID, pid)
		}
		return "mcphub.exe", "svchost.exe", true
	}
	stopForceKillPIDFn = func(gotPID int) error {
		if gotPID != pid {
			t.Fatalf("stopForceKillPIDFn pid = %d, want %d", gotPID, pid)
		}
		return errors.New("synthetic stale PID already gone")
	}
	var portLookups int
	lookupProcess = func(gotPort int) (int, uint64, int64, bool) {
		portLookups++
		if gotPort != port {
			t.Fatalf("lookupProcess port = %d, want %d", gotPort, port)
		}
		return 0, 0, 0, false
	}

	result := forceKillOneSupervisorTarget(
		SupervisorDaemon{TaskName: taskName, Port: port},
		map[string]int{bareTask: pid},
	)
	if result.Err != "" {
		t.Fatalf("forceKillOneSupervisorTarget error = %q, want clean success after an already-gone PID kill (confirmed dead)", result.Err)
	}
	if portLookups != 0 {
		t.Fatalf("port classifier consulted %d times after an already-gone PID kill; want 0 — already-gone short-circuits to success before the port path", portLookups)
	}
}

func TestStopForcePortKillRejectsIdentityLookupFailure(t *testing.T) {
	const port = 33008
	const ownerPID = 65001

	origIdent := processIdentityByPID
	origTaskkill := taskkillProcessTreeByPIDFn
	t.Cleanup(func() {
		processIdentityByPID = origIdent
		taskkillProcessTreeByPIDFn = origTaskkill
	})

	stubLegacyPortObservation(t, func(gotPort int) (int, bool, error) {
		if gotPort != port {
			t.Fatalf("observation port = %d, want %d", gotPort, port)
		}
		return ownerPID, true, nil
	})
	processIdentityByPID = func(pid int) (string, string, bool) {
		if pid != ownerPID {
			t.Fatalf("processIdentityByPID pid = %d, want %d", pid, ownerPID)
		}
		return "", "", false
	}
	taskkillProcessTreeByPIDFn = func(pid int) error {
		t.Fatalf("taskkillProcessTreeByPIDFn called after identity lookup failure for pid %d", pid)
		return nil
	}

	outcome, err := killDaemonByPortOutcome(port, 5*time.Second)
	if err == nil {
		t.Fatal("killDaemonByPortOutcome returned nil error after identity lookup failure; want fail-closed error")
	}
	if outcome != portKillIdentityMismatch {
		t.Fatalf("outcome = %v, want %v", outcome, portKillIdentityMismatch)
	}
	if !strings.Contains(err.Error(), "process identity lookup failed") {
		t.Fatalf("error = %q, want identity lookup failure", err.Error())
	}
}

func TestStopForceSupervisorPIDRejectsIdentityLookupFailure(t *testing.T) {
	const taskName = `\mcp-local-hub-laneatest-default`
	const bareTask = "mcp-local-hub-laneatest-default"
	const stalePID = 65002

	origIdent := processIdentityByPID
	origPIDKill := stopForceKillPIDFn
	t.Cleanup(func() {
		processIdentityByPID = origIdent
		stopForceKillPIDFn = origPIDKill
	})

	processIdentityByPID = func(pid int) (string, string, bool) {
		if pid != stalePID {
			t.Fatalf("processIdentityByPID pid = %d, want %d", pid, stalePID)
		}
		return "", "", false
	}
	stopForceKillPIDFn = func(pid int) error {
		t.Fatalf("stopForceKillPIDFn called after identity lookup failure for pid %d", pid)
		return nil
	}

	result := forceKillOneSupervisorTarget(
		SupervisorDaemon{TaskName: taskName, Port: 0},
		map[string]int{bareTask: stalePID},
	)
	if result.Err == "" {
		t.Fatal("forceKillOneSupervisorTarget returned success after PID identity lookup failure; want fail-closed error")
	}
	if !strings.Contains(result.Err, "process identity lookup failed") {
		t.Fatalf("error = %q, want identity lookup failure", result.Err)
	}
}
