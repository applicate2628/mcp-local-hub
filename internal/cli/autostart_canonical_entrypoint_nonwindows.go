//go:build !windows

package cli

import (
	"context"
	"errors"
	"mcp-local-hub/internal/autostart"
)

func newAutostartBackendForCLI() (autostart.Backend, error) { return autostart.New() }

// The Windows-only liveness admission branch must never infer a canonical
// Windows Task from a different platform's backend status.
func verifyEnsureAliveGUIOwnerTask(context.Context, windowsCanonicalEntryCommandInput, autostart.Options) error {
	return errors.New("Windows GUI autostart observation is unavailable")
}
