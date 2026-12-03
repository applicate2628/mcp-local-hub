package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestObserveSupervisorReadinessDistinguishesListenerRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner int
		found bool
		err   error
		want  string
	}{
		{"different-owner", 321, true, nil, "upstream_listener_owner_mismatch"},
		{"lookup-unavailable", 0, false, errors.New("fixture owner lookup unavailable"), "upstream_listener_owner_unverified"},
		{"not-listening", 0, false, nil, "upstream_listener_unbound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const task = "\\mcp-local-hub-fixture-default"
			const port, rootPID = 9127, 123
			started := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)
			tracker := NewDaemonRuntimeTracker()
			generation := tracker.MarkSpawned(task, rootPID, started)
			observeSupervisorReadinessWithDeps(t.Context(), tracker, nil,
				api.SupervisorDaemon{TaskName: task, Server: "fixture", Daemon: "default", Port: port, StartupBindDeadlineSeconds: 1},
				generation, rootPID, started, supervisorReadinessObserverDeps{
					now: func() time.Time { return started.Add(time.Second) },
					wait: func(context.Context, time.Duration) bool {
						t.Fatal("expired listener attempt tried to wait")
						return false
					},
					inspect: func(d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
						v := supervisorDaemonLivenessVerdictWithProbe(d, entry, now, supervisorLivenessProbe{
							PIDAlive: func(pid int) bool { return pid == rootPID },
							PortOwnerPID: func(value int) (int, bool, error) {
								if value != port {
									t.Fatalf("unexpected port: %d", value)
								}
								return tc.owner, tc.found, tc.err
							},
						}, 0)
						return v
					},
					probe: func(context.Context, int) api.MCPReadinessResult {
						t.Fatal("listener refusal must not trigger an MCP probe")
						return api.MCPReadinessResult{}
					},
				})
			entry, _ := tracker.Get(task)
			if entry.ReadinessObservation == nil || entry.ReadinessObservation.ListenerReady ||
				!entry.ReadinessObservation.DeadlineExceeded || entry.CurrentPID != rootPID ||
				entry.PIDGeneration != generation {
				t.Fatalf("unexpected observer output: %#v", entry)
			}
			snapshot := api.ReduceReadinessV1(api.ReadinessRequest{
				Observations: []api.DaemonReadinessObservationV1{*entry.ReadinessObservation},
			})
			if len(snapshot.Daemons) != 1 {
				t.Fatalf("readiness rows: %#v", snapshot.Daemons)
			}
			got := snapshot.Daemons[0]
			if got.Stage != api.ReadinessStageUpstreamListener || got.ServiceState != api.ServiceStateDegraded ||
				!got.Settled || got.Failure == nil || got.Failure.FailureID != tc.want {
				t.Fatalf("wanted settled %s, got %#v / %#v", tc.want, got, got.Failure)
			}
		})
	}
}
