//go:build windows

package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

// This owner-level fixture keeps the real retained-generation transaction,
// identity checks and IPC envelopes. Only the native wait result is modeled.
type upgradeOriginalExitHeld struct {
	process.HeldPIDGeneration
	wait       func(context.Context) (process.HeldPIDExitResult, error)
	waitCalls  int
	closeCalls int
	closeErr   error
}

func (h *upgradeOriginalExitHeld) WaitExit(ctx context.Context) (process.HeldPIDExitResult, error) {
	h.waitCalls++
	if h.closeCalls != 0 {
		return process.HeldPIDExitResult{}, errors.New("original owner closed before exit observation")
	}
	return h.wait(ctx)
}

func (h *upgradeOriginalExitHeld) Close() error {
	h.closeCalls++
	return errors.Join(h.HeldPIDGeneration.Close(), h.closeErr)
}

func TestRetainedGenerationOriginalExitBeforeSettlement(t *testing.T) {
	waitFailure := errors.New("native original exit wait failed")
	closeFailure := errors.New("native original owner close failed")
	cases := []struct {
		name        string
		result      process.HeldPIDExitResult
		waitErr     error
		closeErr    error
		wantSuccess bool
	}{
		{name: "pending_despite_free_lock_and_ports"},
		{name: "exit_code_unavailable", result: process.HeldPIDExitResult{Exited: true}},
		{name: "nonzero_exit", result: process.HeldPIDExitResult{Exited: true, ExitCodeAvailable: true, ExitCode: 7}, wantSuccess: true},
		{name: "native_wait_error", waitErr: waitFailure},
		{name: "context_cancelled", waitErr: context.Canceled},
		{name: "context_deadline", waitErr: context.DeadlineExceeded},
		{name: "wait_and_close_error", waitErr: waitFailure, closeErr: closeFailure},
		{name: "original_zero_exit", result: process.HeldPIDExitResult{Exited: true, ExitCodeAvailable: true}, wantSuccess: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetainedGenerationRunFixture(t)
			lifecycle := f.lifecycle(func(int) (*retainedGenerationObservationV1, error) {
				copy := f.observation
				copy.Ports = append([]retainedGenerationPortObservationV1(nil), f.observation.Ports...)
				return &copy, nil
			}, func(cmd string, version int) (retainedGenerationIPCExchangeV1, error) {
				return retainedGenerationValidExchange(cmd, version), nil
			})
			held := &upgradeOriginalExitHeld{HeldPIDGeneration: f.held, closeErr: tc.closeErr}
			held.wait = func(ctx context.Context) (process.HeldPIDExitResult, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > defaultSupervisorLockReleaseTimeout {
					t.Errorf("original wait must use the existing bounded handoff context")
				}
				if f.publishCalls != 0 || f.txn.Opts.ReplacementAuthority.Quiescence != nil || containsPartialPreventionStep(*f.pairOrder, "promote-cli") {
					t.Errorf("settlement or promotion preceded original process exit observation")
				}
				return tc.result, tc.waitErr
			}
			lifecycle.Retained.HoldSupervisor = func(pid int) (process.HeldPIDGeneration, error) {
				if pid != f.held.PID() {
					t.Fatalf("hold PID=%d want=%d", pid, f.held.PID())
				}
				return held, nil
			}
			err := f.run(t, lifecycle)
			t.Logf("result=%v wait=%d close=%d send=%v lock=%d ports=%d publish=%d promoted=%v",
				err, held.waitCalls, held.closeCalls, f.sendCalls, f.waitLock, f.verifyPorts, f.publishCalls,
				containsPartialPreventionStep(*f.pairOrder, "promote-cli"))
			if held.waitCalls != 1 || held.closeCalls != 1 || f.held.closeCalls != 1 || f.held.verifyCalls != 1 {
				t.Errorf("original owner wait=%d close=%d underlying_close=%d verify=%d", held.waitCalls, held.closeCalls, f.held.closeCalls, f.held.verifyCalls)
			}
			if strings.Join(f.sendCalls, ",") != "quiesce-timers,exit" || f.held.terminateCalls != 0 || f.legacy.forceKillCalled || f.legacy.quiesceCalled || f.legacy.exitCalled {
				t.Errorf("wrong lifecycle effects: send=%v terminate=%d ordinary=%v", f.sendCalls, f.held.terminateCalls, f.legacy.calls)
			}
			if tc.wantSuccess {
				if err != nil || f.publishCalls != 1 || f.txn.Opts.ReplacementAuthority.Quiescence == nil || !containsPartialPreventionStep(*f.pairOrder, "promote-cli") {
					t.Errorf("complete original exit did not permit settlement: err=%v publish=%d order=%v", err, f.publishCalls, *f.pairOrder)
				}
				return
			}
			if err == nil {
				t.Error("upgrade accepted unsettled original supervisor")
			}
			if tc.waitErr != nil && !errors.Is(err, tc.waitErr) {
				t.Errorf("primary original wait error lost: got=%v want=%v", err, tc.waitErr)
			}
			if tc.closeErr != nil && !errors.Is(err, tc.closeErr) {
				t.Errorf("original owner close error lost: got=%v want=%v", err, tc.closeErr)
			}
			if f.publishCalls != 0 || f.txn.Opts.ReplacementAuthority.Quiescence != nil || containsPartialPreventionStep(*f.pairOrder, "promote-cli") || f.legacy.startCalled {
				t.Errorf("unproved exit reached settlement/promotion/restart: publish=%d authority=%+v order=%v calls=%v", f.publishCalls, f.txn.Opts.ReplacementAuthority, *f.pairOrder, f.legacy.calls)
			}
		})
	}
}

