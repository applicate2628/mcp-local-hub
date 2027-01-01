package cli

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

const stopBatchRequestBodyKey = "stop_batch_request"

type stopBatchLoopRequest struct {
	command  api.StopBatchCommandV1
	deadline time.Time
	reply    chan stopBatchLoopResult
}

type stopBatchLoopResult struct {
	err               error
	receipts          []api.StopSettlementReceiptV1
	applicationErrors map[string]string
	joined            bool
	observations      []*stopReceiptObservation
}

// postStopBatchAndSettle submits the transaction to the FIFO and waits for
// the result. After fresh admission, canceling this wait does not cancel the
// Supervisor-owned settlement sweep.
func (c *supervisorController) postStopBatchAndSettle(ctx context.Context, command api.StopBatchCommandV1) (api.StopBatchResultV1, error) {
	result := api.StopBatchResultV1{ProtocolVersion: command.ProtocolVersion, BatchID: command.BatchID, Targets: append([]api.StopBatchTargetV1(nil), command.Targets...), IntentGeneration: command.IntentGeneration, SupervisorIntent: command.SupervisorIntent, UnifiedStops: command.UnifiedStops}
	if c == nil || c.ctx == nil || c.eventLoop == nil || c.tracker == nil {
		return result, fmt.Errorf("supervisor controller runtime unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		// Use the same bounded budget as the stop-batch IPC handler for
		// direct callers. Posting, waiting and settlement share one deadline.
		bounded, cancel := context.WithTimeout(ctx, reconcileHandlerTimeout)
		defer cancel()
		ctx = bounded
		deadline, _ = bounded.Deadline()
	}
	reply := make(chan stopBatchLoopResult, 1)
	request := stopBatchLoopRequest{command: command, deadline: deadline, reply: reply}
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{Kind: evStopBatch, Body: map[string]any{stopBatchRequestBodyKey: request}}); err != nil {
		return result, err
	}
	var admitted stopBatchLoopResult
	select {
	case admitted = <-reply:
	case <-ctx.Done():
		// A queued acknowledgement wins over a racing caller timeout.
		select {
		case admitted = <-reply:
		default:
			return result, ctx.Err()
		}
	}
	if admitted.err != nil {
		return result, admitted.err
	}
	// The caller owns only this ordered copy. Different batches may join
	// overlapping targets and apply their own application errors independently.
	result.Settlements = make([]api.StoppedSettlement, len(result.Targets))
	for i, target := range result.Targets {
		slot := admitted.observations[i]
		select {
		case <-slot.done:
			result.Settlements[i] = slot.row
		case <-ctx.Done():
			// A result already published wins over a racing deadline.
			select {
			case <-slot.done:
				result.Settlements[i] = slot.row
			default:
				result.Settlements[i] = stoppedSettlementContextResult(api.StoppedSettlement{TaskName: target.TaskName}, ctx.Err())
			}
		}
	}
	for i := range result.Settlements {
		if cause := admitted.applicationErrors[result.Settlements[i].TaskName]; cause != "" && result.Settlements[i].State != api.StoppedSettlementStopped {
			result.Settlements[i].State = api.StoppedSettlementFailed
			result.Settlements[i].Reason = api.StoppedSettlementReasonIdentityUnverified
			result.Settlements[i].Error = cause
		}
	}
	return result, nil
}

// A closed done channel publishes one immutable result to every caller
// waiting on this exact durable attempt. There is no per-client worker.
type stopReceiptObservation struct {
	receipt api.StopSettlementReceiptV1
	done    chan struct{}
	row     api.StoppedSettlement
}

// Admission and observer registration share one FIFO turn. No wait for IPC,
// the controller barrier or listener evidence happens on this goroutine.
func (c *supervisorController) handleStopBatchOnLoop(request stopBatchLoopRequest) {
	admitted := c.admitStopBatchOnLoop(request.command)
	if admitted.err == nil {
		admitted.observations = c.observeStopReceiptsOnLoop(admitted.receipts, request.deadline)
	}
	request.reply <- admitted
}

