//go:build !windows

package cbuild

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

func runBuildCommand(ctx context.Context, cmd *exec.Cmd) error {
	// Enter a fresh group at fork so cancellation can target compiler children.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	if ctx.Err() != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return ctx.Err()
	}
	return err
}
