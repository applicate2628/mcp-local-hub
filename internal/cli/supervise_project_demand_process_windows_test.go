//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func attachNativeDemandProcess(t *testing.T, f *nativeProjectDemandFixture, stateDir string, active, dormant api.SupervisorDaemon) {
	t.Helper()
	if stateDir == "" || os.Getenv("MCPHUB_STATE_DIR_OVERRIDE") != stateDir {
		t.Fatal("native workspace proxy would not inherit the isolated state root")
	}
	checkGopls := os.Getenv("MCPHUB_TEST_DEMAND_GOPLS") == "1"
	h := f.h
	ctrl := h.ctrl
	ctx, cancel := context.WithCancel(ctrl.ctx)
	workers := &fixtureSpawnWorkers{}
	records := &daemonCreatorRecords{projectDemand: &ctrl.projectDemand}
	ctrl.daemonCreators = records
	crashes := make(chan crashEvent, 2)
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		runCrashEventBridge(ctx, crashes, h.loop, ctrl.events)
	}()
	spawn := makeProductionSpawnFnWithCreatorRecords(ctrl.events, h.tracker, ctrl.statePath, nil, "", crashes, ctx, nil, true, workers, records)
	terminate := guardForceStopTermination(records, makeProductionTerminationOutcomeFn(ctrl.events, nil, h.tracker, ctrl.statePath))

	var lifecycleMu sync.Mutex
	closing := false
	var enrolled api.SupervisorDaemon
	t.Cleanup(func() {
		lifecycleMu.Lock()
		closing = true
		lifecycleMu.Unlock()
		defer func() {
			settleFixtureSpawnWorkers(t, workers, cancel)
			<-bridgeDone
		}()
		// The serialized fixture has sealed launch admission. Each retained
		// owner can now complete without a new launcher entering behind it.
		for _, op := range records.operations {
			if op.startupErr != nil {
				if op.owner != nil && (!op.startupReceipt || !op.startupDisposition.StartupResourcesReleased) {
					t.Errorf("release fixture startup resources for %s: %v", op.task, op.startupErr)
				}
				continue
			}
			if op.owner == nil {
				t.Errorf("missing original fixture creator for %s", op.task)
				continue
			}
			cleanupCtx, stop := context.WithTimeout(context.Background(), daemonCreatorTerminalObservationBudget)
			result, err := records.completeTerminal(cleanupCtx, op, op.owner.TerminateCreatorAndWait)
			stop()
			if err != nil || result.Closure() == nil {
				t.Errorf("settle original fixture creator for %s: %v", op.task, err)
			}
		}
	})
	ctrl.portOwnerFn = func(port int) (int, bool, error) {
		probeCtx, stop := context.WithTimeout(ctx, portGateProbeDeadline)
		defer stop()
		return api.LoopbackPortOwnerPIDContext(probeCtx, port)
	}
	probe := defaultSupervisorLivenessProbe()
	ctrl.targetLivenessProbe = func(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		return targetSettlementLivenessWithContext(ctx, d, entry, now, probe, api.LoopbackPortOwnerPIDContext)
	}
	checkDescriptor := func(d api.SupervisorDaemon, provisional bool) error {
		if f.firstUse != nil {
			persisted, err := f.firstUse.readDescriptor(provisional)
			if err != nil {
				return err
			}
			if enrolled.TaskName != "" && !api.SameLSPReallocationDescriptor(persisted, enrolled) {
				return errors.New("the original first-use registration changed")
			}
			if api.SameLSPReallocationDescriptor(d, persisted) && d.ProjectDemandSelector == persisted.ProjectDemandSelector {
				return nil
			}
		} else if api.SameLSPReallocationDescriptor(d, active) || api.SameLSPReallocationDescriptor(d, dormant) {
			return nil
		}
		return fmt.Errorf("workspace proxy descriptor outside fixture: %s", d.TaskName)
	}
	ctrl.spawn = func(d api.SupervisorDaemon) error {
		lifecycleMu.Lock()
		defer lifecycleMu.Unlock()
		launch := h.spawnCalls.Add(1)
		if closing {
			return context.Canceled
		}
		if err := checkDescriptor(d, launch == 1); err != nil {
			return fmt.Errorf("workspace proxy launch: %w", err)
		}
		if pid, owned, err := ctrl.portOwnerFn(d.Port); err != nil || owned {
			return fmt.Errorf("workspace proxy port %d is not confirmed vacant (owner=%d): %v", d.Port, pid, err)
		}
		if f.firstUse != nil && enrolled.TaskName == "" {
			enrolled = d
		}
		return spawn(d)
	}
	ctrl.terminateOutcome = func(d api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
		lifecycleMu.Lock()
		defer lifecycleMu.Unlock()
		f.terminated.Add(1)
		if closing || !expected.Valid || expected != terminationExpectedTupleForTask(h.tracker, d.TaskName) {
			return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: errors.New("workspace proxy termination lacks current fixture identity")}
		}
		if err := checkDescriptor(d, false); err != nil {
			return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: err}
		}
		outcome := terminate(d, expected)
		if outcome.CleanupError != nil {
			t.Errorf("close native termination handle: %v", outcome.CleanupError)
		}
		return outcome
	}
	ctrl.terminate = func(d api.SupervisorDaemon) error {
		return ctrl.terminateOutcome(d, terminationExpectedTupleForTask(h.tracker, d.TaskName)).legacyError()
	}

	var original terminationExpectedTuple
	f.checkProcess = func(t *testing.T, held bool, launches int32) {
		t.Helper()
		activeDescriptor := active
		if f.firstUse != nil {
			var err error
			activeDescriptor, err = f.firstUse.readDescriptor(false)
			if err != nil {
				t.Fatalf("read back first-use registration and intent: %v", err)
			}
			lifecycleMu.Lock()
			launched := enrolled
			lifecycleMu.Unlock()
			if !api.SameLSPReallocationDescriptor(activeDescriptor, launched) {
				t.Fatal("persisted first-use registration changed from the original launcher input")
			}
		}
		probeCtx, stop := context.WithTimeout(ctx, portGateProbeDeadline)
		defer stop()
		owners, err := api.LoopbackPortOwnersSnapshotContext(probeCtx)
		if err != nil {
			t.Fatalf("observe workspace proxy listeners: %v", err)
		}
		if pid, listening := owners[dormant.Port]; dormant.Port > 0 && listening {
			t.Fatalf("dormant workspace unexpectedly has a listener on %d (PID %d)", dormant.Port, pid)
		}
		if entry, _ := h.tracker.Get(f.dormant); entry.CurrentPID != 0 || entry.PIDGeneration != 0 {
			t.Fatalf("dormant workspace unexpectedly has a process generation: PID %d, generation %d", entry.CurrentPID, entry.PIDGeneration)
		}
		records.mu.Lock()
		if len(records.operations) != int(launches) {
			count := len(records.operations)
			records.mu.Unlock()
			t.Fatalf("workspace proxy creator operations = %d, want %d", count, launches)
		}
		op := records.operations[len(records.operations)-1]
		child := terminationExpectedTuple{
			CanonicalTaskName: canonicalSupervisorTaskName(op.task), PID: op.pid, PIDGeneration: op.generation,
			StartedAt: op.startedAt.UTC().Format(time.RFC3339Nano),
			Valid:     op.owner != nil && op.pid > 0 && op.generation > 0 && !op.startedAt.IsZero(),
		}
		root, result, terminalErr := op.root, op.terminal, op.terminalErr
		records.mu.Unlock()
		if !child.Valid || child.CanonicalTaskName != canonicalSupervisorTaskName(activeDescriptor.TaskName) {
			t.Fatalf("workspace proxy lacks the original active creator identity: %+v", child)
		}
		if held {
			if original.Valid && (child.PIDGeneration <= original.PIDGeneration ||
				(child.PID == original.PID && child.StartedAt == original.StartedAt)) {
				t.Fatalf("resumed workspace proxy did not start a new incarnation: prior=%+v, current=%+v", original, child)
			}
			if owners[activeDescriptor.Port] != child.PID || terminationExpectedTupleForTask(h.tracker, activeDescriptor.TaskName) != child {
				t.Fatalf("active workspace port %d owner = %d, want tracked original child %+v", activeDescriptor.Port, owners[activeDescriptor.Port], child)
			}
			identity, err := api.ObserveSupervisorProcessIdentityV1(child.PID)
			if err != nil || identity.CreationTime != child.StartedAt || !strings.EqualFold(filepath.Clean(identity.ImagePath), filepath.Clean(activeDescriptor.Command)) {
				t.Fatalf("inspect original workspace proxy identity: observed=%+v, child=%+v, err=%v", identity, child, err)
			}
			if checkGopls {
				requireNativeDemandBackendReady(t, h.tracker, child)
			}
			original = child
			return
		}
		if pid, listening := owners[activeDescriptor.Port]; listening {
			t.Fatalf("released workspace still has a listener on %d (PID %d)", activeDescriptor.Port, pid)
		}
		if child != original || !root.Known || root.OriginalPID != original.PID || root.OriginalStartedAt != original.StartedAt || result.Closure() == nil || terminalErr != nil {
			t.Fatalf("release lacks the original process exit and resource closure: expected=%+v, root=%+v, err=%v", original, root, terminalErr)
		}
		if entry, _ := h.tracker.Get(activeDescriptor.TaskName); entry.CurrentPID != 0 || entry.PIDGeneration != original.PIDGeneration {
			t.Fatalf("original active generation remains tracked or changed after release: PID %d, generation %d", entry.CurrentPID, entry.PIDGeneration)
		}
		if checkGopls {
			h.tracker.mu.RLock()
			_, backendTracked := h.tracker.lazyReadiness[original.CanonicalTaskName]
			readiness := h.tracker.entries[original.CanonicalTaskName].ReadinessObservation
			h.tracker.mu.RUnlock()
			if backendTracked || readiness != nil {
				t.Fatal("released workspace retained backend readiness")
			}
			// The original Job reports lifetime membership and final vacancy.
			// Its accounting does not identify a separate gopls exit code.
			job := result.Snapshot().Native
			if !job.InitialAccountingKnown || job.InitialTotal < 2 || !job.FinalAccountingKnown ||
				job.FinalTotal != job.InitialTotal || job.FinalActive != 0 || !job.MemberHandlesClosed {
				t.Fatalf("workspace proxy Job did not prove descendant settlement: initial known=%t total=%d, final known=%t total=%d active=%d, handles closed=%t",
					job.InitialAccountingKnown, job.InitialTotal, job.FinalAccountingKnown, job.FinalTotal, job.FinalActive, job.MemberHandlesClosed)
			}
			t.Logf("workspace proxy Job settled %d lifetime processes with zero active", job.FinalTotal)
		}
	}
}

