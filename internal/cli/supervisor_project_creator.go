package cli

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
)

var errAutomaticCreatorReadinessPending = errors.New("automatic project creator started; verified readiness is still pending")

// automaticCreatorTicket binds one registry dispatch to its original creator
// and the controller generation that will account for it.
type automaticCreatorTicket struct {
	activation *projectDemandActivation
	descriptor api.SupervisorDaemon
	operation  *daemonCreatorOperation
	dispatched api.ProjectDemandReservation
	owner      api.SupervisorLockOwner
	registry   *api.Registry
	creators   *daemonCreatorRecords
	accounted  chan struct{}

	starterEntered atomic.Bool
	neverEntered   atomic.Bool // exact native proof that process creation was never entered
	proxyRequired  atomic.Bool // launch issued a project-proxy selector
	proxyClaimed   atomic.Bool // the original creator claimed its bootstrap
	proxyBound     atomic.Bool // Supervisor accepted its authenticated post-bind notification
	accountingErr  error       // published by closing accounted
	closureOnce    sync.Once
	settlementErr  error // owned by the once-only registry operation
	closureErr     error // written by the original waiter before publishing its exit
}

// creatorClosed runs from the original creator's resource-closed publication.
// Settle once, outside the records lock, using that exact proof.
func (t *automaticCreatorTicket) creatorClosed() error {
	if t == nil || t.creators == nil || t.operation == nil || t.registry == nil || t.accounted == nil {
		return errors.New("automatic project original creator unavailable")
	}
	select {
	case <-t.accounted:
	default:
		return errors.New("automatic project creator has not finished controller accounting")
	}
	if t.accountingErr != nil {
		return errors.Join(errors.New("automatic project creator accounting was not confirmed"), t.accountingErr)
	}
	op := t.operation
	t.creators.mu.Lock()
	closed := t.mayHaveCreatedProcess() && op.projectLaunch == t && op.preparedEntered && op.id != 0 && op.task == t.descriptor.TaskName &&
		op.owner != nil && op.terminalErr == nil && op.terminal != nil && op.terminal.Closure() != nil
	t.creators.mu.Unlock()
	if !closed {
		return errors.New("automatic project lacks its original creator closure")
	}
	t.closureOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), api.DefaultReconcileTimeout)
		defer cancel()
		t.settlementErr = t.registry.SettleDispatchedProjectDemandReservation(ctx, t.dispatched, t.owner, op.id, api.ProjectDemandCreatorClosed)
	})
	return t.settlementErr
}

// automaticCreatorNeverCreated reports that the exact dispatched attempt was
// settled with proof that native process creation was never entered.
type automaticCreatorNeverCreated struct {
	activation  *projectDemandActivation
	reservation api.ProjectDemandReservation
	cause       error
}

func (e *automaticCreatorNeverCreated) Error() string { return e.cause.Error() }
func (e *automaticCreatorNeverCreated) Unwrap() error { return e.cause }

func (t *automaticCreatorTicket) mayHaveCreatedProcess() bool {
	return t.starterEntered.Load() && !t.neverEntered.Load()
}

func (t *automaticCreatorTicket) settleNeverCreated(ctx context.Context, cause error) error {
	if t.mayHaveCreatedProcess() || t.accountingErr != nil || !t.activation.fenceUnused(cause) {
		return errors.Join(cause, errors.New("automatic project's exact unstarted generation could not be fenced"))
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.DefaultReconcileTimeout)
	defer cancel()
	if err := t.registry.SettleDispatchedProjectDemandReservation(cleanupCtx, t.dispatched, t.owner, t.operation.id, api.ProjectDemandNeverCreated); err != nil {
		return errors.Join(cause, err)
	}
	return &automaticCreatorNeverCreated{activation: t.activation, reservation: t.dispatched, cause: cause}
}

func (c *supervisorController) recordPreparedDaemonNoncreation(t *automaticCreatorTicket, proof *preparedDaemonNeverCreated) {
	op := t.operation
	if proof == nil || proof.operation != op || proof.cause == nil || automaticProjectReleaseUnconfirmed(proof.cause) {
		return
	}
	t.creators.mu.Lock()
	unused := op.projectLaunch == t && op.starting && op.preparedEntered && op.owner == nil &&
		op.pid == 0 && op.generation == 0 && op.startedAt.IsZero()
	t.creators.mu.Unlock()
	if !unused {
		return
	}
	g := t.activation.generation
	c.projectDemand.mu.Lock()
	unused = c.projectDemand.byTask[g.key.taskName] == g && g.creator == t && !g.child.Valid && !g.exited
	c.projectDemand.mu.Unlock()
	entry, _ := c.tracker.Get(g.key.taskName)
	if unused && entry.CurrentPID == 0 && entry.OrphanPID == 0 {
		t.neverEntered.Store(true)
	}
}

