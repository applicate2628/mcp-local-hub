//go:build !windows

package api

// POSIX coverage uses synthetic process and port observations.

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A successful PID kill does not make a failed port probe a vacancy.
func TestForceKillOneSupervisorTarget_POSIXReleasesPIDButReportsPortProbeFailure(t *testing.T) {
	const (
		taskName = `\mcp-local-hub-time-default`
		pid      = 7711
		port     = 9315
	)

	origPID := stopForceKillPIDFn
	origForceKill := forceKillByPortFn
	origLookup := stopPortPIDProbe
	origIdentity := processIdentityByPID
	t.Cleanup(func() {
		stopForceKillPIDFn = origPID
		forceKillByPortFn = origForceKill
		stopPortPIDProbe = origLookup
		processIdentityByPID = origIdentity
	})

	stopPortPIDProbe = func(int) (int, bool, error) { return 0, false, errors.New("synthetic port observation failure") }

	var killedPIDs []int
	stopForceKillPIDFn = func(got int) error {
		killedPIDs = append(killedPIDs, got)
		return nil // trusted SIGKILL of the process group SUCCEEDED
	}
	// The success path must never consult the port kill after a trusted PID kill.
	forceKillByPortFn = func(p int, _ time.Duration) (portKillOutcome, error) {
		t.Fatalf("forceKillByPortFn called for port %d after a successful trusted PID kill", p)
		return portKillNoListener, nil
	}
	// The pre-kill identity gate (requireMcphubPIDImage) must pass so we reach the
	// trusted kill.
	processIdentityByPID = func(got int) (string, string, bool) {
		if got != pid {
			t.Fatalf("processIdentityByPID pid = %d, want %d", got, pid)
		}
		return mcphubProcessImageName, mcphubProcessImageName, true
	}

	d := SupervisorDaemon{TaskName: taskName, Server: "time", Daemon: "default", Port: port}
	pidByTask := map[string]int{"mcp-local-hub-time-default": pid}

	result := forceKillOneSupervisorTarget(d, pidByTask)

	if len(killedPIDs) != 1 || killedPIDs[0] != pid {
		t.Fatalf("trusted PID kills = %v, want exactly [%d]", killedPIDs, pid)
	}
	if !strings.Contains(result.Err, "synthetic port observation failure") {
		t.Fatalf("inconclusive port observation = %+v", result)
	}
}

// TestForceKillOneSupervisorTarget_POSIXAlreadyGonePIDKillReportsSuccess is the
// FIX 2 falsifying test. With a descriptor port set, lookupProcess nil, and the
// trusted PID kill reporting the process ALREADY GONE ("no such process"), the
// daemon is confirmed dead so the per-target row must be a clean SUCCESS (empty
// Err). forceKillByPortFn must NOT be consulted — falling through to it on POSIX
// is exactly the bug: killDaemonByPortOutcome returns portKillLookupUnavailable
// when lookupProcess == nil, which the caller turned into a "no usable
// port-release proof" FAILED row.
//
// Pre-fix this FAILS: the already-gone branch returned clean success only when
// d.Port == 0; with d.Port != 0 it fell through to the port path and carried the
// port-proof error.
func TestForceKillOneSupervisorTarget_POSIXAlreadyGonePIDKillReportsSuccess(t *testing.T) {
	const (
		taskName = `\mcp-local-hub-time-default`
		pid      = 7712
		port     = 9316
	)

	origPID := stopForceKillPIDFn
	origForceKill := forceKillByPortFn
	origLookup := lookupProcess
	origIdentity := processIdentityByPID
	t.Cleanup(func() {
		stopForceKillPIDFn = origPID
		forceKillByPortFn = origForceKill
		lookupProcess = origLookup
		processIdentityByPID = origIdentity
	})

	lookupProcess = nil

	stopForceKillPIDFn = func(int) error {
		// pidKillAlreadyGoneError(...) matches "no such process".
		return errors.New("no such process")
	}
	forceKillByPortFn = func(p int, _ time.Duration) (portKillOutcome, error) {
		t.Fatalf("forceKillByPortFn called for port %d after an already-gone PID kill; the daemon is confirmed dead", p)
		return portKillNoListener, nil
	}
	processIdentityByPID = func(got int) (string, string, bool) {
		if got != pid {
			t.Fatalf("processIdentityByPID pid = %d, want %d", got, pid)
		}
		return mcphubProcessImageName, mcphubProcessImageName, true
	}

	d := SupervisorDaemon{TaskName: taskName, Server: "time", Daemon: "default", Port: port}
	pidByTask := map[string]int{"mcp-local-hub-time-default": pid}

	result := forceKillOneSupervisorTarget(d, pidByTask)

	if result.Err != "" {
		t.Fatalf("result.Err = %q, want empty — an already-gone daemon with a port is confirmed dead, so the force-stop goal already holds", result.Err)
	}
}
