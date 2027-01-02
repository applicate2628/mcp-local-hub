package install

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

var (
	ErrProviderUpdateEvidence = errors.New("provider update evidence unavailable")
	ErrProviderUpdateUnsafe   = errors.New("provider package update cannot be applied safely")
	ErrProviderUpdateStale    = errors.New("provider update target changed")
)

// ProviderUpdateOptions defaults to observing and planning only.
type ProviderUpdateOptions struct{ Apply bool }

// ProviderUpdateRelease is an owner-qualified physical source and version.
// Distinct sources identify separate staged releases of the same installation.
type ProviderUpdateRelease struct {
	Source  string
	Version string
}

type ProviderUpdatePackage struct {
	Installation string
	Current      ProviderUpdateRelease
	Target       ProviderUpdateRelease
	Qualified    bool
	Exclusive    bool
	Settled      bool
}

type ProviderUpdateInstance struct {
	Installation   string
	Source         string
	ProjectRoot    string // Canonical project root observed by the consumer owner.
	TaskName       string
	Supervisor     api.SupervisorLockOwner
	PID            int
	StartedAt      string
	Generation     uint64
	DescriptorHash string
	Active         bool
	Stopped        bool
}

type ProviderUpdateCohort struct {
	Complete  bool
	Settled   bool
	Instances []ProviderUpdateInstance
}

type ProviderUpdateComponentState string

const (
	ProviderUpdateComponentVerified   ProviderUpdateComponentState = "verified"
	ProviderUpdateComponentMissing    ProviderUpdateComponentState = "missing"
	ProviderUpdateComponentUnverified ProviderUpdateComponentState = "unverified"
)

type ProviderUpdateComponentResult struct {
	Name             string
	State            ProviderUpdateComponentState
	PrepareAttempted bool
}

// ProviderUpdateOwner supplies evidence and mutations from the qualified
// package and Supervisor owners. Settled observations exclude unresolved
// effects of an earlier attempt. Install compares the package and consumer
// preimages at its mutation point. Before disrupting the original, Replace
// checks its exact generation, qualified project (when scoped), current stop
// state and the target's qualified physical source and version at the mutation
// point. It confirms the original exit and returns the exact successor.
// ObserveCohort covers the full installation, including other projects.
// ReportedVersion verifies readiness and settles its initialization session.
// RequiredComponents comes from the qualified provider. An empty catalogue
// must be declared explicitly. VerifyComponent attests actual dispatch for
// the pinned release without changing it. A Missing result also attests no
// unresolved earlier preparation. PrepareComponent rechecks that precondition
// and the pinned release at its mutation point.
type ProviderUpdateOwner struct {
	ObservePackage     func(context.Context) (ProviderUpdatePackage, error)
	ObserveCohort      func(context.Context, string) (ProviderUpdateCohort, error)
	ReportedVersion    func(context.Context, ProviderUpdateInstance) (string, error)
	Install            func(context.Context, ProviderUpdatePackage, ProviderUpdateCohort) error
	Replace            func(context.Context, ProviderUpdateInstance, ProviderUpdateRelease) (ProviderUpdateInstance, error)
	RequiredComponents []string
	VerifyComponent    func(ctx context.Context, installation string, release ProviderUpdateRelease, component string) (ProviderUpdateComponentState, error)
	PrepareComponent   func(ctx context.Context, installation string, release ProviderUpdateRelease, component string) error

	// Set by adapters whose component verification is qualified for one project.
	componentProjectRoot string
	// Verifies current native registration for connected setup after wiring.
	verifyConnectedHooks func(context.Context) error
}

// ProviderUpdateResult retains the initial plan, the verified successor
// prefix, and the first replacement whose outcome was not verified.
type ProviderUpdateResult struct {
	Target                ProviderUpdateRelease
	InstallRequired       bool
	InstallAttempted      bool
	PackageVerified       bool
	ComponentsVerified    bool
	Components            []ProviderUpdateComponentResult
	Planned               []ProviderUpdateInstance
	Verified              []ProviderUpdateInstance
	Skipped               []ProviderUpdateInstance
	UnverifiedReplacement *ProviderUpdateInstance
}

