package cli

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
)

const (
	evProjectDemandAcquire      api.SMEvent = "project-demand-acquire"
	projectDemandAcquireBodyKey             = "project-demand-acquire-request"
)

type projectDemandBindingLookup func(context.Context) (api.WorkspaceEntry, error)
type projectDemandTrustGuard func(context.Context, string, func() error) error

const (
	projectDemandLaunchQueued uint32 = iota
	projectDemandLaunchClaimed
	projectDemandLaunchFinished
	projectDemandLaunchAbandoned
)

// The producer can abandon a queued event. The FIFO owns a claimed launch
// through its reply, including any process creation already in progress.
type projectDemandLaunchTicket struct {
	activation *projectDemandActivation
	state      atomic.Uint32
}

func (t *projectDemandLaunchTicket) matches(request projectDemandAcquireRequest) bool {
	return t != nil && t.activation != nil && t.activation == request.activation &&
		t.activation.generation == request.generation && request.expected.CurrentPID == 0
}

// Shutdown seals admission before waiting, including work registered by an
// already-started caller. The controller cancels its lifetime before joining.
type projectDemandWorkers struct {
	mu      sync.Mutex
	closing bool
	active  sync.WaitGroup
}

func (w *projectDemandWorkers) start(run func()) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing {
		return false
	}
	w.active.Add(1)
	go func() {
		defer w.active.Done()
		run()
	}()
	return true
}

func (w *projectDemandWorkers) join() {
	w.mu.Lock()
	w.closing = true
	w.mu.Unlock()
	w.active.Wait()
}

type projectDemandAcquireRequest struct {
	ctx        context.Context
	row        api.WorkspaceEntry
	descriptor api.SupervisorDaemon
	generation *projectDemandGeneration
	activation *projectDemandActivation
	expected   DaemonRuntimeEntry // empty for a launch, exact runtime for readiness
	reply      chan error
	launch     *projectDemandLaunchTicket
}

func (c *supervisorController) acquireBoundProject(ctx context.Context, selector, language, registrationID string, expectedPort int, kind projectDemandKind, currentRoute func() error) (func(context.Context) error, error) {
	return c.acquireBoundProjectWithResolver(ctx, registrationID, expectedPort, kind, currentRoute, api.WithTrustedProjectLaunch, func(ctx context.Context) (api.WorkspaceEntry, error) {
		return api.ResolveProjectDemandBinding(ctx, selector, language)
	}, nil, false)
}

func (c *supervisorController) acquireBoundProjectWithResolver(ctx context.Context, registrationID string, expectedPort int, kind projectDemandKind, currentRoute func() error, guard projectDemandTrustGuard, resolve projectDemandBindingLookup, expected *api.SupervisorDaemon, draft bool) (func(context.Context) error, error) {
	if c == nil || c.eventLoop == nil || c.tracker == nil || ctx == nil {
		return nil, errors.New("project demand controller unavailable")
	}
	if currentRoute == nil {
		return nil, errAggregatePeerChanged
	}
	if guard == nil {
		return nil, errors.New("project launch trust guard unavailable")
	}
	lookup := func(ctx context.Context) (api.WorkspaceEntry, error) {
		row, err := resolve(ctx)
		if err == nil && row.Port != expectedPort {
			err = errors.New("project demand port changed; reinitialize the project session")
		}
		return row, err
	}
	row, descriptor, err := c.observeProjectDemandBinding(ctx, registrationID, lookup)
	if err != nil {
		return nil, err
	}
	if expected != nil && !api.SameLSPReallocationDescriptor(*expected, *descriptor) {
		return nil, errors.New("project enrollment descriptor changed before acquiring demand")
	}
	if err := currentRoute(); err != nil {
		return nil, err
	}
	key, _ := projectDemandKeyFor(descriptor)
	claim, activation, err := c.projectDemand.acquireWithRoute(ctx, key, kind, currentRoute)
	if err != nil {
		if draft && c.projectDemand.current(key.taskName) != nil {
			return nil, errors.Join(err, api.ErrProjectEnrollmentActivationUncertain)
		}
		return nil, err
	}
	release := c.projectDemandRelease(claim)
	if draft && activation == nil {
		// An enrollment transaction owns a new draft, not another requester’s
		// generation. Drop this hold without acting on the original owner.
		err := errors.New("project enrollment acquired an existing demand generation")
		return nil, errors.Join(err, c.settleFailedProjectEnrollment(ctx, *descriptor, claim.generation, release))
	}
	if activation != nil {
		// The controller owns startup through its deadline, even if the first
		// waiter leaves while another caller still needs this registration.
		if !c.projectDemandWorkers.start(func() { c.activateBoundProject(row.WorkspacePath, guard, lookup, *descriptor, activation) }) {
			c.completeBoundProject(activation, context.Canceled, false)
		}
	}
	if err = claim.wait(ctx); err == nil {
		err = currentRoute()
	}
	if err == nil {
		// An earlier claim may have made this generation ready. Verify that this
		// claim still selects its exact live listener before granting access.
		checkCtx, cancel := context.WithTimeout(ctx, supervisorStartupBindDeadline(*descriptor))
		err = c.confirmBoundProject(checkCtx, lookup, *descriptor, claim.generation, nil)
		cancel()
	}
	if err == nil {
		err = currentRoute()
	}
	if err != nil {
		if draft {
			return nil, errors.Join(err, c.settleFailedProjectEnrollment(ctx, *descriptor, claim.generation, release))
		}
		// Release starts cleanup independently. A canceled waiter need not wait
		// for a launch already inside the supervisor's native create operation.
		if releaseErr := release(ctx); releaseErr != nil && !errors.Is(releaseErr, ctx.Err()) {
			err = errors.Join(err, releaseErr)
		}
		return nil, err
	}
	return release, nil
}

