package cli

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
)

var errAutomaticCreatorCompletionStale = errors.New("automatic project creator completion is stale")

const (
	evAutomaticCreatorAdmit     api.SMEvent = "automatic-project-creator-admit"
	evAutomaticCreatorFinish    api.SMEvent = "automatic-project-creator-finish"
	automaticCreatorLoopBodyKey             = "automatic-project-creator-request"
)

type automaticCreatorLoopRequest struct {
	ctx      context.Context
	ticket   *automaticCreatorTicket
	spawnErr error
	claimed  atomic.Uint32
	reply    chan error
}

type automaticCreatorObservation struct {
	bound  bool
	unused bool
	child  terminationExpectedTuple
}

func (c *supervisorController) admitAutomaticCreator(ctx context.Context, ticket *automaticCreatorTicket) error {
	err, _ := c.postAutomaticCreator(ctx, ticket, evAutomaticCreatorAdmit, nil)
	return err
}

func (c *supervisorController) finishAutomaticCreator(ctx context.Context, ticket *automaticCreatorTicket, spawnErr error) error {
	if c == nil || c.ctx == nil || ctx == nil {
		return errors.New("automatic project creator FIFO is unavailable")
	}
	demand := &c.projectDemand
	demand.mu.Lock()
	generation := demand.automaticCreatorFenceLocked(ticket)
	demand.mu.Unlock()
	if generation == nil {
		return errAutomaticCreatorCompletionStale
	}
	// Once admitted, the supervisor owns the accounting reply. A request
	// deadline or disconnect cannot let the creator publish its exit first.
	err, handled := c.postAutomaticCreator(c.ctx, ticket, evAutomaticCreatorFinish, spawnErr)
	if err != nil && !handled && c.ctx.Err() != nil {
		// An unclaimed shutdown envelope cannot run later. Keep any known
		// original child and return the accounting failure to the creator.
		observed := c.observeAutomaticCreator(ticket, generation.key.taskName)
		demand.finishAutomaticCreatorFence(ticket, observed.child, err)
	}
	return err
}

func (c *supervisorController) postAutomaticCreator(ctx context.Context, ticket *automaticCreatorTicket, kind api.SMEvent, spawnErr error) (err error, handled bool) {
	if c == nil || c.ctx == nil || c.eventLoop == nil || ctx == nil || ticket == nil || ticket.activation == nil || ticket.activation.generation == nil {
		return errors.New("automatic project creator FIFO is unavailable"), false
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	request := &automaticCreatorLoopRequest{ctx: wait, ticket: ticket, spawnErr: spawnErr, reply: make(chan error, 1)}
	if err := c.eventLoop.PostCtx(wait, api.LoopEvent{
		Kind: kind, TaskName: ticket.activation.generation.key.taskName,
		Body: map[string]any{automaticCreatorLoopBodyKey: request},
	}); err != nil {
		return err, false
	}
	select {
	case err := <-request.reply:
		return err, true
	case <-wait.Done():
		if request.claimed.CompareAndSwap(projectDemandLaunchQueued, projectDemandLaunchAbandoned) {
			return wait.Err(), false
		}
		// A claimed handler only performs bounded in-memory accounting. Its
		// reply decides whether admission happened, even after cancellation.
		return <-request.reply, true
	}
}

func (c *supervisorController) handleAutomaticCreatorOnLoop(ev api.LoopEvent) {
	request, ok := ev.Body[automaticCreatorLoopBodyKey].(*automaticCreatorLoopRequest)
	if !ok || request == nil || request.ctx == nil || cap(request.reply) != 1 ||
		!request.claimed.CompareAndSwap(projectDemandLaunchQueued, projectDemandLaunchClaimed) {
		return
	}
	var err error
	if request.ticket == nil || request.ticket.activation == nil || request.ticket.activation.generation == nil || request.ticket.activation.generation.key.taskName != ev.TaskName {
		err = errors.New("automatic project creator envelope changed")
	} else if ev.Kind == evAutomaticCreatorAdmit {
		err = c.admitAutomaticCreatorOnLoop(request.ctx, request.ticket)
	} else {
		err = c.finishAutomaticCreatorOnLoop(request.ticket, request.spawnErr)
	}
	request.reply <- err
}

func (c *supervisorController) admitAutomaticCreatorOnLoop(ctx context.Context, ticket *automaticCreatorTicket) error {
	if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
		return err
	}
	g := ticket.activation.generation
	task := g.key.taskName
	key, valid := projectDemandKeyFor(&ticket.descriptor)
	if !valid || key != g.key || g.automatic == nil || !g.automatic.reservation.SameAttempt(ticket.dispatched) || ticket.starterEntered.Load() {
		return errors.New("automatic project dispatch does not match its reservation and launch projection")
	}
	if observed := c.observeAutomaticCreator(ticket, task); !observed.bound || !observed.unused {
		return errors.New("automatic project dispatch has no unused original creator")
	}
	if c.intentCache == nil || c.tracker == nil {
		return errors.New("automatic project launch state is unavailable")
	}
	if _, ordinary := c.intentCache.LookupCanonical(task); ordinary {
		return errors.New("ordinary supervisor intent already defines the automatic project task")
	}
	if err := c.checkAutomaticProjectStop(task, c.intentCache.CurrentIntent()); err != nil {
		return err
	}
	if err := c.admitCreateProcess(task); err != nil {
		return err
	}
	if c.loadReapMarkerCanonical(&c.reaperOutstanding, task) {
		return errors.New("previous project child exit is pending")
	}
	if entry, _ := c.tracker.Get(task); entry.CurrentPID != 0 || entry.OrphanPID != 0 {
		return errors.New("automatic project task already has a tracked process")
	}
	state := c.stopBatchSMState(task)
	kind := api.EvStart
	switch state {
	case api.StIdle:
	case api.StBackoffWaiting:
		kind = api.EvIntentUpdate
	default:
		return fmt.Errorf("automatic project controller cannot start from %s", state)
	}
	next, side, _, matched := api.Transition(state, kind, api.SMContext{IntentDesired: api.IntentDesiredRunning})
	if !matched || next != api.StSpawning {
		return errors.New("automatic project launch has no matching controller transition")
	}
	d := &c.projectDemand
	d.mu.Lock()
	if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
		d.mu.Unlock()
		return err
	}
	if d.byTask[task] != g || g.phase != projectDemandStarting || !g.wanted(key) || g.creator != nil ||
		g.child.Valid || g.exited || g.cleanupRequired || d.launching[task] != nil {
		d.mu.Unlock()
		return errors.New("automatic project generation no longer admits this creator")
	}
	if d.launching == nil {
		d.launching = make(map[string]chan struct{})
	}
	g.creator = ticket
	g.creatorFence = make(chan struct{})
	g.creatorPreviousState = state
	d.launching[task] = g.creatorFence
	d.mu.Unlock()
	// The durable dispatch already exists. Commit only the in-memory SM
	// transition here; the worker enters native creation after this reply.
	c.recordMatchedTransition(task, state, next, side)
	return nil
}