// UpdateProvider observes one qualified release and active cohort. Apply runs
// the existing owner operations sequentially under the caller's deadline.
func UpdateProvider(ctx context.Context, opts ProviderUpdateOptions, owner ProviderUpdateOwner) (result ProviderUpdateResult, err error) {
	if ctx == nil || owner.ObservePackage == nil || owner.ObserveCohort == nil {
		return result, ErrProviderUpdateEvidence
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return result, fmt.Errorf("%w: provider update requires a deadline", ErrProviderUpdateEvidence)
	}
	result.Components, err = planProviderUpdateComponents(owner.RequiredComponents)
	if err != nil {
		return result, err
	}
	initial, err := owner.observeUpdatePackage(ctx)
	if err != nil {
		return result, err
	}
	result.Target = initial.Target
	result.InstallRequired = initial.Current != initial.Target
	result.PackageVerified = !result.InstallRequired
	cohort, err := owner.observeUpdateCohort(ctx, initial.Installation)
	if err != nil {
		return result, err
	}
	for _, instance := range cohort.Instances {
		if instance.Installation != initial.Installation || !instance.Active || instance.Stopped {
			continue
		}
		if owner.componentProjectRoot != "" && instance.ProjectRoot != owner.componentProjectRoot {
			continue
		}
		current, err := owner.reportsTarget(ctx, instance, initial.Target)
		if err != nil {
			return result, err
		}
		if current {
			result.Skipped = append(result.Skipped, instance)
		} else {
			result.Planned = append(result.Planned, instance)
		}
	}
	if !opts.Apply {
		err := ctx.Err()
		result.ComponentsVerified = err == nil && len(result.Components) == 0
		return result, err
	}
	if (result.InstallRequired && owner.Install == nil) || (len(result.Planned) > 0 && owner.Replace == nil) {
		return result, fmt.Errorf("%w: qualified mutation owner unavailable", ErrProviderUpdateEvidence)
	}
	if len(result.Components) > 0 && owner.VerifyComponent == nil {
		return result, fmt.Errorf("%w: qualified component verification owner unavailable", ErrProviderUpdateEvidence)
	}
	if result.InstallRequired {
		if err := owner.applyPackageUpdate(ctx, initial, &result); err != nil {
			return result, err
		}
	}
	if err := owner.settleProviderComponents(ctx, initial, result.Components); err != nil {
		return result, err
	}
	result.ComponentsVerified = true
	for _, instance := range result.Planned {
		if err := owner.applyInstanceUpdate(ctx, initial, instance, &result); err != nil {
			result.ComponentsVerified = false
			clearVerifiedProviderComponents(result.Components)
			return result, err
		}
	}
	return result, nil
}

func (o ProviderUpdateOwner) observeUpdatePackage(ctx context.Context) (ProviderUpdatePackage, error) {
	if err := ctx.Err(); err != nil {
		return ProviderUpdatePackage{}, err
	}
	observed, err := o.ObservePackage(ctx)
	if err != nil {
		return ProviderUpdatePackage{}, fmt.Errorf("observe provider package: %w", err)
	}
	if !observed.Qualified || !observed.Settled || !providerUpdateIdentity(observed.Installation) ||
		!providerUpdateIdentity(observed.Current.Source) || !providerUpdateIdentity(observed.Current.Version) ||
		!providerUpdateIdentity(observed.Target.Source) || !providerUpdateIdentity(observed.Target.Version) {
		return ProviderUpdatePackage{}, fmt.Errorf("%w: package ownership, release or settlement unverified", ErrProviderUpdateEvidence)
	}
	return observed, ctx.Err()
}

type providerUpdateInstanceKey struct {
	Supervisor api.SupervisorLockOwner
	TaskName   string
}

func (i ProviderUpdateInstance) key() providerUpdateInstanceKey {
	return providerUpdateInstanceKey{Supervisor: i.Supervisor, TaskName: i.TaskName}
}

func providerUpdateIdentity(value string) bool {
	return value != "" && value == strings.TrimSpace(value)
}

func providerUpdateBirth(value string) bool {
	stamp, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !stamp.IsZero()
}

