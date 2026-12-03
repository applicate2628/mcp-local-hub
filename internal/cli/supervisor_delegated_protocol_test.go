package cli

import (
	"context"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestSupervisorReadinessDelegatedListenerRecheckedAfterProtocol(t *testing.T) {
	for _, tc := range []struct {
		name                string
		lost, returns, late bool
	}{
		{"unchanged original", false, false, false},
		{"original listener replaced during protocol", true, false, false},
		{"loss after deadline settles with ownership reason", true, false, true},
		{"temporary ownership refusal reacquires then reprobes", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now().UTC()
			d := api.SupervisorDaemon{TaskName: "fixture", Port: 9127}
			tracker := NewDaemonRuntimeTracker()
			generation := tracker.MarkSpawned(d.TaskName, 42, started)
			ownsListener, inspectCalls, protocolCalls := true, 0, 0
			clock := started
			observeSupervisorReadinessWithDeps(t.Context(), tracker, nil, d, generation, 42, started, supervisorReadinessObserverDeps{
				now: func() time.Time { return clock },
				wait: func(context.Context, time.Duration) bool {
					if !tc.lost || protocolCalls != 1 {
						t.Fatal("unexpected retry")
					}
					state, _ := tracker.Get(d.TaskName)
					if got := state.ReadinessObservation; got == nil || got.ListenerReady || got.MCPInitializeReady || got.MCPToolsListReady {
						t.Fatalf("stale success before reacquisition: %+v", got)
					}
					got := state.ReadinessObservation
					if got.DeadlineExceeded != tc.late || len(got.Failures) != 1 || got.Failures[0].Retryable == tc.late {
						t.Fatalf("transient ownership loss settled before the deadline: %+v", got)
					}
					ownsListener = tc.returns
					return tc.returns
				},
				inspect: func(api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
					inspectCalls++
					if !ownsListener {
						return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortOwnerMismatch, ObservedPortOwnerPID: 99}
					}
					return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofAdmittedProductListener}
				},
				probe: func(context.Context, int) api.MCPReadinessResult {
					protocolCalls++
					if tc.lost && protocolCalls == 1 {
						ownsListener = false
						if tc.late {
							clock = clock.Add(time.Minute)
						}
					}
					return api.MCPReadinessResult{State: api.MCPReadinessReady}
				},
			})
			state, ok := tracker.Get(d.TaskName)
			wantProbes := 1
			if tc.returns {
				wantProbes = 2
			}
			if !ok || state.ReadinessObservation == nil || inspectCalls != 2*wantProbes || protocolCalls != wantProbes {
				t.Fatalf("state=%+v, inspect=%d, protocol=%d", state, inspectCalls, protocolCalls)
			}
			got := *state.ReadinessObservation
			stopped := tc.lost && !tc.returns
			if got.ListenerReady == stopped || got.MCPInitializeReady == stopped || got.MCPToolsListReady == stopped {
				t.Fatalf("protocol result outlived ownership: %+v", got)
			}
			if stopped && (len(got.Failures) != 1 || got.Failures[0].FailureID != "upstream_listener_owner_mismatch") {
				t.Fatalf("must retain listener ownership failure: %+v", got.Failures)
			}
		})
	}
}
