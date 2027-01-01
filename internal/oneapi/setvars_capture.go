package oneapi

import (
	"context"
	"io"
	"os/exec"
	"time"

	"mcp-local-hub/internal/process"
)

// A complete environment dump is required for correct PATH and toolchain
// keys. Reject cap overflow instead of parsing a partial environment.
const setvarsOutputLimit = 1 << 20

func captureSetvarsOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	ctx, cancel := context.WithTimeout(context.Background(), setvarsCaptureTimeout)
	defer cancel()
	const cleanupTimeout = time.Second
	captured := make(chan []byte, 1)
	err := process.RunContainedStream(ctx, cmd, process.ContainedStreamOptions{
		CleanupTimeout: cleanupTimeout,
		Stderr:         io.Discard,
	}, func(reader io.Reader) error {
		out, err := io.ReadAll(io.LimitReader(reader, setvarsOutputLimit+1))
		if len(out) > setvarsOutputLimit {
			return process.ErrContainedOutputLimit
		}
		if err == nil {
			captured <- out
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return <-captured, nil
}
