package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

type targetSettlementLivenessProbeFunc func(
	ctx context.Context,
	d api.SupervisorDaemon,
	entry DaemonRuntimeEntry,
	now time.Time,
) supervisorLivenessVerdict

type targetSettlementWaitFunc func(context.Context) error

const (
	stopSettlementRecoveryRetryDelay = time.Second
	stopSettlementRecoveryRequestKey = "stop_settlement_recovery_request"
)

type stopSettlementRecoveryRequest struct {
	receipt    api.StopSettlementReceiptV1
	finishOnly bool
}

type stopSettlementRetryDecision struct {
	retry         bool
	operatorBlock bool
}

// stopSettlementRetryPolicy is the sole controller retry policy for durable
// stop failures. It is intentionally keyed by the closed enum; FailureDetail
// is diagnostics only and must never decide retry behavior.
var stopSettlementRetryPolicy = map[api.StopSettlementFailureClass]stopSettlementRetryDecision{
	api.StopSettlementFailureProcessAlive:       {retry: true},
	api.StopSettlementFailureListenerAlive:      {retry: true},
	api.StopSettlementFailureSettlementTimeout:  {retry: true},
	api.StopSettlementFailureSettlementCanceled: {retry: true},
	api.StopSettlementFailureIdentityUnverified: {operatorBlock: true},
	api.StopSettlementFailureRuntimeReplaced:    {operatorBlock: true},
	api.StopSettlementFailureTerminationFailed:  {retry: true},
	api.StopSettlementFailurePersistence:        {operatorBlock: true},
}

// reserveStopSettlementRecovery keeps the existing one-slot-per-task queue,
// but binds each owner to a single receipt attempt rather than the task name.
// A replacement can reserve the same slot; an earlier timer/event can no
// longer run or release the replacement's slot.
func (c *supervisorController) reserveStopSettlementRecovery(receipt api.StopSettlementReceiptV1, finishOnly bool) *stopSettlementRecoveryRequest {
	key := receipt.TaskName
	request := &stopSettlementRecoveryRequest{receipt: receipt, finishOnly: finishOnly}
	for {
		armed, exists := c.stopSettlementRecoveryArmed.Load(key)
		current, pending := c.tracker.StopSettlementReceipt(key)
		if !pending || !sameStopSettlementAttempt(receipt, current) {
			return nil
		}
		if !exists {
			if _, loaded := c.stopSettlementRecoveryArmed.LoadOrStore(key, request); !loaded {
				return request
			}
			continue
		}
		previous := armed.(*stopSettlementRecoveryRequest)
		if sameStopSettlementAttempt(previous.receipt, receipt) &&
			(!previous.finishOnly || finishOnly || c.stopSettlementAwaitingOwnedExit(current)) {
			return nil
		}
		if c.stopSettlementRecoveryArmed.CompareAndSwap(key, previous, request) {
			return request
		}
	}
}

func (c *supervisorController) enqueueStopSettlementRecovery(ctx context.Context, taskName string) error {
	if c == nil || c.eventLoop == nil || c.tracker == nil {
		return fmt.Errorf("stop settlement controller unavailable")
	}
	if receipt, pending := c.tracker.StopSettlementReceipt(taskName); pending {
		if request := c.reserveStopSettlementRecovery(receipt, false); request != nil {
			return c.postStopSettlementRecovery(ctx, request)
		}
	}
	return nil
}

func (c *supervisorController) postStopSettlementRecovery(ctx context.Context, request *stopSettlementRecoveryRequest) error {
	key := request.receipt.TaskName
	if armed, _ := c.stopSettlementRecoveryArmed.Load(key); armed != request {
		return nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			c.stopSettlementRecoveryArmed.CompareAndDelete(key, request)
			return err
		}
	}
	event := api.LoopEvent{Kind: evStopSettlementRecovery, TaskName: key, Body: map[string]any{stopSettlementRecoveryRequestKey: request}}
	if err := c.eventLoop.PostCtx(ctx, event); err != nil {
		c.stopSettlementRecoveryArmed.CompareAndDelete(key, request)
		return err
	}
	return nil
}

func (c *supervisorController) enqueuePendingStopSettlementRecovery(ctx context.Context) {
	if c == nil || c.tracker == nil {
		return
	}
	for _, receipt := range c.tracker.PendingStopSettlements() {
		_ = c.enqueueStopSettlementRecovery(ctx, receipt.TaskName)
	}
}

func (c *supervisorController) armStopSettlementRecovery(receipt api.StopSettlementReceiptV1, finishOnly bool) {
	if c == nil || c.ctx == nil || c.ctx.Err() != nil || c.eventLoop == nil || c.tracker == nil {
		return
	}
	request := c.reserveStopSettlementRecovery(receipt, finishOnly)
	if request == nil {
		return
	}
	time.AfterFunc(stopSettlementRecoveryRetryDelay, func() {
		_ = c.postStopSettlementRecovery(c.ctx, request)
	})
}

