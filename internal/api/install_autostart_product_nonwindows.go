//go:build !windows

package api

import (
	"context"
	"io"
)

func ensureBoundGlobalInstallAutostartOwner(_ context.Context, w io.Writer, strictMode bool, ownerMode OwnerMode, _ InstallWindowsAutostartBinding) {
	ensureGlobalInstallAutostartOwner(w, strictMode, ownerMode)
}