// observeStopReceiptsOnLoop is shared by admissions, compatible joins and
// recovery. The loop alone installs slots. A batch starts one bounded sweep
// for just its unowned rows, retaining the caller's ordering for attached rows.
func (c *supervisorController) observeStopReceiptsOnLoop(receipts []api.StopSettlementReceiptV1, deadline time.Time) []*stopReceiptObservation {
	slots := make([]*stopReceiptObservation, len(receipts))
	var fresh []*stopReceiptObservation
	var bound []api.StopSettlementReceiptV1
	var targets []api.StopBatchTargetV1
	for i, receipt := range receipts {
		if active, ok := c.stopSettlementObservers.Load(receipt.TaskName); ok {
			slot := active.(*stopReceiptObservation)
			if sameStopSettlementAttempt(slot.receipt, receipt) {
				slots[i] = slot
				continue
			}
		}
		slot := &stopReceiptObservation{receipt: receipt, done: make(chan struct{})}
		c.stopSettlementObservers.Store(receipt.TaskName, slot)
		slots[i] = slot
		fresh = append(fresh, slot)
		bound = append(bound, receipt)
		targets = append(targets, api.StopBatchTargetV1{TaskName: receipt.TaskName, ExpectedPort: receipt.Port})
	}
	if len(fresh) == 0 {
		return slots
	}

	c.stopSettlementWorkers.Go(func() {
		defer guardSupervisorGoroutine(c.events, "stop-batch-settlement", "")
		ctx, cancel := context.WithDeadline(c.ctx, deadline)
		defer cancel()
		rows := c.settleStopBatchTargets(ctx, targets, bound)
		for i, slot := range fresh {
			receipt := slot.receipt
			slot.row = rows[i]
			c.stopSettlementObservers.CompareAndDelete(receipt.TaskName, slot)
			// Recovery is another bounded observation. A timeout there must
			// retain the exact same finish-only handoff as the initial sweep.
			if slot.row.State == api.StoppedSettlementIncomplete && c.ctx.Err() == nil {
				c.armStopSettlementRecovery(receipt, true)
			}
			close(slot.done)
		}
	})
	return slots
}

// admitStopBatchOnLoop validates all targets and makes exactly one durable
// receipt mutation before applying the stop transitions on this FIFO turn.
// A refused admission issues no transition or terminate for any target.
func (c *supervisorController) admitStopBatchOnLoop(command api.StopBatchCommandV1) stopBatchLoopResult {
	if command.ProtocolVersion != 1 || command.BatchID == "" || len(command.Targets) == 0 || command.IntentGeneration == 0 || command.SupervisorIntent == nil || command.UnifiedStops == nil || c.intentCache == nil || c.tracker == nil || c.statePath == "" {
		return stopBatchLoopResult{err: fmt.Errorf("invalid or unavailable stop_batch v1")}
	}
	// Admission is deliberately split in two.  This first pass is pure: it
	// validates every target against the command snapshot and current controller
	// state without changing caches, receipts, state-machine state or processes.
	// An invalid Nth row therefore cannot partially select a new intent or issue
	// work for any preceding target.
	if err := c.preflightStopBatch(command); err != nil {
		return stopBatchLoopResult{err: err}
	}
	if c.routeIntake.routeHeld() {
		accepted, _ := c.intentCache.LookupCanonical(api.BuiltinRouteTaskName)
		stop := c.daemonIntent.Lookup(api.BuiltinRouteTaskName)
		for _, target := range command.Targets {
			if target.TaskName != api.BuiltinRouteTaskName {
				continue
			}
			if accepted == nil {
				return stopBatchLoopResult{err: errMCPFrontRouteIntakeHeld}
			}
			port, _ := api.EffectiveDaemonPort(*accepted)
			if port != target.ExpectedPort {
				return stopBatchLoopResult{err: errMCPFrontRouteIntakeHeld}
			}
			// The original stop-batch admission already validated this
			// operator stop. Its target still uses the accepted descriptor.
			stop = command.UnifiedStops.Tasks[target.TaskName]
			break
		}
		command.SupervisorIntent = keepAcceptedMCPFrontRoute(command.SupervisorIntent, accepted, stop)
		command.UnifiedStops = keepAcceptedMCPFrontRouteStops(command.UnifiedStops, stop)
	}
	joined, err := c.joinPendingStopBatch(command)
	if err != nil {
		return stopBatchLoopResult{err: err}
	}
	if joined != nil {
		// A semantically identical stop is already durable and in flight.  The
		// caller joins its existing receipt and uses the ordinary FIFO
		// settlement barrier; it must not allocate a second epoch or issue a
		// duplicate terminate for the same owned generation.
		return stopBatchLoopResult{receipts: joined, joined: true}
	}
	if err := c.selectStopBatchIntent(command); err != nil {
		return stopBatchLoopResult{err: err}
	}
	receipts, err := c.tracker.BeginStopSettlementBatch(c.statePath, command, stopBatchPorts(command))
	if err != nil {
		return stopBatchLoopResult{err: err}
	}
	applicationErrors := make(map[string]string)
	for i, target := range command.Targets {
		descriptor := command.SupervisorIntent.FindSupervisorDaemonByTaskName(target.TaskName)
		if err := c.applyAuthoritativeStopTransition(target.TaskName, descriptor); err != nil {
			applicationErrors[target.TaskName] = err.Error()
			if receipt, ok := c.tracker.StopSettlementReceipt(target.TaskName); ok && sameStopSettlementAttempt(receipts[i], receipt) && receipt.Phase != api.StopSettlementPhaseFailed {
				if _, persistErr := c.tracker.AdvanceStopSettlement(c.statePath, receipt, api.StopSettlementPhaseFailed, api.StopSettlementFailureTerminationFailed, err.Error()); persistErr != nil {
					applicationErrors[target.TaskName] += "; persist failure: " + persistErr.Error()
				}
			}
			c.armStopSettlementRecovery(receipts[i], false)
		}
	}
	return stopBatchLoopResult{receipts: receipts, applicationErrors: applicationErrors}
}

