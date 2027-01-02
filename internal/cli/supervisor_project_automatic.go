package cli

import (
	"context"
	"errors"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

type automaticProjectLookup func(context.Context, api.ProjectDemandEnrollment) (api.WorkspaceEntry, error)

func (c *supervisorController) openAutomaticProject(ctx context.Context, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error, registry *api.Registry, resolver *lsp_routing.WorkspaceResolver, command string, start func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error) (api.AutomaticProjectTarget, func(context.Context) error, error) {
	if req.Binding != nil {
		return api.AutomaticProjectTarget{}, nil, errProjectOperationUnavailable
	}
	claim, err := c.openReservedAutomaticProject(ctx, req, peer, currentRoute, registry, resolver, command, start)
	if err != nil {
		return api.AutomaticProjectTarget{}, nil, err
	}
	descriptor := claim.generation.automatic.descriptor
	target := api.AutomaticProjectTarget{RegistrationID: descriptor.LSPRegistrationID, Port: descriptor.Port, ConsumerRef: claim.consumerRef}
	release := c.projectDemandRelease(claim)
	if !target.Valid() {
		return api.AutomaticProjectTarget{}, nil, errors.Join(errors.New("automatic project consumer target unavailable"), release(ctx))
	}
	return target, release, nil
}

// openReservedAutomaticProject hands the exact reservation to demand while
// the project-language lease is held. Controller startup runs outside it and
// continues for surviving claimants if the initial connection closes.
func (c *supervisorController) openReservedAutomaticProject(ctx context.Context, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error, registry *api.Registry, resolver *lsp_routing.WorkspaceResolver, command string, start func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error) (*projectDemandClaim, error) {
	if req.Join != nil {
		return nil, errors.New("automatic project Join cannot reserve a launch")
	}
	if c == nil || c.ctx == nil || c.intentCache == nil || c.reapIntentReader == nil ||
		ctx == nil || ctx.Done() == nil || registry == nil || resolver == nil || command == "" || start == nil {
		return nil, errors.New("automatic project reservation admission unavailable")
	}
	if peer.original == nil || peer.generation <= 0 || peer.pid <= 0 || currentRoute == nil {
		return nil, errAggregatePeerChanged
	}
	project := req.Project
	if project.Directory == "" || project.Selector == "" || project.Language == "" {
		return nil, errors.New("automatic project locator is incomplete")
	}
	if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
		return nil, err
	}
	if err := currentRoute(); err != nil {
		return nil, err
	}
	reserveCtx, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	root, err := resolver.CheckProjectEnrollmentRoot(reserveCtx, project.Directory, project.Selector, project.Language)
	if err != nil {
		return nil, err
	}
	task := api.LSPTaskNameForWorkspaceLanguage(api.WorkspaceKey(root), project.Language)
	qualify := func(ctx context.Context) error {
		current, err := resolver.CheckProjectEnrollmentRoot(ctx, project.Directory, project.Selector, project.Language)
		if err != nil {
			return err
		}
		if current != root {
			return errors.New("automatic project locator has changed its project root")
		}
		if err := errors.Join(api.CheckProjectDemandTrust(root), ctx.Err(), c.ctx.Err()); err != nil {
			return err
		}
		if err := c.recheckAutomaticProjectStop(task); err != nil {
			return err
		}
		return errors.Join(ctx.Err(), c.ctx.Err())
	}
	persisted, err := c.readAutomaticProjectStopIntent()
	if err != nil {
		return nil, err
	}
	if err := c.checkAutomaticProjectStop(task, persisted); err != nil {
		return nil, err
	}
	var reservation api.ProjectDemandReservation
	var descriptor api.SupervisorDaemon
	var claim *projectDemandClaim
	var activation *projectDemandActivation
	var rejectedFresh bool
	err = registry.WithProjectDemandReservation(reserveCtx, root, project.Selector, project.Language, req.ExpectedRegistrationID,
		func(candidate api.ProjectDemandReservation, newlyReserved bool) error {
			reservation = candidate
			var attachErr error
			descriptor, attachErr = candidate.Descriptor(command)
			if attachErr == nil {
				attachErr = errors.Join(reserveCtx.Err(), c.ctx.Err(), c.checkAutomaticProjectStop(descriptor.TaskName, persisted))
			}
			if attachErr == nil {
				claim, activation, attachErr = c.projectDemand.attachAutomaticConsumer(ctx, candidate, descriptor, newlyReserved, peer, currentRoute, qualify)
			}
			rejectedFresh = newlyReserved && attachErr != nil && claim == nil && activation == nil
			return attachErr
		})
	cancel()
	if err != nil {
		if rejectedFresh && !automaticProjectReleaseUnconfirmed(err) {
			err = errors.Join(err, abandonAutomaticProjectReservation(ctx, registry, reservation))
		}
		if activation != nil {
			err = c.settleUnusedAutomaticProjectStart(ctx, registry, reservation, activation, err)
		}
		if claim != nil {
			err = errors.Join(err, c.projectDemandRelease(claim)(ctx))
		}
		return nil, err
	}
	if claim == nil {
		return nil, errors.New("automatic project reservation did not acquire a demand claim")
	}
	if activation != nil && !c.projectDemandWorkers.start(func() {
		startCtx, stop := context.WithTimeout(c.ctx, supervisorStartupBindDeadline(descriptor))
		defer stop()
		qualified := c.projectDemand.currentQualifiedOpening(startCtx, activation.generation)
		err := errors.Join(startCtx.Err(), c.ctx.Err())
		if err == nil && !qualified {
			// A failed qualification may be an operator stop rather than a
			// changed peer. Keep the stop cause visible on this refusal path.
			err = c.recheckAutomaticProjectStop(descriptor.TaskName)
			if err == nil {
				err = errors.Join(startCtx.Err(), c.ctx.Err(), errAggregatePeerChanged)
			}
		}
		if err != nil {
			c.settleUnusedAutomaticProjectStart(startCtx, registry, reservation, activation, err)
			return
		}
		invoked := false
		err = registry.StartProjectDemandReservation(startCtx, reservation, func() error {
			invoked = true
			return start(startCtx, reservation, descriptor, activation)
		})
		if !invoked {
			if err == nil {
				err = errors.New("automatic project reservation did not invoke its launch")
			}
			c.settleUnusedAutomaticProjectStart(startCtx, registry, reservation, activation, err)
			return
		}
		if err == nil {
			c.projectDemand.mu.Lock()
			hasCreator := activation.generation.creator != nil
			c.projectDemand.mu.Unlock()
			if hasCreator {
				// The real worker returned only after the FIFO completed
				// readiness for this exact creator. The controlled no-
				// creator startup seam still uses the completion below.
				return
			}
		}
		// Failed handoff gives no process-creation proof. Retain the
		// attempt unless the creator directly reports exact settlement
		// before its starter was entered.
		unused, _ := err.(*automaticCreatorNeverCreated)
		settled := unused != nil && unused.activation == activation && unused.reservation.SameAttempt(reservation)
		err = errors.Join(err, startCtx.Err())
		c.completeBoundProject(activation, err, err != nil && !settled)
	}) {
		c.settleUnusedAutomaticProjectStart(ctx, registry, reservation, activation, context.Canceled)
	}
	if err = claim.wait(ctx); err == nil {
		err = c.confirmOpenAutomaticProject(ctx, claim, currentRoute, qualify)
	}
	if err == nil {
		err = errors.Join(ctx.Err(), c.ctx.Err())
	}
	if err != nil {
		return nil, errors.Join(err, c.projectDemandRelease(claim)(ctx))
	}
	return claim, nil
}

