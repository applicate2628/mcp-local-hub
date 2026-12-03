package api

import (
	"errors"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestPortOutcomeRechecksAfterObservedOwnerExits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		nextPID int
		err     error
	}{{"absent", 0, nil}, {"new-listener", 502, nil}, {"same-numeric-pid", 501, nil}, {"unreadable", 0, errors.New("fixture second observation failed")}} {
		t.Run(tc.name, func(t *testing.T) {
			fakeMcphubIdentityForTest(t)
			const port, originalPID = 54321, 501
			ownerChecks := 0
			processOwnerSIDMatchesCurrentFn = func(pid int) (bool, error) {
				ownerChecks++
				if pid != originalPID {
					t.Fatalf("validated unexpected PID %d", pid)
				}
				return false, process.ErrProcessAlreadyExited
			}
			before := lookupPortPID
			t.Cleanup(func() { lookupPortPID = before })
			count := 0
			lookupPortPID = func(gotPort int) (int, bool, error) {
				if gotPort != port {
					t.Fatalf("lookup for port %d, want %d", gotPort, port)
				}
				count++
				if count == 1 {
					return originalPID, true, nil
				}
				return tc.nextPID, tc.nextPID != 0, tc.err
			}
			previous := taskkillProcessTreeByPIDFn
			t.Cleanup(func() { taskkillProcessTreeByPIDFn = previous })
			taskkillProcessTreeByPIDFn = func(int) error { t.Fatal("an observed or replacement PID must not be terminated"); return nil }
			outcome, err := killDaemonByPortOutcome(port, time.Millisecond)
			if count != 2 || ownerChecks != 1 {
				t.Errorf("exited observed owner did not get a fresh port observation: lookups=%d owner checks=%d", count, ownerChecks)
			}
			if tc.name == "absent" {
				if err != nil || outcome != portKillNoListener {
					t.Fatalf("no listener = %v, %v", outcome, err)
				}
			} else if err == nil || outcome != portKillProbeUnknown || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("claimed free port for %s: %v, %v", tc.name, outcome, err)
			}
		})
	}
}
