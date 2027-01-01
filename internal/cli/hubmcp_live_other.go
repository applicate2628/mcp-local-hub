//go:build !windows

package cli

import (
	"context"

	"mcp-local-hub/internal/api"
)

func queryInstalledAggregateStatus[T any](context.Context, windowsCanonicalEntryCommandInput, func(context.Context, string, api.SupervisorLockOwner, api.SupervisorProcessIdentityV1, func(context.Context) error) (T, error)) (T, error) {
	var zero T
	return zero, api.ErrSupervisorControlPeerUnsupported
}
