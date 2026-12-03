package cli

import (
	"context"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

type productDispatchSource struct {
	operation *daemonCreatorOperation
	owner     *process.ProvisionalProcess
	identity  process.ProductDispatchIdentity
}

func (r *daemonCreatorRecords) currentProductDispatch(task string, entry DaemonRuntimeEntry, candidatePID int) productDispatchSource {
	if r == nil || entry.State != daemonRuntimeStateRunning || entry.CurrentPID <= 0 ||
		entry.PIDGeneration <= 0 || entry.StartedAt.IsZero() || candidatePID <= 0 || candidatePID == entry.CurrentPID ||
		uint64(candidatePID) > uint64(^uint32(0)) {
		return productDispatchSource{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, op := range r.operations {
		if op.task != task || op.pid != entry.CurrentPID || op.generation != entry.PIDGeneration ||
			!op.startedAt.Equal(entry.StartedAt) || op.owner == nil || op.complete || op.root.Known ||
			op.terminalDone != nil || op.terminal != nil || op.forceStopRequested ||
			op.otherTerminationSelected || op.removalRetainers != 0 {
			continue
		}
		id := op.productDispatch
		if id.PID == uint32(candidatePID) && id.NativeBirthFILETIME != 0 {
			return productDispatchSource{op, op.owner, id}
		}
	}
	return productDispatchSource{}
}

// Revalidate one observed PID against the same original Job and dispatch
// receipt. Sample the socket while the live member handle is retained and
// revalidate that same member after the sample. Callers check the tracker.
func (r *daemonCreatorRecords) matchOriginalProductDispatch(ctx context.Context, task string,
	entry DaemonRuntimeEntry, candidatePID int, observeSocket func() bool,
) bool {
	if ctx == nil || ctx.Err() != nil || observeSocket == nil {
		return false
	}
	source := r.currentProductDispatch(task, entry, candidatePID)
	if source.owner == nil {
		return false
	}
	observation, err := source.owner.ObserveOriginalMembers(ctx)
	if observation == nil {
		return false
	}
	matched := err == nil &&
		productDispatchMemberPresent(observation.Snapshot(), source.identity) &&
		observation.MatchOwnerPID(ctx, source.identity.PID) == nil && ctx.Err() == nil &&
		observeSocket() && observation.MatchOwnerPID(ctx, source.identity.PID) == nil
	closeReceipt, closeErr := observation.CloseObserved()
	return matched && closeReceipt != nil && closeErr == nil && ctx.Err() == nil &&
		r.currentProductDispatch(task, entry, candidatePID) == source
}

func productDispatchMemberPresent(snapshot process.OriginalJobMemberSnapshotV1, identity process.ProductDispatchIdentity) bool {
	if !snapshot.Complete || identity.PID == 0 || identity.NativeBirthFILETIME == 0 {
		return false
	}
	for _, row := range snapshot.Rows {
		if row.PID == identity.PID && row.NativeBirthFILETIME == identity.NativeBirthFILETIME &&
			row.MembershipDefined && row.IsMember && row.LiveDefined && row.Live {
			return true
		}
	}
	return false
}

// This observation augments readiness only; the ordinary liveness and stop
// predicates cannot consume the delegated success as direct PID authority.
func observeAdmittedProductListener(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry,
	base supervisorLivenessVerdict, match func(context.Context, string, DaemonRuntimeEntry, int, func() bool) bool,
	freshOwner func(context.Context, int) (int, bool, error),
) supervisorLivenessVerdict {
	if ctx == nil || ctx.Err() != nil || d.Port <= 0 || base.Reason != supervisorLivenessReasonPortOwnerMismatch ||
		base.ObservedPortOwnerPID <= 0 || match == nil || freshOwner == nil {
		return base
	}
	budget, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if !match(budget, d.TaskName, entry, base.ObservedPortOwnerPID, func() bool {
		pid, found, err := freshOwner(budget, d.Port)
		return err == nil && found && pid == base.ObservedPortOwnerPID
	}) || budget.Err() != nil {
		return base
	}
	return supervisorLivenessVerdict{Live: true, PortBound: true,
		OwnershipProof: supervisorLivenessProofAdmittedProductListener}
}
