package cli

import (
	"context"
	"errors"

	"mcp-local-hub/internal/api"
)

type automaticProjectLookup func(context.Context, api.ProjectDemandEnrollment) (api.WorkspaceEntry, error)

// acquireReadyAutomaticProject attaches to a prepared runtime. An Open may
// learn the current registration; a Join must present the consumer's target.
func (c *supervisorController) acquireReadyAutomaticProject(ctx context.Context, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error, lookup automaticProjectLookup) (api.AutomaticProjectTarget, func(context.Context) error, error) {
	var target api.AutomaticProjectTarget
	if ctx == nil || c == nil || c.eventLoop == nil || c.tracker == nil || c.reapIntentReader == nil || lookup == nil {
		return target, nil, errors.New("automatic project admission unavailable")
	}
	if currentRoute == nil {
		return target, nil, errAggregatePeerChanged
	}
	project := req.Project
	if project.Directory == "" || project.Selector == "" || project.Language == "" {
		return target, nil, errors.New("automatic project locator is incomplete")
	}
	registration, port, ref := req.ExpectedRegistrationID, 0, ""
	if req.Join != nil {
		join := *req.Join
		if req.ExpectedRegistrationID != "" || !join.Valid() {
			return target, nil, errors.New("automatic project operation requires its exact consumer target")
		}
		registration, port, ref = join.RegistrationID, join.Port, join.ConsumerRef
	}
	if err := currentRoute(); err != nil {
		return target, nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	resolve := func(ctx context.Context) (api.WorkspaceEntry, error) {
		row, err := lookup(ctx, project)
		if err == nil && (row.ProjectSelector != project.Selector || row.Language != project.Language ||
			(registration != "" && row.LSPRegistrationID != registration) || (port != 0 && row.Port != port)) {
			err = errors.New("automatic project locator or registration changed")
		}
		return row, err
	}
	row, err := resolve(checkCtx)
	if err != nil {
		return target, nil, err
	}
	descriptor, err := c.observeProjectDemandDescriptor(checkCtx, row)
	if err != nil {
		return target, nil, err
	}
	key, ok := projectDemandKeyFor(descriptor)
	if !ok {
		return target, nil, errors.New("automatic project descriptor lacks exact launch identity")
	}
	// The source connection owns the consumer. A deadline for local proof
	// must never become the connection's lifetime in the demand ledger.
	claim, consumerRef, err := c.projectDemand.acquireReadyProject(ctx, key, peer, ref, currentRoute)
	if err != nil {
		return target, nil, err
	}
	release := c.projectDemandRelease(claim)
	pinned := func(ctx context.Context) (api.WorkspaceEntry, error) {
		current, err := resolve(ctx)
		if err == nil && (current.Port != row.Port || !current.RegisteredAt.Equal(row.RegisteredAt)) {
			err = errors.New("automatic project registration changed during readiness")
		}
		return current, err
	}
	err = c.confirmBoundProject(checkCtx, pinned, *descriptor, claim.generation, nil)
	if err == nil {
		// Read the real locator again after the FIFO wait. Route ownership
		// and persisted trust/stop state can change while the reply is queued.
		_, current, lookupErr := c.observeProjectDemandBinding(checkCtx, row.LSPRegistrationID, pinned)
		err = lookupErr
		if err == nil && !api.SameLSPReallocationDescriptor(*descriptor, *current) {
			err = errors.New("automatic project descriptor changed after readiness")
		}
	}
	if err == nil {
		_, err = c.observeBoundProjectRuntime(claim.generation)
	}
	if err == nil {
		err = errors.Join(currentRoute(), checkCtx.Err())
	}
	if err == nil && ref == "" {
		if consumerRef == "" {
			err = errors.New("automatic project consumer reference unavailable")
		} else {
			target = api.AutomaticProjectTarget{RegistrationID: row.LSPRegistrationID, Port: row.Port, ConsumerRef: consumerRef}
		}
	}
	if err != nil {
		return api.AutomaticProjectTarget{}, nil, errors.Join(err, release(ctx))
	}
	return target, release, nil
}
