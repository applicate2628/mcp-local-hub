package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"mcp-local-hub/internal/api"
)

const TrailProjectWiringComponent = "trail-project-wiring"

// ErrTrailProjectWiringPending indicates an attempted init whose effects need
// reconciliation by the admission owner before a new operation can be admitted.
var ErrTrailProjectWiringPending = errors.New("Trail project init effects pending reconciliation")

// TrailProjectAdmission is supplied by the owner of the selected project and
// the qualified release. WithAdmission revalidates official Node and the entire
// Trail package (including its public bin), the physical project identity, and
// absence of earlier unresolved effects. It calls run exactly once synchronously.
// For apply it owns exclusive writers through post-init readback and revalidates
// untouched assets before returning. Before admitting mutation it must verify
// trusted Git and its configuration, clean staged and worktree AGENTS.md when
// tracked, no tracked graft content to migrate, and the exact Trail home and
// Git exclude targets. It must bind these preimages and retain any unresolved
// callback outcome, including across newly constructed owners.
type TrailProjectAdmission struct {
	Installation      string
	Release           ProviderUpdateRelease
	ProjectRoot       string
	NodeExecutable    string
	PackageEntrypoint string
	GitExecutable     string // Required to apply init, which itself invokes Git.
	TrailHome         string // Required to apply init, which writes per-repo Trail state.
	WithAdmission     func(ctx context.Context, apply bool, run func(context.Context) error) error
}

type trailProjectComponent struct {
	admission TrailProjectAdmission
	verify    func(context.Context, string, string) (bool, error)
	run       func(context.Context, TrailProjectAdmission) (bool, error)
	pending   atomic.Bool
}

func WithTrailProjectWiring(owner ProviderUpdateOwner, admission TrailProjectAdmission) (ProviderUpdateOwner, error) {
	return withTrailProjectWiring(owner, admission, api.VerifyTrailProjectWiring, runTrailProjectInit)
}

func withTrailProjectWiring(owner ProviderUpdateOwner, admission TrailProjectAdmission,
	verify func(context.Context, string, string) (bool, error), run func(context.Context, TrailProjectAdmission) (bool, error),
) (ProviderUpdateOwner, error) {
	if owner.RequiredComponents == nil || admission.WithAdmission == nil ||
		!providerUpdateIdentity(admission.Installation) || !providerUpdateIdentity(admission.Release.Source) ||
		!providerUpdateIdentity(admission.Release.Version) || !trailProjectAbsolute(admission.ProjectRoot) ||
		!trailProjectAbsolute(admission.NodeExecutable) || !trailProjectAbsolute(admission.PackageEntrypoint) {
		return ProviderUpdateOwner{}, ErrProviderUpdateEvidence
	}
	if owner.componentProjectRoot != "" && owner.componentProjectRoot != admission.ProjectRoot {
		return ProviderUpdateOwner{}, ErrProviderUpdateStale
	}
	component := &trailProjectComponent{admission: admission, verify: verify, run: run}
	owner.componentProjectRoot = admission.ProjectRoot
	owner.RequiredComponents = slices.Clone(owner.RequiredComponents)
	if !slices.Contains(owner.RequiredComponents, TrailProjectWiringComponent) {
		owner.RequiredComponents = append(owner.RequiredComponents, TrailProjectWiringComponent)
	}
	previousVerify, previousPrepare := owner.VerifyComponent, owner.PrepareComponent
	owner.VerifyComponent = func(ctx context.Context, installation string, release ProviderUpdateRelease, name string) (ProviderUpdateComponentState, error) {
		if name != TrailProjectWiringComponent {
			if previousVerify == nil {
				return ProviderUpdateComponentUnverified, ErrProviderUpdateEvidence
			}
			return previousVerify(ctx, installation, release, name)
		}
		if installation != admission.Installation || release != admission.Release {
			return ProviderUpdateComponentUnverified, ErrProviderUpdateStale
		}
		return component.reconcile(ctx, false)
	}
	owner.PrepareComponent = func(ctx context.Context, installation string, release ProviderUpdateRelease, name string) error {
		if name != TrailProjectWiringComponent {
			if previousPrepare == nil {
				return ErrProviderUpdateEvidence
			}
			return previousPrepare(ctx, installation, release, name)
		}
		if installation != admission.Installation || release != admission.Release {
			return ErrProviderUpdateStale
		}
		_, err := component.reconcile(ctx, true)
		return err
	}
	return owner, nil
}