// stopSettlementAwaitingOwnedExit identifies an exact tracked stop whose runtime
// is idle but whose owned Wait has not yet advanced the durable receipt.
func (c *supervisorController) stopSettlementAwaitingOwnedExit(receipt api.StopSettlementReceiptV1) bool {
	if receipt.Mode != "stop" || receipt.Phase != api.StopSettlementPhaseStopRequested ||
		!c.loadReapMarkerCanonical(&c.reaperOutstanding, receipt.TaskName) {
		return false
	}
	entry, present := c.tracker.Get(receipt.TaskName)
	return present && entry.State == daemonRuntimeStateIdle && entry.CurrentPID == 0 &&
		entry.PIDGeneration == receipt.PIDGeneration
}

// runStopSettlementRecoveryOnLoop keeps a finishing obligation until the
// matching owned exit is recorded, without retrying termination or starting
// a timer for that exit.
func (c *supervisorController) runStopSettlementRecoveryOnLoop(request *stopSettlementRecoveryRequest) {
	key := request.receipt.TaskName
	if armed, _ := c.stopSettlementRecoveryArmed.Load(key); armed != request {
		return
	}
	if c.ctx == nil || c.ctx.Err() != nil || c.tracker == nil {
		c.stopSettlementRecoveryArmed.CompareAndDelete(key, request)
		return
	}
	if current, pending := c.tracker.StopSettlementReceipt(key); pending &&
		sameStopSettlementAttempt(request.receipt, current) && current.Phase == api.StopSettlementPhaseStopRequested {
		if request.finishOnly {
			return
		}
		if c.stopSettlementAwaitingOwnedExit(current) {
			// A busy listener at the deadline can leave a generic ticket
			// without a durable Failed revision. Keep the slot for the
			// exact owned Wait instead of consuming it as a live retry.
			finishing := *request
			finishing.finishOnly = true
			c.stopSettlementRecoveryArmed.CompareAndSwap(key, request, &finishing)
			return
		}
	}
	if !c.stopSettlementRecoveryArmed.CompareAndDelete(key, request) {
		return
	}
	receipt, ok := c.recoverStopReceiptOnLoop(request)
	if !ok {
		return
	}
	c.observeStopReceiptsOnLoop([]api.StopSettlementReceiptV1{receipt}, time.Now().Add(api.DefaultTargetedReconcileTimeout))
}

// recoverStopReceiptOnLoop owns a single retry admission. It validates the
// current intent and exact runtime identity before any tracked re-terminate;
// port fences never terminate or spawn and only return their admitted receipt.
func (c *supervisorController) recoverStopReceiptOnLoop(request *stopSettlementRecoveryRequest) (api.StopSettlementReceiptV1, bool) {
	if c == nil || c.tracker == nil || c.intentCache == nil || strings.TrimSpace(c.statePath) == "" {
		return api.StopSettlementReceiptV1{}, false
	}
	taskName := request.receipt.TaskName
	receipt, ok := c.tracker.StopSettlementReceipt(taskName)
	if !ok || !sameStopSettlementAttempt(request.receipt, receipt) {
		return api.StopSettlementReceiptV1{}, false
	}
	// The first observation's expiry may hand off proof of listener
	// release, but must not resume a failed attempt or issue a terminate.
	if request.finishOnly && receipt.Phase != api.StopSettlementPhaseExitObserved && receipt.Phase != api.StopSettlementPhasePortReleased {
		return api.StopSettlementReceiptV1{}, false
	}
	desc, ok := c.intentCache.LookupCanonical(taskName)
	if !ok || desc == nil {
		return api.StopSettlementReceiptV1{}, false
	}
	port, ok := api.EffectiveDaemonPort(*desc)
	if !ok || port != receipt.Port {
		return api.StopSettlementReceiptV1{}, false
	}
	intent := c.daemonIntent.Lookup(taskName)
	active, _ := intent.IsActiveStop(time.Now().UTC())
	if intent.Desired != api.IntentDesiredStopped || !active {
		return api.StopSettlementReceiptV1{}, false
	}
	entry, present := c.tracker.Get(taskName)
	effectivePhase := receipt.Phase
	if receipt.Phase == api.StopSettlementPhaseFailed {
		effectivePhase = receipt.ResumePhase
	}
	if !present || !stopReceiptRecoveryIdentityMatches(receipt, effectivePhase, entry) {
		return api.StopSettlementReceiptV1{}, false
	}
	if receipt.Phase == api.StopSettlementPhaseFailed {
		decision, known := stopSettlementRetryPolicy[receipt.FailureClass]
		if !known || !decision.retry || decision.operatorBlock {
			return api.StopSettlementReceiptV1{}, false
		}
		resumed, err := c.tracker.AdvanceStopSettlement(c.statePath, receipt, receipt.ResumePhase, "", "")
		if err != nil {
			c.armStopSettlementRecovery(receipt, false)
			return api.StopSettlementReceiptV1{}, false
		}
		receipt = resumed
	}
	if receipt.Mode == "port_fence" || receipt.Phase != api.StopSettlementPhaseStopRequested {
		return receipt, true
	}
	if err := c.applyAuthoritativeStopTransition(taskName, desc); err != nil {
		if current, exists := c.tracker.StopSettlementReceipt(taskName); exists && current.Phase != api.StopSettlementPhaseFailed {
			_, _ = c.tracker.AdvanceStopSettlement(c.statePath, current, api.StopSettlementPhaseFailed, api.StopSettlementFailureTerminationFailed, err.Error())
		}
		c.armStopSettlementRecovery(receipt, false)
		return api.StopSettlementReceiptV1{}, false
	}
	return receipt, true
}

