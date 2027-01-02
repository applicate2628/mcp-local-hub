package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/process"
)

var errTrailProjectWriterUnverified = errors.New("Trail init write targets and exclusive ownership are unverified")

func installedTrailProjectOwner(ctx context.Context, a *api.API, releases *api.ConnectedTrailPackageSession, root string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
	if ctx == nil || a == nil || releases == nil {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, ErrProviderUpdateEvidence
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, ErrProviderUpdateEvidence
	}
	canonical, err := api.CanonicalWorkspacePath(root)
	if err != nil || canonical != root {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, ErrProviderUpdateStale
	}
	connected, err := releases.Observe(ctx, a, root)
	if err != nil {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, fmt.Errorf("observe connected Trail package: %w", err)
	}
	if connected == nil {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, ErrProviderUpdateEvidence
	}
	release := ProviderUpdateRelease{Source: connected.Installation, Version: connected.Version}
	pin := ProviderUpdatePackage{
		Installation: connected.Installation, Current: release, Target: release,
		Qualified: true, Settled: true,
	}
	verify := func(ctx context.Context) error {
		// The sealed package proof rechecks current project trust and the exact
		// HTTP bridge before revalidating the physical release.
		if err := connected.Validate(ctx); err != nil {
			return fmt.Errorf("verify connected Trail release and project route: %w", err)
		}
		return ctx.Err()
	}
	admission := installedTrailAdmission{
		root: root, version: connected.Version,
		stateDir: api.DaemonStateDirReadOnly, verify: verify,
		withInputsHeld: func(ctx context.Context, run func(context.Context) error) error {
			return a.WithConnectedTrailInitCustody(ctx, root, connected, run)
		},
		gitPreimage: func(ctx context.Context) (installedTrailGitPreimage, error) {
			return captureInstalledTrailGitPreimage(ctx, root, connected.GitExecutable, runInstalledTrailGit)
		},
		// This owner verifies existing wiring. Write admission requires proof
		// of the exact per-repo destination and custody of shared Trail state.
	}
	owner, err := WithTrailProjectWiring(ProviderUpdateOwner{
		RequiredComponents: []string{},
		ObservePackage: func(ctx context.Context) (ProviderUpdatePackage, error) {
			if err := verify(ctx); err != nil {
				return ProviderUpdatePackage{}, err
			}
			return pin, nil
		},
	}, TrailProjectAdmission{
		Installation: connected.Installation, Release: release, ProjectRoot: root,
		NodeExecutable: connected.NodeExecutable, PackageEntrypoint: connected.PackageEntrypoint,
		GitExecutable: connected.GitExecutable, TrailHome: connected.TrailHome,
		WithAdmission: admission.withAdmission,
	})
	if err != nil {
		return ProviderUpdateOwner{}, ProviderUpdatePackage{}, err
	}
	owner.verifyConnectedHooks = func(ctx context.Context) error {
		return verifyConnectedCodexHooks(ctx, root, pin, connected)
	}
	return owner, pin, nil
}

// The Hub's observed state lease serializes connected Trail operations for one
// physical project. The pending leaf is created before a possible launch and
// survives an interrupted process or a new Hub invocation.
type installedTrailAdmission struct {
	root, version  string
	stateDir       func() (string, error)
	verify         func(context.Context) error
	gitPreimage    func(context.Context) (installedTrailGitPreimage, error)
	withInputsHeld func(context.Context, func(context.Context) error) error

	// A writer must bind the exact init destinations, including shared Trail
	// home state, and hold exclusive access through its synchronous callback.
	// It returns only after validating and releasing that custody.
	withWriterAdmission func(context.Context, func() error) error
}