func (c *supervisorController) startAutomaticCreator(ctx context.Context, registry *api.Registry, owner api.SupervisorLockOwner, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, activation *projectDemandActivation, starter startPreparedDaemon) error {
	ticket, err := c.launchAutomaticCreator(ctx, registry, owner, reservation, descriptor, activation, starter)
	if err != nil {
		return err
	}
	if err := c.awaitAutomaticCreatorReady(ctx, ticket); err != nil {
		return errors.Join(errAutomaticCreatorReadinessPending, err)
	}
	return nil
}

// The original waiter cannot publish exit until this function completes
// accounting. Readiness observations must run after its defers release it.
func (c *supervisorController) launchAutomaticCreator(ctx context.Context, registry *api.Registry, owner api.SupervisorLockOwner, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, activation *projectDemandActivation, starter startPreparedDaemon) (_ *automaticCreatorTicket, retErr error) {
	if ctx == nil || c == nil || c.ctx == nil || c.eventLoop == nil || c.tracker == nil || c.daemonCreators == nil ||
		c.daemonCreators.projectDemand != &c.projectDemand || registry == nil || activation == nil || activation.generation == nil || starter == nil {
		return nil, errors.New("automatic project creator unavailable")
	}
	if birth, err := time.Parse(time.RFC3339Nano, owner.StartedAt); err != nil || birth.IsZero() || owner.PID <= 0 {
		return nil, errors.New("automatic project Supervisor owner is incomplete")
	}
	if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
		return nil, err
	}
	projection, err := reservation.Descriptor(descriptor.Command)
	if err != nil || !api.SameLSPReallocationDescriptor(projection, descriptor) {
		return nil, errors.Join(errors.New("automatic project creator descriptor does not match the reservation"), err)
	}
	key, ok := projectDemandKeyFor(&descriptor)
	g := activation.generation
	c.projectDemand.mu.Lock()
	current := ok && g.owner == &c.projectDemand && c.projectDemand.byTask[key.taskName] == g && g.key == key &&
		g.phase == projectDemandStarting && g.startErr == nil && g.creator == nil && !g.child.Valid && !g.exited && g.automatic != nil &&
		g.automatic.reservation.SameAttempt(reservation) && api.SameLSPReallocationDescriptor(g.automatic.descriptor, descriptor)
	c.projectDemand.mu.Unlock()
	if !current {
		return nil, errors.New("automatic project creator has no matching pending demand generation")
	}
	creators := c.daemonCreators
	op, err := creators.begin(descriptor.TaskName)
	if err != nil {
		return nil, err
	}
	ticket := &automaticCreatorTicket{
		activation: activation, descriptor: descriptor, operation: op, owner: owner,
		registry: registry, creators: creators, accounted: make(chan struct{}),
	}
	var spawnErr error
	defer close(ticket.accounted)
	defer func() {
		if !ticket.starterEntered.Load() {
			spawnErr = retErr
		}
		creators.endStart(op, spawnErr)
	}()
	creators.mu.Lock()
	op.projectLaunch = ticket
	creators.mu.Unlock()
	ticket.dispatched, err = registry.DispatchProjectDemandReservation(ctx, reservation, owner, op.id)
	if err != nil {
		return nil, err
	}
	if !ticket.dispatched.SameAttempt(reservation) {
		return nil, errors.New("automatic project creator dispatch did not return the exact attempt")
	}
	if err := c.admitAutomaticCreator(ctx, ticket); err != nil {
		return nil, ticket.settleNeverCreated(ctx, err)
	}
	defer func() {
		entered := ticket.mayHaveCreatedProcess()
		outcome := spawnErr
		if !entered {
			outcome = retErr
		}
		// An admitted launch holds its accounting gate until the FIFO
		// acknowledges completion or controller shutdown stops the loop.
		ticket.accountingErr = c.finishAutomaticCreator(c.ctx, ticket, outcome)
		if !entered && ticket.accountingErr == nil {
			retErr = ticket.settleNeverCreated(ctx, retErr)
			return
		}
		retErr = errors.Join(retErr, ticket.accountingErr)
	}()
	if !c.projectDemand.currentQualifiedOpening(ctx, g) {
		return nil, errors.Join(ctx.Err(), c.ctx.Err(), errAggregatePeerChanged)
	}
	if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
		return nil, err
	}
	ticket.starterEntered.Store(true)
	spawnErr = starter(ctx, descriptor, op)
	if spawnErr != nil {
		if proof, ok := spawnErr.(*preparedDaemonNeverCreated); ok {
			c.recordPreparedDaemonNoncreation(ticket, proof)
		}
		return nil, errors.Join(spawnErr, ctx.Err(), c.ctx.Err())
	}
	return ticket, nil
}
