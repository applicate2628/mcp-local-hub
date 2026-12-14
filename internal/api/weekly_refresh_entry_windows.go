//go:build windows

package api

import (
	"context"

	"mcp-local-hub/internal/binaryadmission"
)

func acquireInstalledEntryForWeeklyRefresh(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) (*binaryadmission.WindowsCanonicalEntryDispatchSetV2, error) {
	// Existing isolated fake-Scheduler tests already use this explicit in-process
	// seam. Native qualification must leave it empty and acquire real V4 files.
	if testCanonicalMcphubPathOverride != "" {
		return nil, nil
	}
	launcher, err := LocalInstallMcphubPath()
	if err != nil {
		return nil, err
	}
	return binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, binding)
}
