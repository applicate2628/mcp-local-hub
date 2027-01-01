//go:build windows

package process

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func runUnderKillJob(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Err != nil {
		return containedError(ContainedStageStart, cmd.Err, nil)
	}
	if cmd.Process != nil || cmd.ProcessState != nil || cmd.Stdin != nil || len(cmd.ExtraFiles) != 0 {
		return containedError(ContainedStageValidate, errInvalidContainedRun, nil)
	}
	// os/exec owns the CommandContext setup on POSIX. The Windows runner
	// instead owns context cancellation and every standard endpoint.
	nativeCmd := &exec.Cmd{Path: cmd.Path, Args: cmd.Args, Dir: cmd.Dir, Env: cmd.Env, SysProcAttr: cmd.SysProcAttr}
	stdout := cmd.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	// Like os/exec, comparable identical writers share one child descriptor.
	shared := cmd.Stdout == nil && cmd.Stderr == nil
	if stdout, stderr := reflect.ValueOf(cmd.Stdout), reflect.ValueOf(cmd.Stderr); stdout.Comparable() && stderr.Comparable() {
		shared = cmd.Stdout == cmd.Stderr
	}
	cmdWaitDelay := cmd.WaitDelay
	deps := defaultContainedStreamDependencies()
	deps.newChild = func(cmd *exec.Cmd) (containedChild, error) {
		owner, err := newPlatformContainedChild(cmd)
		if err != nil {
			return nil, err
		}
		return &windowsCommandChild{
			windowsContainedChild: owner.(*windowsContainedChild),
			ctx:                   ctx,
			cleanupTimeoutMs:      uint32(cmdWaitDelay / time.Millisecond),
		}, nil
	}
	return runContainedStreamWithDependencies(ctx, nativeCmd, ContainedStreamOptions{
		CleanupTimeout: cmd.WaitDelay,
		Stderr:         cmd.Stderr,
		combinedOutput: shared,
	}, func(r io.Reader) error {
		_, err := io.Copy(stdout, r)
		return err
	}, deps)
}

type windowsCommandChild struct {
	*windowsContainedChild
	ctx              context.Context
	cleanupTimeoutMs uint32
	waitHandle       windows.Handle
}

func (c *windowsCommandChild) start(cmd *exec.Cmd, stdin containedInputFile, stdout, stderr containedWriteFile) error {
	if err := c.ctx.Err(); err != nil {
		return fixedContainedError(ContainedStageContext, err)
	}
	image, arguments, err := resolveContainedCommandImage(cmd)
	if err != nil {
		return fixedContainedError(ContainedStageStart, err)
	}
	if err := c.windowsContainedChild.startWithImage(cmd, stdin, stdout, stderr, image, arguments); err != nil {
		if c.process != 0 {
			return c.settlePartialStart(err)
		}
		return err
	}
	// Wait owns its own reference to the exact created process. If cleanup
	// times out the original handle can close without invalidating Wait.
	if err := windows.DuplicateHandle(windows.CurrentProcess(), c.process, windows.CurrentProcess(),
		&c.waitHandle, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return c.settlePartialStart(err)
	}
	return nil
}

func (c *windowsCommandChild) settlePartialStart(cause error) error {
	return &containedPlatformError{stage: ContainedStageStart, cause: cause, cleanup: c.terminate(c.cleanupTimeoutMs)}
}

func (c *windowsCommandChild) wait() containedWaitResult {
	result := waitContainedWindowsHandle(c.waitHandle)
	result.cleanupErr = windows.CloseHandle(c.waitHandle)
	return result
}

// Go executes a relative image from Cmd.Dir. Windows CreateProcess resolves a
// relative application before changing the child's working directory, so bind
// the resolved application separately from the process arguments.
func resolveContainedCommandImage(cmd *exec.Cmd) (image, arguments *uint16, err error) {
	path := cmd.Path
	if path == "" {
		return nil, nil, errInvalidContainedRun
	}
	// An explicit suffix identifies the image handed to CreateProcess.
	// Only extensionless requests enter lookup. In particular, a change in
	// PATHEXT cannot substitute a different file for a selected image.
	if filepath.Ext(path) == "" {
		lookup := path
		if cmd.Dir != "" && filepath.VolumeName(path) == "" && !os.IsPathSeparator(path[0]) {
			lookup = filepath.Join(cmd.Dir, path)
		}
		if filepath.Base(lookup) == lookup {
			lookup = ".\\" + lookup
		}
		resolved, err := exec.LookPath(lookup)
		if err != nil {
			return nil, nil, err
		}
		path += strings.TrimPrefix(resolved, lookup)
	}
	if cmd.Dir != "" && !filepath.IsAbs(path) {
		dir, err := filepath.Abs(cmd.Dir)
		if err != nil {
			return nil, nil, err
		}
		volume, dirVolume := filepath.VolumeName(path), filepath.VolumeName(dir)
		switch {
		case volume != "" && strings.EqualFold(volume, dirVolume):
			path = filepath.Join(dir, path[len(volume):])
		case volume != "":
			// A different drive-relative path uses that drive's current directory.
		case os.IsPathSeparator(path[0]):
			path = dirVolume + path
		default:
			path = filepath.Join(dir, path)
		}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	image, err = windows.UTF16PtrFromString(absolute)
	if err != nil {
		return nil, nil, err
	}
	argv := cmd.Args
	if len(argv) == 0 {
		argv = []string{cmd.Path}
	}
	line := windows.ComposeCommandLine(argv)
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CmdLine != "" {
		line = cmd.SysProcAttr.CmdLine
	}
	arguments, err = windows.UTF16PtrFromString(line)
	return image, arguments, err
}
