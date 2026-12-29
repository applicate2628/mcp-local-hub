// Package install composes application install commands with their production
// post-commit discovery owner.
package install

import (
	"context"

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

// Marketplace is the production entry point for both graphical and headless
// Marketplace installs.
func Marketplace(ctx context.Context, a *api.API, req api.MarketplaceInstallRequest, hooks api.MarketplaceInstallHooks) (api.MarketplaceInstallResult, error) {
	return marketplace(ctx, a, req, hooks, Server)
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
