//go:build !windows

package api

import (
	"context"

	"mcp-local-hub/internal/binaryadmission"
)

func acquireInstalledEntryForWeeklyRefresh(context.Context, binaryadmission.WindowsCanonicalEntryBuildBindingV1) (*binaryadmission.WindowsCanonicalEntryDispatchSetV2, error) {
	return nil, nil
}
