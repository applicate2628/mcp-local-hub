package perftools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sync/atomic"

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
	cmd := exec.CommandContext(ctx, binPath, args...)
	process.NoConsole(cmd) // suppress console flash on windowsgui parent
	// Run the perf tool (clang-tidy / iwyu / llvm-objdump) under the Intel
	// oneAPI build environment when an install is present, so the analyzers
	// resolve oneAPI headers (mkl.h) + link libs. EnvOverlay returns nil on a
	// non-oneAPI host → cmd.Env stays unset → the child inherits os.Environ()
	// unchanged (byte-identical to the pre-overlay behavior). The first call on
	// a oneAPI host pays setvars' one-time ~1-3 s capture (cached thereafter).
	if env := oneapi.EnvOverlay(); env != nil {
		cmd.Env = env
	}
	if workingDir != "" {
		cmd.Dir = workingDir
	}
	stdout := cappedBuffer{limit: stdoutLimit}
	stderr := cappedBuffer{limit: stderrLimit}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// CommandContext can report a killed analyzer as an ordinary ExitError.
	// Record only an acknowledged kill: a late ctx.Err() alone cannot
	// invalidate diagnostics from an analyzer that already finished.
	var canceled atomic.Bool
	if cancel := cmd.Cancel; cancel != nil {
		cmd.Cancel = func() error {
			err := cancel()
			if err == nil {
				canceled.Store(true)
			}
			return err
		}
	}
	err := cmd.Run()
	res := &captureResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	// When the cap is hit we close our reader side; the child may then exit with a
	// broken-pipe / SIGPIPE code that surfaces as *exec.ExitError. Surface the cap
	// condition first so callers can report it, not the misleading exit code.
	if stdout.exceeded || stderr.exceeded {
		return nil, errOutputLimitExceeded
	}
	if err == nil {
		return res, nil
	}
	if canceled.Load() {
		return nil, ctx.Err()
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
