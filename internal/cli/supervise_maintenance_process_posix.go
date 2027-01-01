//go:build !windows

package cli

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func launchMaintenanceProcess(t api.MaintenanceTimer, admit func(api.TransientPID) error) (*maintenanceProcess, error) {
	cmd := exec.Command(t.Command, t.Args...)
	process.NewProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	row := api.TransientPID{PID: pid, Kind: t.Kind, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if observed, ok := process.ProcessStartTime(pid); ok {
		row.StartedAt = observed.UTC().Format(time.RFC3339Nano)
		row.OriginalStartKnown = true
	}
	entry := &maintenanceProcess{
		pid: pid,
		kill: func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return process.TreeKillByPID(pid)
		},
		wait: func() (int, error) {
			err := cmd.Wait()
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode(), nil
			}
			return 0, err
		},
	}
	return entry, admit(row)
}