func (c *supervisorController) projectDemandRelease(claim *projectDemandClaim) func(context.Context) error {
	var once sync.Once
	var err error
	done := make(chan struct{})
	return func(ctx context.Context) error {
		once.Do(func() {
			if !c.projectDemandWorkers.start(func() {
				if drain := claim.release(); drain != nil {
					err = c.runProjectDemandDrain(drain)
				}
				close(done)
			}) {
				if drain := claim.release(); drain != nil {
					err = context.Canceled
					drain.complete(err)
				}
				close(done)
			}
		})
		if ctx == nil {
			ctx = c.projectDemandLifetime()
		}
		select {
		case <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *supervisorController) projectDemandLifetime() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *supervisorController) activateBoundProject(root string, guard projectDemandTrustGuard, lookup projectDemandBindingLookup, selected api.SupervisorDaemon, activation *projectDemandActivation) {
	ctx, cancel := context.WithTimeout(c.projectDemandLifetime(), supervisorStartupBindDeadline(selected))
	defer cancel()
	key := activation.key()
	err := c.startBoundProject(ctx, root, guard, lookup, selected, activation)
	if err != nil {
		c.completeBoundProject(activation, err, false)
		return
	}
	wait := c.targetSettlementWait
	if wait == nil {
		wait = waitForNextTargetSettlementProbe
	}
	for {
		if !c.projectDemand.wanted(key) {
			err = errors.New("project demand ended before runtime became ready")
			break
		}
		err = c.confirmBoundProject(ctx, lookup, selected, activation.generation, activation)
		if !errors.Is(err, errProjectDemandListenerPending) {
			break
		}
		if err = wait(ctx); err != nil {
			err = fmt.Errorf("wait for project listener: %w", err)
			break
		}
	}
	if err != nil {
		c.completeBoundProject(activation, err, false)
	}
}

func (c *supervisorController) startBoundProject(ctx context.Context, root string, guard projectDemandTrustGuard, lookup projectDemandBindingLookup, selected api.SupervisorDaemon, activation *projectDemandActivation) error {
	if !c.projectDemand.wanted(activation.key()) {
		return errors.New("project demand ended before launch")
	}
	return guard(ctx, root, func() error {
		row, current, err := c.observeProjectDemandBinding(ctx, selected.LSPRegistrationID, lookup)
		if err != nil {
			return err
		}
		if row.WorkspacePath != root || !api.SameLSPReallocationDescriptor(selected, *current) {
			return errors.New("project descriptor changed before launch")
		}
		return c.postProjectDemandAcquire(ctx, projectDemandAcquireRequest{
			row: row, descriptor: selected, generation: activation.generation, activation: activation,
			launch: &projectDemandLaunchTicket{activation: activation},
		})
	})
}

var errProjectDemandListenerPending = errors.New("project listener ownership is not ready")

func (c *supervisorController) confirmBoundProject(ctx context.Context, lookup projectDemandBindingLookup, selected api.SupervisorDaemon, generation *projectDemandGeneration, activation *projectDemandActivation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, err := c.observeBoundProjectRuntime(generation)
	if err != nil {
		return err
	}
	verdict := c.probeReconcileTargetLiveness(ctx, selected, entry)
	switch verdict.Reason {
	case supervisorLivenessReasonPortOwnerMismatch, supervisorLivenessReasonPortOwnerSelf,
		supervisorLivenessReasonPIDDead, supervisorLivenessReasonPIDIdentityMismatch, supervisorLivenessReasonPIDIdentityMissing:
		return fmt.Errorf("project listener identity failed: %s", verdict.Reason)
	}
	// The target settlement also serves platforms where the owner is not
	// queryable. A route-only proxy requires positive PID ownership proof.
	if !verdict.TargetReady() || verdict.OwnershipProof != supervisorLivenessProofPortOwnerPID {
		return errProjectDemandListenerPending
	}
	row, current, err := c.observeProjectDemandBinding(ctx, selected.LSPRegistrationID, lookup)
	if err != nil {
		return err
	}
	if !api.SameLSPReallocationDescriptor(selected, *current) {
		return errors.New("project descriptor changed during readiness probe")
	}
	return c.postProjectDemandAcquire(ctx, projectDemandAcquireRequest{
		row: row, descriptor: selected, generation: generation, activation: activation, expected: entry,
	})
}

func (c *supervisorController) observeBoundProjectRuntime(generation *projectDemandGeneration) (DaemonRuntimeEntry, error) {
	key := generation.key
	c.projectDemand.mu.Lock()
	current := c.projectDemand.byTask[key.taskName] == generation
	child, exited, failure := generation.child, generation.exited, generation.startErr
	c.projectDemand.mu.Unlock()
	if failure != nil {
		return DaemonRuntimeEntry{}, failure
	}
	entry, ok := c.tracker.Get(key.taskName)
	if !current || !ok || exited || !matchesProjectDemandChild(entry, child) {
		return entry, errors.New("project runtime generation is no longer active")
	}
	if detail := c.reconcileTargetStopPending(key.taskName); detail != "" {
		return entry, fmt.Errorf("project readiness refused: %s", detail)
	}
	return entry, nil
}

func matchesProjectDemandChild(entry DaemonRuntimeEntry, child terminationExpectedTuple) bool {
	return child.Valid && entry.CurrentPID == child.PID && entry.PIDGeneration == child.PIDGeneration &&
		entry.StartedAt.UTC().Format(time.RFC3339Nano) == child.StartedAt
}

func (c *supervisorController) observeProjectDemandBinding(ctx context.Context, registrationID string, lookup projectDemandBindingLookup) (api.WorkspaceEntry, *api.SupervisorDaemon, error) {
	row, err := lookup(ctx)
	if err != nil {
		return row, nil, err
	}
	if registrationID == "" || row.LSPRegistrationID != registrationID {
		return row, nil, errors.New("project demand registration changed; reinitialize the project session")
	}
	current, err := c.observeProjectDemandDescriptor(ctx, row)
	return row, current, err
}

func (c *supervisorController) observeProjectDemandDescriptor(ctx context.Context, row api.WorkspaceEntry) (*api.SupervisorDaemon, error) {
	current, err := selectedProjectDemandDescriptor(c.intentCache.Snapshot(), row)
	if err != nil {
		return nil, err
	}
	// A persisted stop or descriptor change can lead the watcher snapshot.
	// Use the controller's current persisted-input reader outside its FIFO.
	if c.reapIntentReader != nil {
		intent, err := c.reapIntentReader()
		if err != nil {
			return nil, fmt.Errorf("read current project intent: %w", err)
		}
		persisted, err := selectedProjectDemandDescriptor(intent, row)
		if err != nil {
			return nil, err
		}
		if !api.SameLSPReallocationDescriptor(*current, *persisted) {
			return nil, errors.New("project descriptor has changed on disk")
		}
	}
	return current, ctx.Err()
}

func selectedProjectDemandDescriptor(intent *api.SupervisorIntentFile, row api.WorkspaceEntry) (*api.SupervisorDaemon, error) {
	descriptor, err := api.SelectProjectDemandDescriptor(intent, row)
	if err != nil {
		return nil, err
	}
	if descriptor == nil {
		return nil, errors.New("project binding does not match the supervisor descriptor")
	}
	taskName := canonicalSupervisorTaskName(row.TaskName)
	if projectDemandStopSelected(intent.Stops[taskName]) || projectDemandStopSelected(intent.Stops[toggleSupervisorTaskNameBackslash(taskName)]) {
		return nil, errors.New("project launch is blocked by operator stop intent")
	}
	return descriptor, nil
}

func projectDemandStopSelected(intent api.DaemonIntent) bool {
	active, _ := intent.IsActiveStop(time.Now().UTC())
	return active || (intent.Desired != "" && intent.Desired != api.IntentDesiredRunning)
}

func (c *supervisorController) postProjectDemandAcquire(ctx context.Context, request projectDemandAcquireRequest) error {
	request.ctx = ctx
	request.reply = make(chan error, 1)
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{
		Kind: evProjectDemandAcquire, TaskName: request.generation.key.taskName,
		Body: map[string]any{projectDemandAcquireBodyKey: request},
	}); err != nil {
		return err
	}
	select {
	case err := <-request.reply:
		return errors.Join(err, ctx.Err())
	case <-ctx.Done():
		if request.launch == nil || request.launch.state.CompareAndSwap(projectDemandLaunchQueued, projectDemandLaunchAbandoned) {
			return ctx.Err()
		}
		// The handler claimed the ticket before cancellation. Hold the trust
		// guard until the handler has settled the native launch or refusal.
		return errors.Join(<-request.reply, ctx.Err())
	}
}

