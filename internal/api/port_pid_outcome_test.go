package api

import (
	"errors"
	"testing"
	"time"
)

// These tests replace package-level probes and must run serially.
func TestPortPIDInitialObservationOutcome(t *testing.T) {
	const port, pid = 33831, 63831
	probeErr := errors.New("port owner observation failed")
	for _, tc := range []struct {
		name  string
		pid   int
		found bool
		err   error
	}{
		{name: "observation failure", err: probeErr},
		{name: "observation deadline", err: ErrProbeTimeout},
		{name: "error overrides reported listener", pid: pid, found: true, err: probeErr},
		{name: "observed vacancy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldProbe, oldMetrics := stopPortPIDProbe, lookupProcess
			oldIdentity, oldTaskkill := processIdentityByPID, taskkillProcessTreeByPIDFn
			t.Cleanup(func() {
				stopPortPIDProbe, lookupProcess = oldProbe, oldMetrics
				processIdentityByPID, taskkillProcessTreeByPIDFn = oldIdentity, oldTaskkill
			})

			// The legacy metrics hook conflated a failed observation with vacancy.
			lookupProcess = func(int) (int, uint64, int64, bool) { return 0, 0, 0, false }
			stopPortPIDProbe = func(gotPort int) (int, bool, error) {
				if gotPort != port {
					t.Fatalf("observation port = %d, want %d", gotPort, port)
				}
				return tc.pid, tc.found, tc.err
			}
			processIdentityByPID = func(gotPID int) (string, string, bool) {
				t.Fatalf("unexpected identity lookup for pid %d", gotPID)
				return "", "", false
			}
			taskkillProcessTreeByPIDFn = func(gotPID int) error {
				t.Fatalf("unexpected stop for pid %d", gotPID)
				return nil
			}

			outcome, err := killDaemonByPortOutcome(port, time.Second)
			if !errors.Is(err, tc.err) {
				t.Fatalf("stop outcome = (%v, %v), want cause %v", outcome, err, tc.err)
			}
			if tc.err == nil && outcome != portKillNoListener {
				t.Fatalf("outcome = %v, want observed vacancy", outcome)
			}
			if tc.err != nil && outcome != portKillProbeUnknown {
				t.Fatalf("outcome = %v reports vacancy or release after a failed observation", outcome)
			}
		})
	}
}

func TestPortPIDReleaseObservationOutcome(t *testing.T) {
	const port, pid = 33832, 63832
	probeErr := errors.New("port release observation failed")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "observation failure", err: probeErr},
		{name: "observation deadline", err: ErrProbeTimeout},
		{name: "observed release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldProbe, oldMetrics := stopPortPIDProbe, lookupProcess
			oldIdentity, oldSID := processIdentityByPID, processOwnerSIDMatchesCurrentFn
			oldTaskkill := taskkillProcessTreeByPIDFn
			t.Cleanup(func() {
				stopPortPIDProbe, lookupProcess = oldProbe, oldMetrics
				processIdentityByPID, processOwnerSIDMatchesCurrentFn = oldIdentity, oldSID
				taskkillProcessTreeByPIDFn = oldTaskkill
			})

			stops, observations := 0, 0
			lookupProcess = func(int) (int, uint64, int64, bool) {
				if stops == 0 {
					return pid, 0, 0, true
				}
				return 0, 0, 0, false
			}
			stopPortPIDProbe = func(gotPort int) (int, bool, error) {
				if gotPort != port {
					t.Fatalf("observation port = %d, want %d", gotPort, port)
				}
				observations++
				if stops == 0 {
					return pid, true, nil
				}
				return 0, false, tc.err
			}
			processIdentityByPID = func(gotPID int) (string, string, bool) {
				return mcphubProcessImageName, "", gotPID == pid
			}
			processOwnerSIDMatchesCurrentFn = func(gotPID int) (bool, error) {
				return gotPID == pid, nil
			}
			taskkillProcessTreeByPIDFn = func(gotPID int) error {
				if gotPID != pid {
					t.Fatalf("stop pid = %d, want %d", gotPID, pid)
				}
				stops++
				return nil
			}

			outcome, err := killDaemonByPortOutcome(port, time.Second)
			if !errors.Is(err, tc.err) {
				t.Fatalf("stop outcome = (%v, %v), want cause %v", outcome, err, tc.err)
			}
			if tc.err == nil && outcome != portKillKilled {
				t.Fatalf("outcome = %v, want observed release", outcome)
			}
			if tc.err != nil && outcome != portKillProbeUnknown {
				t.Fatalf("outcome = %v reports vacancy or release after a failed observation", outcome)
			}
			if stops != 1 || observations != 2 {
				t.Fatalf("stops = %d, observations = %d; want one stop and two observations", stops, observations)
			}
		})
	}
}

