package cli

import (
	"context"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

// routeAutomaticProject adapts the original Route's verified connection to a
// prepared-only consumer. JoinOperation retains its exact Supervisor target.
func routeAutomaticProject(ctx context.Context, in api.ProjectDemandEnrollment, expected string) (lsp_routing.AutomaticProjectTarget, func(context.Context) error, error) {
	launch, err := routeProjectDemandLaunch()
	if err != nil {
		return lsp_routing.AutomaticProjectTarget{}, nil, err
	}
	target, release, err := api.AcquireAutomaticRouteProject(ctx, launch, api.AutomaticProjectRequest{
		Project: in, ExpectedRegistrationID: expected,
	})
	if err != nil {
		return lsp_routing.AutomaticProjectTarget{}, release, err
	}
	return lsp_routing.AutomaticProjectTarget{
		RegistrationID: target.RegistrationID,
		Port:           target.Port,
		JoinOperation: func(ctx context.Context) (func(context.Context) error, error) {
			_, release, err := api.AcquireAutomaticRouteProject(ctx, launch, api.AutomaticProjectRequest{
				Project: in, Join: &target,
			})
			return release, err
		},
	}, release, nil
}
