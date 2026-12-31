//go:build linux

package autostart

import (
	"context"
	"fmt"

	"mcp-local-hub/internal/scheduler"
)

// StartOwner starts the installed systemd-user autostart owner immediately.
func StartOwner() error {
	if _, _, err := systemctlFn([]string{"--user", "start", linuxUnitName}); err != nil {
		return fmt.Errorf("autostart owner start: systemctl --user start %s: %w", linuxUnitName, err)
	}
	return nil
}

// RequestOwnerForExpectedOptions is the Windows scheduled-task recovery path.
func RequestOwnerForExpectedOptions(context.Context, string, Options, ...OwnerStartRequestOption) error {
	return scheduler.ErrNotImplemented
}