func (c *supervisorController) handleProjectDemandAcquire(ev api.LoopEvent) {
	request, ok := ev.Body[projectDemandAcquireBodyKey].(projectDemandAcquireRequest)
	if !ok || request.reply == nil || request.generation == nil || request.generation.key.taskName != ev.TaskName {
		return
	}
	if request.expected.CurrentPID == 0 {
		if !request.launch.matches(request) || !request.launch.state.CompareAndSwap(projectDemandLaunchQueued, projectDemandLaunchClaimed) {
			return
		}
		err := c.applyProjectDemandAcquire(request)
		request.launch.state.Store(projectDemandLaunchFinished)
		request.reply <- err
		return
	}
	request.reply <- c.applyProjectDemandAcquire(request)
}

// This check is used by the controller's ordinary SM dispatch. A pending
// demand claim alone must never authorize a reconcile or timer launch.
func projectDemandAcquisitionLaunchAllowed(ev api.LoopEvent, d *api.SupervisorDaemon) bool {
	if ev.Kind != api.EvStart && ev.Kind != api.EvIntentUpdate {
		return false
	}
	request, ok := ev.Body[projectDemandAcquireBodyKey].(projectDemandAcquireRequest)
	key, exact := projectDemandKeyFor(d)
	return ok && exact && request.ctx != nil && request.ctx.Err() == nil && request.generation != nil &&
		request.expected.CurrentPID == 0 && request.activation != nil && request.activation.generation == request.generation &&
		request.reply != nil && request.launch.matches(request) && request.launch.state.Load() == projectDemandLaunchClaimed &&
		request.generation.key == key && key.taskName == ev.TaskName && api.SameLSPReallocationDescriptor(request.descriptor, *d)
}

