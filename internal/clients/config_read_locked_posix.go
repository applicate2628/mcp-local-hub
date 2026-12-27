//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package clients

import "context"

// ProjectGlobalCodexManagedRegistrationSnapshot is the operation-scoped port
// for the existing API read owner. read must acquire native exclusion inside
// the call and settle it before returning one bounded byte image. It must not
// reenter the decorator. The projection is neither provenance nor authority.
func ProjectGlobalCodexManagedRegistrationSnapshot(ctx context.Context, client Client, entryName string, read func(context.Context, string) ([]byte, error)) (ManagedRegistrationEntrySnapshot, error) {
	locked, ok := client.(*lockingClient)
	if !ok {
		return ManagedRegistrationEntrySnapshot{}, managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	return locked.globalCodexSnapshotFromOwnedRead(ctx, entryName, read)
}
