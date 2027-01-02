package cli

import (
	"context"
	"errors"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

// projectEnrollmentRuntime is supplied only by a composition that establishes
// exclusive Supervisor ownership, strict Job custody and downgrade safety.
// Its verify callback must recheck that owner without taking registry or trust
// locks or making a nested Supervisor IPC request.
type projectEnrollmentRuntime struct {
	executable string
	resolver   *lsp_routing.WorkspaceResolver
	verify     func(context.Context) error
}

func (r *projectEnrollmentRuntime) acquire(ctx context.Context, in api.ProjectDemandEnrollment, ctrl *supervisorController, check func(context.Context) error, currentRoute func() error) (func(context.Context) error, error) {
	if r == nil || r.resolver == nil || r.executable == "" || r.verify == nil {
		return nil, errors.New("project enrollment unavailable")
	}
	// Bound the server work even if the admitted Route never disconnects.
	// Use the same startup and control budgets as its enrollment client.
	descriptor := api.BuildSupervisorDaemonForLSP(api.WorkspaceEntry{Language: in.Language}, "")
	startup := time.Duration(api.EffectiveStartupBindDeadlineSeconds(descriptor)) * time.Second
	open, cancel := context.WithTimeout(ctx, startup+api.SupervisorAggregateStatusTimeout)
	defer cancel()

	root, err := r.resolver.CheckProjectEnrollmentRoot(open, in.Directory, in.Selector, in.Language)
	if err != nil {
		return nil, err
	}
	return api.EnrollProjectDemand(open, root, in.Selector, in.Language, api.ProjectEnrollmentOwner{
		Executable: r.executable,
		Verify: func(ctx context.Context) error {
			return r.verifyProject(ctx, in, check)
		},
		Activate: func(ctx context.Context, row api.WorkspaceEntry, descriptor api.SupervisorDaemon, lookup func(context.Context) (api.WorkspaceEntry, error)) (func(context.Context) error, error) {
			return ctrl.activateEnrolledProject(ctx, row, descriptor, lookup, func() error {
				if err := currentRoute(); err != nil {
					return errors.Join(api.ErrSupervisorControlGenerationChanged, err)
				}
				return nil
			})
		},
	})
}

func (r *projectEnrollmentRuntime) verifyProject(ctx context.Context, in api.ProjectDemandEnrollment, check func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ownerErr := r.verify(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if ownerErr != nil {
		return errors.Join(api.ErrSupervisorControlGenerationChanged, ownerErr)
	}
	peerErr := check(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if peerErr != nil {
		return errors.Join(api.ErrSupervisorControlGenerationChanged, peerErr)
	}
	// Re-resolve from the requesting directory while the writer still owns its
	// locks. A nearer marker or registration can supersede the original root.
	_, err := r.resolver.CheckProjectEnrollmentRoot(ctx, in.Directory, in.Selector, in.Language)
	return err
}
