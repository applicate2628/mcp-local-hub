package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

const forceStopRequestBodyKey = "force_stop_request"

type forceStopLoopRequest struct {
	ctx     context.Context
	command api.ForceStopCommandV1
	reply   chan api.ForceStopResultV1
	removal *forceStopRemovalCapture
}

func handleForceStop(conn net.Conn, req api.IPCRequest, deps ipcDispatchDeps) error {
	var command api.ForceStopCommandV1
	raw, err := json.Marshal(req.Args["command"])
	if err == nil {
		err = json.Unmarshal(raw, &command)
	}
	if err == nil {
		err = api.ValidateForceStopCommandV1(command)
	}
	if err == nil && ((req.Cmd == "force_stop") != (command.RemovalPhase == "")) {
		err = errors.New("removal phases require the force_stop_removed verb")
	}
	if err != nil {
		return writeIPCFrame(conn, api.IPCResponse{ID: req.ID, Error: &api.IPCErr{Code: api.ForceStopInvalidRequest, Message: err.Error()}, Final: true})
	}
	var ctrl *supervisorController
	if deps.controllerProvider != nil {
		ctrl = deps.controllerProvider()
	}
	// The existing connection handler owns this bounded request. Disconnecting
	// does not issue a second action or transfer custody to the client.
	ctx, cancel := context.WithTimeout(baseReconcileContext(deps), daemonCreatorTerminalObservationBudget)
	defer cancel()
	result := ctrl.postForceStopWithRemoval(ctx, command, deps.forceStopRemoval)
	return writeIPCFrame(conn, api.IPCResponse{ID: req.ID, OK: true, Result: result, Final: true})
}

func forceStopRefusal(command api.ForceStopCommandV1, reason string, cause error) api.ForceStopResultV1 {
	return api.ForceStopResultV1{ProtocolVersion: command.ProtocolVersion, Target: command.Target,
		State: api.ForceStopRefused, Reason: reason, Action: "not-requested", PortState: "not_observed", Error: cause.Error()}
}

func (c *supervisorController) postForceStop(ctx context.Context, command api.ForceStopCommandV1) api.ForceStopResultV1 {
	return c.postForceStopWithRemoval(ctx, command, nil)
}

func (c *supervisorController) postForceStopWithRemoval(ctx context.Context, command api.ForceStopCommandV1, removal *forceStopRemovalCapture) api.ForceStopResultV1 {
	if c == nil || c.eventLoop == nil || c.tracker == nil {
		return forceStopRefusal(command, api.ForceStopOwnerUnavailable, errors.New("Supervisor controller is unavailable"))
	}
	reply := make(chan api.ForceStopResultV1, 1)
	request := forceStopLoopRequest{ctx: ctx, command: command, reply: reply, removal: removal}
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{Kind: evForceStop, Body: map[string]any{forceStopRequestBodyKey: request}}); err != nil {
		return forceStopRefusal(command, api.ForceStopControllerBusy, err)
	}
	return receiveForceStopReply(ctx, command, reply)
}

func receiveForceStopReply(ctx context.Context, command api.ForceStopCommandV1, reply <-chan api.ForceStopResultV1) api.ForceStopResultV1 {
	select {
	case result := <-reply:
		return result
	case <-ctx.Done():
		// Prefer a reply published before the deadline was observed.
		select {
		case result := <-reply:
			return result
		default:
		}
		result := forceStopRefusal(command, api.ForceStopClosureIncomplete, ctx.Err())
		result.State, result.Action = api.ForceStopIncomplete, "requested-unknown"
		return result
	}
}

// The FIFO admits and completes at most one bounded terminal operation. It
// never posts a synthetic exit or restart: the original waiter remains the
// only publisher. Concurrent lifecycle requests cannot retarget this action.
func (c *supervisorController) forceStopOnLoop(ctx context.Context, command api.ForceStopCommandV1) api.ForceStopResultV1 {
	return c.forceStopWithRemovalOnLoop(ctx, command, nil)
}