// stopReceiptRecoveryIdentityMatches evaluates the identity needed for the
// phase being recovered. A receipt already at exit_observed has deliberately
// lost its live PID, while a stop_requested receipt still requires that exact
// live child before controller re-termination is permitted.
func stopReceiptRecoveryIdentityMatches(receipt api.StopSettlementReceiptV1, phase api.StopSettlementPhase, entry DaemonRuntimeEntry) bool {
	switch receipt.Mode {
	case "stop":
		switch phase {
		case api.StopSettlementPhaseStopRequested:
			return entry.CurrentPID == receipt.PID && entry.PIDGeneration == receipt.PIDGeneration && !entry.StartedAt.IsZero() && entry.StartedAt.UTC().Format(time.RFC3339Nano) == receipt.StartedAt
		case api.StopSettlementPhaseExitObserved, api.StopSettlementPhasePortReleased:
			return entry.State == daemonRuntimeStateIdle && entry.CurrentPID == 0 && entry.PIDGeneration == receipt.PIDGeneration
		}
	case "port_fence":
		switch phase {
		case api.StopSettlementPhaseExitObserved, api.StopSettlementPhasePortReleased:
			return entry.State == daemonRuntimeStateIdle && entry.CurrentPID == 0 && entry.PIDGeneration == receipt.PIDGeneration
		}
	}
	return false
}

