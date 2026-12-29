//go:build windows

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/process"
)

const upgradeSupervisorProbeArg = "--internal-upgrade-supervisor-job-probe"
const upgradeSupervisorOutsideJob = "supervisor-probe-v1:outside"
const upgradeSupervisorInsideJob = "supervisor-probe-v1:member"

const upgradeSupervisorProbeRelease = "release-v1"
const upgradeSupervisorProbeTimeout = time.Duration(defaultExitTimeoutMs) * time.Millisecond

// HandleUpgradeSupervisorProbe accepts one fixed handshake, never commands.
// It must run before console policy, invocation preparation or Cobra.
func HandleUpgradeSupervisorProbe(args []string) (bool, int) {
	if len(args) != 2 || args[1] != upgradeSupervisorProbeArg {
		return false, 0
	}
	// A stray private invocation must not wait on a console or outlive the
	// parent's settlement budget. Anonymous Windows pipes have no read deadline.
	kind, err := windows.GetFileType(windows.Handle(os.Stdin.Fd()))
	if err != nil || kind != windows.FILE_TYPE_PIPE {
		return true, 1
	}
	timer := time.AfterFunc(upgradeSupervisorProbeTimeout, func() { os.Exit(1) })
	defer timer.Stop()
	return true, writeUpgradeSupervisorProbe(os.Stdin, os.Stdout, process.CurrentProcessInAnyJob)
}

func writeUpgradeSupervisorProbe(in io.Reader, out io.Writer, query func() (bool, error)) int {
	// Wait for an exact token AND EOF. The parent only releases after image
	// verification, while the native image is still queryable.
	token, err := io.ReadAll(io.LimitReader(in, int64(len(upgradeSupervisorProbeRelease)+1)))
	if err != nil || string(token) != upgradeSupervisorProbeRelease {
		return 1
	}
	member, err := query()
	if err != nil {
		return 1
	}
	value := upgradeSupervisorOutsideJob
	if member {
		value = upgradeSupervisorInsideJob
	}
	if n, err := io.WriteString(out, value); err != nil || n != len(value) {
		return 1
	}
	return 0
}

type upgradeSupervisorProbeSource interface {
	VerifyOriginalProductProcessHandle(uintptr) error
	Close() error
}

func preflightUpgradeSupervisor(ctx context.Context, exe string, source upgradeSupervisorProbeSource) error {
	return preflightUpgradeSupervisorWithStart(ctx, exe, source, func(cmd *exec.Cmd, rebuild func() *exec.Cmd) (*exec.Cmd, error) {
		return startSupervisorDetachedBreakaway(cmd, rebuild, nil, process.BreakawayRequired)
	})
}

func preflightUpgradeSupervisorWithStart(ctx context.Context, exe string, source upgradeSupervisorProbeSource, start func(*exec.Cmd, func() *exec.Cmd) (*exec.Cmd, error)) error {
	if source == nil || !filepath.IsAbs(exe) {
		return errors.New("missing executing Product")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The original admission owner rejects pseudo handles. Bind the parent
	// image and the exact created process to the same retained file object.
	self, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, windows.GetCurrentProcessId())
	if err != nil {
		return fmt.Errorf("open executing Product: %w", err)
	}
	if err := errors.Join(source.VerifyOriginalProductProcessHandle(uintptr(self)), windows.CloseHandle(self)); err != nil {
		return fmt.Errorf("executing Product proof: %w", err)
	}

	// Reuse the supervisor's existing exit budget for a single finite child.
	limit, cancel := context.WithTimeout(ctx, upgradeSupervisorProbeTimeout)
	defer cancel()
	reader, release, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create supervisor probe handshake: %w", err)
	}
	var reply bytes.Buffer
	build := func() *exec.Cmd {
		cmd := newInstallSupervisorCmdContext(limit, exe, []string{upgradeSupervisorProbeArg})
		cmd.Env = []string{}
		cmd.Stdin = reader
		cmd.Stdout = &reply
		cmd.WaitDelay = upgradeSupervisorProbeTimeout
		return cmd
	}
	if err := limit.Err(); err != nil {
		return errors.Join(err, reader.Close(), release.Close())
	}
	started, err := start(build(), build)
	if err != nil {
		return errors.Join(fmt.Errorf("required supervisor launch: %w", err), reader.Close(), release.Close())
	}
	readCloseErr := reader.Close()
	return settleUpgradeSupervisorProbe(limit, &reply, release, func() error {
		var imageErr error
		borrowErr := started.Process.WithHandle(func(handle uintptr) {
			imageErr = source.VerifyOriginalProductProcessHandle(handle)
		})
		return errors.Join(readCloseErr, borrowErr, imageErr)
	}, started.Wait)
}

// Always receive the exact creator's Wait, even when native image proof
// fails. CommandContext owns cancellation through that same process handle.
func settleUpgradeSupervisorProbe(ctx context.Context, reply *bytes.Buffer, release io.WriteCloser, verify, wait func() error) error {
	identityErr := verify()
	var releaseErr error
	if identityErr == nil && ctx.Err() == nil {
		if n, err := io.WriteString(release, upgradeSupervisorProbeRelease); err != nil {
			releaseErr = err
		} else if n != len(upgradeSupervisorProbeRelease) {
			releaseErr = io.ErrShortWrite
		}
	}
	closeErr := release.Close()
	waitErr := wait()
	if err := errors.Join(identityErr, releaseErr, closeErr, waitErr, ctx.Err()); err != nil {
		return fmt.Errorf("Product probe proof or exit: %w", err)
	}
	switch reply.String() {
	case upgradeSupervisorOutsideJob:
		return nil
	case upgradeSupervisorInsideJob:
		return errors.New("probe child belongs to a Windows Job")
	default:
		return errors.New("missing or invalid supervisor probe result")
	}
}