func TestPortPIDLegacyUnavailableSkipsObservation(t *testing.T) {
	oldProbe, oldMetrics := stopPortPIDProbe, lookupProcess
	t.Cleanup(func() { stopPortPIDProbe, lookupProcess = oldProbe, oldMetrics })
	lookupProcess = nil
	stopPortPIDProbe = func(port int) (int, bool, error) {
		t.Fatalf("observation ran for port %d without the legacy platform hook", port)
		return 0, false, nil
	}

	outcome, err := killDaemonByPortOutcome(33833, time.Second)
	if outcome != portKillLookupUnavailable || err != nil {
		t.Fatalf("stop outcome = (%v, %v), want unavailable with no error", outcome, err)
	}
}

// stubLegacyPortObservation enables the legacy port operation while keeping
// its actual observations on the PID-only probe.
func stubLegacyPortObservation(t *testing.T, probe func(int) (int, bool, error)) {
	t.Helper()
	oldProbe, oldMetrics := stopPortPIDProbe, lookupProcess
	t.Cleanup(func() { stopPortPIDProbe, lookupProcess = oldProbe, oldMetrics })
	stopPortPIDProbe = probe
	lookupProcess = func(port int) (int, uint64, int64, bool) {
		t.Fatalf("legacy port operation queried metrics for port %d", port)
		return 0, 0, 0, false
	}
}

func TestPortPIDUnknownOwnershipDoesNotPermitDowngrade(t *testing.T) {
	const port, wrapperPID = 33835, 63835
	probeErr := errors.New("port owner query failed")
	cases := []struct {
		name         string
		wired        bool
		missingProbe bool
		pid          int
		found        bool
		err          error
		wantOutcome  probeOutcome
		wantOwned    bool
		wantResolved bool
	}{
		{name: "surface absent", wantOutcome: probeSurfaceUnavailable},
		{name: "wired without PID probe", wired: true, missingProbe: true, wantOutcome: probeUnknown, wantResolved: true},
		{name: "successful snapshot without owner", wired: true, wantOutcome: probeUnknown, wantResolved: true},
		{name: "query failure", wired: true, err: probeErr, wantOutcome: probeUnknown, wantResolved: true},
		{name: "query timeout", wired: true, err: ErrProbeTimeout, wantOutcome: probeUnknown, wantResolved: true},
		{name: "error overrides matching wrapper", wired: true, pid: wrapperPID, found: true, err: probeErr, wantOutcome: probeUnknown, wantResolved: true},
		{name: "invalid listener", wired: true, pid: -1, found: true, wantOutcome: probeUnknown, wantResolved: true},
		{name: "matching wrapper observed", wired: true, pid: wrapperPID, found: true, wantOutcome: probeResolved, wantOwned: true, wantResolved: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.wired {
				stubLegacyPortObservation(t, func(int) (int, bool, error) {
					t.Fatal("port probe ran without legacy platform support")
					return 0, false, nil
				})
				lookupProcess = nil
			} else if tc.missingProbe {
				stubLegacyPortObservation(t, nil)
			} else {
				stubLegacyPortObservation(t, func(int) (int, bool, error) { return tc.pid, tc.found, tc.err })
			}
			pid, outcome := supervisorOwnedPortPIDOutcome(port)
			wantPID := 0
			if tc.wantOutcome == probeResolved {
				wantPID = wrapperPID
			}
			if pid != wantPID || outcome != tc.wantOutcome {
				t.Fatalf("owner observation = (%d, %v), want (%d, %v)", pid, outcome, wantPID, tc.wantOutcome)
			}
			owned, resolved := internalPortListenerChainsToWrapperPID(port, wrapperPID)
			if owned != tc.wantOwned || resolved != tc.wantResolved {
				t.Fatalf("internal ownership = (%v, %v), want (%v, %v)", owned, resolved, tc.wantOwned, tc.wantResolved)
			}
		})
	}
}
