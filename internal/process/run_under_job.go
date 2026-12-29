package process

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// RunUnderKillJob runs a configured command and settles its descendant tree.
// Build cmd with exec.CommandContext using the same ctx and set WaitDelay to
// the caller's cleanup budget. This runner supports output writers and null
// stdin. On Windows the Job owns the child from its first instruction.
func RunUnderKillJob(ctx context.Context, cmd *exec.Cmd) error {
	if ctx == nil || cmd == nil {
		return containedError(ContainedStageValidate, errInvalidContainedRun, nil)
	}
	if err := ctx.Err(); err != nil {
		return containedError(ContainedStageContext, err, nil)
	}
	err := runUnderKillJob(ctx, cmd)
	if failure, ok := err.(*ContainedRunError); ok {
		if failure.CleanupCause != nil {
			return fmt.Errorf("%w: %v (cleanup: %v)", err, failure.Cause, failure.CleanupCause)
		}
		return fmt.Errorf("%w: %v", err, failure.Cause)
	}
	return err
}

// CommandCanceled reports a context cancellation with successful cleanup.
func CommandCanceled(err error) bool {
	var failure *ContainedRunError
	if errors.As(err, &failure) {
		return (failure.Stage == ContainedStageContext || failure.Stage == ContainedStageValidate) &&
			failure.CleanupCause == nil &&
			(errors.Is(failure.Cause, context.Canceled) || errors.Is(failure.Cause, context.DeadlineExceeded))
	}
	return err == context.Canceled || err == context.DeadlineExceeded
}

// CommandExitCode reports a nonzero command exit only when cleanup succeeded.
func CommandExitCode(err error) (int, bool) {
	var failure *ContainedRunError
	if errors.As(err, &failure) {
		if failure.Stage == ContainedStageExit && failure.ExitCode != nil && failure.CleanupCause == nil {
			return *failure.ExitCode, true
		}
		return 0, false
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), true
	}
	return 0, false
}
