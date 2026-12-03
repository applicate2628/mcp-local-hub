package cli

import (
	"context"
	"errors"
	"time"

	"mcp-local-hub/internal/api"
)

// observeSupervisorReadiness records bounded, current-generation evidence
// after a spawn. The tracker remains the only writer; API later reduces the
// observation. Bind and initial-protocol work stay deadline-bounded; a
// retryable post-budget failure remains in this same generation-scoped
// goroutine at the existing liveness cadence. It does not mutate tasks,
// intents, ports, DACLs, or client configuration.
func observeSupervisorReadiness(ctx context.Context, tracker *DaemonRuntimeTracker, events *api.SupervisorEventLog, d api.SupervisorDaemon, generation int, pid int, startedAt time.Time, creators *daemonCreatorRecords) {
	observeSupervisorReadinessWithDeps(ctx, tracker, events, d, generation, pid, startedAt, supervisorReadinessObserverDeps{
		now:  func() time.Time { return time.Now().UTC() },
		wait: waitSupervisorReadiness,
		inspect: func(d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
			base := supervisorDaemonLivenessVerdictWithProbe(d, entry, now, supervisorLivenessProbeFns, 0)
			return observeAdmittedProductListener(ctx, d, entry, base, creators.matchOriginalProductDispatch,
				api.LoopbackPortOwnerPIDContext)
		},
		probe:      api.ProbeMCPReadinessContext,
		routeProbe: api.AssertMCPFrontRoutesLive,
	})
}

