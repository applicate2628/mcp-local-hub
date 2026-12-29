//go:build windows

package cli

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/process"
)

type upgradeTrayTestWaiter struct {
	*upgradeGUITestHeldGeneration
	wait func(context.Context) (process.HeldPIDExitResult, error)
}

func (h upgradeTrayTestWaiter) WaitExit(ctx context.Context) (process.HeldPIDExitResult, error) {
	return h.wait(ctx)
}

func TestUpgradeTrayAcceptsCooperativeExitWithoutTermination(t *testing.T) {
	var order []string
	held := upgradeTrayTestWaiter{
		upgradeGUITestHeldGeneration: &upgradeGUITestHeldGeneration{role: "tray", order: &order},
		wait: func(ctx context.Context) (process.HeldPIDExitResult, error) {
			if _, bounded := ctx.Deadline(); !bounded {
				t.Fatal("cooperative tray observation has no deadline")
			}
			order = append(order, "observe")
			return process.HeldPIDExitResult{Exited: true, ExitCodeAvailable: true}, nil
		},
	}
	if err := settleUpgradeTrayExit(t.Context(), held); err != nil || !reflect.DeepEqual(order, []string{"observe"}) {
		t.Fatalf("cooperative tray exit: err=%v order=%v", err, order)
	}
}

func TestUpgradeTrayReceivesDelayedOriginalExitAfterDenial(t *testing.T) {
	waitStarted := make(chan struct{})
	exitSignalled := make(chan struct{})
	result := make(chan error, 1)
	var order []string
	observations := 0
	held := upgradeTrayTestWaiter{
		upgradeGUITestHeldGeneration: &upgradeGUITestHeldGeneration{role: "tray", order: &order, terminateErr: windows.ERROR_ACCESS_DENIED},
		wait: func(ctx context.Context) (process.HeldPIDExitResult, error) {
			observations++
			order = append(order, "observe")
			if observations == 1 {
				return process.HeldPIDExitResult{}, context.DeadlineExceeded
			}
			close(waitStarted)
			select {
			case <-exitSignalled:
				return process.HeldPIDExitResult{Exited: true, ExitCodeAvailable: true}, nil
			case <-ctx.Done():
				return process.HeldPIDExitResult{}, ctx.Err()
			}
		},
	}
	go func() { result <- settleUpgradeTrayExit(t.Context(), held) }()
	select {
	case err := <-result:
		t.Fatalf("upgrade settled before the original tray signalled: %v", err)
	case <-waitStarted:
		close(exitSignalled)
	}
	err := <-result
	if err != nil || !reflect.DeepEqual(order, []string{"observe", "terminate-tray", "observe"}) {
		t.Fatalf("delayed tray exit: err=%v order=%v", err, order)
	}
}

func TestUpgradeTrayKeepsDenialWithoutCompleteExitEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit process.HeldPIDExitResult
		err  error
	}{
		{name: "still live", err: context.DeadlineExceeded},
		{name: "cancelled", err: context.Canceled},
		{name: "unobservable", err: process.ErrProcessIdentityUnsupported},
		{name: "missing exit code", exit: process.HeldPIDExitResult{Exited: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			held := upgradeTrayTestWaiter{
				upgradeGUITestHeldGeneration: &upgradeGUITestHeldGeneration{role: "tray", order: &order, terminateErr: windows.ERROR_ACCESS_DENIED},
				wait: func(context.Context) (process.HeldPIDExitResult, error) {
					order = append(order, "observe")
					if len(order) == 1 {
						return process.HeldPIDExitResult{}, context.DeadlineExceeded
					}
					return tc.exit, tc.err
				},
			}
			err := settleUpgradeTrayExit(t.Context(), held)
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || (tc.err != nil && !errors.Is(err, tc.err)) || !reflect.DeepEqual(order, []string{"observe", "terminate-tray", "observe"}) {
				t.Fatalf("unconfirmed tray exit: err=%v order=%v", err, order)
			}
		})
	}
}
