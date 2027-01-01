//go:build !windows && !linux

package api

import (
	"context"
)

// loopbackPortOwnerPID is the unsupported-POSIX fail-closed stub. It never
// resolves an owner and never falls through to an HTTP self-report — it returns
// errPortOwnerUnsupported so liveness/status surface an unverifiable owner
// instead of trusting any listener on the daemon port.
func loopbackPortOwnerPID(port int) (int, bool, error) {
	return 0, false, errPortOwnerUnsupported
}

// loopbackPortOwnerPIDContext is the context-bounded stub. Like the non-ctx
// form it fails closed with errPortOwnerUnsupported; it exists only so the
// cross-platform LoopbackPortOwnerPIDContext seam links on every target.
func loopbackPortOwnerPIDContext(ctx context.Context, port int) (int, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	return loopbackPortOwnerPID(port)
}

// loopbackPortOwnersSnapshot is the unsupported-POSIX fail-closed stub for the
// batch owner lookup. Like loopbackPortOwnerPID it refuses rather than guess,
// returning the same errPortOwnerUnsupported sentinel so a caller batching the
// snapshot gets the identical fail-closed signal as the per-port path.
func loopbackPortOwnersSnapshot() (map[int]int, error) {
	return loopbackPortOwnersSnapshotContext(context.Background())
}

// loopbackPortOwnersSnapshotContext is the context-bounded fail-closed stub, so
// the cross-platform LoopbackPortOwnersSnapshotContext seam links on every target.
func loopbackPortOwnersSnapshotContext(ctx context.Context) (map[int]int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return nil, errPortOwnerUnsupported
}

// guiImageForPID is the POSIX counterpart to the Windows image lookup. It is
// unreachable in production because loopbackPortOwnerPID fails closed first,
// but it is defined so the cross-platform build compiles and so the
// guiImageForPIDFn seam has a real default on every platform. It fails closed
// (no image resolvable without the Windows process tooling).
func guiImageForPID(pid int) (string, bool) {
	return "", false
}