// This slot belongs to one authenticated IPC connection. It is a reference to
// the existing creator record, not native authority reconstructed from a tuple.
// The record already survives tracker retirement. Closing an unused slot only
// releases that reference; it neither terminates nor changes running intent.
type forceStopRemovalCapture struct {
	mu      sync.Mutex
	closed  bool
	records *daemonCreatorRecords
	owner   *supervisorController
	entry   *daemonCreatorOperation
	target  api.ForceStopTargetV1
}

func (capture *forceStopRemovalCapture) close() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.closed = true
	if capture.entry != nil {
		capture.records.releaseRemoval(capture.entry)
		capture.entry = nil
	}
}

func (c *supervisorController) forceStopWithRemovalOnLoop(ctx context.Context, command api.ForceStopCommandV1, capture *forceStopRemovalCapture) api.ForceStopResultV1 {
	if err := api.ValidateForceStopCommandV1(command); err != nil {
		return forceStopRefusal(command, api.ForceStopInvalidRequest, err)
	}
	if err := ctx.Err(); err != nil {
		return forceStopRefusal(command, api.ForceStopControllerBusy, err)
	}
	if runtime.GOOS != "windows" {
		return forceStopRefusal(command, api.ForceStopUnsupported, errors.New("original creator tree termination is unavailable on this platform"))
	}
	if c.daemonCreators == nil {
		return forceStopRefusal(command, api.ForceStopOwnerUnavailable, errors.New("this Supervisor has no original daemon creators"))
	}
	if command.RemovalPhase != "" {
		if capture == nil {
			return forceStopRefusal(command, api.ForceStopOwnerUnavailable, errors.New("removal requires the original connection's capture"))
		}
		capture.mu.Lock()
		defer capture.mu.Unlock()
		if capture.closed || (capture.entry != nil && (capture.target != command.Target || capture.owner != c)) {
			return forceStopRefusal(command, api.ForceStopGenerationChanged, errors.New("removal capture is closed or belongs to another original generation"))
		}
		if command.RemovalPhase == api.ForceStopRetainRemoved {
			if capture.entry == nil {
				operation, refusal := c.selectForceStopOperation(ctx, command, true)
				if refusal != nil {
					return *refusal
				}
				capture.records, capture.owner, capture.entry, capture.target = c.daemonCreators, c, operation, command.Target
			}
			return api.ForceStopResultV1{ProtocolVersion: 1, Target: command.Target,
				State: api.ForceStopRetained, Reason: api.ForceStopRetained, Action: "not-requested", PortState: "not_observed"}
		}
		if capture.entry == nil {
			return forceStopRefusal(command, api.ForceStopOwnerUnavailable, errors.New("removal was not captured before descriptor mutation on this connection"))
		}
		if c.intentCache == nil {
			return forceStopRefusal(command, api.ForceStopControllerBusy, errors.New("current descriptor snapshot is unavailable"))
		}
		return c.completeForceStopOperation(ctx, command, capture.entry)
	}
	operation, refusal := c.selectForceStopOperation(ctx, command, false)
	if refusal != nil {
		return *refusal
	}
	return c.completeForceStopOperation(ctx, command, operation)
}

