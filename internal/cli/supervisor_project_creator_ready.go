package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

var errAutomaticProjectProxyBindPending = errors.New("automatic project proxy bind is not acknowledged")

func (t *automaticCreatorTicket) checkProxyBindForReadiness() error {
	if t.proxyRequired.Load() && !t.proxyBound.Load() {
		return errAutomaticProjectProxyBindPending
	}
	return nil
}

func (c *supervisorController) awaitAutomaticCreatorReady(ctx context.Context, ticket *automaticCreatorTicket) error {
	wait := c.targetSettlementWait
	if wait == nil {
		wait = waitForNextTargetSettlementProbe
	}
	for {
		if err := c.requireAutomaticCreatorOpening(ctx, ticket); err != nil {
			return err
		}
		_, pending := c.observeAutomaticCreatorReadiness(ctx, ticket)
		if pending == nil {
			break
		}
		if !errors.Is(pending, errProjectDemandListenerPending) && !errors.Is(pending, errAutomaticProjectProxyBindPending) {
			return pending
		}
		if err := wait(ctx); err != nil {
			return fmt.Errorf("wait for automatic project readiness: %w", errors.Join(pending, err))
		}
	}
	if err := c.recheckAutomaticProjectStop(ticket.descriptor.TaskName); err != nil {
		return err
	}
	confirmed, err := ticket.registry.ConfirmProjectDemandReservation(ctx, ticket.dispatched, ticket.owner, ticket.operation.id, func() error {
		observed, err := c.observeAutomaticCreatorReadiness(ctx, ticket)
		if err != nil {
			return err
		}
		// A claimant can lose authority while confirmation waits for the
		// tuple lease. The read-only locator and anchored trust/stop reads
		// take no registry or trust lock and precede the durable write.
		if err := c.requireAutomaticCreatorOpening(ctx, ticket); err != nil {
			return err
		}
		return c.checkAutomaticCreatorLive(ticket, observed)
	})
	if err != nil {
		return err
	}
	if !confirmed.Confirmed() || !confirmed.SameAttempt(ticket.dispatched) {
		return errors.New("automatic project confirmation did not return the exact dispatched attempt")
	}
	if err := c.requireAutomaticCreatorOpening(ctx, ticket); err != nil {
		return err
	}
	observed, err := c.observeAutomaticCreatorReadiness(ctx, ticket)
	if err != nil {
		return err
	}
	if err := c.recheckAutomaticProjectStop(ticket.descriptor.TaskName); err != nil {
		return err
	}
	return c.publishAutomaticCreatorReady(ctx, ticket, confirmed, observed)
}

// Bootstrap can inspect the original listener before recording its signal.
// Only readiness additionally requires the authenticated bind notification.
func (c *supervisorController) observeAutomaticCreatorReadiness(ctx context.Context, ticket *automaticCreatorTicket) (DaemonRuntimeEntry, error) {
	observed, err := c.observeAutomaticCreatorListener(ctx, ticket)
	if err != nil {
		return observed, err
	}
	return observed, ticket.checkProxyBindForReadiness()
}

func (c *supervisorController) requireAutomaticCreatorOpening(ctx context.Context, ticket *automaticCreatorTicket) error {
	if !c.projectDemand.currentQualifiedOpening(ctx, ticket.activation.generation) {
		if err := errors.Join(ctx.Err(), c.ctx.Err()); err != nil {
			return errors.Join(errAggregatePeerChanged, err)
		}
		if err := c.recheckAutomaticProjectStop(ticket.descriptor.TaskName); err != nil {
			return err
		}
		return errAggregatePeerChanged
	}
	return errors.Join(ctx.Err(), c.ctx.Err())
}

// observeAutomaticCreatorListener binds the listener PID observation to the
// retained original root on both sides of the probe.
func (c *supervisorController) observeAutomaticCreatorListener(ctx context.Context, ticket *automaticCreatorTicket) (DaemonRuntimeEntry, error) {
	if ctx == nil || ticket == nil || ticket.activation == nil || ticket.activation.generation == nil {
		return DaemonRuntimeEntry{}, errors.New("automatic project listener observation unavailable")
	}
	probeCtx, cancel := context.WithTimeout(ctx, portGateProbeDeadline)
	defer cancel()
	entry, err := c.observeBoundProjectRuntime(ticket.activation.generation)
	if err != nil {
		return entry, err
	}
	owner, err := c.automaticCreatorLiveOwner(ticket, entry)
	if err != nil {
		return entry, err
	}
	if err := observeAutomaticCreatorIdentity(probeCtx, owner, ticket.descriptor.Command, entry); err != nil {
		return entry, err
	}
	if err := c.observeBoundProjectListener(probeCtx, ticket.descriptor, entry); err != nil {
		return entry, err
	}
	if err := observeAutomaticCreatorIdentity(probeCtx, owner, ticket.descriptor.Command, entry); err != nil {
		return entry, err
	}
	return entry, errors.Join(probeCtx.Err(), c.checkAutomaticCreatorLive(ticket, entry))
}