func (c *supervisorController) confirmOpenAutomaticProject(ctx context.Context, claim *projectDemandClaim, currentRoute func() error, qualify func(context.Context) error) error {
	demand := &c.projectDemand
	generation := claim.generation
	demand.mu.Lock()
	ticket := generation.creator
	demand.mu.Unlock()

	if ticket == nil {
		if err := currentRoute(); err != nil {
			return err
		}
		proofCtx, stop := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
		defer stop()
		return qualify(proofCtx)
	}
	proofCtx, stop := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer stop()
	observed, err := c.observeAutomaticCreatorListener(proofCtx, ticket)
	if err != nil {
		return err
	}
	if err := currentRoute(); err != nil {
		return err
	}
	// A stop may be selected while the peer is rechecked. Persisted stop
	// qualification must follow that check, with only in-memory checks left.
	if err := qualify(proofCtx); err != nil {
		return err
	}
	if err := c.checkAutomaticCreatorLive(ticket, observed); err != nil {
		return err
	}
	demand.mu.Lock()
	_, held := generation.consumers[claim]
	current := held && demand.byTask[generation.key.taskName] == generation && generation.creator == ticket &&
		generation.phase == projectDemandReady && generation.startErr == nil && !generation.exited &&
		matchesProjectDemandChild(observed, generation.child)
	demand.mu.Unlock()
	if !current {
		return errors.New("automatic project claim lost its ready creator generation")
	}
	return proofCtx.Err()
}