func TestRetainedGenerationMissingOriginalWaitCapabilityRefusesBeforeIPC(t *testing.T) {
	f := newRetainedGenerationRunFixture(t)
	lifecycle := f.lifecycle(func(int) (*retainedGenerationObservationV1, error) {
		copy := f.observation
		copy.Ports = append([]retainedGenerationPortObservationV1(nil), f.observation.Ports...)
		return &copy, nil
	}, func(cmd string, version int) (retainedGenerationIPCExchangeV1, error) {
		return retainedGenerationValidExchange(cmd, version), nil
	})
	// Expose only the base contract even if the fixture gains an exit waiter.
	lifecycle.Retained.HoldSupervisor = func(int) (process.HeldPIDGeneration, error) {
		return struct{ process.HeldPIDGeneration }{f.held}, nil
	}
	err := f.run(t, lifecycle)
	if err == nil || len(f.sendCalls) != 0 || f.publishCalls != 0 || f.held.closeCalls != 1 || f.held.terminateCalls != 0 || f.txn.Opts.ReplacementAuthority.Quiescence != nil || containsPartialPreventionStep(*f.pairOrder, "promote-cli") {
		t.Fatalf("missing original wait capability: err=%v send=%v publish=%d close=%d terminate=%d authority=%+v order=%v",
			err, f.sendCalls, f.publishCalls, f.held.closeCalls, f.held.terminateCalls, f.txn.Opts.ReplacementAuthority, *f.pairOrder)
	}
}

func TestRetainedGenerationOriginalExitAndLockShareBudget(t *testing.T) {
	for _, name := range []string{"default_handoff", "earlier_parent"} {
		t.Run(name, func(t *testing.T) {
			f := newRetainedGenerationRunFixture(t)
			lifecycle := f.lifecycle(func(int) (*retainedGenerationObservationV1, error) {
				copy := f.observation
				copy.Ports = append([]retainedGenerationPortObservationV1(nil), f.observation.Ports...)
				return &copy, nil
			}, func(cmd string, version int) (retainedGenerationIPCExchangeV1, error) {
				return retainedGenerationValidExchange(cmd, version), nil
			})
			ctx := context.Background()
			var parentDeadline time.Time
			if name == "earlier_parent" {
				parentDeadline = time.Now().Add(30 * time.Second)
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, parentDeadline)
				defer cancel()
			}
			var originalWaitDeadline time.Time
			held := &upgradeOriginalExitHeld{HeldPIDGeneration: f.held}
			held.wait = func(waitCtx context.Context) (process.HeldPIDExitResult, error) {
				var ok bool
				originalWaitDeadline, ok = waitCtx.Deadline()
				if !ok || (!parentDeadline.IsZero() && !originalWaitDeadline.Equal(parentDeadline)) {
					t.Errorf("original wait deadline=%s, parent=%s", originalWaitDeadline, parentDeadline)
				}
				return process.HeldPIDExitResult{Exited: true, ExitCodeAvailable: true, ExitCode: 7}, nil
			}
			lifecycle.Retained.HoldSupervisor = func(int) (process.HeldPIDGeneration, error) { return held, nil }
			err := RunInstallUpgrade(ctx, UpgradeOpts{
				WindowsProduct: f.txn, WindowsProductPairLifecycle: lifecycle,
				BinaryPath: f.paths.priorCLI, PipePath: "retained-original-shared-budget", ExpectedPorts: []int{9123, 9124, 9125},
				WaitSupervisorLockReleased: func(lockCtx context.Context, timeout time.Duration) error {
					f.waitLock++
					deadline, ok := lockCtx.Deadline()
					if !ok || originalWaitDeadline.IsZero() || !deadline.Equal(originalWaitDeadline) || timeout != defaultSupervisorLockReleaseTimeout {
						t.Errorf("lock must retain original handoff budget: original=%s lock=%s timeout=%s", originalWaitDeadline, deadline, timeout)
					}
					return lockCtx.Err()
				},
				VerifyPortsUnbound: func([]int, time.Duration) error { f.verifyPorts++; return nil },
				Deps:               f.legacy,
			})
			if err != nil || held.waitCalls != 1 || held.closeCalls != 1 || f.waitLock != 1 || f.publishCalls != 1 {
				t.Fatalf("shared handoff: err=%v wait=%d close=%d lock=%d publish=%d", err, held.waitCalls, held.closeCalls, f.waitLock, f.publishCalls)
			}
		})
	}
}