func (i ProviderUpdateInstance) validGeneration() bool {
	return providerUpdateIdentity(i.Installation) && providerUpdateIdentity(i.Source) && providerUpdateIdentity(i.TaskName) &&
		providerUpdateIdentity(i.DescriptorHash) && i.PID > 0 && i.Generation > 0 && providerUpdateBirth(i.StartedAt) &&
		i.Supervisor.PID > 0 && providerUpdateBirth(i.Supervisor.StartedAt)
}

func (o ProviderUpdateOwner) observeUpdateCohort(ctx context.Context, installation string) (ProviderUpdateCohort, error) {
	if err := ctx.Err(); err != nil {
		return ProviderUpdateCohort{}, err
	}
	cohort, err := o.ObserveCohort(ctx, installation)
	if err != nil {
		return ProviderUpdateCohort{}, fmt.Errorf("observe provider consumers: %w", err)
	}
	if !cohort.Complete || !cohort.Settled {
		return ProviderUpdateCohort{}, fmt.Errorf("%w: consumer census or prior effect unsettled", ErrProviderUpdateEvidence)
	}
	seen := make(map[providerUpdateInstanceKey]bool)
	for _, instance := range cohort.Instances {
		if instance.Active && !providerUpdateIdentity(instance.Installation) {
			return ProviderUpdateCohort{}, fmt.Errorf("%w: active consumer installation unverified", ErrProviderUpdateEvidence)
		}
		if instance.Installation != installation || !instance.Active {
			continue
		}
		if !instance.validGeneration() || seen[instance.key()] {
			return ProviderUpdateCohort{}, fmt.Errorf("%w: invalid or ambiguous active consumer", ErrProviderUpdateEvidence)
		}
		if o.componentProjectRoot != "" && (!filepath.IsAbs(instance.ProjectRoot) ||
			filepath.Clean(instance.ProjectRoot) != instance.ProjectRoot || strings.ContainsRune(instance.ProjectRoot, 0)) {
			return ProviderUpdateCohort{}, fmt.Errorf("%w: active consumer project unverified", ErrProviderUpdateEvidence)
		}
		seen[instance.key()] = true
	}
	return cohort, ctx.Err()
}

func (o ProviderUpdateOwner) reportsTarget(ctx context.Context, instance ProviderUpdateInstance, target ProviderUpdateRelease) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if o.ReportedVersion == nil {
		return false, fmt.Errorf("%w: reported-version owner unavailable", ErrProviderUpdateEvidence)
	}
	version, err := o.ReportedVersion(ctx, instance)
	if err != nil {
		return false, fmt.Errorf("read provider version for %q: %w", instance.TaskName, err)
	}
	if !providerUpdateIdentity(version) {
		return false, fmt.Errorf("%w: unverified reported version for %q", ErrProviderUpdateEvidence, instance.TaskName)
	}
	return instance.Source == target.Source && version == target.Version, ctx.Err()
}

func (o ProviderUpdateOwner) observePinnedPackage(ctx context.Context, pin ProviderUpdatePackage) (ProviderUpdatePackage, error) {
	current, err := o.observeUpdatePackage(ctx)
	if err != nil {
		return ProviderUpdatePackage{}, err
	}
	if current.Installation != pin.Installation || current.Target != pin.Target {
		return ProviderUpdatePackage{}, fmt.Errorf("%w: qualified package or target release changed", ErrProviderUpdateStale)
	}
	return current, nil
}

