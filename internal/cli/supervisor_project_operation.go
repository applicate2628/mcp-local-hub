package cli

import (
	"context"
	"crypto/rand"
	"errors"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

var errProjectOperationUnavailable = errors.New("automatic project operation is unavailable")

type projectOperationPhase uint8

const (
	projectOperationGranted projectOperationPhase = iota
	projectOperationRedeemed
	projectOperationSent
)

type projectOperationSource struct {
	consumer *projectDemandClaim
	ticket   *automaticCreatorTicket
}

// joinBoundAutomaticProject only attaches to an existing exact creator. Its
// proof deadline is independent of the operation connection's lifetime.
func (c *supervisorController) joinBoundAutomaticProject(ctx context.Context, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error, resolver *lsp_routing.WorkspaceResolver) (api.AutomaticProjectTarget, func(context.Context) error, error) {
	var target api.AutomaticProjectTarget
	if c == nil || c.ctx == nil || c.intentCache == nil || c.reapIntentReader == nil || ctx == nil || ctx.Done() == nil ||
		resolver == nil || currentRoute == nil || !peer.valid() || req.Join == nil || req.ExpectedRegistrationID != "" ||
		!req.Join.Valid() || req.Join.OperationRef != "" || (req.Binding != nil && !req.Binding.Valid()) {
		return target, nil, errProjectOperationUnavailable
	}
	checkCtx, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	if err := errors.Join(checkCtx.Err(), c.ctx.Err()); err != nil {
		return target, nil, err
	}
	if err := currentRoute(); err != nil {
		return target, nil, err
	}
	project := req.Project
	root, err := resolver.CheckProjectEnrollmentRoot(checkCtx, project.Directory, project.Selector, project.Language)
	if err != nil {
		return target, nil, err
	}
	demand := &c.projectDemand
	demand.mu.Lock()
	source := demand.automaticOperationSourceLocked(root, req, peer)
	demand.mu.Unlock()
	if source.ticket == nil {
		return target, nil, errProjectOperationUnavailable
	}
	ticket := source.ticket
	observed, err := c.observeAutomaticCreatorListener(checkCtx, ticket)
	if err != nil {
		return target, nil, err
	}
	if err := currentRoute(); err != nil {
		return target, nil, err
	}
	currentRoot, err := resolver.CheckProjectEnrollmentRoot(checkCtx, project.Directory, project.Selector, project.Language)
	if err != nil || currentRoot != root {
		return target, nil, errors.Join(errProjectOperationUnavailable, err)
	}
	if err := api.CheckProjectDemandTrust(root); err != nil {
		return target, nil, err
	}
	if err := c.recheckAutomaticProjectStop(ticket.descriptor.TaskName); err != nil {
		return target, nil, err
	}
	if err := c.checkAutomaticCreatorLive(ticket, observed); err != nil {
		return target, nil, err
	}
	if err := errors.Join(checkCtx.Err(), c.ctx.Err()); err != nil {
		return target, nil, err
	}
	claim, err := demand.addAutomaticOperation(ctx, root, req, peer, source, currentRoute)
	if err != nil {
		return target, nil, err
	}
	if req.Binding != nil {
		target = *req.Join
		target.OperationRef = claim.operationGrant.Reference
	}
	return target, c.projectDemandRelease(claim), nil
}

func (d *projectDemand) readyAutomaticTicketLocked(g *projectDemandGeneration, ticket *automaticCreatorTicket) bool {
	return g != nil && ticket != nil && g.owner == d && g.creator == ticket && ticket.activation != nil &&
		ticket.activation.generation == g && ticket.registry != nil && ticket.operation != nil &&
		d.byTask[g.key.taskName] == g && g.automatic != nil && g.creatorFence == nil && g.creatorReady &&
		g.phase == projectDemandReady && !g.exited && g.startErr == nil && g.child.Valid &&
		g.child.CanonicalTaskName == g.key.taskName && ticket.proxyRequired.Load() && ticket.proxyBound.Load()
}

func (d *projectDemand) automaticOperationSourceLocked(root string, req api.AutomaticProjectRequest, peer projectDemandPeer) projectOperationSource {
	task := canonicalSupervisorTaskName(api.LSPTaskNameForWorkspaceLanguage(api.WorkspaceKey(root), req.Project.Language))
	g := d.byTask[task]
	if g == nil || req.Join == nil || !d.readyAutomaticTicketLocked(g, g.creator) {
		return projectOperationSource{}
	}
	desc := g.automatic.descriptor
	target := req.Join
	if root != desc.Workspace || desc.ProjectDemandSelector != req.Project.Selector ||
		lspWorkspaceProxyArgValue(desc, "--language") != req.Project.Language ||
		desc.LSPRegistrationID != target.RegistrationID || desc.Port != target.Port {
		return projectOperationSource{}
	}
	consumer := g.findRouteConsumer(target.ConsumerRef)
	if consumer == nil || consumer.peer != peer || !consumer.connectionLive() {
		return projectOperationSource{}
	}
	return projectOperationSource{consumer: consumer, ticket: g.creator}
}

func (d *projectDemand) addAutomaticOperation(ctx context.Context, root string, req api.AutomaticProjectRequest, peer projectDemandPeer, source projectOperationSource, currentRoute func() error) (*projectDemandClaim, error) {
	if ctx == nil || ctx.Done() == nil || source.consumer == nil || source.ticket == nil || currentRoute == nil {
		return nil, errProjectOperationUnavailable
	}
	var grant api.ProjectOperationGrant
	if req.Binding != nil {
		grant = api.ProjectOperationGrant{Binding: *req.Binding, Reference: rand.Text()}
		if !grant.Valid() {
			return nil, errProjectOperationUnavailable
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.automaticOperationSourceLocked(root, req, peer) != source {
		return nil, errProjectOperationUnavailable
	}
	g := source.consumer.generation
	if grant.Reference != "" {
		for held := range g.operations {
			if held.operationGrant.Reference == grant.Reference {
				return nil, errProjectOperationUnavailable
			}
		}
	}
	claim := g.addClaim(ctx, projectDemandOperation, currentRoute)
	claim.peer, claim.connectionDone, claim.operationGrant = peer, ctx.Done(), grant
	return claim, nil
}

func (c *projectDemandClaim) connectionLive() bool {
	if c.connectionDone == nil {
		return false
	}
	select {
	case <-c.connectionDone:
		return false
	default:
		return true
	}
}

func (d *projectDemand) operationGenerationLocked(ticket *automaticCreatorTicket) *projectDemandGeneration {
	if ticket == nil || ticket.activation == nil {
		return nil
	}
	g := ticket.activation.generation
	if !d.readyAutomaticTicketLocked(g, ticket) {
		return nil
	}
	return g
}

type projectOperationStage uint8

const (
	projectOperationRedeem projectOperationStage = iota
	projectOperationCheckCreate
	projectOperationAdmitSend
)

func (claim *projectDemandClaim) matchesOperation(grant api.ProjectOperationGrant, stage projectOperationStage) bool {
	if !claim.connectionLive() {
		return false
	}
	switch stage {
	case projectOperationRedeem:
		return claim.operationPhase == projectOperationGranted && claim.operationGrant == grant
	case projectOperationCheckCreate:
		return claim.operationPhase == projectOperationRedeemed
	case projectOperationAdmitSend:
		return claim.operationPhase == projectOperationRedeemed && claim.operationGrant == grant
	default:
		return false
	}
}

// A shared create can use any live redeemed operation. A stale Route or an
// EOF on one candidate cannot invalidate another caller's claim.
func (d *projectDemand) selectProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, grant api.ProjectOperationGrant, stage projectOperationStage, finish func(*projectDemandClaim) error) error {
	if ctx == nil || ctx.Err() != nil || (stage != projectOperationCheckCreate && !grant.Valid()) {
		return errProjectOperationUnavailable
	}
	checked := make(map[*projectDemandClaim]struct{})
	err := errProjectOperationUnavailable
	for ctx.Err() == nil {
		d.mu.Lock()
		var candidates []*projectDemandClaim
		if g := d.operationGenerationLocked(ticket); g != nil {
			for claim := range g.operations {
				if _, seen := checked[claim]; !seen && claim.currentRoute != nil && claim.matchesOperation(grant, stage) {
					candidates = append(candidates, claim)
				}
			}
		}
		d.mu.Unlock()
		if len(candidates) == 0 {
			return err
		}
		for _, claim := range candidates {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			checked[claim] = struct{}{}
			// Route proof can acquire the same creator mutex as final admission.
			if err = claim.currentRoute(); err != nil {
				continue
			}
			if err = finish(claim); err == nil {
				return nil
			}
		}
		// Another caller may redeem while the previous Route proof runs.
	}
	return ctx.Err()
}

func (d *projectDemand) finishProjectOperationLocked(ctx context.Context, ticket *automaticCreatorTicket, grant api.ProjectOperationGrant, stage projectOperationStage, claim *projectDemandClaim) error {
	g := d.operationGenerationLocked(ticket)
	if g == nil || ctx.Err() != nil {
		return errProjectOperationUnavailable
	}
	if _, held := g.operations[claim]; !held || !claim.matchesOperation(grant, stage) {
		return errProjectOperationUnavailable
	}
	switch stage {
	case projectOperationRedeem:
		claim.operationPhase = projectOperationRedeemed
	case projectOperationAdmitSend:
		claim.operationPhase = projectOperationSent
	}
	return nil
}

func (c *supervisorController) redeemProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, observed DaemonRuntimeEntry, grant api.ProjectOperationGrant) error {
	return c.useProjectOperation(ctx, ticket, observed, grant, projectOperationRedeem)
}

func (c *supervisorController) checkProjectOperationCreate(ctx context.Context, ticket *automaticCreatorTicket, observed DaemonRuntimeEntry) error {
	return c.useProjectOperation(ctx, ticket, observed, api.ProjectOperationGrant{}, projectOperationCheckCreate)
}

func (c *supervisorController) admitProjectOperationSend(ctx context.Context, ticket *automaticCreatorTicket, observed DaemonRuntimeEntry, grant api.ProjectOperationGrant) error {
	return c.useProjectOperation(ctx, ticket, observed, grant, projectOperationAdmitSend)
}

func (c *supervisorController) useProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, observed DaemonRuntimeEntry, grant api.ProjectOperationGrant, stage projectOperationStage) error {
	if c == nil || c.ctx == nil || c.tracker == nil || ticket == nil || ticket.creators == nil || ticket.creators != c.daemonCreators {
		return errProjectOperationUnavailable
	}
	d := &c.projectDemand
	return d.selectProjectOperation(ctx, ticket, grant, stage, func(claim *projectDemandClaim) error {
		return c.finishProjectOperation(ctx, ticket, observed, grant, stage, claim)
	})
}

