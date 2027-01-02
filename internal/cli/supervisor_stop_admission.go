package cli

import (
	"fmt"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

// BeginStopSettlementBatch durably admits a complete v1 stop command as one
// atomic state-file mutation.  It does not alter the in-memory mirror or post
// a controller event until every canonical descriptor, port and running
// generation validates.  Callers must post exactly one command only after
// this method returns its ordered receipts.
func (t *DaemonRuntimeTracker) BeginStopSettlementBatch(path string, command api.StopBatchCommandV1, descriptorPorts map[string]int) ([]api.StopSettlementReceiptV1, error) {
	if t == nil {
		return nil, fmt.Errorf("nil daemon runtime tracker")
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("empty supervisor state path")
	}
	if command.ProtocolVersion != 1 || strings.TrimSpace(command.BatchID) == "" || len(command.Targets) == 0 {
		return nil, fmt.Errorf("invalid stop batch v1")
	}
	t.persistMu.Lock()
	defer t.persistMu.Unlock()

	// Validate the full batch under one snapshot.  Do not build a partial list:
	// an invalid Nth target must leave every preceding task untouched.
	targets := make([]string, len(command.Targets))
	entries := make([]DaemonRuntimeEntry, len(command.Targets))
	seen := make(map[string]struct{}, len(command.Targets))
	t.mu.RLock()
	if t.stopSettlementIntegrityErr != "" {
		err := t.stopSettlementIntegrityErr
		t.mu.RUnlock()
		return nil, fmt.Errorf("stop settlement recovery required: %s", err)
	}
	knownEpoch := t.stopSettlementEpoch
	for i, target := range command.Targets {
		taskName := canonicalSupervisorTaskName(target.TaskName)
		if target.TaskName != taskName || target.ExpectedPort <= 0 || target.ExpectedPort > 65535 {
			t.mu.RUnlock()
			return nil, fmt.Errorf("invalid stop batch target at index %d", i)
		}
		if _, duplicate := seen[taskName]; duplicate {
			t.mu.RUnlock()
			return nil, fmt.Errorf("duplicate stop batch target %s", taskName)
		}
		seen[taskName] = struct{}{}
		if port, ok := descriptorPorts[taskName]; !ok || port != target.ExpectedPort {
			t.mu.RUnlock()
			return nil, fmt.Errorf("descriptor port mismatch for %s", taskName)
		}
		entry, present := t.entries[taskName]
		if !stopSettlementAdmissionEntry(entry, present) {
			t.mu.RUnlock()
			return nil, fmt.Errorf("stop settlement requires running generation or idle port fence for %s", taskName)
		}
		if _, pending := t.stopSettlements[taskName]; pending {
			t.mu.RUnlock()
			return nil, fmt.Errorf("stop settlement already pending for %s", taskName)
		}
		targets[i], entries[i] = taskName, entry
	}
	t.mu.RUnlock()
	if uint64(len(targets)) > ^uint64(0)-knownEpoch {
		return nil, fmt.Errorf("stop settlement epoch overflow")
	}
	receipts := make([]api.StopSettlementReceiptV1, len(targets))
	persist := t.persistStopBatchState
	if persist == nil {
		persist = api.MutateSupervisorState
	}
	staged := false
	if err := persist(path, func(file *api.SupervisorStateFile) error {
		epoch := file.StopSettlementEpoch
		if knownEpoch > epoch {
			epoch = knownEpoch
		}
		if uint64(len(targets)) > ^uint64(0)-epoch {
			return fmt.Errorf("stop settlement epoch overflow")
		}
		for i, taskName := range targets {
			if _, exists := file.StopSettlements[taskName]; exists {
				return fmt.Errorf("stop settlement already durable for %s", taskName)
			}
			epoch++
			phase, mode, startedAt := api.StopSettlementPhaseStopRequested, "stop", entries[i].StartedAt.UTC().Format(time.RFC3339Nano)
			if entries[i].CurrentPID == 0 {
				phase, mode, startedAt = api.StopSettlementPhaseExitObserved, "port_fence", ""
			}
			receipts[i] = api.StopSettlementReceiptV1{
				Version: 1, BatchID: command.BatchID, TaskName: taskName, Epoch: epoch, PID: entries[i].CurrentPID,
				StartedAt: startedAt, PIDGeneration: entries[i].PIDGeneration,
				BatchIndex: i, Mode: "stop", Port: command.Targets[i].ExpectedPort,
				Revision: 1, Attempt: 1, Phase: phase, OperationID: command.BatchID,
			}
			receipts[i].Mode = mode
			file.StopSettlements[taskName] = receipts[i]
		}
		file.StopSettlementEpoch = epoch
		if err := advanceStopSettlementMapMetadata(file); err != nil {
			return err
		}
		staged = true
		return nil
	}); err != nil {
		if staged {
			// A writer can return an error after publishing the file. Without a
			// confirmed outcome, the absence of a mirror is not a safe fence.
			t.mu.Lock()
			if t.stopSettlementIntegrityErr == "" {
				t.stopSettlementIntegrityErr = "stop batch publication outcome is unknown"
			}
			t.mu.Unlock()
		}
		return nil, fmt.Errorf("persist stop batch: %w", err)
	}

	// Install the whole mirror only if every staged runtime identity remains
	// current.  A raced exit leaves disk recovery material and refuses the FIFO
	// post, never a half-admitted transaction.
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, taskName := range targets {
		current, present := t.entries[taskName]
		if !present || !sameStopSettlementRuntimeIdentity(current, receipts[i]) {
			t.stopSettlementIntegrityErr = fmt.Sprintf("durable stop batch mirror not installed for %s", taskName)
			return nil, fmt.Errorf("stop batch raced runtime generation for %s", taskName)
		}
		if _, pending := t.stopSettlements[taskName]; pending {
			t.stopSettlementIntegrityErr = fmt.Sprintf("durable stop batch mirror changed during admission for %s", taskName)
			return nil, fmt.Errorf("stop settlement changed during batch admission for %s", taskName)
		}
	}
	if t.stopSettlements == nil {
		t.stopSettlements = map[string]api.StopSettlementReceiptV1{}
	}
	for _, receipt := range receipts {
		t.stopSettlements[receipt.TaskName] = receipt
		if receipt.Epoch > t.stopSettlementEpoch {
			t.stopSettlementEpoch = receipt.Epoch
		}
	}
	return receipts, nil
}

// tryReconcileTargetReadiness observes the runtime and stop fence together
// without making the controller loop wait for another tracker user.
func (t *DaemonRuntimeTracker) tryReconcileTargetReadiness(taskName string, expected DaemonRuntimeEntry) (DaemonRuntimeEntry, string) {
	if !t.mu.TryRLock() {
		return expected, "target runtime snapshot is busy"
	}
	defer t.mu.RUnlock()
	return t.reconcileTargetReadinessLocked(taskName, expected)
}

func (t *DaemonRuntimeTracker) reconcileTargetReadinessLocked(taskName string, expected DaemonRuntimeEntry) (DaemonRuntimeEntry, string) {
	current, present := t.entries[taskName]
	if !present || current.State != daemonRuntimeStateRunning ||
		current.CurrentPID != expected.CurrentPID || current.PIDGeneration != expected.PIDGeneration ||
		!current.StartedAt.Equal(expected.StartedAt) {
		return current, "runtime state or identity changed during readiness probe"
	}
	if t.stopSettlementIntegrityErr != "" {
		return current, "stop settlement integrity is unresolved"
	}
	if _, pending := t.stopSettlements[taskName]; pending {
		return current, "target stop settlement is pending"
	}
	return current, ""
}