func (o ProviderUpdateOwner) applyPackageUpdate(ctx context.Context, pin ProviderUpdatePackage, result *ProviderUpdateResult) error {
	current, err := o.observePinnedPackage(ctx, pin)
	if err != nil {
		return err
	}
	if current.Current == pin.Target {
		result.PackageVerified = true
		return nil
	}
	if current.Current != pin.Current {
		return fmt.Errorf("%w: installed release changed", ErrProviderUpdateStale)
	}
	cohort, err := o.observeUpdateCohort(ctx, pin.Installation)
	if err != nil {
		return err
	}
	if current.Current.Source == pin.Target.Source {
		if !current.Exclusive {
			return fmt.Errorf("%w: in-place change requires exclusive ownership", ErrProviderUpdateUnsafe)
		}
		for _, instance := range cohort.Instances {
			if instance.Installation == pin.Installation && instance.Active {
				return fmt.Errorf("%w: in-place change has active consumers", ErrProviderUpdateUnsafe)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result.InstallAttempted = true
	if err := o.Install(ctx, current, cohort); err != nil {
		return fmt.Errorf("apply provider package update: %w", err)
	}
	installed, err := o.observePinnedPackage(ctx, pin)
	if err != nil {
		return err
	}
	if installed.Current != pin.Target {
		return fmt.Errorf("%w: installed release did not match target", ErrProviderUpdateEvidence)
	}
	result.PackageVerified = true
	return nil
}

func (c ProviderUpdateCohort) activeInstance(expected ProviderUpdateInstance) (ProviderUpdateInstance, bool, error) {
	changedOwner := false
	for _, instance := range c.Instances {
		if instance.Installation != expected.Installation || instance.TaskName != expected.TaskName || !instance.Active || instance.Stopped {
			continue
		}
		if instance.Supervisor == expected.Supervisor {
			return instance, true, nil
		}
		changedOwner = true
	}
	if changedOwner {
		return ProviderUpdateInstance{}, false, fmt.Errorf("%w: supervisor changed for %q", ErrProviderUpdateStale, expected.TaskName)
	}
	return ProviderUpdateInstance{}, false, nil
}

func validProviderSuccessor(original, successor ProviderUpdateInstance, target ProviderUpdateRelease) bool {
	return successor.validGeneration() && successor.Active && !successor.Stopped &&
		successor.Installation == original.Installation && successor.key() == original.key() &&
		successor.Source == target.Source && successor.Generation > original.Generation &&
		(successor.PID != original.PID || successor.StartedAt != original.StartedAt)
}

func (o ProviderUpdateOwner) checkInstalledTarget(ctx context.Context, pin ProviderUpdatePackage) error {
	installed, err := o.observePinnedPackage(ctx, pin)
	if err != nil {
		return err
	}
	if installed.Current != pin.Target {
		return fmt.Errorf("%w: installed target changed", ErrProviderUpdateStale)
	}
	return nil
}

func planProviderUpdateComponents(required []string) ([]ProviderUpdateComponentResult, error) {
	if required == nil {
		return nil, fmt.Errorf("%w: required component catalogue is undeclared", ErrProviderUpdateEvidence)
	}
	components := make([]ProviderUpdateComponentResult, 0, len(required))
	seen := make(map[string]bool, len(required))
	for _, name := range required {
		if !providerUpdateIdentity(name) || seen[name] {
			return nil, fmt.Errorf("%w: invalid or duplicate required component", ErrProviderUpdateEvidence)
		}
		seen[name] = true
		components = append(components, ProviderUpdateComponentResult{Name: name, State: ProviderUpdateComponentUnverified})
	}
	return components, nil
}

// SettleProviderComponents is the common integration gate for a qualified
// installation or update. Apply authorizes examination and preparation of
// missing components. The default returns their unverified catalogue.
func (o ProviderUpdateOwner) SettleProviderComponents(ctx context.Context, opts ProviderUpdateOptions, pin ProviderUpdatePackage) ([]ProviderUpdateComponentResult, error) {
	components, err := planProviderUpdateComponents(o.RequiredComponents)
	if err != nil || !opts.Apply {
		return components, err
	}
	return components, o.settleProviderComponents(ctx, pin, components)
}

func (o ProviderUpdateOwner) settleProviderComponents(ctx context.Context, pin ProviderUpdatePackage, components []ProviderUpdateComponentResult) (err error) {
	defer func() {
		if err != nil {
			clearVerifiedProviderComponents(components)
		}
	}()
	if ctx == nil || o.ObservePackage == nil || (len(components) > 0 && o.VerifyComponent == nil) {
		return fmt.Errorf("%w: qualified component verification owner unavailable", ErrProviderUpdateEvidence)
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return fmt.Errorf("%w: component settlement requires a deadline", ErrProviderUpdateEvidence)
	}
	if err := o.checkInstalledTarget(ctx, pin); err != nil {
		return err
	}
	if len(components) == 0 {
		return nil
	}
	var verifyAgainBefore int
	for i := range components {
		component := &components[i]
		if err := o.observeProviderComponent(ctx, pin, component); err != nil {
			return err
		}
		if component.State == ProviderUpdateComponentMissing && o.PrepareComponent != nil {
			if err := o.checkInstalledTarget(ctx, pin); err != nil {
				return err
			}
			component.PrepareAttempted = true
			component.State = ProviderUpdateComponentUnverified
			if err := o.PrepareComponent(ctx, pin.Installation, pin.Target, component.Name); err != nil {
				return fmt.Errorf("prepare provider component %q: %w", component.Name, err)
			}
			verifyAgainBefore = i
			if err := o.checkInstalledTarget(ctx, pin); err != nil {
				return err
			}
			if err := o.observeProviderComponent(ctx, pin, component); err != nil {
				return err
			}
		}
		if err := component.requireVerified(); err != nil {
			return err
		}
	}
	// Preparation can change any component. Only observations made after
	// the last preparation count towards the complete catalogue.
	for i := range verifyAgainBefore {
		component := &components[i]
		if err := o.observeProviderComponent(ctx, pin, component); err != nil {
			return err
		}
		if err := component.requireVerified(); err != nil {
			return err
		}
	}
	return o.checkInstalledTarget(ctx, pin)
}

func (c ProviderUpdateComponentResult) requireVerified() error {
	if c.State != ProviderUpdateComponentVerified {
		return fmt.Errorf("%w: provider component %q is %s", ErrProviderUpdateEvidence, c.Name, c.State)
	}
	return nil
}

func clearVerifiedProviderComponents(components []ProviderUpdateComponentResult) {
	for i := range components {
		if components[i].State == ProviderUpdateComponentVerified {
			components[i].State = ProviderUpdateComponentUnverified
		}
	}
}

func (o ProviderUpdateOwner) observeProviderComponent(ctx context.Context, pin ProviderUpdatePackage, component *ProviderUpdateComponentResult) error {
	component.State = ProviderUpdateComponentUnverified
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := o.VerifyComponent(ctx, pin.Installation, pin.Target, component.Name)
	if err != nil {
		return fmt.Errorf("verify provider component %q: %w", component.Name, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if state == ProviderUpdateComponentMissing || state == ProviderUpdateComponentVerified {
		component.State = state
	}
	return nil
}

func (o ProviderUpdateOwner) applyInstanceUpdate(ctx context.Context, pin ProviderUpdatePackage, original ProviderUpdateInstance, result *ProviderUpdateResult) error {
	cohort, err := o.observeUpdateCohort(ctx, pin.Installation)
	if err != nil {
		return err
	}
	current, active, err := cohort.activeInstance(original)
	if err != nil {
		return err
	}
	if !active {
		result.Skipped = append(result.Skipped, original)
		return nil
	}
	if current != original {
		return fmt.Errorf("%w: original generation changed for %q", ErrProviderUpdateStale, original.TaskName)
	}
	if err := o.checkInstalledTarget(ctx, pin); err != nil {
		return err
	}
	result.UnverifiedReplacement = &original
	successor, err := o.Replace(ctx, original, pin.Target)
	if err != nil {
		return fmt.Errorf("replace provider consumer %q: %w", original.TaskName, err)
	}
	if !validProviderSuccessor(original, successor, pin.Target) ||
		(o.componentProjectRoot != "" && successor.ProjectRoot != original.ProjectRoot) {
		return fmt.Errorf("%w: invalid successor for %q", ErrProviderUpdateEvidence, original.TaskName)
	}
	ready, err := o.reportsTarget(ctx, successor, pin.Target)
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("%w: successor did not report the target version for %q", ErrProviderUpdateEvidence, original.TaskName)
	}
	if err := o.checkInstalledTarget(ctx, pin); err != nil {
		return err
	}
	cohort, err = o.observeUpdateCohort(ctx, pin.Installation)
	if err != nil {
		return err
	}
	verified, active, err := cohort.activeInstance(successor)
	if err != nil {
		return err
	}
	if !active || verified != successor {
		return fmt.Errorf("%w: successor changed while verifying %q", ErrProviderUpdateStale, original.TaskName)
	}
	result.Verified = append(result.Verified, successor)
	result.UnverifiedReplacement = nil
	return nil
}