// settleStopBatchTargets settles one ordered batch through a single FIFO barrier
// and one port-owner snapshot per sweep. Stop and recovery supply their admitted
// receipts; idle-respawn may observe an existing receipt without admitting one.
func (c *supervisorController) settleStopBatchTargets(ctx context.Context, targets []api.StopBatchTargetV1, receipts []api.StopSettlementReceiptV1) (results []api.StoppedSettlement) {
	results = make([]api.StoppedSettlement, len(targets))
	for i, target := range targets {
		results[i] = api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementIncomplete, Reason: api.StoppedSettlementReasonIdentityUnverified}
	}
	if len(targets) == 0 {
		return results
	}
	if c == nil || c.eventLoop == nil || c.tracker == nil {
		for i := range results {
			results[i].Error = "supervisor controller runtime unavailable"
		}
		return results
	}
	admitted := receipts != nil
	if admitted && len(receipts) != len(targets) {
		for i := range results {
			results[i].Error = "admitted stop receipts do not match targets"
		}
		return results
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.waitForControllerBarrier(ctx); err != nil {
		for i := range results {
			results[i] = stoppedSettlementContextResult(results[i], err)
		}
		return results
	}
	if receipts == nil {
		// Idle-respawn shares the preflight. Use only a receipt already present
		// before observing the listener; absence grants no authority to commit.
		receipts = make([]api.StopSettlementReceiptV1, len(targets))
		for i, target := range targets {
			if receipt, ok := c.tracker.StopSettlementReceipt(target.TaskName); ok && receipt.Port == target.ExpectedPort {
				receipts[i] = receipt
			}
		}
	}
	defer func() {
		for i, receipt := range receipts {
			results[i] = c.finalizeStoppedSettlementReceipt(ctx, receipt, results[i])
		}
	}()

	descriptors := make([]*api.SupervisorDaemon, len(targets))
	pending := make([]bool, len(targets))
	for i, target := range targets {
		if receipt := receipts[i]; admitted &&
			(receipt.Epoch == 0 || receipt.TaskName != canonicalSupervisorTaskName(target.TaskName) || receipt.Port != target.ExpectedPort) {
			results[i].Error = "admitted stop receipt does not match target"
			continue
		}
		d, terminal := c.observeStopBatchTarget(target)
		if terminal != nil {
			results[i] = *terminal
			continue
		}
		descriptors[i] = d
		pending[i] = true
	}
	snapshotFn := c.stoppedSettlementPortOwnersSnapshot
	if snapshotFn == nil {
		snapshotFn = api.LoopbackPortOwnersSnapshotContext
	}
	waitFn := c.stoppedSettlementWait
	if waitFn == nil {
		waitFn = waitForNextTargetSettlementProbe
	}
	for {
		anyPending := false
		for _, p := range pending {
			anyPending = anyPending || p
		}
		if !anyPending {
			return results
		}
		owners, snapshotErr := snapshotFn(ctx)
		for i, target := range targets {
			if !pending[i] {
				continue
			}
			before, present := c.tracker.Get(target.TaskName)
			if !present {
				results[i].Error = "runtime generation not observed"
				continue
			}
			after, stillPresent := c.tracker.Get(target.TaskName)
			if !stillPresent || after.PIDGeneration != before.PIDGeneration {
				results[i].Error = "runtime generation replaced during stop settlement"
				continue
			}
			// Quarantine is a PID-less terminal suspension of automatic respawn,
			// not evidence of a live process. Admit only that exact non-idle state
			// to the existing listener-free fence; every other non-idle state stays
			// fail-closed, and any nonzero PID still refuses.
			if after.CurrentPID != 0 || (after.State != daemonRuntimeStateIdle && after.State != daemonRuntimeStateQuarantine) {
				results[i] = api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementFailed, Reason: api.StoppedSettlementReasonProcessAlive, CurrentPID: after.CurrentPID, PIDGeneration: after.PIDGeneration, Error: "controller runtime has not reached idle"}
				continue
			}
			if snapshotErr != nil {
				results[i] = api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementIncomplete, Reason: api.StoppedSettlementReasonIdentityUnverified, PIDGeneration: after.PIDGeneration, Error: "probe stopped listener: " + snapshotErr.Error()}
				continue
			}
			if ownerPID, occupied := owners[descriptors[i].Port]; occupied && ownerPID > 0 {
				results[i] = api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementFailed, Reason: api.StoppedSettlementReasonListenerAlive, CurrentPID: ownerPID, PIDGeneration: after.PIDGeneration, Error: "expected listener remains bound"}
				continue
			}
			results[i] = api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementStopped, Reason: api.StoppedSettlementReasonStopped, PIDGeneration: after.PIDGeneration}
			pending[i] = false
		}
		anyPending = false
		for _, p := range pending {
			anyPending = anyPending || p
		}
		if !anyPending {
			return results
		}
		if err := waitFn(ctx); err != nil {
			for i := range results {
				if pending[i] && results[i].State != api.StoppedSettlementFailed {
					results[i] = stoppedSettlementContextResult(results[i], err)
				}
			}
			return results
		}
	}
}

// sameStopSettlementAttempt compares ownership without pinning the phase revision.
// A child exit or compatible waiter can advance the phase within one attempt.
func sameStopSettlementAttempt(expected, current api.StopSettlementReceiptV1) bool {
	return sameStopSettlementToken(expected, current) && expected.Attempt == current.Attempt
}