func (c *supervisorController) selectForceStopOperation(ctx context.Context, command api.ForceStopCommandV1, retainRemoved bool) (*daemonCreatorOperation, *api.ForceStopResultV1) {
	refuse := func(reason string, cause error) (*daemonCreatorOperation, *api.ForceStopResultV1) {
		result := forceStopRefusal(command, reason, cause)
		return nil, &result
	}
	// Exact duplicates join the retained result even after the tracker advances
	// to a successor. They never select the successor or repeat a native action.
	operation, repeated := c.daemonCreators.forceStopOperation(command.Target)
	if !repeated || retainRemoved {
		if c.tracker == nil || c.intentCache == nil || (c.graceful != nil && c.graceful.InProgress()) {
			return refuse(api.ForceStopControllerBusy, errors.New("Supervisor is unavailable or draining"))
		}
		if err := c.tracker.StopSettlementIntegrityError(); err != nil {
			return refuse(api.ForceStopControllerBusy, err)
		}
		if _, pending := c.tracker.StopSettlementReceipt(command.Target.TaskName); pending {
			return refuse(api.ForceStopControllerBusy, errors.New("terminal stop settlement is already in progress"))
		}
		state, present := c.GetSMState(command.Target.TaskName)
		if !present || state != api.StRunning {
			return refuse(api.ForceStopNotRunning, fmt.Errorf("task is not a running creator generation (state %s)", state))
		}
		descriptor, found := c.intentCache.LookupCanonical(command.Target.TaskName)
		if !found || !api.ForceStopDescriptorMatches(command.Target, descriptor) {
			return refuse(api.ForceStopGenerationChanged, errors.New("task missing or descriptor changed"))
		}
		port, _ := api.EffectiveDaemonPort(*descriptor)
		if port != command.Target.ExpectedPort {
			return refuse(api.ForceStopGenerationChanged, errors.New("task descriptor port changed"))
		}
		if c.daemonIntent != nil {
			stop := c.daemonIntent.Lookup(command.Target.TaskName)
			if active, _ := stop.IsActiveStop(time.Now().UTC()); active {
				return refuse(api.ForceStopIntentStopped, errors.New("task has an active stopped intent"))
			}
		}
		entry, found := c.tracker.Get(command.Target.TaskName)
		if !found || !forceStopTargetMatchesEntry(command.Target, entry) {
			return refuse(api.ForceStopGenerationChanged, errors.New("runtime generation changed since status"))
		}
		if operation == nil || operation.owner == nil {
			return refuse(api.ForceStopOwnerUnavailable, errors.New("original creator was not retained for this generation"))
		}
		owner := operation.owner
		identity, err := owner.ObserveCreatorIdentity(ctx)
		if err != nil {
			return refuse(api.ForceStopOwnerUnavailable, err)
		}
		observed := identity.Snapshot()
		if !observed.OriginalJobBound || !observed.RootWaitKnown || observed.OriginalPID != command.Target.PID || observed.OriginalStartedAt != command.Target.StartedAt {
			return refuse(api.ForceStopGenerationChanged, errors.New("retained creator identity differs from requested generation"))
		}
		c.daemonCreators.mu.Lock()
		unsupported := operation != nil && operation.unsupported
		available := operation.owner == owner && !unsupported && !operation.starting && c.daemonCreators.matchesTargetLocked(operation, command.Target)
		otherTermination := available && operation.otherTerminationSelected
		if available && !otherTermination {
			if retainRemoved {
				operation.removalTarget = &command.Target
				operation.removalRetainers++
			} else {
				operation.forceStopTarget = &command.Target
			}
		}
		c.daemonCreators.mu.Unlock()
		if unsupported {
			return refuse(api.ForceStopUnsupported, errors.New("this generation has no native original creator capability"))
		}
		if !available {
			return refuse(api.ForceStopOwnerUnavailable, errors.New("original creator was not retained for this generation"))
		}
		if otherTermination {
			return refuse(api.ForceStopControllerBusy, errors.New("another lifecycle path already selected termination for this generation"))
		}
	}
	return operation, nil
}

func (c *supervisorController) completeForceStopOperation(ctx context.Context, command api.ForceStopCommandV1, operation *daemonCreatorOperation) api.ForceStopResultV1 {
	var terminal *process.CreatorTerminalResult
	var err error
	if command.RemovalPhase == api.ForceStopCompleteRemoved {
		terminal, err = c.daemonCreators.completeRemovedTerminal(ctx, operation, command.Target, c.intentCache)
	} else {
		terminal, err = c.daemonCreators.completeTerminal(ctx, operation, operation.owner.TerminateCreatorAndWait)
	}
	result := api.ForceStopResultV1{ProtocolVersion: command.ProtocolVersion, Target: command.Target,
		State: api.ForceStopIncomplete, Reason: api.ForceStopClosureIncomplete, Action: "not-requested", PortState: "not_observed"}
	if terminal != nil {
		snapshot := terminal.Snapshot()
		result.RootExited, result.TreeClosed, result.HandlesClosed = snapshot.Root.Known, snapshot.CurrentMembersExited, snapshot.HandlesClosed
		result.Action = snapshot.Action
		if snapshot.Root.OriginalPID != command.Target.PID || snapshot.Root.OriginalStartedAt != command.Target.StartedAt {
			err = errors.Join(err, errors.New("original creator terminal receipt does not match the selected generation"))
		}
		if terminal.Closure() != nil && err == nil {
			result.State, result.Reason = api.ForceStopClosed, api.ForceStopClosed
		}
	}
	if result.State != api.ForceStopClosed {
		if err == nil {
			err = errors.New("original creator terminal receipt is incomplete")
		}
		result.Error = err.Error()
		return result
	}
	if command.Target.ExpectedPort == 0 {
		result.PortState = "unspecified"
		return result
	}
	pid, occupied, probeErr := api.LoopbackPortOwnerPIDContext(ctx, command.Target.ExpectedPort)
	switch {
	case probeErr != nil:
		result.PortState, result.PortError = "unknown", probeErr.Error()
	case occupied:
		result.PortState, result.PortOwnerPID = "occupied", pid
	default:
		result.PortState = "free"
	}
	return result
}

