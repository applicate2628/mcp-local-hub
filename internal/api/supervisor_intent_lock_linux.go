//go:build linux

package api

import (
	"context"
	"errors"
	"path/filepath"
)

// withExistingSupervisorIntentObservation lends the original version-one intent
// and its byte digest under the ordinary supervisor-intent lock for the admitted
// state root. It does not resolve another owner, normalize, or repair state.
// Only a nil return confirms closure; it cannot authorize an install.
func withExistingSupervisorIntentObservation(ctx context.Context, stateRoot string, visit func(*SupervisorIntentFile, string) error) error {
	return withExistingSupervisorIntentObservationUsing(ctx, stateRoot, visit, withExistingLockedConfig)
}

// withOriginalPosixInstallManifestLease selects strict existing-only root
// admission for this private Linux observation. It shares the ordinary
// Install scope, binding, revocation and release; it does not call Apply.
func withOriginalPosixInstallManifestLease(ctx context.Context, opts InstallOpts, visit func(InstallOpts, *installManifestLeaseBorrow) error) error {
	if ctx == nil || visit == nil || opts.DryRun || IsSerenaServer(opts.Server) || opts.ProjectClientCreate != nil {
		return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	owner := manifestMutationLeaseOwner{
		acquirePlatform: func(manifest string) (adoptManifestLeasePlatform, bool, error) {
			return acquireOriginalPosixInstallManifestLease(ctx, manifest)
		},
	}
	err := withInstallManifestLeaseUsing(opts, func(opts InstallOpts, borrow *installManifestLeaseBorrow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !borrow.holds(opts.Server) {
			return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
		}
		return visit(opts, borrow)
	}, owner)
	return errors.Join(err, ctx.Err())
}

// withOriginalSupervisorIntentObservation accepts only the existing original
// manifest owner and its fixed intent leaf; there is no caller-supplied path.
// The observation must not escape as authority before the manifest lease
// and its originally admitted parent have settled.
func (b *installManifestLeaseBorrow) withOriginalSupervisorIntentObservation(ctx context.Context, manifest string, visit func(*SupervisorIntentFile, string) error) error {
	if ctx == nil || visit == nil {
		return ErrSupervisorRuntimeIntentUnavailable
	}
	if _, err := b.observeOriginalPosixManifestRoot(ctx, manifest); err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	owner := b.original.impl.(*posixAdoptLease) // the synchronous original borrow was just checked
	return withExistingSupervisorIntentObservationUsing(ctx, owner.stateRoot, visit, func(ctx context.Context, path string, maxBytes int64, visitBytes func([]byte) error) error {
		if filepath.Dir(path) != owner.stateRoot || filepath.Base(path) != supervisorIntentFileLeaf {
			return ErrSupervisorRuntimeIntentUnavailable
		}
		if err := validateExistingLockedConfigPOSIX(ctx, path, maxBytes, visitBytes); err != nil {
			return err
		}
		return withExistingLockedConfigAtPOSIX(ctx, owner.readRoot.fd, path, maxBytes, visitBytes)
	})
}

func withExistingSupervisorIntentObservationUsing(ctx context.Context, stateRoot string, visit func(*SupervisorIntentFile, string) error, read existingLockedStateRead) error {
	if ctx == nil || visit == nil {
		return ErrSupervisorRuntimeIntentUnavailable
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	path := joinStateFilePath(stateRoot, supervisorIntentFileLeaf)
	if _, err := observedStateFileLeasePath(path); err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	err := withExistingLedgeredStateReadUsing(ctx, path, stateFileReadCapBytes(path), func(raw []byte) error {
		intent, err := decodeOriginalSupervisorIntentFile(path, raw)
		if err != nil {
			return err
		}
		if intent.Version != 1 || intent.IntentGeneration == 0 || !intent.OwnerMode.Valid() {
			return errors.New("original supervisor intent revision or owner unavailable")
		}
		return visit(intent, stateFileReadObservationDigest(raw))
	}, read)
	if err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	return nil
}
