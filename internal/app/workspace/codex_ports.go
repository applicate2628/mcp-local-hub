package workspace

import (
	"context"
	"errors"
	"fmt"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
)

// PlanCodexEndpoints preserves the profile adapter's explicit port overrides
// and configured fallback. A profile may describe endpoints before startup.
func (r *Reader) PlanCodexEndpoints(ctx context.Context, query Query, routePort, buildPort int) (Endpoints, error) {
	return r.resolve(ctx, query, query.Languages, func(ctx context.Context) (endpointPorts, error) {
		return r.codexPorts(ctx, routePort, buildPort)
	})
}

func (r *Reader) codexPorts(ctx context.Context, routePort, buildPort int) (endpointPorts, error) {
	if routePort != 0 && buildPort != 0 {
		return endpointPorts{route: routePort, build: buildPort}, nil
	}
	var buildDaemon *config.DaemonSpec
	if buildPort == 0 {
		manifest, err := r.manifest(buildServer)
		if err != nil {
			return endpointPorts{}, err
		}
		var daemonName string
		for _, binding := range manifest.ClientBindings {
			if binding.Client != "codex-cli" {
				continue
			}
			if daemonName != "" || binding.Daemon == "" {
				return endpointPorts{}, errors.New("mcp-cbuild manifest has an invalid or ambiguous Codex client binding")
			}
			daemonName = binding.Daemon
		}
		for i := range manifest.Daemons {
			daemon := &manifest.Daemons[i]
			if daemon.Name != daemonName || daemonName == "" {
				continue
			}
			if buildDaemon != nil || !ValidPort(daemon.Port) {
				return endpointPorts{}, errors.New("mcp-cbuild manifest has an invalid or ambiguous Codex daemon port")
			}
			buildDaemon = daemon
		}
		if buildDaemon == nil {
			return endpointPorts{}, errors.New("mcp-cbuild manifest is missing a daemon bound to Codex")
		}
	}
	rows, err := r.status(ctx)
	if err != nil && !errors.Is(err, api.ErrSupervisorIPCUnavailable) && !errors.Is(err, api.ErrSupervisorDown) {
		return endpointPorts{}, fmt.Errorf("observe active Hub endpoints: %w", err)
	}
	if routePort == 0 {
		routePort, err = codexActivePort(rows, api.BuiltinRouteServer, api.BuiltinRouteDaemonName)
		if err != nil {
			return endpointPorts{}, err
		}
		if routePort == 0 {
			routePort, err = r.hub.ResolveMCPFrontPort()
			if err != nil {
				return endpointPorts{}, err
			}
		}
	}
	if buildDaemon != nil {
		buildPort, err = codexActivePort(rows, buildServer, buildDaemon.Name)
		if err != nil {
			return endpointPorts{}, err
		}
		if buildPort == 0 {
			buildPort = buildDaemon.Port
		}
	}
	return endpointPorts{route: routePort, build: buildPort}, nil
}

func codexActivePort(rows []api.DaemonStatus, server, daemon string) (int, error) {
	var port int
	for _, row := range rows {
		if row.Server != server || row.Daemon != daemon || row.IsMaintenance || row.Workspace != "" ||
			(row.State != "Running" && row.State != "Ready") {
			continue
		}
		if port != 0 || !ValidPort(row.Port) {
			return 0, fmt.Errorf("invalid or ambiguous active port for %s/%s", server, daemon)
		}
		port = row.Port
	}
	return port, nil
}