func forceStopTargetMatchesEntry(target api.ForceStopTargetV1, entry DaemonRuntimeEntry) bool {
	return target.PID == entry.CurrentPID && target.PIDGeneration == entry.PIDGeneration && target.StartedAt == entry.StartedAt.UTC().Format(time.RFC3339Nano)
}

// This is selection over already retained creators, never OpenProcess by PID.
func (r *daemonCreatorRecords) forceStopOperation(target api.ForceStopTargetV1) (*daemonCreatorOperation, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, operation := range r.operations {
		if canonicalSupervisorTaskName(operation.task) == target.TaskName && operation.generation == target.PIDGeneration &&
			operation.pid == target.PID && operation.startedAt.UTC().Format(time.RFC3339Nano) == target.StartedAt {
			return operation, operation.forceStopTarget != nil && *operation.forceStopTarget == target &&
				(operation.terminalAttempt == nil || !operation.terminalAttempt.canceledBeforeEntry())
		}
	}
	return nil, false
}

// Called under records.mu after native observation or while receiving a
// capture. The tracker may already describe a successor, never use it here.
func (r *daemonCreatorRecords) matchesTargetLocked(op *daemonCreatorOperation, target api.ForceStopTargetV1) bool {
	if op == nil || op.generation != target.PIDGeneration || op.pid != target.PID ||
		canonicalSupervisorTaskName(op.task) != target.TaskName || op.startedAt.UTC().Format(time.RFC3339Nano) != target.StartedAt ||
		(op.removalTarget != nil && *op.removalTarget != target) || (op.forceStopTarget != nil && *op.forceStopTarget != target) {
		return false
	}
	for _, candidate := range r.operations {
		if candidate == op {
			return true
		}
	}
	return false
}

func (r *daemonCreatorRecords) releaseRemoval(op *daemonCreatorOperation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	op.removalRetainers--
	if op.removalRetainers == 0 {
		op.removalTarget = nil
	}
}

// A capture is passive. Only the confirmed-removal path may claim it;
// routine stops and restarts still use the ordinary lifecycle policy.
func (r *daemonCreatorRecords) reapCapturedRemoval(ctx context.Context, descriptor *api.SupervisorDaemon, expected terminationExpectedTuple) (terminationOutcome, bool) {
	if r == nil {
		return terminationOutcome{}, false
	}
	r.mu.Lock()
	var original *daemonCreatorOperation
	var target api.ForceStopTargetV1
	for _, op := range r.operations {
		if op.removalTarget == nil || op.removalTarget.TaskName != canonicalSupervisorTaskName(descriptor.TaskName) {
			continue
		}
		if expected.Valid && op.pid == expected.PID && op.generation == expected.PIDGeneration && op.startedAt.UTC().Format(time.RFC3339Nano) == expected.StartedAt {
			// The confirmed reaper receives its own reference while the
			// connection is still live. Its own admission still checks disk.
			op.removalRetainers++
			original, target = op, *op.removalTarget
			break
		}
	}
	r.mu.Unlock()
	if original == nil {
		return terminationOutcome{}, false
	}
	defer r.releaseRemoval(original)
	outcome := terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected}
	if !api.ForceStopDescriptorMatches(target, descriptor) {
		outcome.Cause = errors.New("removed descriptor differs from the retained original")
		return outcome, true
	}
	callCtx, cancel := context.WithTimeout(ctx, daemonCreatorTerminalObservationBudget)
	defer cancel()
	terminal, err := r.completeRemovedTerminal(callCtx, original, target, nil)
	if err != nil || terminal == nil || terminal.Closure() == nil {
		outcome.Cause = errors.Join(err, errors.New("retained removal incomplete"))
		return outcome, true
	}
	exit := terminal.Snapshot().Root
	if !exit.Known || exit.OriginalPID != target.PID || exit.OriginalStartedAt != target.StartedAt {
		outcome.Cause = errors.New("removal receipt differs from original generation")
		return outcome, true
	}
	outcome.Kind = terminationOutcomeAlreadyExited
	return outcome, true
}