// preflightStopBatch validates every operation prerequisite without side
// effects. It is intentionally kept ahead of selectStopBatchIntent and
// BeginStopSettlementBatch: the latter two persist/select state respectively.
func (c *supervisorController) preflightStopBatch(command api.StopBatchCommandV1) error {
	if c == nil || c.intentCache == nil || c.tracker == nil || strings.TrimSpace(c.statePath) == "" {
		return fmt.Errorf("stop_batch controller prerequisites unavailable")
	}
	if err := c.tracker.StopSettlementIntegrityError(); err != nil {
		return err
	}
	if command.SupervisorIntent.IntentGeneration != command.IntentGeneration {
		return fmt.Errorf("stop_batch intent generation does not match snapshot")
	}
	wantStops := command.SupervisorIntent.StopsAsDaemonIntentFile()
	if !reflect.DeepEqual(wantStops.Tasks, command.UnifiedStops.Tasks) {
		return fmt.Errorf("stop_batch unified stops do not match supervisor intent snapshot")
	}
	if err := c.validateStopBatchIntentSelection(command); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(command.Targets))
	for i, target := range command.Targets {
		canonical := canonicalSupervisorTaskName(target.TaskName)
		if target.TaskName != canonical || target.ExpectedPort <= 0 || target.ExpectedPort > 65535 {
			return fmt.Errorf("invalid stop_batch target at index %d", i)
		}
		if _, duplicate := seen[canonical]; duplicate {
			return fmt.Errorf("duplicate stop_batch target %s", target.TaskName)
		}
		seen[canonical] = struct{}{}
		descriptor := command.SupervisorIntent.FindSupervisorDaemonByTaskName(target.TaskName)
		if descriptor == nil {
			return fmt.Errorf("stop_batch descriptor absent for %s", target.TaskName)
		}
		port, ok := api.EffectiveDaemonPort(*descriptor)
		if !ok || port != target.ExpectedPort {
			return fmt.Errorf("stop_batch descriptor port mismatch for %s", target.TaskName)
		}
		stop, ok := command.UnifiedStops.Tasks[target.TaskName]
		active, _ := stop.IsActiveStop(time.Now().UTC())
		if !ok || stop.Desired != api.IntentDesiredStopped || !active {
			return fmt.Errorf("stop_batch snapshot has no active stopped intent for %s", target.TaskName)
		}
		entry, present := c.tracker.Get(target.TaskName)
		if !stopSettlementAdmissionEntry(entry, present) {
			return fmt.Errorf("stop settlement requires running generation or idle port fence for %s", target.TaskName)
		}
		state := c.stopBatchSMState(target.TaskName)
		failures := c.tracker.CrashCountInWindow(target.TaskName, time.Now().UTC(), c.failureWindow)
		queuedAction, _ := c.queuedActions.Load(target.TaskName)
		queued, _ := queuedAction.(string)
		_, side, _, matched := api.Transition(state, api.EvIntentUpdate, api.SMContext{
			IntentDesired: api.IntentDesiredStopped, IntentIsActiveStop: true, Failures: failures, QueuedAction: queued,
		})
		if !matched {
			return fmt.Errorf("stop_batch has no state transition for %s from %s", target.TaskName, state)
		}
		if strings.Contains(side, "terminate") && c.terminateOutcome == nil && c.terminate == nil {
			return fmt.Errorf("stop_batch terminate implementation unavailable for %s", target.TaskName)
		}
	}
	return nil
}