func (c *supervisorController) finalizeStoppedSettlementReceipt(ctx context.Context, expected api.StopSettlementReceiptV1, result api.StoppedSettlement) api.StoppedSettlement {
	failed := result.State == api.StoppedSettlementFailed
	stopped := result.State == api.StoppedSettlementStopped && result.Reason == api.StoppedSettlementReasonStopped
	if expected.Epoch == 0 || (!failed && !stopped) || strings.TrimSpace(c.statePath) == "" {
		return result
	}
	readReceipt := func() (api.StopSettlementReceiptV1, bool) {
		return c.tracker.StopSettlementReceipt(expected.TaskName)
	}
	incomplete := func(message string) api.StoppedSettlement {
		return api.StoppedSettlement{TaskName: result.TaskName, State: api.StoppedSettlementIncomplete, Reason: api.StoppedSettlementReasonIdentityUnverified, PIDGeneration: result.PIDGeneration, Error: message}
	}
	replaced := func() api.StoppedSettlement {
		return incomplete("stop settlement receipt was replaced before completion")
	}
	armRecovery := func() {
		c.armStopSettlementRecovery(expected, false)
	}
	persistError := func(message string, err error) api.StoppedSettlement {
		armRecovery()
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			if failed {
				// Preserve negative evidence without pretending we wrote it.
				return result
			}
			return stoppedSettlementContextResult(result, cause)
		}
		return incomplete(message + err.Error())
	}
	receipt, pending := readReceipt()
	if !pending {
		return result
	}
	if !sameStopSettlementAttempt(expected, receipt) {
		return replaced()
	}
	if stopped && result.PIDGeneration != expected.PIDGeneration {
		return incomplete("stop settlement runtime generation was replaced")
	}
	if failed {
		if receipt.Phase != api.StopSettlementPhaseFailed {
			if _, err := c.tracker.advanceStopSettlement(ctx, c.statePath, receipt, api.StopSettlementPhaseFailed, stopSettlementFailureForResult(result), result.Error); err != nil {
				if current, pending := readReceipt(); pending && !sameStopSettlementAttempt(expected, current) {
					return replaced()
				}
				return persistError("persist failed stop settlement: ", err)
			}
		}
		armRecovery()
		return result
	}

	// Commit a free-listener observation only after exit on this attempt. The
	// tracker CAS still compares the complete fresh revision in memory and on disk.
	commitError := "commit recovered stop settlement:"
	if receipt.Phase != api.StopSettlementPhasePortReleased {
		if receipt.Phase != api.StopSettlementPhaseExitObserved {
			return incomplete("stop receipt has no exact child-exit observation")
		}
		released, err := c.tracker.advanceStopSettlement(ctx, c.statePath, receipt, api.StopSettlementPhasePortReleased, "", "")
		if err != nil {
			// A compatible observation may already have committed that same
			// attempt. A different epoch/attempt is never a retry candidate.
			current, pending := readReceipt()
			if !pending {
				return result
			}
			if !sameStopSettlementAttempt(expected, current) {
				return replaced()
			}
			if current.Phase != api.StopSettlementPhasePortReleased {
				return persistError("persist released stop listener: ", err)
			}
			receipt = current
		} else {
			receipt = released
		}
		commitError = "commit stop settlement:"
	}
	if err := c.tracker.removeStopSettlement(ctx, c.statePath, receipt); err != nil {
		current, pending := readReceipt()
		if !pending {
			return result
		}
		if !sameStopSettlementAttempt(expected, current) {
			return replaced()
		}
		return persistError(commitError+" ", err)
	}
	return result
}

// stopSettlementFailureForResult is the single controller mapping from an
// observed terminal settlement outcome to a durable retry class. The retry
// path consumes this enum, never Error text.
func stopSettlementFailureForResult(result api.StoppedSettlement) api.StopSettlementFailureClass {
	switch result.Reason {
	case api.StoppedSettlementReasonProcessAlive:
		return api.StopSettlementFailureProcessAlive
	case api.StoppedSettlementReasonListenerAlive:
		return api.StopSettlementFailureListenerAlive
	case api.StoppedSettlementReasonSettlementTimeout:
		return api.StopSettlementFailureSettlementTimeout
	case api.StoppedSettlementReasonSettlementCancelled:
		return api.StopSettlementFailureSettlementCanceled
	default:
		return api.StopSettlementFailureIdentityUnverified
	}
}

func (c *supervisorController) observeStopBatchTarget(target api.StopBatchTargetV1) (*api.SupervisorDaemon, *api.StoppedSettlement) {
	base := api.StoppedSettlement{TaskName: target.TaskName, State: api.StoppedSettlementFailed, Reason: api.StoppedSettlementReasonIdentityUnverified}
	if target.TaskName == "" || target.ExpectedPort <= 0 || target.ExpectedPort > 65535 {
		base.Error = "invalid stopped settlement target"
		return nil, &base
	}
	if c.intentCache == nil {
		base.Error = "supervisor intent cache unavailable"
		return nil, &base
	}
	descriptor, ok := c.intentCache.LookupCanonical(target.TaskName)
	if !ok || descriptor == nil {
		base.Error = "task descriptor absent from supervisor intent"
		return nil, &base
	}
	port, ok := api.EffectiveDaemonPort(*descriptor)
	if !ok || port != target.ExpectedPort || canonicalSupervisorTaskName(descriptor.TaskName) != canonicalSupervisorTaskName(target.TaskName) {
		base.Error = "task descriptor does not match requested stop generation"
		return nil, &base
	}
	copy := *descriptor
	copy.Port = port
	return &copy, nil
}

func stoppedSettlementContextResult(base api.StoppedSettlement, err error) api.StoppedSettlement {
	base.State = api.StoppedSettlementIncomplete
	base.Error = err.Error()
	if errors.Is(err, context.Canceled) {
		base.Reason = api.StoppedSettlementReasonSettlementCancelled
	} else {
		base.Reason = api.StoppedSettlementReasonSettlementTimeout
	}
	return base
}

