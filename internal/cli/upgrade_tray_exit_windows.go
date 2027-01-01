//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/process"
	"mcp-local-hub/internal/tray"
)

func settleUpgradeTrayExit(ctx context.Context, held process.HeldPIDGeneration) error {
	waiter, canObserve := held.(process.HeldPIDExitWaiter)
	if canObserve {
		// GUI exit closes the tray's input. Give its normal EOF path the
		// same opportunity to finish as a GUI-initiated tray shutdown.
		err := waitUpgradeTrayExit(ctx, waiter)
		if err == nil {
			return ctx.Err()
		}
		if err != context.DeadlineExceeded {
			return fmt.Errorf("observe cooperative tray exit: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	committed, err := held.Terminate()
	if err == nil {
		return nil
	}
	terminationErr := fmt.Errorf("tray termination committed=%v: %w", committed, err)
	if committed || !canObserve || (!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, process.ErrProcessAlreadyExited)) {
		return terminationErr
	}

	// A denied termination may overlap normal exit. The original held
	// handle alone can prove that exit, and the caller never retries it.
	observationErr := waitUpgradeTrayExit(ctx, waiter)
	if observationErr == nil {
		observationErr = ctx.Err()
	}
	if observationErr != nil {
		return errors.Join(terminationErr, fmt.Errorf("observe tray exit after termination refusal: %w", observationErr))
	}
	return nil
}

func waitUpgradeTrayExit(ctx context.Context, waiter process.HeldPIDExitWaiter) error {
	waitCtx, cancel := context.WithTimeout(ctx, tray.ShutdownGracePeriod)
	defer cancel()
	exit, err := waiter.WaitExit(waitCtx)
	if err != nil {
		return err
	}
	if !exit.Exited || !exit.ExitCodeAvailable {
		return fmt.Errorf("original tray exit observation incomplete: exited=%t exit-code-available=%t", exit.Exited, exit.ExitCodeAvailable)
	}
	return nil
}