// joinPendingStopBatch recognizes one whole-batch retry of an existing
// nonfailed settlement.  It intentionally admits no mixed batch: allocating a
// fresh receipt beside an older target would break the original atomic stop
// transaction.  The current controller snapshot, not only the caller's
// snapshot, must still keep every target actively stopped.
func (c *supervisorController) joinPendingStopBatch(command api.StopBatchCommandV1) ([]api.StopSettlementReceiptV1, error) {
	if c == nil || c.intentCache == nil || c.tracker == nil {
		return nil, fmt.Errorf("stop_batch controller prerequisites unavailable")
	}
	current := c.intentCache.Snapshot()
	if current == nil {
		return nil, fmt.Errorf("stop_batch current intent unavailable")
	}
	receipts := make([]api.StopSettlementReceiptV1, 0, len(command.Targets))
	for _, target := range command.Targets {
		receipt, pending := c.tracker.StopSettlementReceipt(target.TaskName)
		if !pending {
			continue
		}
		if receipt.Phase == api.StopSettlementPhaseFailed {
			return nil, fmt.Errorf("stop settlement pending receipt failed for %s", target.TaskName)
		}
		if receipt.Port != target.ExpectedPort {
			return nil, fmt.Errorf("stop settlement pending receipt port mismatch for %s", target.TaskName)
		}
		descriptor := current.FindSupervisorDaemonByTaskName(target.TaskName)
		if descriptor == nil {
			return nil, fmt.Errorf("stop settlement pending descriptor absent for %s", target.TaskName)
		}
		port, ok := api.EffectiveDaemonPort(*descriptor)
		if !ok || port != target.ExpectedPort {
			return nil, fmt.Errorf("stop settlement pending current descriptor port mismatch for %s", target.TaskName)
		}
		stop, present := current.Stops[target.TaskName]
		active, _ := stop.IsActiveStop(time.Now().UTC())
		if !present || stop.Desired != api.IntentDesiredStopped || !active {
			return nil, fmt.Errorf("stop settlement pending current intent is not actively stopped for %s", target.TaskName)
		}
		entry, present := c.tracker.Get(target.TaskName)
		if !present || !stopReceiptRecoveryIdentityMatches(receipt, receipt.Phase, entry) {
			return nil, fmt.Errorf("stop settlement pending runtime generation mismatch for %s", target.TaskName)
		}
		receipts = append(receipts, receipt)
	}
	if len(receipts) == 0 {
		return nil, nil
	}
	if len(receipts) != len(command.Targets) {
		return nil, fmt.Errorf("stop settlement pending for only part of stop_batch")
	}
	return receipts, nil
}

func stopBatchPorts(command api.StopBatchCommandV1) map[string]int {
	ports := make(map[string]int, len(command.Targets))
	for _, target := range command.Targets {
		ports[canonicalSupervisorTaskName(target.TaskName)] = target.ExpectedPort
	}
	return ports
}

func (c *supervisorController) stopBatchSMState(taskName string) api.SMState {
	if c != nil {
		if raw, ok := c.smStates.Load(taskName); ok {
			if state, ok := raw.(api.SMState); ok {
				return state
			}
		}
	}
	return api.StIdle
}