// settleReconcileTarget is the single runtime-readiness owner for a targeted
// reconcile. It first establishes a FIFO controller-processing barrier, then
// observes the exact persisted generation, processed intent snapshot, tracker
// generation, and canonical PID/port liveness under the caller's bounded
// context. It never starts a background lifecycle.
func (c *supervisorController) settleReconcileTarget(ctx context.Context, target api.ReconcileTarget) api.ReconcileTargetSettlement {
	result := api.ReconcileTargetSettlement{
		State:  api.ReconcileTargetSettlementIncomplete,
		Reason: api.ReconcileTargetReasonLivenessUnverified,
		Target: target,
	}
	if c == nil {
		result.Reason = api.ReconcileTargetReasonControllerUnavailable
		return result
	}
	if c.eventLoop == nil {
		result.Reason = api.ReconcileTargetReasonEventLoopUnavailable
		return result
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.waitForControllerBarrier(ctx); err != nil {
		return targetSettlementContextResult(result, err)
	}

	registryPathFn := c.targetRegistryPath
	if registryPathFn == nil {
		registryPathFn = api.DefaultRegistryPath
	}
	registryPath, err := registryPathFn()
	if err != nil {
		result.Reason = api.ReconcileTargetReasonRegistryUnavailable
		result.Error = fmt.Sprintf("resolve workspace registry: %v", err)
		return result
	}

	waitFn := c.targetSettlementWait
	if waitFn == nil {
		waitFn = waitForNextTargetSettlementProbe
	}
	last := result
	for {
		descriptor, terminal := c.observeReconcileTargetIdentity(registryPath, target)
		if terminal != nil {
			return *terminal
		}
		if c.tracker == nil {
			last.Reason = api.ReconcileTargetReasonControllerUnavailable
			last.Error = "runtime tracker unavailable"
			return last
		}

		entry, ok := c.tracker.Get(target.TaskName)
		if !ok {
			last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, "runtime generation not yet observed")
		} else {
			switch entry.State {
			case daemonRuntimeStateQuarantine:
				return targetSettlementWithRuntime(result, api.ReconcileTargetSettlementFailed, api.ReconcileTargetReasonQuarantined, entry, entry.LastError)
			case daemonRuntimeStateBackoff:
				return targetSettlementWithRuntime(result, api.ReconcileTargetSettlementFailed, api.ReconcileTargetReasonBackoff, entry, entry.LastError)
			case daemonRuntimeStateRunning:
				if detail := c.reconcileTargetStopPending(target.TaskName); detail != "" {
					last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, detail)
					break
				}
				verdict := c.probeReconcileTargetLiveness(ctx, *descriptor, entry)
				if verdict.TargetReady() {
					// An already-exiting actor is a sufficient negative observation.
					// Absence of that state is not a positive readiness proof.
					if c.stopBatchSMState(canonicalSupervisorTaskName(target.TaskName)) == api.StExiting {
						last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, "target is exiting")
						break
					}
					observed, err := c.observeTargetReadiness(ctx, target, entry)
					if err == nil && observed.detail == "" {
						// Recheck persisted registration after the queued observation,
						// then resample the same runtime so the registry read cannot
						// leave a stale positive result. Keep all file I/O off the loop.
						if _, changed := c.observeReconcileTargetIdentity(registryPath, target); changed != nil {
							return *changed
						}
						observed, err = c.observeTargetReadiness(ctx, target, entry)
					}
					if err != nil {
						incomplete := targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, "")
						return targetSettlementContextResult(incomplete, err)
					}
					if observed.detail != "" {
						last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, observed.entry, observed.detail)
					} else {
						ready := targetSettlementWithRuntime(result, api.ReconcileTargetSettlementReady, api.ReconcileTargetReasonReady, observed.entry, "")
						if err := ctx.Err(); err != nil {
							return targetSettlementContextResult(ready, err)
						}
						return ready
					}
				} else if verdict.Live && verdict.PortBound {
					// A TCP listener without either a strong proof or the canonical
					// capability-unavailable verdict remains unverified. TargetReady owns
					// the narrow platform fallback so injected nil probes and transient
					// owner-probe failures cannot enter it here.
					return targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, "TCP listener observed without current-PID ownership proof")
				} else {
					switch verdict.Reason {
					case supervisorLivenessReasonPortOwnerMismatch, supervisorLivenessReasonPortOwnerSelf:
						return targetSettlementWithRuntime(result, api.ReconcileTargetSettlementFailed, api.ReconcileTargetReasonPortOwnerMismatch, entry, verdict.IdentityDetail)
					case supervisorLivenessReasonPortUnbound:
						return targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonPortUnbound, entry, verdict.IdentityDetail)
					default:
						detail := verdict.IdentityDetail
						if detail == "" {
							detail = verdict.Reason
						}
						last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, detail)
					}
				}
			default:
				last = targetSettlementWithRuntime(result, api.ReconcileTargetSettlementIncomplete, api.ReconcileTargetReasonLivenessUnverified, entry, entry.LastError)
			}
		}

		if err := waitFn(ctx); err != nil {
			return targetSettlementContextResult(last, err)
		}
	}
}

