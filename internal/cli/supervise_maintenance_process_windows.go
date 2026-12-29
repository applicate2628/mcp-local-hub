//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

type maintenanceCreateAdmission struct {
	kind  string
	admit func(api.TransientPID) error
}

func (a maintenanceCreateAdmission) AfterCreateBeforeResume(original *process.AtCreateJobProcess) error {
	identity, err := original.Identity()
	if err != nil {
		return err
	}
	return a.admit(api.TransientPID{PID: identity.PID, Kind: a.kind, StartedAt: identity.StartedAt, OriginalStartKnown: true})
}

func (maintenanceCreateAdmission) Close() error { return nil }

func launchMaintenanceProcess(t api.MaintenanceTimer, admit func(api.TransientPID) error) (*maintenanceProcess, error) {
	cmd := exec.Command(t.Command, t.Args...)
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		return nil, errors.Join(err, null.Close())
	}
	original, startErr := process.StartWithJobFilesOriginalAdmitted(job, cmd, null, null, null, maintenanceCreateAdmission{kind: t.Kind, admit: admit})
	startErr = errors.Join(startErr, null.Close())
	if original == nil {
		return nil, errors.Join(startErr, job.Close())
	}
	if !original.Created() {
		ctx, cancel := context.WithTimeout(context.Background(), process.RetainedTerminationAllowance())
		defer cancel()
		observation, observeErr := original.ObserveOriginal(ctx, false)
		if !observation.NoChildKnown {
			return nil, errors.Join(startErr, observeErr, job.Close())
		}
		_, releaseErr := original.ReleaseOriginal()
		return nil, errors.Join(startErr, observeErr, releaseErr)
	}

	identity, identityErr := original.Identity()
	settlementGate := make(chan struct{}, 1)
	settle := func(ctx context.Context, natural bool) (process.ContainedNativeSnapshot, error) {
		select {
		case settlementGate <- struct{}{}:
			defer func() { <-settlementGate }()
		case <-ctx.Done():
			return process.ContainedNativeSnapshot{}, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return process.ContainedNativeSnapshot{}, err
		}
		return original.ObserveOriginal(ctx, natural)
	}

	entry := &maintenanceProcess{
		pid: identity.PID,
		kill: func(ctx context.Context) error {
			_, err := settle(ctx, false)
			return err
		},
		wait: func() (int, error) {
			root := original.WaitOriginal()
			ctx, cancel := context.WithTimeout(context.Background(), process.RetainedTerminationAllowance())
			defer cancel()
			observation, observeErr := settle(ctx, root.Known)
			if !root.Known || !observation.MembersExited {
				return root.ExitCode, errors.Join(root.Error, observeErr, errors.New("maintenance original Job exit unconfirmed"))
			}
			settlement, releaseErr := original.ReleaseOriginal()
			if !settlement.Complete() {
				return root.ExitCode, errors.Join(root.Error, observeErr, releaseErr, errors.New("maintenance original Job release unconfirmed"))
			}
			return root.ExitCode, nil
		},
	}
	return entry, errors.Join(startErr, identityErr)
}
