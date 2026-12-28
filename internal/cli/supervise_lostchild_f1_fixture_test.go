package cli

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func TestF1FixtureJoinsOwnedWorkersBeforeTeardown(t *testing.T) {
	for _, worker := range []string{"event_loop", "port_gate_worker"} {
		t.Run(worker, func(t *testing.T) {
			var outlived atomic.Bool
			synctest.Test(t, func(t *testing.T) {
				teardown := make(chan struct{})
				// Register first: this marker runs after the fixture TempDir cleanup.
				t.Cleanup(func() { close(teardown) })
				entered, release := make(chan struct{}), make(chan struct{})
				hold := func() {
					close(entered)
					<-release
				}
				probe := func(int) (int, bool, error) { return 0, false, nil }
				if worker == "port_gate_worker" {
					probe = func(int) (int, bool, error) {
						hold()
						return 0, false, nil // Stop at the fake probe; never classify or reap.
					}
				}
				d := globalDaemonDescriptor()
				ctrl, loop, _ := f1Controller(t, probe, func(api.SupervisorDaemon) error { return nil }, d)
				go func() {
					<-ctrl.ctx.Done()
					// The held worker cannot retire yet. Teardown must itself be waiting,
					// not allowed to finish while this callback is still in flight.
					synctest.Wait()
					select {
					case <-teardown:
						outlived.Store(true)
					default:
					}
					close(release)
				}()
				if worker == "event_loop" {
					loop.RegisterHandler(func(ev api.LoopEvent) {
						if ev.Kind == evControllerBarrier {
							hold()
						}
					})
					loop.Post(api.LoopEvent{Kind: evControllerBarrier})
				} else {
					ctrl.portGateCh <- portGateReq{d: d, ownerPID: 12345}
				}
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatalf("F1 fixture %s callback never entered", worker)
				}
			})
			if outlived.Load() {
				t.Fatalf("F1 fixture cleaned its temporary state before the %s callback retired", worker)
			}
		})
	}
}
