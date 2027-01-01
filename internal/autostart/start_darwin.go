//go:build darwin

package autostart

import (
	"context"
	"fmt"

	"mcp-local-hub/internal/scheduler"
)

// StartOwner starts the installed LaunchAgent autostart owner immediately.
func StartOwner() error {
	target := "gui/" + currentUIDFn() + "/" + DarwinLabel
	if _, _, err := launchctlFn([]string{"kickstart", "-k", target}); err != nil {
		return fmt.Errorf("autostart owner start: launchctl kickstart -k %s: %w", target, err)
	}
	return nil
}

// RequestOwnerForExpectedOptions is the Windows scheduled-task recovery path.
func RequestOwnerForExpectedOptions(context.Context, string, Options, ...OwnerStartRequestOption) error {
	return scheduler.ErrNotImplemented
}