func requireNativeDemandBackendReady(t *testing.T, tracker *DaemonRuntimeTracker, child terminationExpectedTuple) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), api.SupervisorAggregateStatusTimeout)
	defer cancel()
	for {
		tracker.mu.RLock()
		entry := tracker.entries[child.CanonicalTaskName]
		backend := tracker.lazyReadiness[child.CanonicalTaskName]
		observation := entry.ReadinessObservation
		ready := backend.Epoch > 0 && backend.Transition == "ready" && observation != nil &&
			observation.Policy == api.ReadinessPolicyMCPUpstream && observation.PID == child.PID &&
			observation.ObservedPIDGeneration == uint64(child.PIDGeneration)
		tracker.mu.RUnlock()
		if !matchesProjectDemandChild(entry, child) {
			t.Fatalf("workspace proxy changed before backend readiness: expected=%+v, PID=%d, generation=%d", child, entry.CurrentPID, entry.PIDGeneration)
		}
		if ready {
			t.Logf("accepted backend readiness for workspace proxy PID %d, generation %d, epoch %d", child.PID, child.PIDGeneration, backend.Epoch)
			return
		}
		if err := waitForNextTargetSettlementProbe(ctx); err != nil {
			t.Fatalf("workspace proxy has no accepted upstream readiness for the original generation: epoch=%d transition=%q: %v", backend.Epoch, backend.Transition, err)
		}
	}
}