// Both the reconciliation path and the connection-bound completion must
// exclude re-addition at the instant of selection. Never wait for a writer
// from the Supervisor loop. The client releases its mutation lease before IPC.
func (r *daemonCreatorRecords) completeRemovedTerminal(ctx context.Context, op *daemonCreatorOperation, target api.ForceStopTargetV1, cache *IntentCache) (result *process.CreatorTerminalResult, retErr error) {
	// A completed or in-flight action needs no new permission to read its
	// original receipt. In particular a later writer cannot hide that result.
	r.mu.Lock()
	if r.matchesTargetLocked(op, target) && op.removalTarget != nil && op.removalRetainers > 0 {
		if a := op.terminalAttempt; a != nil && !a.canceledBeforeEntry() {
			r.mu.Unlock()
			return a.wait(ctx)
		}
	}
	r.mu.Unlock()
	if cache != nil {
		if _, present := cache.LookupCanonical(target.TaskName); present {
			return nil, errors.New("descriptor still present or reappeared in current intent")
		}
	}
	lease, err := api.TryAcquireStateFileObservedLease(ctx, r.removalIntentPath)
	if lease != nil {
		defer func() {
			proof, closeErr := lease.CloseObserved()
			retErr = errors.Join(retErr, closeErr, proof.Validate(lease))
		}()
	}
	if err != nil {
		return nil, err
	}
	current, err := api.ReadSupervisorIntentIfPresentObserved(ctx, r.removalIntentPath)
	if err != nil {
		return nil, err
	}
	if _, present := taskNameSetFromIntent(current)[target.TaskName]; present {
		return nil, errors.New("descriptor present on disk; removal cleanup refused")
	}
	r.mu.Lock()
	if !r.matchesTargetLocked(op, target) || op.removalTarget == nil || op.removalRetainers <= 0 || op.owner == nil || op.otherTerminationSelected {
		r.mu.Unlock()
		return nil, errors.New("original removal owner is no longer retained")
	}
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return nil, err
	}
	op.forceStopTarget = &target
	return r.completeTerminalLocked(ctx, op, op.owner.TerminateCreatorAndWait)
}

type daemonCreatorTerminalAttempt struct {
	done           chan struct{}
	observedWaiter bool // guarded by daemonCreatorRecords.mu
	result         *process.CreatorTerminalResult
	err            error
}

func (a *daemonCreatorTerminalAttempt) wait(ctx context.Context) (*process.CreatorTerminalResult, error) {
	select {
	case <-a.done:
	case <-ctx.Done():
		// A result already published belongs to this waiter even when the
		// cancellation signal and completion become observable together.
		select {
		case <-a.done:
		default:
			return nil, ctx.Err()
		}
	}
	return a.result, a.err
}

// The attempt stays attached even after a canceled admission. A late exit
// waiter must distinguish that handoff from first-time natural settlement.
// Read only under daemonCreatorRecords.mu.
func (a *daemonCreatorTerminalAttempt) canceledBeforeEntry() bool {
	return a.result == nil && process.CreatorTerminalCanceledBeforeEntry(a.err)
}

type daemonTerminalAction func(context.Context) (*process.CreatorTerminalResult, error)

// Each caller keeps its own attempt receipt. Only direct cancellation before
// the creator's admission boundary permits a later attempt.
func (r *daemonCreatorRecords) completeTerminal(ctx context.Context, operation *daemonCreatorOperation, finish daemonTerminalAction) (*process.CreatorTerminalResult, error) {
	r.mu.Lock()
	return r.completeTerminalLocked(ctx, operation, finish)
}