func observeAutomaticCreatorIdentity(ctx context.Context, owner *process.ProvisionalProcess, command string, expected DaemonRuntimeEntry) error {
	for {
		identity, err := owner.ObserveCreatorIdentity(ctx)
		if errors.Is(err, process.ErrOriginalMemberObservationBusy) {
			if err := waitForNextTargetSettlementProbe(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("automatic project original creator identity: %w", err)
		}
		observed := identity.Snapshot()
		if !observed.RootAlive || !observed.CurrentJobMember || !observed.OriginalJobBound ||
			observed.OriginalPID != expected.CurrentPID || observed.OriginalStartedAt != expected.StartedAt.UTC().Format(time.RFC3339Nano) ||
			!samePath(observed.ExecutablePath, command) {
			return errors.New("automatic project original creator no longer owns the observed process")
		}
		return ctx.Err()
	}
}

// checkAutomaticCreatorLive observes controller memory only. Callers must
// release creator, demand and tracker locks before taking these snapshots.
func (c *supervisorController) checkAutomaticCreatorLive(ticket *automaticCreatorTicket, expected DaemonRuntimeEntry) error {
	_, err := c.automaticCreatorLiveOwner(ticket, expected)
	return err
}

func (c *supervisorController) automaticCreatorLiveOwner(ticket *automaticCreatorTicket, expected DaemonRuntimeEntry) (*process.ProvisionalProcess, error) {
	if c == nil || c.ctx == nil || c.tracker == nil || c.intentCache == nil || ticket == nil || ticket.activation == nil || ticket.activation.generation == nil ||
		ticket.creators == nil || ticket.creators != c.daemonCreators || ticket.operation == nil || ticket.accounted == nil {
		return nil, errors.New("automatic project creator unavailable for readiness")
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-ticket.accounted:
	default:
		return nil, errors.New("automatic project creator accounting is pending")
	}
	if ticket.accountingErr != nil {
		return nil, ticket.accountingErr
	}
	g := ticket.activation.generation
	task := g.key.taskName
	c.projectDemand.mu.Lock()
	bound := g.owner == &c.projectDemand && c.projectDemand.byTask[task] == g && g.creator == ticket && g.creatorFence == nil &&
		(g.phase == projectDemandStarting || g.phase == projectDemandReady) && g.startErr == nil && !g.exited && g.held() &&
		matchesProjectDemandChild(expected, g.child)
	c.projectDemand.mu.Unlock()
	if !bound {
		return nil, errors.New("automatic project demand no longer holds the exact original child")
	}
	if err := c.checkAutomaticProjectStop(task, c.intentCache.CurrentIntent()); err != nil {
		return nil, err
	}
	if state := c.stopBatchSMState(task); state != api.StSpawning && state != api.StRunning {
		return nil, errors.New("automatic project controller runtime no longer admits readiness")
	}
	if _, detail := c.tracker.tryReconcileTargetReadiness(task, expected); detail != "" {
		return nil, fmt.Errorf("automatic project readiness changed: %s", detail)
	}
	ticket.creators.mu.Lock()
	owner := ticket.operation.owner
	live := ticket.liveOperationLocked(expected)
	ticket.creators.mu.Unlock()
	if !live {
		return nil, errors.New("automatic project original creator is no longer live")
	}
	return owner, nil
}

// liveOperationLocked validates the original creator while its records mutex
// is held. Callers separately validate the controller and demand generation.
func (t *automaticCreatorTicket) liveOperationLocked(expected DaemonRuntimeEntry) bool {
	return t != nil && t.creators.liveOriginalOperationLocked(t.operation, expected) &&
		t.operation.projectLaunch == t && t.operation.preparedEntered &&
		canonicalSupervisorTaskName(t.operation.task) == canonicalSupervisorTaskName(t.descriptor.TaskName)
}

// liveOriginalOperationLocked checks the passive creator record. A selected
// termination fences the original even while its tracker still shows it live.
func (r *daemonCreatorRecords) liveOriginalOperationLocked(op *daemonCreatorOperation, expected DaemonRuntimeEntry) bool {
	return r != nil && expected.CurrentPID > 0 && expected.PIDGeneration > 0 && !expected.StartedAt.IsZero() &&
		r.ownsOperationLocked(op) && !op.starting && op.startupErr == nil && op.owner != nil &&
		op.pid == expected.CurrentPID && op.generation == expected.PIDGeneration && op.startedAt.Equal(expected.StartedAt) &&
		!op.root.Known && op.rootErr == nil && !op.waiterDone && op.terminalAttempt == nil && op.terminal == nil && op.terminalErr == nil &&
		!op.otherTerminationSelected && op.forceStopTarget == nil && op.removalTarget == nil && op.removalRetainers == 0
}