func (c *trailProjectComponent) reconcile(ctx context.Context, apply bool) (ProviderUpdateComponentState, error) {
	const unverified = ProviderUpdateComponentUnverified
	if ctx == nil {
		return unverified, ErrProviderUpdateEvidence
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return unverified, ErrProviderUpdateEvidence
	}
	if err := ctx.Err(); err != nil {
		return unverified, err
	}
	if c.pending.Load() {
		return unverified, ErrTrailProjectWiringPending
	}
	a := c.admission
	state := unverified
	var callbackErr error
	var calls int
	var attempted bool
	admissionErr := a.WithAdmission(ctx, apply, func(guardCtx context.Context) (err error) {
		calls++
		if calls != 1 {
			return ErrProviderUpdateEvidence
		}
		defer func() { callbackErr = err }()
		if guardCtx == nil {
			return ErrProviderUpdateEvidence
		}
		guardDeadline, bounded := guardCtx.Deadline()
		if !bounded || guardDeadline.After(deadline) {
			return ErrProviderUpdateEvidence
		}
		if err := errors.Join(ctx.Err(), guardCtx.Err()); err != nil {
			return err
		}
		if c.pending.Load() {
			return ErrTrailProjectWiringPending
		}
		canonical, err := api.CanonicalWorkspacePath(a.ProjectRoot)
		if err != nil || canonical != a.ProjectRoot {
			return errors.Join(ErrProviderUpdateStale, err)
		}
		ready, err := c.verify(guardCtx, canonical, a.Release.Version)
		if err != nil {
			return err
		}
		if ready {
			state = ProviderUpdateComponentVerified
			return nil
		}
		if !apply {
			state = ProviderUpdateComponentMissing
			return nil
		}
		if !trailProjectAbsolute(a.GitExecutable) || !trailProjectAbsolute(a.TrailHome) {
			return fmt.Errorf("%w: selected Git executable and Trail home required", ErrProviderUpdateEvidence)
		}
		project, err := os.OpenRoot(canonical)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, project.Close()) }()
		before, err := captureTrailProjectPreimage(guardCtx, project)
		if err != nil {
			return err
		}
		if err := checkTrailProjectHomeWrites(guardCtx, canonical, a.TrailHome); err != nil {
			return err
		}
		if err := errors.Join(ctx.Err(), guardCtx.Err()); err != nil {
			return err
		}
		if !c.pending.CompareAndSwap(false, true) {
			return ErrTrailProjectWiringPending
		}
		attempted, err = c.run(guardCtx, a)
		if !attempted {
			c.pending.Store(false)
			return errors.Join(ErrProviderUpdateEvidence, err)
		}
		if err != nil {
			return errors.Join(ErrTrailProjectWiringPending, err)
		}
		if err := before.verify(guardCtx, project); err != nil {
			return errors.Join(ErrTrailProjectWiringPending, err)
		}
		ready, err = c.verify(guardCtx, canonical, a.Release.Version)
		if err != nil || !ready {
			return errors.Join(ErrTrailProjectWiringPending, err)
		}
		state = ProviderUpdateComponentVerified
		return nil
	})
	if calls != 1 && admissionErr == nil {
		admissionErr = ErrProviderUpdateEvidence
	}
	if err := errors.Join(admissionErr, callbackErr, ctx.Err()); err != nil {
		if attempted {
			err = errors.Join(ErrTrailProjectWiringPending, err)
		}
		return unverified, err
	}
	if attempted {
		c.pending.Store(false)
	}
	return state, nil
}

func trailProjectAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}
