//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"

	"mcp-local-hub/internal/clients"
)

// readExistingLockedConfigPOSIX returns an independent image only after the
// original lock and parent settle. An error never releases a partial copy.
func readExistingLockedConfigPOSIX(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	var image []byte
	err := withExistingLockedConfigPOSIX(ctx, path, maxBytes, func(raw []byte) error {
		image = append([]byte{}, raw...)
		return nil
	})
	if err != nil {
		zeroStateSecretBytes(image)
		return nil, err
	}
	return image, nil
}

// withExistingLockedConfigPOSIX borrows the trusted client's exact canonical
// path under its existing process-local mutex. The synchronous visitor borrows
// the read-only image after the original leaf has closed, with the original
// shared flock still held. It must not retain the bytes or reenter that owner.
// A visitor result is not settled until this scope succeeds, and cannot
// authorize a repeat. The caller owns the cap; no create, reopen or retry.
func withExistingLockedConfigPOSIX(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	if err := validateExistingLockedConfigPOSIX(ctx, path, maxBytes, visit); err != nil {
		return err
	}
	ok, err := secureParentDirAnywhereModeVisit(ctx, filepath.Dir(path), false, false, func(pfd int) error {
		return withExistingLockedConfigAtPOSIX(ctx, pfd, path, maxBytes, visit)
	})
	if err == nil && !ok {
		return &os.PathError{Op: "open", Path: filepath.Dir(path), Err: os.ErrNotExist}
	}
	if err == nil {
		return ctx.Err()
	}
	return err
}

func validateExistingLockedConfigPOSIX(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	if ctx == nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return errors.New("existing config read requires a canonical client path and context")
	}
	if err := ValidateStateFileReadCapacity(maxBytes); err != nil {
		return err
	}
	if visit == nil {
		return errors.New("existing config read requires a visitor")
	}
	return nil
}

// withExistingLockedConfigAtPOSIX borrows a live, already qualified parent.
// The caller binds path to its actual leaf and owns the parent settlement;
// only the basename is used for the two native opens. It lends only bytes,
// and never closes, replaces, resolves or exports the admitted parent.
func withExistingLockedConfigAtPOSIX(ctx context.Context, pfd int, path string, maxBytes int64, visit func([]byte) error) (retErr error) {
	strict := func() bool { return true }
	visited := false
	lockPath := path + ".lock"
	fd, err := openExistingStateReadLeafAtPOSIX(ctx, nil, pfd, lockPath)
	if err != nil {
		return err
	}
	defer func() {
		if fd >= 0 { // sole raw owner before transfer; never retry a close
			if closeErr := unix.Close(fd); closeErr != nil {
				retErr = errors.Join(retErr, closeErr)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := qualifyOpenedStateReadLeafPOSIX(ctx, nil, fd, &st, lockPath, strict, false, nil); err != nil {
		return err
	}
	lockFile := os.NewFile(uintptr(fd), lockPath)
	if lockFile == nil {
		return errors.New("cannot adopt original config lock descriptor")
	}
	fd = -1 // the flock scope owns lockFile even on refusal
	release, scopeErr := flock.WithOwnedTryRLockObserved(ctx, lockFile, func() error {
		b := newStateFileReadBuilder(ctx, path, maxBytes)
		const audit, consume, exactOpenedSize = false, false, true
		image, readErr := readStateFileLeafFromAdmittedParentModePOSIX(pfd, path, strict, maxBytes, audit, consume, nil, ctx, b, exactOpenedSize)
		defer zeroStateSecretBytes(image)
		leaf := b.resource("leaf")
		if leaf.view.Acquired && (!leaf.view.CloseAttempted || !leaf.view.CloseResultDefined || !leaf.view.Closed || leaf.closeErr != nil) {
			return errors.Join(readErr, leaf.closeErr, errors.New("original config leaf close unconfirmed"))
		}
		if readErr != nil {
			return readErr
		}
		if !leaf.view.Acquired || !leaf.view.IdentityDefined || !b.view.PolicyQualified {
			return errors.New("original config leaf not admitted")
		}
		if image == nil {
			return errors.New("existing config read did not produce an image")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		visited = true
		return visit(image)
	})
	// A native busy/canceled attempt can close cleanly without ever
	// holding a lock. Complete describes held-and-released only.
	closed := release.Generation != 0 && release.AcquisitionAttempted && release.AcquisitionReturned &&
		!release.LegacyReleaseAttempted && !release.Pending && release.Error == nil &&
		release.FileCloseAttempted && release.FileCloseReturned && release.FileCloseError == nil &&
		release.FilesOpened == 1 && release.FileCloseAttempts == 1 && release.FilesClosed == 1 && release.AllocatedFilesClosed
	settled := !release.Complete && !release.UnlockAttempted && !release.UnlockReturned && release.UnlockError == nil
	if release.HeldAtRelease {
		settled = release.Complete && release.UnlockAttempted && release.UnlockReturned && release.UnlockError == nil
	}
	if !closed || !settled {
		return errors.Join(clients.ErrConfigLockReleaseUnconfirmed, scopeErr, release.Error)
	}
	if scopeErr == nil && !release.HeldAtRelease {
		return errors.New("existing config read requires a held shared lock")
	}
	if scopeErr != nil {
		return scopeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !visited {
		return errors.New("existing config read did not produce an image")
	}
	return nil
}

func withExistingLockedConfig(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	return withExistingLockedConfigPOSIX(ctx, path, maxBytes, visit)
}

// readGlobalCodexManagedRegistrationSnapshotPOSIX makes a point-in-time
// entry observation through the existing global Codex writer mutex and the
// settled read owner. maxBytes is the caller's existing bound, not authority.
func readGlobalCodexManagedRegistrationSnapshotPOSIX(ctx context.Context, client clients.Client, entryName string, maxBytes int64) (clients.ManagedRegistrationEntrySnapshot, error) {
	return clients.ProjectGlobalCodexManagedRegistrationSnapshot(ctx, client, entryName, func(ctx context.Context, path string) ([]byte, error) {
		return readExistingLockedConfigPOSIX(ctx, path, maxBytes)
	})
}