func (a installedTrailAdmission) withAdmission(ctx context.Context, apply bool, run func(context.Context) error) (retErr error) {
	if ctx == nil || run == nil {
		return ErrProviderUpdateEvidence
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return ErrProviderUpdateEvidence
	}
	if err := a.verify(ctx); err != nil {
		return err
	}
	dir, err := a.stateDir()
	if err != nil {
		return fmt.Errorf("resolve Hub state for Trail operation: %w", err)
	}
	physical, err := process.CanonicalizePathStrict(dir)
	if err != nil || !trailProjectAbsolute(dir) || clients.CanonicalProjectKey(physical) != clients.CanonicalProjectKey(dir) {
		return fmt.Errorf("%w: Hub state path is not ordinary", ErrProviderUpdateUnsafe)
	}
	state, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("%w: open Hub state for Trail operation", ErrProviderUpdateEvidence)
	}
	defer func() { retErr = errors.Join(retErr, state.Close()) }()
	key := sha256.Sum256([]byte(clients.CanonicalProjectKey(a.root)))
	leaf := fmt.Sprintf("trail-project-init-%x.pending", key)
	lock, err := state.Lstat(leaf + ".lock")
	if (err != nil && !errors.Is(err, fs.ErrNotExist)) || (lock != nil && !lock.Mode().IsRegular()) {
		return fmt.Errorf("%w: Trail operation lock is not ordinary", ErrProviderUpdateUnsafe)
	}
	path := filepath.Join(dir, leaf)
	lease, err := api.AcquireStateFileObservedLease(ctx, path)
	if lease != nil {
		defer func() {
			closeObservation, closeErr := lease.CloseObserved()
			retErr = errors.Join(retErr, closeErr)
			if err == nil {
				retErr = errors.Join(retErr, closeObservation.Validate(lease))
			}
		}()
	}
	if err != nil {
		return errors.Join(ErrProviderUpdateEvidence, err)
	}
	return lease.Borrow(ctx, path, func() error {
		if _, err := state.Lstat(leaf); !errors.Is(err, fs.ErrNotExist) {
			return ErrTrailProjectWiringPending
		}
		if err := a.verify(ctx); err != nil {
			return err
		}
		if !apply {
			return errors.Join(run(ctx), a.verify(ctx))
		}
		if a.withWriterAdmission == nil {
			return errTrailProjectWriterUnverified
		}
		record := []byte("hub-trail-project-init/v1\n" + a.version + "\n")
		var original fs.FileInfo
		var runErr error
		applyProject := func(heldCtx context.Context) error {
			before, err := a.gitPreimage(heldCtx)
			if err != nil {
				return err
			}
			if err := a.verify(heldCtx); err != nil {
				return err
			}
			original, err = recordInstalledTrailAttempt(state, leaf, record)
			if err != nil {
				return errors.Join(ErrTrailProjectWiringPending, err)
			}
			runErr = run(heldCtx)
			if errors.Is(runErr, ErrTrailProjectWiringPending) {
				return runErr
			}
			return errors.Join(before.verify(heldCtx), a.verify(heldCtx))
		}
		guardErr := a.withWriterAdmission(ctx, func() error {
			if a.withInputsHeld != nil {
				return a.withInputsHeld(ctx, applyProject)
			}
			return applyProject(ctx)
		})
		if err := errors.Join(guardErr, ctx.Err()); err != nil {
			if original != nil && !errors.Is(err, ErrTrailProjectWiringPending) {
				return errors.Join(ErrTrailProjectWiringPending, runErr, err)
			}
			return err
		}
		if original == nil {
			return ErrProviderUpdateEvidence
		}
		// Clear the marker after guard validation and release, under the lease.
		if err := settleInstalledTrailAttempt(state, leaf, original, record); err != nil {
			return errors.Join(ErrTrailProjectWiringPending, runErr, err)
		}
		return runErr
	})
}

func recordInstalledTrailAttempt(state *os.Root, leaf string, record []byte) (fs.FileInfo, error) {
	f, err := state.OpenFile(leaf, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	original, statErr := f.Stat()
	_, writeErr := f.Write(record)
	if err := errors.Join(statErr, writeErr, f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	return original, verifyInstalledTrailAttempt(state, leaf, original, record)
}

func verifyInstalledTrailAttempt(state *os.Root, leaf string, original fs.FileInfo, record []byte) error {
	current, err := state.Lstat(leaf)
	if err != nil || current == nil || !current.Mode().IsRegular() || !os.SameFile(original, current) || current.Size() != int64(len(record)) {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	data, err := state.ReadFile(leaf)
	if err != nil || !bytes.Equal(data, record) {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	return nil
}

func settleInstalledTrailAttempt(state *os.Root, leaf string, original fs.FileInfo, record []byte) error {
	if err := verifyInstalledTrailAttempt(state, leaf, original, record); err != nil {
		return err
	}
	if err := state.Remove(leaf); err != nil {
		return err
	}
	if _, err := state.Lstat(leaf); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	return nil
}