// Takes ownership of the lock and drops it before waiting or entering the owner.
func (r *daemonCreatorRecords) completeTerminalLocked(ctx context.Context, operation *daemonCreatorOperation, finish daemonTerminalAction) (*process.CreatorTerminalResult, error) {
	if a := operation.terminalAttempt; a != nil && (a.observedWaiter || !a.canceledBeforeEntry()) {
		r.mu.Unlock()
		return a.wait(ctx)
	}
	a := &daemonCreatorTerminalAttempt{done: make(chan struct{})}
	operation.terminalAttempt = a
	r.mu.Unlock()
	result, err := finish(ctx)
	r.mu.Lock()
	a.result, a.err = result, err
	operation.terminal, operation.terminalErr = result, err
	close(a.done)
	r.mu.Unlock()
	return result, err
}

// The natural waiter may be the last retained owner available to settle the original.
func (r *daemonCreatorRecords) completeObservedCreatorTerminal(ctx context.Context, operation *daemonCreatorOperation, owner *process.ProvisionalProcess, root process.CreatorRootExitSnapshot, finish daemonTerminalAction) (*process.CreatorTerminalResult, error) {
	r.mu.Lock()
	a := operation.terminalAttempt
	if a == nil || a.observedWaiter {
		return r.completeTerminalLocked(ctx, operation, finish)
	}
	// While the original exit waiter is joining, a competing force request
	// must not take the slot between a no-entry receipt and its handoff.
	a.observedWaiter = true
	r.mu.Unlock()
	result, err := a.wait(ctx)
	r.mu.Lock()
	a.observedWaiter = false
	// A force attempt can only have been admitted after matching its target
	// to both the recorded generation and the original held creation time.
	// Do not relax that check for a fallback tracker timestamp. A first
	// natural exit (no attempt above) still settles through its own creator.
	if operation.terminalAttempt == a && a.canceledBeforeEntry() {
		if ctx.Err() == nil && root.Known && owner != nil && operation.owner == owner &&
			operation.generation > 0 && operation.pid == root.OriginalPID &&
			operation.startedAt.UTC().Format(time.RFC3339Nano) == root.OriginalStartedAt {
			for _, retained := range r.operations {
				if retained == operation {
					return r.completeTerminalLocked(ctx, operation, finish)
				}
			}
		}
	}
	r.mu.Unlock()
	return result, err
}

// Other lifecycle requests may arrive after force-stop and before its real
// child-exit event is consumed. They join that generation's outcome and must
// not issue a second numerical termination, even after an incomplete action.
func guardForceStopTermination(records *daemonCreatorRecords, next terminationOutcomeFunc) terminationOutcomeFunc {
	return func(descriptor api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
		if records != nil {
			records.mu.Lock()
			var operation *daemonCreatorOperation
			for _, candidate := range records.operations {
				if canonicalSupervisorTaskName(candidate.task) != expected.CanonicalTaskName {
					continue
				}
				matches := expected.Valid && candidate.pid == expected.PID && candidate.generation == expected.PIDGeneration && candidate.startedAt.UTC().Format(time.RFC3339Nano) == expected.StartedAt
				if candidate.forceStopTarget != nil && (!expected.Valid || matches) {
					operation = candidate
				} else if matches {
					// Startup reconciliation also calls this closure off the FIFO.
					// Reserve that selection before releasing the record lock so
					// force-stop cannot race an already entered legacy action.
					candidate.otherTerminationSelected = true
				}
			}
			var terminal *process.CreatorTerminalResult
			var err error
			if operation != nil {
				terminal, err = operation.terminal, operation.terminalErr
			}
			records.mu.Unlock()
			if operation != nil {
				if expected.Valid && terminal != nil && terminal.Closure() != nil && err == nil {
					return terminationOutcome{Kind: terminationOutcomeAlreadyExited, Expected: expected}
				}
				return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: errors.Join(err, errors.New("original force-stop result is pending or incomplete; another termination is forbidden"))}
			}
		}
		return next(descriptor, expected)
	}
}