func (c *supervisorController) finishAutomaticCreatorOnLoop(ticket *automaticCreatorTicket, spawnErr error) error {
	task := ticket.activation.generation.key.taskName
	observed := c.observeAutomaticCreator(ticket, task)
	entered := ticket.mayHaveCreatedProcess()
	previous, settled := c.projectDemand.finishAutomaticCreatorFence(ticket, observed.child, nil)
	if !settled {
		return errAutomaticCreatorCompletionStale
	}
	if !observed.bound {
		return errors.New("automatic project completion lost its original creator record")
	}
	if observed.child.Valid {
		c.accountOwnedSpawn(task)
		if !entered {
			return errors.New("automatic project observed an owned child before starter entry was recorded")
		}
		return nil
	}
	if entered {
		if spawnErr == nil {
			return errors.New("automatic project starter returned success without an exact owned child")
		}
		return errors.New("automatic project startup failed without an exact child observation")
	}
	if !observed.unused {
		return errors.New("automatic project pre-entry completion cannot prove an unused creator")
	}
	entry, _ := c.tracker.Get(task)
	if entry.CurrentPID != 0 || entry.OrphanPID != 0 || c.stopBatchSMState(task) != api.StSpawning {
		return errors.New("automatic project pre-entry completion found changed runtime state")
	}
	c.recordMatchedTransition(task, api.StSpawning, previous, "clear queued_action")
	return nil
}

// Matching an operation and a tracker tuple only observes existing owner
// state. Neither lock is held while taking the other snapshot.
func (c *supervisorController) observeAutomaticCreator(ticket *automaticCreatorTicket, task string) (observed automaticCreatorObservation) {
	creator := ticket.creators
	op := ticket.operation
	if creator == nil || creator != c.daemonCreators || op == nil || c.tracker == nil {
		return observed
	}
	creator.mu.Lock()
	observed.bound = op.projectLaunch == ticket && op.id != 0 && canonicalSupervisorTaskName(op.task) == task && creator.ownsOperationLocked(op)
	pid, generation, started := op.pid, op.generation, op.startedAt
	hasOwner := op.owner != nil
	observed.unused = observed.bound && op.starting && !hasOwner && pid == 0 && generation == 0 && started.IsZero()
	creator.mu.Unlock()
	if !observed.bound || !hasOwner || pid <= 0 || generation <= 0 || started.IsZero() {
		return observed
	}
	child := terminationExpectedTupleForTask(c.tracker, task)
	if child.Valid && child.PID == pid && child.PIDGeneration == generation && child.StartedAt == started.UTC().Format(time.RFC3339Nano) {
		observed.child = child
	}
	return observed
}

func (d *projectDemand) automaticCreatorFenceLocked(ticket *automaticCreatorTicket) *projectDemandGeneration {
	if ticket == nil || ticket.activation == nil || ticket.activation.generation == nil {
		return nil
	}
	g := ticket.activation.generation
	task := g.key.taskName
	if d.byTask[task] != g || g.creator != ticket || g.creatorFence == nil || d.launching[task] != g.creatorFence {
		return nil
	}
	return g
}

// Release exactly the slot installed at admission, including when a queued
// finish was abandoned during shutdown. The original ticket
// remains bound and can never replace or reopen a generation.
func (d *projectDemand) finishAutomaticCreatorFence(ticket *automaticCreatorTicket, child terminationExpectedTuple, unclaimed error) (api.SMState, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.automaticCreatorFenceLocked(ticket)
	if g == nil {
		return api.StIdle, false
	}
	if child.Valid {
		g.child = child
	}
	g.cleanupRequired = g.cleanupRequired || ticket.mayHaveCreatedProcess() || child.Valid
	if unclaimed != nil {
		g.startErr = errors.Join(g.startErr, unclaimed)
	}
	delete(d.launching, g.key.taskName)
	close(g.creatorFence)
	g.creatorFence = nil
	return g.creatorPreviousState, true
}

func (c *supervisorController) accountOwnedSpawn(task string) {
	c.ownSpawned.Store(task, true)
	c.reaperOutstanding.Store(task, true)
}