func (c *supervisorController) applyProjectDemandAcquire(request projectDemandAcquireRequest) error {
	if err := request.ctx.Err(); err != nil {
		return err
	}
	taskName := request.generation.key.taskName
	current, err := selectedProjectDemandDescriptor(c.intentCache.Snapshot(), request.row)
	if err != nil {
		return err
	}
	if !api.SameLSPReallocationDescriptor(request.descriptor, *current) {
		return errors.New("project descriptor changed on the controller")
	}
	if projectDemandStopSelected(c.daemonIntent.Lookup(taskName)) || (c.graceful != nil && c.graceful.InProgress()) {
		return errors.New("project runtime is stopping")
	}
	if _, pending := c.pendingReap.Load(taskName); pending {
		return errors.New("project descriptor removal is pending")
	}
	c.projectDemand.mu.Lock()
	generation := c.projectDemand.byTask[taskName]
	wanted := generation == request.generation && generation.wanted(request.generation.key)
	c.projectDemand.mu.Unlock()
	if !wanted {
		return errors.New("project demand generation is no longer active")
	}
	state := c.stopBatchSMState(taskName)
	if request.expected.CurrentPID > 0 {
		if state != api.StRunning {
			return errors.New("project runtime is no longer running")
		}
		if _, detail := c.tracker.tryReconcileTargetReadiness(taskName, request.expected); detail != "" {
			return fmt.Errorf("project readiness changed: %s", detail)
		}
		if c.portOwnerFn == nil {
			return errors.New("no project listener observer")
		}
		pid, owned, err := c.portOwnerFn(current.Port)
		if err != nil || !owned || pid != request.expected.CurrentPID {
			return errors.New("project listener changed before readiness acknowledgement")
		}
		if _, detail := c.tracker.tryReconcileTargetReadiness(taskName, request.expected); detail != "" {
			return errors.New("runtime changed during final listener check")
		}
		if request.activation != nil {
			if !c.projectDemand.currentOpening(request.ctx, request.generation) {
				return errAggregatePeerChanged
			}
			c.completeBoundProject(request.activation, nil, false)
		}
		return nil
	}
	return c.launchProjectDemandOnLoop(request, state)
}

