// Package install composes application install commands with their production
// post-commit discovery owner.
package install

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/daemon_env_overlay"
)

// ServerOptions binds a single install and its post-commit binary discovery.
func ServerOptions(name, expectedHash string, guiPort int) api.InstallOpts {
	return api.InstallOpts{
		Server:               name,
		ExpectedManifestHash: expectedHash,
		GUIPort:              guiPort,
		SeedOverlay:          daemon_env_overlay.SeedInstalledOverlay,
	}
}

// Server runs an install through the retained API and its readiness coordinator.
func Server(ctx context.Context, a *api.API, opts api.InstallOpts) (api.CommandSettlementV1, error) {
	return api.NewCommandCoordinator(a).Install(ctx, opts)
}

// ServerWithAttempt runs a keyed install through the retained command owner.
func ServerWithAttempt(ctx context.Context, a *api.API, opts api.InstallOpts, request *api.InstallAttemptRequest) (api.CommandSettlementV1, api.InstallAttemptState, *api.InstallAttemptReceipt, error) {
	return api.NewCommandCoordinator(a).InstallWithAttempt(ctx, opts, request)
}

// VerifiedAttemptFinalizationError preserves the verified readiness observation
// when the attempt owner fails to finalize. The underlying error stays private.
func VerifiedAttemptFinalizationError(settlement api.CommandSettlementV1, err error) error {
	if err == nil || !settlement.Snapshot.Settled {
		return nil
	}
	switch settlement.CommitState {
	case "settled", api.CommandCommitStateCommittedUnverified:
		return errors.New("Installation and readiness were verified, but the attempt could not be finalized. Read the install attempt status before taking further action.")
	default:
		return nil
	}
}

// Marketplace is the production entry point for both graphical and headless
// Marketplace installs. A qualified host can supply its component owner for
// this invocation. Without one, provider installs that require the gate remain pending.
func Marketplace(ctx context.Context, a *api.API, req api.MarketplaceInstallRequest, hooks api.MarketplaceInstallHooks,
	providerHosts ...MarketplaceProviderComponentHost,
) (api.MarketplaceInstallResult, error) {
	if len(providerHosts) > 1 {
		return api.MarketplaceInstallResult{}, ErrProviderUpdateEvidence
	}
	// Only the application-owned gate can consume the provider observation here.
	hooks.ProviderComponents = nil
	if len(providerHosts) == 1 && providerHosts[0] != nil {
		hooks.ProviderComponents = providerHosts[0].check
	}
	return marketplace(ctx, a, req, hooks, Server)
}

// MarketplaceWithProjectSelection handles the connected-project selector at
// the application boundary shared by the CLI and the Marketplace POST.
func MarketplaceWithProjectSelection(ctx context.Context, a *api.API, req api.MarketplaceInstallRequest, hooks api.MarketplaceInstallHooks, connectedProjects bool) (api.MarketplaceInstallResult, *MarketplaceConnectedProjectsResult, error) {
	trailHub := strings.TrimSpace(req.ID) == "trail" && strings.TrimSpace(req.Mode) == "hub"
	if connectedProjects && (!trailHub || req.ProjectSourceRoot != "") {
		cause := errors.New("connected projects requires Trail hub mode and cannot be combined with a project root")
		return api.MarketplaceInstallResult{}, nil, &api.MarketplaceInstallError{Kind: api.MarketplaceInvalid, Cause: cause}
	}
	if connectedProjects || (trailHub && filepath.IsAbs(req.ProjectSourceRoot)) {
		actionCtx, cancel, err := api.ResolveCodexSharedStdioActionContext(ctx, nil)
		if err != nil {
			return api.MarketplaceInstallResult{}, nil, &api.MarketplaceInstallError{Kind: api.MarketplaceInvalid, Cause: err}
		}
		defer cancel()
		var releases api.ConnectedTrailPackageSession
		report, err := settleMarketplaceTrailSelection(actionCtx, req.ProjectSourceRoot, connectedTrailOperations{
			discover: a.ConnectedTrailProjects,
			verify:   a.VerifyConnectedTrailProject,
			owner: func(ctx context.Context, root string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
				return installedTrailProjectOwner(ctx, a, &releases, root)
			},
		})
		if report != nil || err != nil {
			return api.MarketplaceInstallResult{Mode: "hub", Name: "trail"}, report, err
		}
	}
	result, err := Marketplace(ctx, a, req, hooks)
	return result, nil, err
}

func marketplace(ctx context.Context, a *api.API, req api.MarketplaceInstallRequest, hooks api.MarketplaceInstallHooks,
	run func(context.Context, *api.API, api.InstallOpts) (api.CommandSettlementV1, error),
) (api.MarketplaceInstallResult, error) {
	if hooks.Install == nil {
		hooks.Install = func(ctx context.Context, name, hash string, guiPort int) (api.CommandSettlementV1, error) {
			return run(ctx, a, ServerOptions(name, hash, guiPort))
		}
	}
	return a.InstallMarketplace(ctx, req, hooks)
}