// The controller enters StExiting before the tracked PID can be retired. A
// durable stop receipt can also precede that controller state transition.
func (c *supervisorController) reconcileTargetStopPending(taskName string) string {
	if state, _ := c.GetSMState(canonicalSupervisorTaskName(taskName)); state == api.StExiting {
		return "target is exiting"
	}
	if _, pending := c.tracker.StopSettlementReceipt(taskName); pending {
		return "target stop settlement is pending"
	}
	return ""
}

type targetReadinessLoopRequest struct {
	target   api.ReconcileTarget
	expected DaemonRuntimeEntry
	reply    chan<- targetReadinessObservation
}

type targetReadinessObservation struct {
	entry  DaemonRuntimeEntry
	detail string
}

func (c *supervisorController) observeTargetReadiness(ctx context.Context, target api.ReconcileTarget, expected DaemonRuntimeEntry) (targetReadinessObservation, error) {
	// A caller may expire after posting. The one reply must not block the FIFO.
	reply := make(chan targetReadinessObservation, 1)
	request := targetReadinessLoopRequest{target: target, expected: expected, reply: reply}
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{
		Kind: evControllerBarrier,
		Body: map[string]any{controllerBarrierResultBodyKey: request},
	}); err != nil {
		return targetReadinessObservation{}, err
	}
	select {
	case observed := <-reply:
		return observed, ctx.Err()
	case <-ctx.Done():
		return targetReadinessObservation{}, ctx.Err()
	}
}

func (c *supervisorController) handleControllerBarrier(ev api.LoopEvent) {
	switch request := ev.Body[controllerBarrierResultBodyKey].(type) {
	case chan struct{}:
		close(request)
	case targetReadinessLoopRequest:
		if request.reply != nil {
			request.reply <- c.observeTargetReadinessOnLoop(request.target, request.expected)
		}
	}
}

// The FIFO is the sole issuer of new durable stop receipts. Observe the
// selected intent and runtime after any earlier admission turn has finished;
// never wait for persistence or read files from this observation.
func (c *supervisorController) observeTargetReadinessOnLoop(target api.ReconcileTarget, expected DaemonRuntimeEntry) targetReadinessObservation {
	taskName := canonicalSupervisorTaskName(target.TaskName)
	if c.tracker == nil {
		return targetReadinessObservation{entry: expected, detail: "runtime tracker unavailable"}
	}
	current, detail := c.tracker.tryReconcileTargetReadiness(taskName, expected)
	observation := targetReadinessObservation{entry: current, detail: detail}
	if detail != "" {
		return observation
	}
	if c.stopBatchSMState(taskName) == api.StExiting {
		observation.detail = "target is exiting"
		return observation
	}
	observation.detail = selectedTargetReadinessBlock(c.intentCache.Snapshot(), target)
	return observation
}

func selectedTargetReadinessBlock(intent *api.SupervisorIntentFile, target api.ReconcileTarget) string {
	if intent == nil {
		return "selected intent unavailable"
	}
	taskName := canonicalSupervisorTaskName(target.TaskName)
	// The name index can collapse duplicate raw rows. Exact readiness needs
	// exactly one canonical match in this same immutable selected snapshot.
	var descriptor *api.SupervisorDaemon
	for i := range intent.Daemons {
		d := &intent.Daemons[i]
		if canonicalSupervisorTaskName(d.TaskName) != taskName {
			continue
		}
		if descriptor != nil {
			return "selected intent has ambiguous target descriptors"
		}
		descriptor = d
	}
	if _, ok := reconcileTargetDescriptorPort(descriptor, target); !ok {
		return "selected intent does not describe the exact target"
	}
	if stop, present := intent.Stops[taskName]; present && stop.Desired == api.IntentDesiredStopped {
		if active, _ := stop.IsActiveStop(time.Now().UTC()); active {
			return "target has selected stop intent"
		}
	}
	return ""
}