// Creator terminal selection and tracker changes must serialize with the
// demand transition. Native and Route probes have already completed.
func (c *supervisorController) finishProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, observed DaemonRuntimeEntry, grant api.ProjectOperationGrant, stage projectOperationStage, claim *projectDemandClaim) error {
	creator := ticket.creators
	creator.mu.Lock()
	defer creator.mu.Unlock()
	if !ticket.liveOperationLocked(observed) {
		return errProjectOperationUnavailable
	}
	d := &c.projectDemand
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.operationGenerationLocked(ticket)
	if g == nil || c.ctx.Err() != nil || !matchesProjectDemandChild(observed, g.child) || c.stopBatchSMState(g.key.taskName) != api.StRunning {
		return errProjectOperationUnavailable
	}
	tracker := c.tracker
	if !tracker.mu.TryRLock() {
		return errProjectOperationUnavailable
	}
	defer tracker.mu.RUnlock()
	current, detail := tracker.reconcileTargetReadinessLocked(g.key.taskName, observed)
	if detail != "" || current.OrphanPID != 0 {
		return errProjectOperationUnavailable
	}
	peer := claim.peer
	if !peer.valid() {
		return errAggregatePeerChanged
	}
	route, tracked := tracker.entries[api.BuiltinRouteTaskName]
	generation, err := creator.currentRouteAggregateGenerationLocked(peer.original, peer.pid, peer.original.startedAt, route, tracked)
	if err != nil || generation != peer.generation || !creator.liveOriginalOperationLocked(peer.original, route) {
		return errAggregatePeerChanged
	}
	if _, detail := tracker.reconcileTargetReadinessLocked(api.BuiltinRouteTaskName, route); detail != "" || route.OrphanPID != 0 {
		return errAggregatePeerChanged
	}
	return d.finishProjectOperationLocked(ctx, ticket, grant, stage, claim)
}
