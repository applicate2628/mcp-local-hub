package perftools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/oneapi"
	"mcp-local-hub/internal/process"
)

// captureResult is the shared subprocess output bundle used by every
// per-tool handler. stdout / stderr are captured separately (unlike a
// merged buffer) so parsers that expect diagnostics on a specific
// stream (clang-tidy writes to stdout, iwyu to stderr) can pick the
// right one. exitCode distinguishes "tool emitted suggestions" (non-
// zero is legitimate for some tools like iwyu / clang-tidy) from
// "subprocess crashed" (err != nil and not *exec.ExitError).
type captureResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

var errOutputLimitExceeded = errors.New("subprocess output exceeded configured limit")

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.limit >= 0 && c.buf.Len()+len(p) > c.limit {
		remaining := c.limit - c.buf.Len()
		if remaining > 0 {
			_, _ = c.buf.Write(p[:remaining])
		}
		c.exceeded = true
		return len(p), errOutputLimitExceeded
	}
	return c.buf.Write(p)
}

func (c *cappedBuffer) Bytes() []byte {
	return c.buf.Bytes()
}

func (c *cappedBuffer) String() string {
	return c.buf.String()
}

// runCapture spawns cmd under ctx, captures stdout and stderr into
// separate buffers, and reports the exit code. Non-zero exit with an
// *exec.ExitError is NOT a failure (some tools use exit codes to
// signal "found diagnostics"); only returns error on genuine subprocess
// problems (binary not executable, context cancelled, pipe setup
// failure). workingDir is optional — pass "" to inherit parent's cwd.
func runCapture(ctx context.Context, binPath, workingDir string, args []string) (*captureResult, error) {
	return runCaptureLimited(ctx, binPath, workingDir, args, math.MaxInt, math.MaxInt)
}

// runCaptureLimited is runCapture with explicit stdout/stderr limits in bytes.
func runCaptureLimited(ctx context.Context, binPath, workingDir string, args []string, stdoutLimit, stderrLimit int) (*captureResult, error) {
	// Run the perf tool (clang-tidy / iwyu / llvm-objdump) under the Intel
	// oneAPI build environment when an install is present, so the analyzers
	// resolve oneAPI headers (mkl.h) + link libs. EnvOverlay returns nil on a
	// non-oneAPI host → cmd.Env stays unset → the child inherits os.Environ()
	// unchanged (byte-identical to the pre-overlay behavior). The first call on
	// a oneAPI host pays setvars' one-time ~1-3 s capture (cached thereafter).
	return runCaptureLimitedWithEnv(ctx, binPath, workingDir, args, stdoutLimit, stderrLimit, oneapi.EnvOverlay())
}

// runCaptureLimitedWithEnv owns command execution and output limits. A nil env
// inherits the live process environment; a non-nil env is used exactly as given.
func runCaptureLimitedWithEnv(ctx context.Context, binPath, workingDir string, args []string, stdoutLimit, stderrLimit int, env []string) (*captureResult, error) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	process.HideToolConsole(cmd) // ordinary tool children inherit a hidden console
	cmd.Env = env
	if workingDir != "" {
		cmd.Dir = workingDir
	}
	stdout := cappedBuffer{limit: stdoutLimit}
	stderr := cappedBuffer{limit: stderrLimit}
	err, drainErr := runToolWithOutputDrain(ctx, cmd, &stdout, &stderr)
	res := &captureResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	// When the cap is hit we close our reader side; the child may then exit with a
	// broken-pipe / SIGPIPE code that surfaces as *exec.ExitError. Surface the cap
	// condition first so callers can report it, not the misleading exit code.
	if stdout.exceeded || stderr.exceeded {
		return nil, errOutputLimitExceeded
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("run %s: %w", binPath, err)
	}
	if drainErr != nil {
		return nil, fmt.Errorf("drain output from %s: %w", binPath, drainErr)
	}
	if err == nil {
		return res, nil
	}
	if ee, ok := err.(*exec.ExitError); ok {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	if errors.Is(err, errOutputLimitExceeded) {
		return nil, errOutputLimitExceeded
	}
	return nil, fmt.Errorf("run %s: %w (stderr: %s)", binPath, err, stderr.String())
}

const captureOutputDrainTimeout = time.Second

// Keep the pipe readers separate from Cmd.Wait: os/exec can mask the
// stream's drain error with a legitimate nonzero process exit.
func runToolWithOutputDrain(ctx context.Context, cmd *exec.Cmd, stdout, stderr io.Writer) (waitErr, drainErr error) {
	sinks := [2]io.Writer{stdout, stderr}
	var readers, writers [2]*os.File
	for i := range readers {
		reader, writer, err := os.Pipe()
		if err != nil {
			return err, nil
		}
		readers[i], writers[i] = reader, writer
		defer reader.Close()
		defer writer.Close()
	}
	// Record a successful cancellation request to the original process.
	// A later context error by itself is not an exit outcome.
	var cancelAcknowledged atomic.Bool
	if cancel := cmd.Cancel; cancel != nil {
		cmd.Cancel = func() error {
			err := cancel()
			if err == nil {
				cancelAcknowledged.Store(true)
			}
			return err
		}
	}
	cmd.Stdout, cmd.Stderr = writers[0], writers[1]
	if err := cmd.Start(); err != nil {
		return err, nil
	}

	copied := make(chan error, len(readers))
	for i, reader := range readers {
		drainErr = errors.Join(drainErr, writers[i].Close())
		go func() {
			_, err := io.Copy(sinks[i], reader)
			_ = reader.Close()
			copied <- err
		}()
	}
	waitErr = toolWaitOutcome(cmd.Wait(), cancelAcknowledged.Load(), ctx.Err())
	timer := time.NewTimer(captureOutputDrainTimeout)
	defer timer.Stop()
	for remaining := len(readers); remaining > 0; remaining-- {
		var stop error
		// Already-finished output should not become incomplete just because
		// the caller is canceled after a successful command.
		select {
		case err := <-copied:
			drainErr = errors.Join(drainErr, err)
			continue
		default:
		}
		select {
		case err := <-copied:
			drainErr = errors.Join(drainErr, err)
			continue
		case <-ctx.Done():
			stop = ctx.Err()
		case <-timer.C:
			stop = exec.ErrWaitDelay
		}
		for _, reader := range readers {
			_ = reader.Close()
		}
		for range remaining {
			<-copied
		}
		return waitErr, errors.Join(drainErr, stop)
	}
	return waitErr, drainErr
}

func toolWaitOutcome(waitErr error, cancelAcknowledged bool, cause error) error {
	if waitErr != nil && cancelAcknowledged && cause != nil {
		return cause
	}
	return waitErr
}