func (c *supervisorController) waitForControllerBarrier(ctx context.Context) error {
	done := make(chan struct{})
	if err := c.eventLoop.PostCtx(ctx, api.LoopEvent{
		Kind: evControllerBarrier,
		Body: map[string]any{controllerBarrierResultBodyKey: done},
	}); err != nil {
		return err
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitForNextTargetSettlementProbe(ctx context.Context) error {
	timer := time.NewTimer(supervisorPortProbeTimeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *supervisorController) observeReconcileTargetIdentity(registryPath string, target api.ReconcileTarget) (*api.SupervisorDaemon, *api.ReconcileTargetSettlement) {
	base := api.ReconcileTargetSettlement{Target: target}
	registry := api.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		out := base
		out.State = api.ReconcileTargetSettlementIncomplete
		out.Reason = api.ReconcileTargetReasonRegistryUnavailable
		out.Error = err.Error()
		return nil, &out
	}
	row, ok := registry.GetSerena(target.WorkspaceKey)
	registeredAt, parseErr := time.Parse(time.RFC3339Nano, target.RegisteredAt)
	if !ok || parseErr != nil || row.PendingSerenaRemoval ||
		row.WorkspacePath != target.WorkspacePath ||
		canonicalSupervisorTaskName(row.TaskName) != canonicalSupervisorTaskName(target.TaskName) ||
		row.Port != target.ExpectedPort ||
		!row.RegisteredAt.Equal(registeredAt) {
		out := base
		out.State = api.ReconcileTargetSettlementFailed
		out.Reason = api.ReconcileTargetReasonTargetGenerationReplaced
		if parseErr != nil {
			out.Error = fmt.Sprintf("parse target registered_at: %v", parseErr)
		}
		return nil, &out
	}
	if c.intentCache == nil {
		out := base
		out.State = api.ReconcileTargetSettlementFailed
		out.Reason = api.ReconcileTargetReasonIntentMissing
		return nil, &out
	}
	descriptor, ok := c.intentCache.LookupCanonical(target.TaskName)
	if !ok || descriptor == nil {
		out := base
		out.State = api.ReconcileTargetSettlementFailed
		out.Reason = api.ReconcileTargetReasonIntentMissing
		return nil, &out
	}
	effectivePort, matches := reconcileTargetDescriptorPort(descriptor, target)
	if !matches {
		out := base
		out.State = api.ReconcileTargetSettlementFailed
		out.Reason = api.ReconcileTargetReasonTargetGenerationReplaced
		return nil, &out
	}
	copy := *descriptor
	copy.Port = effectivePort
	return &copy, nil
}

func reconcileTargetDescriptorPort(descriptor *api.SupervisorDaemon, target api.ReconcileTarget) (int, bool) {
	if descriptor == nil {
		return 0, false
	}
	port, ok := api.EffectiveDaemonPort(*descriptor)
	return port, ok && port == target.ExpectedPort && descriptor.Workspace == target.WorkspacePath &&
		canonicalSupervisorTaskName(descriptor.TaskName) == canonicalSupervisorTaskName(target.TaskName)
}

func (c *supervisorController) probeReconcileTargetLiveness(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry) supervisorLivenessVerdict {
	if c.targetLivenessProbe != nil {
		return c.targetLivenessProbe(ctx, d, entry, time.Now().UTC())
	}
	return targetSettlementLivenessWithContext(ctx, d, entry, time.Now().UTC(), supervisorLivenessProbeFns, api.LoopbackPortOwnerPIDContext)
}

// targetSettlementLivenessWithContext derives the target request's liveness
// probe from the shared production probe without mutating it. Only the known
// production per-port owner probe is rebound to the target's bounded context;
// custom test probes and unsupported-platform TCP fallback remain unchanged.
func targetSettlementLivenessWithContext(
	ctx context.Context,
	d api.SupervisorDaemon,
	entry DaemonRuntimeEntry,
	now time.Time,
	probe supervisorLivenessProbe,
	portOwnerPIDContext func(context.Context, int) (int, bool, error),
) supervisorLivenessVerdict {
	targetProbe := probe
	if supervisorLivenessUsesProductionPortOwnerProbe(targetProbe.PortOwnerPID) {
		targetProbe.PortOwnerPID = func(port int) (int, bool, error) {
			return portOwnerPIDContext(ctx, port)
		}
	}
	return supervisorDaemonLivenessVerdictWithProbe(
		d,
		entry,
		now,
		targetProbe,
		supervisorStartupBindDeadline(d),
	)
}

func targetSettlementWithRuntime(base api.ReconcileTargetSettlement, state api.ReconcileTargetSettlementState, reason string, entry DaemonRuntimeEntry, detail string) api.ReconcileTargetSettlement {
	base.State = state
	base.Reason = reason
	base.CurrentPID = entry.CurrentPID
	base.PIDGeneration = entry.PIDGeneration
	base.Error = detail
	return base
}

func targetSettlementContextResult(base api.ReconcileTargetSettlement, err error) api.ReconcileTargetSettlement {
	base.State = api.ReconcileTargetSettlementIncomplete
	base.Error = err.Error()
	if errors.Is(err, context.Canceled) {
		base.Reason = api.ReconcileTargetReasonSettlementCancelled
	} else {
		base.Reason = api.ReconcileTargetReasonSettlementTimeout
	}
	return base
}