func automaticProjectReleaseUnconfirmed(err error) bool {
	return errors.Is(err, api.ErrLockReleaseUnconfirmed) || api.IsAppliedLockReleaseUnconfirmed(err)
}

func abandonAutomaticProjectReservation(ctx context.Context, registry *api.Registry, reservation api.ProjectDemandReservation) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.DefaultReconcileTimeout)
	defer cancel()
	return registry.AbandonProjectDemandReservation(cleanupCtx, reservation)
}

// Fence attachment before abandoning the exact unstarted reservation. The
// activation publishes its failure only after the registry outcome is known.
func (c *supervisorController) settleUnusedAutomaticProjectStart(ctx context.Context, registry *api.Registry, reservation api.ProjectDemandReservation, activation *projectDemandActivation, err error) error {
	if !automaticProjectReleaseUnconfirmed(err) && activation.fenceUnused(err) {
		cleanupErr := abandonAutomaticProjectReservation(ctx, registry, reservation)
		c.completeBoundProject(activation, cleanupErr, false)
		return errors.Join(err, cleanupErr)
	}
	c.completeBoundProject(activation, err, false)
	return err
}

func (c *supervisorController) readAutomaticProjectStopIntent() (*api.SupervisorIntentFile, error) {
	intent, err := c.reapIntentReader()
	if err != nil || intent == nil {
		return nil, errors.Join(errors.New("current automatic project stop intent unavailable"), err)
	}
	return intent, nil
}

func (c *supervisorController) recheckAutomaticProjectStop(taskName string) error {
	persisted, err := c.readAutomaticProjectStopIntent()
	if err != nil {
		return err
	}
	if err := c.checkAutomaticProjectStop(taskName, persisted); err != nil {
		return err
	}
	if c.tracker != nil {
		if detail := c.reconcileTargetStopPending(canonicalSupervisorTaskName(taskName)); detail != "" {
			return errors.New(detail)
		}
	}
	return nil
}

func (c *supervisorController) checkAutomaticProjectStop(taskName string, persisted *api.SupervisorIntentFile) error {
	task := canonicalSupervisorTaskName(taskName)
	cached := c.intentCache.CurrentIntent()
	if taskName == "" || persisted == nil || cached == nil {
		return errors.New("automatic project stop intent is incomplete")
	}
	for _, intent := range []*api.SupervisorIntentFile{cached, persisted} {
		if api.CheckProjectDemandStop(intent.Stops, taskName) != nil {
			return errors.New("automatic project launch is blocked by supervisor intent")
		}
	}
	if c.daemonIntent.checkProjectDemandStop(taskName) != nil || (c.graceful != nil && c.graceful.InProgress()) {
		return errors.New("automatic project runtime is stopping")
	}
	if _, pending := c.pendingReap.Load(task); pending {
		return errors.New("automatic project descriptor removal is pending")
	}
	return nil
}

// acquireReadyAutomaticProject attaches to a prepared runtime. An Open may
// learn the current registration; a Join must present the consumer's target.
func (c *supervisorController) acquireReadyAutomaticProject(ctx context.Context, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error, lookup automaticProjectLookup) (api.AutomaticProjectTarget, func(context.Context) error, error) {
	var target api.AutomaticProjectTarget
	if req.Binding != nil {
		return target, nil, errProjectOperationUnavailable
	}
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
