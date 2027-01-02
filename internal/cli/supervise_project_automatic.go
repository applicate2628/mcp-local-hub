package cli

import (
	"context"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

// routeAutomaticProject adapts the original Route's verified connection to a
// consumer. Both joins retain its exact Supervisor target.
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
	join := func(ctx context.Context, binding *api.ProjectOperationBinding) (api.AutomaticProjectTarget, func(context.Context) error, error) {
		return api.AcquireAutomaticRouteProject(ctx, launch, api.AutomaticProjectRequest{
			Project: in, Join: &target, Binding: binding,
		})
	}
	return lsp_routing.AutomaticProjectTarget{
		RegistrationID: target.RegistrationID,
		Port:           target.Port,
		JoinOperation: func(ctx context.Context) (func(context.Context) error, error) {
			_, release, err := join(ctx, nil)
			return release, err
		},
		JoinBoundOperation: func(ctx context.Context, binding api.ProjectOperationBinding) (api.ProjectOperationGrant, func(context.Context) error, error) {
			joined, release, err := join(ctx, &binding)
			if err != nil {
				return api.ProjectOperationGrant{}, release, err
			}
			return api.ProjectOperationGrant{Binding: binding, Reference: joined.OperationRef}, release, nil
		},
	}, release, nil
}