type supervisorReadinessObserverDeps struct {
	now     func() time.Time
	wait    func(context.Context, time.Duration) bool
	inspect func(api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict
	probe   func(context.Context, int) api.MCPReadinessResult
	// routeProbe is the API-owned, combined readiness predicate for the
	// supervisor's one reserved route-front descriptor. It owns the Serena and
	// LSP route checks; ordinary daemon descriptors retain probe's /mcp check.
	routeProbe func(context.Context, int) error
}

func observeSupervisorReadinessWithDeps(ctx context.Context, tracker *DaemonRuntimeTracker, events *api.SupervisorEventLog, d api.SupervisorDaemon, generation int, pid int, startedAt time.Time, deps supervisorReadinessObserverDeps) {
	if ctx == nil {
		ctx = context.Background()
	}
	if tracker == nil || generation <= 0 || deps.now == nil || deps.wait == nil || deps.inspect == nil || deps.probe == nil {
		return
	}
	policy := api.ReadinessPolicyMCPUpstream
	if api.IsMaintenanceTaskName(d.TaskName) {
		policy = api.ReadinessPolicyProcessOnly
	} else if api.IsLazyProxyTaskName(d.TaskName) {
		policy = api.ReadinessPolicySyntheticProxy
	}
	deadlineSeconds := d.StartupBindDeadlineSeconds
	if deadlineSeconds <= 0 {
		deadlineSeconds = 5
	}
	listenerDeadline := startedAt.Add(time.Duration(deadlineSeconds) * time.Second)
	initialProtocolDeadline := listenerDeadline.Add(api.MCPReadinessProbeBudget)
	newObservation := func() api.DaemonReadinessObservationV1 {
		return api.DaemonReadinessObservationV1{
			TaskName: d.TaskName, Server: d.Server, Daemon: d.Daemon, Port: d.Port, PID: pid,
			ProcessState: "Running", CurrentPIDGeneration: uint64(generation), ObservedPIDGeneration: uint64(generation),
			IntentPresent: true, IntentRunnable: true, WrapperStarted: true, Policy: policy,
		}
	}
	current := func() (DaemonRuntimeEntry, bool) {
		if ctx.Err() != nil {
			return DaemonRuntimeEntry{}, false
		}
		entry, ok := tracker.Get(d.TaskName)
		if !ok || entry.PIDGeneration != generation || entry.CurrentPID != pid || entry.State != daemonRuntimeStateRunning {
			return DaemonRuntimeEntry{}, false
		}
		return entry, true
	}
	settleListener := func(observation *api.DaemonReadinessObservationV1, verdict supervisorLivenessVerdict, deadline time.Time) {
		observation.ListenerReady = false
		observation.DeadlineExceeded = !deps.now().Before(deadline)
		if failure := upstreamListenerOwnershipFailure(d, verdict.Reason); failure != nil {
			failure.Retryable = !observation.DeadlineExceeded
			observation.Failures = []api.ReadinessFailureV1{*failure}
		}
		emitReadinessSettlement(events, tracker, *observation)
	}
	// A protocol response alone cannot establish delegated listener ownership.
	// A listener may disappear or change while initialize/tools/list is running.
	delegated := false
	recheckDelegated := func(observation *api.DaemonReadinessObservationV1) bool {
		entry, ok := current()
		if !ok {
			return false
		}
		if !delegated {
			return true
		}
		verdict := deps.inspect(d, entry, deps.now())
		if _, ok := current(); !ok {
			return false
		}
		if verdict.Live && verdict.PortBound && verdict.OwnershipProof == supervisorLivenessProofAdmittedProductListener {
			return true
		}
		settleListener(observation, verdict, initialProtocolDeadline)
		return false
	}
	// On delegated proof loss, discard the protocol response and reacquire
	// ownership before another request. Past startup use the existing slow
	// readiness cadence, not an independent retry or restart mechanism.
	waitReacquire := func() bool {
		if _, ok := current(); !ok {
			return false
		}
		delay := 100 * time.Millisecond
		if !deps.now().Before(initialProtocolDeadline) {
			delay = supervisorLivenessInterval
		}
		return deps.wait(ctx, delay)
	}
	reacquiring := false
listener:
	for {
		entry, ok := current()
		if !ok {
			return
		}
		observation := newObservation()
		if policy == api.ReadinessPolicySyntheticProxy {
			if _, ok := current(); !ok {
				return
			}
			emitReadinessSettlement(events, tracker, observation)
			return
		}
		verdict := deps.inspect(d, entry, deps.now())
		if _, ok := current(); !ok {
			return
		}
		observation.ListenerReady = verdict.Live && verdict.PortBound
		if observation.ListenerReady {
			delegated = verdict.OwnershipProof == supervisorLivenessProofAdmittedProductListener
			if policy == api.ReadinessPolicyProcessOnly {
				emitReadinessSettlement(events, tracker, observation)
				return
			}
			if d.TaskName == api.BuiltinRouteTaskName {
				if deps.routeProbe == nil {
					return
				}
				err := deps.routeProbe(ctx, d.Port)
				if !recheckDelegated(&observation) {
					reacquiring = true
					if waitReacquire() {
						continue
					}
					return
				}
				if err == nil {
					observation.MCPInitializeReady, observation.MCPToolsListReady = true, true
					emitReadinessSettlement(events, tracker, observation)
					return
				}
				observation.Failures = []api.ReadinessFailureV1{routeFrontReadinessFailure(d, err)}
				if emitReadinessSettlement(events, tracker, observation) {
					emitRouteFrontReadinessDiagnostic(events, d, err)
				}
				return
			}
			break
		}
		if reacquiring || !deps.now().Before(listenerDeadline) {
			deadline := listenerDeadline
			if reacquiring {
				deadline = initialProtocolDeadline
			}
			settleListener(&observation, verdict, deadline)
			if reacquiring && waitReacquire() {
				continue
			}
			return
		}
		if _, ok := current(); !ok {
			return
		}
		if !deps.wait(ctx, 100*time.Millisecond) {
			return
		}
		if _, ok := current(); !ok {
			return
		}
	}

	deadlineExceeded := reacquiring && !deps.now().Before(initialProtocolDeadline)
	for {
		if _, ok := current(); !ok {
			return
		}
		attemptCtx := ctx
		cancel := func() {}
		if deadlineExceeded {
			attemptCtx, cancel = context.WithTimeout(ctx, api.MCPReadinessProbeBudget)
		} else {
			attemptCtx, cancel = context.WithDeadline(ctx, initialProtocolDeadline)
		}
		result := deps.probe(attemptCtx, d.Port)
		cancel()
		observation := newObservation()
		observation.ListenerReady = true
		if !recheckDelegated(&observation) {
			reacquiring = true
			if waitReacquire() {
				goto listener
			}
			return
		}
		if result.State == api.MCPReadinessReady {
			observation.MCPInitializeReady, observation.MCPToolsListReady = true, true
			emitReadinessSettlement(events, tracker, observation)
			return
		}
		stage := api.ReadinessStageMCPInitialize
		if result.Stage == api.MCPReadinessStageToolsList {
			stage = api.ReadinessStageMCPToolsList
		}
		observation.Failures = []api.ReadinessFailureV1{{
			Stage: stage, FailureID: result.FailureID, Retryable: result.Retryable,
			TaskName: d.TaskName, Port: d.Port,
		}}
		if !result.Retryable {
			emitReadinessSettlement(events, tracker, observation)
			return
		}
		if !deadlineExceeded && deps.now().Before(initialProtocolDeadline) {
			emitReadinessSettlement(events, tracker, observation)
			if _, ok := current(); !ok {
				return
			}
			if !deps.wait(ctx, 100*time.Millisecond) {
				return
			}
			continue
		}
		deadlineExceeded = true
		observation.DeadlineExceeded = true
		emitReadinessSettlement(events, tracker, observation)
		if _, ok := current(); !ok {
			return
		}
		if !deps.wait(ctx, supervisorLivenessInterval) {
			return
		}
	}
}

// Preserve ownership refusals without carrying probe details or changing who
// can qualify a listener. A different owner is not an unbound port.
func upstreamListenerOwnershipFailure(d api.SupervisorDaemon, reason string) *api.ReadinessFailureV1 {
	var id string
	switch reason {
	case supervisorLivenessReasonPortOwnerMismatch, supervisorLivenessReasonPortOwnerSelf:
		id = "upstream_listener_owner_mismatch"
	case supervisorLivenessReasonPortOwnerUnverified:
		id = "upstream_listener_owner_unverified"
	default:
		return nil
	}
	return &api.ReadinessFailureV1{Stage: api.ReadinessStageUpstreamListener, FailureID: id, TaskName: d.TaskName, Port: d.Port}
}

func waitSupervisorReadiness(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// routeFrontReadinessFailure maps the API's combined route proof to its
// existing stable public failure identifier. The full Serena-versus-LSP cause
// remains in the supervisor event; ReadinessFailureV1 intentionally exposes
// only safe stable coordinates.
func routeFrontReadinessFailure(d api.SupervisorDaemon, err error) api.ReadinessFailureV1 {
	failureID := "mcp_initialize_failed"
	var routeErr *api.MCPFrontRoutesLiveError
	if errors.As(err, &routeErr) && routeErr.Code == api.MCPFrontRouteNotReadyCode {
		failureID = api.MCPFrontRouteNotReadyCode
	}
	return api.ReadinessFailureV1{
		Stage: api.ReadinessStageMCPInitialize, FailureID: failureID, TaskName: d.TaskName, Port: d.Port,
	}
}

// emitRouteFrontReadinessDiagnostic retains the causal route projection in
// the event log without widening ReadinessFailureV1's deliberately safe wire
// schema. Its fields are the API's closed enums and manifest-derived names.
func emitRouteFrontReadinessDiagnostic(events *api.SupervisorEventLog, d api.SupervisorDaemon, err error) {
	if events == nil {
		return
	}
	var routeErr *api.MCPFrontRoutesLiveError
	if !errors.As(err, &routeErr) {
		return
	}
	if err := events.Emit(api.SupervisorEvent{
		Severity: api.SupervisorEventSeverityWarn, Source: "readiness", Event: "route-front-readiness-failed-v1", TaskName: d.TaskName,
		Body: map[string]any{
			"schema_version": "route-front-readiness-failed-v1", "task_name": d.TaskName,
			"route": string(routeErr.Stage), "probe_stage": string(routeErr.ProbeStage),
			"language": routeErr.Language, "backend": routeErr.Backend,
		},
	}); err != nil {
		_ = events.Emit(api.SupervisorEvent{
			Severity: api.SupervisorEventSeverityError, Source: "readiness", Event: "supervisor_event_write_failed", TaskName: d.TaskName,
			Body: map[string]any{"event": "route-front-readiness-failed-v1"},
		})
	}
}

func emitReadinessSettlement(events *api.SupervisorEventLog, tracker *DaemonRuntimeTracker, observation api.DaemonReadinessObservationV1) bool {
	accepted, event := tracker.MarkReadinessObservationWithSettlement(observation)
	if !accepted {
		return false
	}
	if event == nil || events == nil {
		return true
	}
	if err := events.Emit(*event); err != nil {
		_ = events.Emit(api.SupervisorEvent{
			Severity: api.SupervisorEventSeverityError, Source: "readiness", Event: "supervisor_event_write_failed", TaskName: event.TaskName,
			Body: map[string]any{"event": event.Event},
		})
	}
	return true
}
