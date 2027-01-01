package cli

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

type cancelMCPFrontRecoveryOnDeadlineContext struct {
	context.Context
	cancel context.CancelFunc
}

func (c cancelMCPFrontRecoveryOnDeadlineContext) Deadline() (time.Time, bool) {
	c.cancel()
	return c.Context.Deadline()
}

func TestMCPFrontRouteActivationRecoveryDriver_SkipsPassAfterOwnerCancellation(t *testing.T) {
	stateDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		var lockCalls int
		var reported api.SupervisorEvent
		// Cancel when the selected pass computes its child deadline. Do not
		// rely on the order of two ready select cases or on elapsed real time.
		driver := startMCPFrontRouteActivationRecoveryDriver(
			cancelMCPFrontRecoveryOnDeadlineContext{Context: parent, cancel: cancel}, nil,
			func(ctx context.Context) {
				_ = recoverMCPFrontRouteActivation(ctx, stateDir, mcpFrontRouteActivationRecoveryOps{
					acquireLock: func(ctx context.Context, _ string) (func(), error) {
						lockCalls++
						return func() {}, ctx.Err()
					},
					emit: func(event api.SupervisorEvent) error {
						reported = event
						return nil
					},
				})
			},
		)
		defer driver.Stop()

		driver.Trigger()
		synctest.Wait()
		if err := parent.Err(); err != context.Canceled {
			t.Fatalf("pass did not reach the fixture cancellation point: %v", err)
		}
		if lockCalls != 0 || reported.Event != "" {
			t.Fatalf("canceled queued recovery entered lock %d time(s), emitted %q (%v); want no pass",
				lockCalls, reported.Event, reported.Body["reason"])
		}
	})
}
