package install

import (
	"context"
	"errors"
	"slices"
	"strings"

	"mcp-local-hub/internal/api"
)

// MarketplaceConnectedProjectsResult contains only public dispositions. In a
// partial discovery the project list covers the roots positively identified.
type MarketplaceConnectedProjectsResult struct {
	DiscoveryComplete bool                       `json:"discovery_complete"`
	Projects          []MarketplaceProjectResult `json:"projects"`
	Guidance          string                     `json:"guidance,omitempty"`
}

type MarketplaceProjectResult struct {
	ProjectID                string `json:"project_id"`
	Status                   string `json:"status"`
	WiringVerified           bool   `json:"wiring_verified"`
	HookRegistrationVerified bool   `json:"hook_registration_verified"`
	DispatchObserved         bool   `json:"dispatch_observed"`
}

type connectedTrailOperations struct {
	discover func(context.Context) ([]string, error)
	verify   func(context.Context, string) error
	owner    func(context.Context, string) (ProviderUpdateOwner, ProviderUpdatePackage, error)
}

type connectedTrailCohort struct {
	packagePin *ProviderUpdatePackage
}

type marketplaceConnectedProjectsError struct{ cause error }

func (*marketplaceConnectedProjectsError) Error() string {
	return "Trail setup could not be verified for all selected connected projects."
}

func (e *marketplaceConnectedProjectsError) Unwrap() error { return e.cause }

// An explicit root stays scoped to that root. Only verified absence of a
// connection delegates the action to ordinary Marketplace installation.
func settleMarketplaceTrailSelection(ctx context.Context, selectedRoot string, ops connectedTrailOperations) (*MarketplaceConnectedProjectsResult, error) {
	var roots []string
	var unverifiedRoot string
	var discoveryErr error
	if selectedRoot == "" {
		roots, discoveryErr = ops.discover(ctx)
	} else if discoveryErr = ctx.Err(); discoveryErr == nil {
		canonical, err := api.CanonicalWorkspacePath(selectedRoot)
		if err == nil {
			err = ops.verify(ctx, canonical)
			if contextErr := ctx.Err(); contextErr != nil {
				err = errors.Join(err, contextErr)
			}
			switch err {
			case nil:
				roots = []string{canonical}
			case api.ErrNoConnectedTrailProject:
				return nil, nil
			default:
				unverifiedRoot = canonical
			}
		}
		discoveryErr = err
	}
	report := &MarketplaceConnectedProjectsResult{
		DiscoveryComplete: discoveryErr == nil,
		Projects:          make([]MarketplaceProjectResult, 0, len(roots)),
	}
	if unverifiedRoot != "" {
		report.Projects = append(report.Projects, MarketplaceProjectResult{
			ProjectID: api.WorkspaceKey(unverifiedRoot),
			Status:    "connection_unverified",
		})
	}
	var failures []error
	if discoveryErr != nil {
		failures = append(failures, discoveryErr)
	}
	var cohort connectedTrailCohort
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		if seen[root] {
			continue
		}
		seen[root] = true
		project, err := cohort.settleProject(ctx, root, ops)
		project.ProjectID = api.WorkspaceKey(root)
		report.Projects = append(report.Projects, project)
		if err != nil {
			failures = append(failures, err)
		}
	}
	if err := errors.Join(failures...); err != nil {
		var guidance []string
		if errors.Is(err, ErrTrailCodexHookTrustPending) {
			guidance = append(guidance, "Open /hooks in Codex for the affected project. Review and trust the expected Trail registrations, then rerun setup.")
		}
		if errors.Is(err, errTrailProjectWriterUnverified) {
			guidance = append(guidance, "Setup for projects with missing Trail wiring is on hold until the exact write targets and exclusive access can be verified.")
		}
		report.Guidance = strings.Join(guidance, " ")
		return report, &marketplaceConnectedProjectsError{cause: err}
	}
	return report, nil
}

func (c *connectedTrailCohort) settleProject(ctx context.Context, root string, ops connectedTrailOperations) (MarketplaceProjectResult, error) {
	if err := ctx.Err(); err != nil {
		return MarketplaceProjectResult{Status: "not_attempted"}, err
	}
	if err := ops.verify(ctx, root); err != nil {
		return MarketplaceProjectResult{Status: "connection_unverified"}, err
	}
	owner, pin, err := ops.owner(ctx, root)
	if err != nil {
		return MarketplaceProjectResult{Status: "wiring_unverified"}, err
	}
	if owner.componentProjectRoot != root || owner.ObservePackage == nil ||
		!slices.Contains(owner.RequiredComponents, TrailProjectWiringComponent) {
		return MarketplaceProjectResult{Status: "wiring_unverified"}, ErrProviderUpdateEvidence
	}
	if c.packagePin != nil && *c.packagePin != pin {
		return MarketplaceProjectResult{Status: "package_unverified"}, ErrProviderUpdateStale
	}
	observe := owner.observeUpdatePackage
	var packageErr error
	owner.ObservePackage = func(ctx context.Context) (ProviderUpdatePackage, error) {
		current, err := observe(ctx)
		if err == nil && (current != pin || current.Current != pin.Target) {
			err = ErrProviderUpdateStale
		}
		if err != nil {
			packageErr = err
			return ProviderUpdatePackage{}, err
		}
		if c.packagePin == nil {
			c.packagePin = &pin
		}
		return current, nil
	}
	_, err = owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	switch {
	case err == nil:
		return verifyConnectedProjectHookRegistration(ctx, owner.verifyConnectedHooks)
	case errors.Is(err, ErrTrailProjectWiringPending):
		return MarketplaceProjectResult{Status: "wiring_pending"}, err
	case packageErr != nil:
		return MarketplaceProjectResult{Status: "package_unverified"}, err
	default:
		return MarketplaceProjectResult{Status: "wiring_unverified"}, err
	}
}

func verifyConnectedProjectHookRegistration(ctx context.Context, verify func(context.Context) error) (MarketplaceProjectResult, error) {
	result := MarketplaceProjectResult{Status: "hooks_unverified", WiringVerified: true}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if verify == nil {
		return result, ErrTrailCodexHookUnverified
	}
	if err := errors.Join(verify(ctx), ctx.Err()); err != nil {
		if errors.Is(err, ErrTrailCodexHookTrustPending) {
			result.Status = "trust_pending"
		}
		return result, err
	}
	result.Status = "configured"
	result.HookRegistrationVerified = true
	return result, nil
}
