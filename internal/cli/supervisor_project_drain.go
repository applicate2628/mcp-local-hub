package cli

import (
	"context"
	"errors"
	"fmt"

	"mcp-local-hub/internal/api"
)

const (
	evBoundProjectDrain         api.SMEvent = "bound-project-drain"
	boundProjectDrainRequestKey             = "bound_project_drain_request"
)

type boundProjectDrainRequest struct {
	ctx   context.Context
	drain *projectDemandDrain
	reply chan boundProjectDrainResult
}

type boundProjectDrainResult struct {
	exit <-chan struct{}
	err  error
}

// drainBoundProject owns the last-release ticket. The controller loop selects
// any termination and the original wait event proves exit; the caller waits
// off-loop so the controller can consume that event.
func (c *supervisorController) drainBoundProject(ctx context.Context, drain *projectDemandDrain) (err error) {
	if drain == nil || drain.generation == nil || drain.generation.owner == nil {
		return errors.New("invalid project drain ticket")
	}
	defer func() { drain.complete(err) }()
	if ctx == nil || c == nil || c.ctx == nil || c.eventLoop == nil || drain.generation.owner != &c.projectDemand {
		return errors.New("project drain controller unavailable")
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, reconcileHandlerTimeout)
		defer cancel()
	}
	if err := c.ctx.Err(); err != nil {
		return err
	}
	reply := make(chan boundProjectDrainResult, 1)
	request := boundProjectDrainRequest{ctx: ctx, drain: drain, reply: reply}
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{
		Kind: evBoundProjectDrain, TaskName: drain.key().taskName,
		Body: map[string]any{boundProjectDrainRequestKey: request},
	}); err != nil {
		return err
	}
	var result boundProjectDrainResult
	select {
	case result = <-reply:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
	if result.exit == nil {
		return result.err
	}
	select {
	case <-result.exit:
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.ctx.Done():
		err = c.ctx.Err()
	}
	// An exact exit can arrive while cancellation is being observed.
	if err != nil {
		select {
		case <-result.exit:
		default:
			return errors.Join(err, result.err)
		}
	}
	c.projectDemand.mu.Lock()
	settlementErr := drain.generation.boundProjectSettlementError()
	c.projectDemand.mu.Unlock()
	if settlementErr != nil {
		return errors.Join(result.err, settlementErr)
	}
	return nil
}

func (c *supervisorController) handleBoundProjectDrainOnLoop(ev api.LoopEvent) {
	request, ok := ev.Body[boundProjectDrainRequestKey].(boundProjectDrainRequest)
	if !ok || request.reply == nil {
		return
	}
	request.reply <- c.startBoundProjectDrainOnLoop(request, ev.TaskName)
}

