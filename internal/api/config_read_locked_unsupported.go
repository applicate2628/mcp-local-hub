//go:build !windows && !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd

package api

import (
	"context"

	"mcp-local-hub/internal/clients"
)

func withExistingLockedConfig(context.Context, string, int64, func([]byte) error) error {
	return clients.ErrCodexLayerRootUnresolved
}
