package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

const supervisorProductDispatchStartTimeout = 10 * time.Second

func newSupervisorProductDispatchStart(input windowsCanonicalEntryCommandInput) supervisorProductDispatchStart {
	if !input.supplied || input.bindingErr != nil || input.binding.BuildID() == "" {
		return nil
	}
	return func(parent context.Context, job *process.Job, cmd *exec.Cmd, retain func(*process.ProvisionalProcess) error) (*process.ProvisionalProcess, *os.File, bool, error) {
		_, launcher, err := resolveUpgradeSelfPaths()
		// The executable path only selects the route. It is never proof
		// of the image created by the process owner.
		if err != nil || cmd == nil || !samePath(cmd.Path, launcher) {
			return nil, nil, false, nil
		}
		ctx, cancel := context.WithTimeout(parent, supervisorProductDispatchStartTimeout)
		defer cancel()
		installed, err := binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, input.binding)
		release := func() error {
			if installed == nil {
				return nil
			}
			defer func() { installed = nil }()
			if err := installed.Close(); err != nil {
				return errors.New("close retained canonical Launcher originals")
			}
			return nil
		}
		defer func() { _ = release() }()
		if errors.Is(err, binaryadmission.ErrCompiledWindowsProductRegistryAbsent) && installed == nil {
			return nil, nil, false, nil
		}
		if err != nil || installed == nil {
			return nil, nil, true, errors.Join(errors.New("could not admit installed canonical Launcher originals"), ctx.Err())
		}
		reader, writer, err := os.Pipe()
		if err != nil {
			return nil, nil, true, errors.New("could not create private Product dispatch pipe")
		}
		creator, startErr := process.StartProvisionalWithProductDispatch(ctx, job, cmd, writer,
			func(verifyCtx context.Context, originalHandle uintptr) error {
				verifyErr := installed.VerifyCurrentLauncherProcessPath(verifyCtx, originalHandle)
				// Close before the process owner resumes the original child.
				return errors.Join(verifyErr, release())
			}, retain)
		writerErr := writer.Close()
		if startErr != nil || writerErr != nil {
			_ = reader.Close()
			// A failed observation channel is not a failed actual start.
			return creator, nil, true, startErr
		}
		return creator, reader, true, nil
	}
}
