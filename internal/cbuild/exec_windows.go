//go:build windows

package cbuild

import (
	"context"
	"os/exec"

	"mcp-local-hub/internal/process"
)

func runBuildCommand(ctx context.Context, cmd *exec.Cmd) error {
	return process.RunUnderKillJob(ctx, cmd)
}