// selectStopBatchIntent makes the command's durable snapshot the controller
// source before any receipt or termination mutation. A newer command refreshes
// the caches synchronously on this FIFO. An older command is rejected only
// when the newer selected intent would keep one of its targets running; this
// preserves an already-stopped operation without letting it revive a target.
func (c *supervisorController) selectStopBatchIntent(command api.StopBatchCommandV1) error {
	if err := c.validateStopBatchIntentSelection(command); err != nil {
		return err
	}
	current := c.intentCache.Snapshot()
	if current != nil && current.IntentGeneration > command.IntentGeneration {
		for _, target := range command.Targets {
			stop, active := current.Stops[target.TaskName]
			if !active {
				return fmt.Errorf("stop_batch command generation %d is older than current running intent %d for %s", command.IntentGeneration, current.IntentGeneration, target.TaskName)
			}
			isStop, _ := stop.IsActiveStop(time.Now().UTC())
			if !isStop || stop.Desired != api.IntentDesiredStopped {
				return fmt.Errorf("stop_batch command generation %d is older than current running intent %d for %s", command.IntentGeneration, current.IntentGeneration, target.TaskName)
			}
		}
		return nil
	}
	if current == nil || current.IntentGeneration <= command.IntentGeneration {
		c.intentCache.Refresh(command.SupervisorIntent)
		if c.daemonIntent != nil {
			c.daemonIntent.Refresh(command.UnifiedStops)
		}
	}
	return nil
}

// validateStopBatchIntentSelection is the read-only counterpart to
// selectStopBatchIntent. Keeping this check separate prevents a later target
// validation error from changing the selected cache generation.
func (c *supervisorController) validateStopBatchIntentSelection(command api.StopBatchCommandV1) error {
	if c == nil || c.intentCache == nil {
		return fmt.Errorf("stop_batch intent cache unavailable")
	}
	current := c.intentCache.Snapshot()
	if current != nil && current.IntentGeneration > command.IntentGeneration {
		for _, target := range command.Targets {
			stop, active := current.Stops[target.TaskName]
			if !active {
				return fmt.Errorf("stop_batch command generation %d is older than current running intent %d for %s", command.IntentGeneration, current.IntentGeneration, target.TaskName)
			}
			isStop, _ := stop.IsActiveStop(time.Now().UTC())
			if !isStop || stop.Desired != api.IntentDesiredStopped {
				return fmt.Errorf("stop_batch command generation %d is older than current running intent %d for %s", command.IntentGeneration, current.IntentGeneration, target.TaskName)
			}
		}
	}
	return nil
}

// applyAuthoritativeStopTransition is the controller-owned stop transition for
// one admitted batch target. It intentionally does not recurse through the
// generic event dispatcher: the batch snapshot is already selected and the
// transition/terminate happens on this FIFO turn, without waiting for an
// intent watcher or an unrelated EvIntentUpdate.
func (c *supervisorController) applyAuthoritativeStopTransition(taskName string, descriptor *api.SupervisorDaemon) error {
	if c == nil || descriptor == nil {
		return fmt.Errorf("stop_batch descriptor unavailable for %s", taskName)
	}
	currentState := api.StIdle
	if raw, ok := c.smStates.Load(taskName); ok {
		if state, ok := raw.(api.SMState); ok {
			currentState = state
		}
	}
	failures := 0
	if c.tracker != nil {
		failures = c.tracker.CrashCountInWindow(taskName, time.Now().UTC(), c.failureWindow)
	}
	queuedAction := ""
	if raw, ok := c.queuedActions.Load(taskName); ok {
		queuedAction, _ = raw.(string)
	}
	newState, side, persistBefore, matched := api.Transition(currentState, api.EvIntentUpdate, api.SMContext{
		IntentDesired: api.IntentDesiredStopped, IntentIsActiveStop: true, Failures: failures, QueuedAction: queuedAction,
	})
	if !matched {
		return fmt.Errorf("stop_batch has no state transition for %s from %s", taskName, currentState)
	}
	c.recordMatchedTransition(taskName, currentState, newState, side)
	if persistBefore && c.tracker != nil && c.statePath != "" {
		if err := persistDaemonRuntimeTracker(c.events, c.tracker, c.statePath, taskName); err != nil {
			return err
		}
	}
	return c.executeSideEffect(side, newState, descriptor, api.LoopEvent{Kind: api.EvIntentUpdate, TaskName: taskName})
}
