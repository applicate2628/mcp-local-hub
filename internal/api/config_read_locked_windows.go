//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/clients"
)

// readExistingLockedConfigWindows returns an owned copy only after the
// original reader, shared lock and checked parent have all settled.
func readExistingLockedConfigWindows(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	var image []byte
	err := withExistingLockedConfigWindows(ctx, path, maxBytes, func(raw []byte) error {
		image = append([]byte{}, raw...)
		return nil
	})
	if err != nil {
		zeroStateSecretBytes(image)
		return nil, err
	}
	if image == nil {
		return nil, errors.New("existing config read did not produce an image")
	}
	return image, nil
}

func withExistingLockedConfig(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	return withExistingLockedConfigWindows(ctx, path, maxBytes, visit)
}

// The trusted client supplies its exact canonical config path while its usual
// writer mutex is held. The visit borrows bytes synchronously after the leaf
// closes, while the original shared lock and strict parent are still held.
// Treat conclusions as tentative until this function returns nil.
func withExistingLockedConfigWindows(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	dir := filepath.Dir(path)
	if ctx == nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || dir == path {
		return errors.New("existing config read requires a canonical client path and context")
	}
	if visit == nil {
		return errors.New("existing config read requires a visitor")
	}
	if err := ValidateStateFileReadCapacity(maxBytes); err != nil {
		return err
	}

	exists, parent, err := secureConfigLockParentPolicyObserved(ctx, dir, false, existingWindowsLockedConfigVisitor(ctx, path, maxBytes, visit))
	if err == nil {
		err = parent.Validate(ctx, dir, false)
	}
	if err == nil && !exists {
		err = &os.PathError{Op: "open", Path: dir, Err: os.ErrNotExist}
	}
	if err == nil && parent.view.GateDisposition != "strict-gate" {
		err = errors.New("original strict config parent required")
	}
	if err == nil {
		err = ctx.Err()
	}
	return err
}

// existingWindowsLockedConfigVisitor borrows the original checked parent only
// for the synchronous visit. The caller retains ownership of that parent.
func existingWindowsLockedConfigVisitor(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) checkedConfigParentVisitor {
	strict := func() bool { return true }
	return func(parentHandle windows.Handle, _ ConfigParentDirectoryIdentityV1) (retErr error) {
		lockPath := path + ".lock"
		lockPolicy := newStateFileReadBuilder(ctx, lockPath, 0)
		// LockFileEx requires generic read or write. Request only GENERIC_READ
		// on the sidecar. The existing native opener refuses ungranted rights.
		h, err := openExistingStateLeafAtWindows(ctx, lockPolicy, parentHandle, lockPath, windows.GENERIC_READ)
		if err != nil {
			return err
		}
		if h == 0 || h == windows.InvalidHandle {
			return errors.New("existing config lock open returned no original handle")
		}
		defer func() {
			if h != windows.InvalidHandle { // sole raw owner until transfer
				retErr = errors.Join(retErr, windows.CloseHandle(h))
			}
		}()
		var lockInfo windows.ByHandleFileInformation
		qualifyErr := qualifyOpenedStateReadLeafWindows(ctx, lockPolicy, h, &lockInfo, lockPath, strict, false, nil)
		if err := errors.Join(qualifyErr, validateExistingWindowsReadClosures(lockPolicy)); err != nil {
			return err
		}
		if !lockPolicy.view.LeafIdentityDefined {
			return errors.New("original config lock leaf identity undefined")
		}

		// NewFile wraps the same synchronous handle. Do not duplicate it or
		// leave a second closer armed when the flock scope takes ownership.
		lockFile := os.NewFile(uintptr(h), "owned config lock")
		if lockFile == nil {
			return errors.New("cannot adopt original config lock handle")
		}
		h = windows.InvalidHandle
		release, scopeErr := flock.WithOwnedTryRLockObserved(ctx, lockFile, func() error {
			b := newStateFileReadBuilder(ctx, path, maxBytes)
			const audit, consume, exactOpenedSize = false, false, true
			image, readErr := readStateFileFromAdmittedWindowsParent(ctx, b, path, parentHandle, strict, maxBytes, audit, consume, nil, exactOpenedSize)
			defer zeroStateSecretBytes(image)
			if err := validateExistingWindowsReadClosures(b); err != nil {
				return errors.Join(readErr, err)
			}
			if readErr != nil {
				return readErr
			}
			leaf := b.resource("leaf")
			if !leaf.view.Acquired || !leaf.view.IdentityDefined || !b.view.PolicyQualified {
				return errors.New("original config leaf not admitted")
			}
			if image == nil {
				return errors.New("existing config read did not produce an image")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return visit(image)
		})
		// A clean no-held refusal is not completion of a held lock. Pending
		// native I/O cannot establish either settlement even if Close returned.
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
		return scopeErr
	}
}

// Only inspect the original reader/qualifier defers. Never re-close an
// uncertain handle or treat a borrowed native allocation as settled.
func validateExistingWindowsReadClosures(b *stateFileReadBuilder) error {
	err := b.borrowedErr
	for _, resource := range b.resources {
		if resource.view.Acquired && (!resource.view.CloseAttempted || !resource.view.CloseResultDefined || !resource.view.Closed || resource.closeErr != nil) {
			err = errors.Join(err, resource.closeErr, errors.New("original Windows config read resource close unconfirmed"))
		}
	}
	return err
}