func (c *supervisorController) launchProjectDemandOnLoop(request projectDemandAcquireRequest, state api.SMState) error {
	taskName := request.generation.key.taskName
	if state != api.StIdle && state != api.StBackoffWaiting {
		return fmt.Errorf("project controller is not idle or waiting to start (state %s)", state)
	}
	if _, pending := c.reaperOutstanding.Load(taskName); pending {
		return errors.New("previous project child exit is pending")
	}
	if entry, _ := c.tracker.Get(taskName); entry.CurrentPID != 0 || entry.OrphanPID != 0 {
		return errors.New("project runtime already has a tracked process")
	}
	if detail := c.reconcileTargetStopPending(taskName); detail != "" {
		return fmt.Errorf("project launch refused: %s", detail)
	}
	result := make(chan error, 1)
	kind := api.EvStart
	if state == api.StBackoffWaiting {
		kind = api.EvIntentUpdate
	}
	c.handleLoopEvent(api.LoopEvent{
		Kind: kind, TaskName: taskName,
		Body: map[string]any{projectDemandAcquireBodyKey: request, idleRespawnResultBodyKey: result},
	})
	select {
	case err := <-result:
		if err != nil {
			if entry, _ := c.tracker.Get(taskName); entry.OrphanPID != 0 {
				c.completeBoundProject(request.activation, err, true)
			}
			return err
		}
	default:
		return errors.New("project start transition produced no result")
	}
	c.projectDemand.mu.Lock()
	owned := request.generation.child.Valid
	c.projectDemand.mu.Unlock()
	if !owned {
		err := errors.New("project start produced no exact child identity")
		c.completeBoundProject(request.activation, err, true)
		return err
	}
	return nil
}

func (c *supervisorController) completeBoundProject(activation *projectDemandActivation, err error, cleanupRequired bool) {
	if drain := activation.complete(err, cleanupRequired); drain != nil {
		if !c.projectDemandWorkers.start(func() { c.runProjectDemandDrain(drain) }) {
			drain.complete(context.Canceled)
		}
	}
}

func (c *supervisorController) runProjectDemandDrain(drain *projectDemandDrain) error {
	ctx, cancel := context.WithTimeout(c.projectDemandLifetime(), api.DefaultReconcileTimeout)
	defer cancel()
	err := c.drainBoundProject(ctx, drain)
	if err != nil && c.events != nil {
		_ = c.events.Emit(api.SupervisorEvent{
			Severity: "error", Source: "lifecycle", Event: "project-demand-drain-failed", TaskName: drain.key().taskName,
			Body: map[string]any{"reason": err.Error()},
		})
	}
	return err
}
