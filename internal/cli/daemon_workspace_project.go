package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"mcp-local-hub/internal/api"
)

func takeWorkspaceProxyLaunch(registryOverride bool) (*api.ProjectProxyLaunchV1, error) {
	raw, supplied := os.LookupEnv(api.ProjectProxyLaunchEnv)
	if !supplied {
		return nil, nil
	}
	if err := os.Unsetenv(api.ProjectProxyLaunchEnv); err != nil {
		return nil, fmt.Errorf("remove automatic workspace proxy launch from the environment: %w", err)
	}
	if registryOverride {
		return nil, errors.New("automatic workspace proxy requires the Supervisor registry path")
	}
	launch, err := api.DecodeProjectProxyLaunch(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid automatic workspace proxy launch: %w", err)
	}
	return &launch, nil
}

func bindAutomaticWorkspaceProxy(ctx context.Context, launch api.ProjectProxyLaunchV1, workspace, language, backend string, port int,
	bind func(api.WorkspaceEntry, string, *api.ProjectProxyBootstrapV1) error) error {
	ctx, cancel := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	return api.BootstrapProjectProxy(ctx, launch, func(bootstrap api.ProjectProxyBootstrapV1) error {
		if bootstrap.Workspace != workspace || bootstrap.Language != language || bootstrap.Backend != backend || bootstrap.Port != port {
			return errors.New("automatic workspace proxy flags or manifest differ from the Supervisor binding")
		}
		registry, err := workspaceProxyBootstrapRegistry(launch.Supervisor.StateDir, bootstrap)
		if err != nil {
			return err
		}
		return registry.WithProjectProxyBind(ctx, bootstrap, func(row api.WorkspaceEntry) error {
			return bind(row, bootstrap.RegistryPath, &bootstrap)
		})
	})
}

// The local trust and intent readers must resolve the authenticated
// Supervisor's state directory. The authenticated bootstrap selects the registry.
func workspaceProxyBootstrapRegistry(stateDir string, bootstrap api.ProjectProxyBootstrapV1) (*api.Registry, error) {
	localStateDir, err := api.DaemonStateDirReadOnly()
	if err != nil {
		return nil, fmt.Errorf("resolve automatic workspace proxy state root: %w", err)
	}
	state, err := os.Stat(stateDir)
	if err != nil || !state.IsDir() {
		return nil, errors.New("automatic workspace proxy could not establish the Supervisor state root")
	}
	local, err := os.Stat(localStateDir)
	if err != nil || !local.IsDir() || !os.SameFile(state, local) {
		return nil, errors.New("automatic workspace proxy local state root differs from the Supervisor state root")
	}
	return api.NewRegistry(bootstrap.RegistryPath), nil
}
