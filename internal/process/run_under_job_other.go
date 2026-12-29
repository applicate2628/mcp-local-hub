//go:build !windows

package process

import (
	"context"
	"errors"
	"os/exec"
)

func runUnderKillJob(ctx context.Context, cmd *exec.Cmd) error {
	prepareProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return containedError(ContainedStageContext, err, nil)
		}
		return err
	}
	defer killProcessGroup(cmd)
	err := cmd.Wait()
	if ctx.Err() != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return containedError(ContainedStageContext, ctx.Err(), nil)
	}
	return err
}