func (c *supervisorController) startBoundProjectDrainOnLoop(request boundProjectDrainRequest, task string) boundProjectDrainResult {
	if err := errors.Join(request.ctx.Err(), c.ctx.Err()); err != nil {
		return boundProjectDrainResult{err: err}
	}
	g := request.drain.generation
	demand := &c.projectDemand
	demand.mu.Lock()
	if demand.byTask[task] != g || g.phase != projectDemandDraining || g.held() {
		demand.mu.Unlock()
		return boundProjectDrainResult{err: errors.New("project drain ticket is no longer current")}
	}
	if g.exited {
		settlementErr := g.boundProjectSettlementError()
		demand.mu.Unlock()
		return boundProjectDrainResult{err: settlementErr}
	}
	expected := g.child
	if !expected.Valid || expected.CanonicalTaskName != task {
		demand.mu.Unlock()
		return boundProjectDrainResult{err: errors.New("project drain has no confirmed child identity")}
	}
	if g.exitObserved == nil {
		g.exitObserved = make(chan struct{})
	}
	exit := g.exitObserved
	automatic := g.automatic != nil
	demand.mu.Unlock()

	if c.intentCache == nil || c.tracker == nil {
		return boundProjectDrainResult{err: errors.New("project drain runtime unavailable")}
	}
	var desc *api.SupervisorDaemon
	if automatic {
		// A child launched automatically has no ordinary intent row. Only its
		// original generation descriptor may authorize this drain.
		var currentAutomatic bool
		desc, currentAutomatic = demand.automaticProjectDescriptor(task, expected)
		if !currentAutomatic {
			return boundProjectDrainResult{err: errors.New("project drain ticket is no longer current")}
		}
	} else {
		desc, _ = c.intentCache.LookupCanonical(task)
	}
	key, declared := projectDemandKeyFor(desc)
	_, pendingRemoval := c.pendingReap.Load(task)
	if !declared || key != g.key || pendingRemoval {
		return boundProjectDrainResult{err: errors.New("project drain descriptor changed or is being removed")}
	}
	if err := c.tracker.StopSettlementIntegrityError(); err != nil {
		return boundProjectDrainResult{err: err}
	}
	if _, pendingStop := c.tracker.StopSettlementReceipt(task); pendingStop {
		// The existing stop owner may still deliver the exact wait event.
		return boundProjectDrainResult{exit: exit}
	}
	current, tracked := c.tracker.Get(task)
	if !tracked || current.PIDGeneration != expected.PIDGeneration {
		return boundProjectDrainResult{err: errors.New("project drain child generation changed")}
	}
	if !c.loadReapMarkerCanonical(&c.ownSpawned, task) || !c.loadReapMarkerCanonical(&c.reaperOutstanding, task) {
		return boundProjectDrainResult{err: errors.New("project drain lacks the original controller-owned reaper")}
	}
	if current.CurrentPID == 0 {
		// The reaper can clear the tracker before it posts the exit event.
		return boundProjectDrainResult{exit: exit}
	}
	if terminationExpectedTupleForTask(c.tracker, task) != expected {
		return boundProjectDrainResult{err: errors.New("project drain child identity changed")}
	}
	state, _ := c.GetSMState(task)
	next, action, persist, matched := api.Transition(state, api.EvRequestGraceful, api.SMContext{})
	if !matched || next != api.StExiting || (state != api.StExiting && c.terminateOutcome == nil) {
		return boundProjectDrainResult{err: fmt.Errorf("project drain has no exact termination path from %s", state)}
	}
	if err := request.ctx.Err(); err != nil {
		return boundProjectDrainResult{err: err}
	}
	c.recordMatchedTransition(task, state, next, action)
	if persist && c.statePath != "" {
		_ = persistDaemonRuntimeTracker(c.events, c.tracker, c.statePath, task)
	}
	if state == api.StExiting {
		return boundProjectDrainResult{exit: exit}
	}
	// The typed owner revalidates process identity. Forward the captured
	// tuple so a changed tracker can never retarget this termination.
	target := *desc
	target.TaskName = task
	outcome := c.terminateOutcome(target, expected)
	if outcome.Expected != expected {
		return boundProjectDrainResult{err: errors.New("project termination returned a different child identity")}
	}
	switch outcome.Kind {
	case terminationOutcomeTerminated, terminationOutcomeAlreadyExited:
		return boundProjectDrainResult{exit: exit}
	case terminationOutcomeCommitted:
		return boundProjectDrainResult{exit: exit, err: outcome.legacyError()}
	default:
		return boundProjectDrainResult{err: fmt.Errorf("project termination %s: %w", outcome.Kind,
			errors.Join(outcome.Cause, errors.New("original child exit is unconfirmed")))}
	}
}

// The caller holds g.owner.mu. The original creator records its settlement
// result before the matching owned wait can set exited.
func (g *projectDemandGeneration) boundProjectSettlementError() error {
	if !g.exited || g.automatic == nil || g.creator == nil {
		return nil
	}
	return g.creator.closureErr
}

// Run after the real wait event's ordinary handling. An earlier notification
// could admit a new generation before the state machine settles the old one.
// A superseded generation's real wait may still settle its own retained drain.
func (c *supervisorController) observeBoundProjectDrainExitOnLoop(ev api.LoopEvent) {
	if ev.Kind != evOwnedChildWaitExit {
		return
	}
	child := exitTuple(ev)
	demand := &c.projectDemand
	demand.mu.Lock()
	defer demand.mu.Unlock()
	g := demand.byTask[child.CanonicalTaskName]
	if !child.Valid || g == nil || child != g.child ||
		(g.phase != projectDemandDraining && g.phase != projectDemandDrainFailed) {
		return
	}
	g.exited = true
	if g.exitObserved != nil {
		close(g.exitObserved)
		g.exitObserved = nil
	}
	if g.phase == projectDemandDrainFailed {
		if settlementErr := g.boundProjectSettlementError(); settlementErr != nil {
			if !errors.Is(g.drainErr, settlementErr) {
				g.drainErr = errors.Join(g.drainErr, settlementErr)
			}
			return
		}
		g.phase = projectDemandDrained
		delete(demand.byTask, child.CanonicalTaskName)
	}
}
