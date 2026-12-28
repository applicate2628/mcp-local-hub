package cli

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func TestSettleReconcileTarget_DurableStopCannotReadyBeforeMirror(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		typedReadiness := 0
		h := newTargetSettlementHarnessWithLoop(t, func(ctrl *supervisorController, ev api.LoopEvent) bool {
			if ev.Kind == evControllerBarrier {
				if _, typed := ev.Body[controllerBarrierResultBodyKey].(targetReadinessLoopRequest); typed {
					typedReadiness++
				}
			}
			if ev.Kind != evStopBatch {
				return false
			}
			// Exercise actual FIFO admission, without starting the independent
			// post-admission port/exit settlement worker.
			request := ev.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest)
			request.reply <- ctrl.admitStopBatchOnLoop(request.command)
			return true
		})
		ctrl := h.ctrl
		task := canonicalSupervisorTaskName(h.target.TaskName)
		ctrl.statePath = filepath.Join(t.TempDir(), "supervisor-state.json")
		ctrl.smStates.Store(task, api.StRunning)
		ctrl.terminate = func(api.SupervisorDaemon) error { return errors.New("synthetic owned child remains running") }
		ctrl.spawn = func(api.SupervisorDaemon) error {
			t.Error("readiness and stop observation must not spawn a replacement")
			return errors.New("unexpected spawn")
		}
		original, present := ctrl.tracker.Get(task)
		if !present {
			t.Fatal("original runtime missing from fixture")
		}
		descriptor, present := ctrl.intentCache.LookupCanonical(task)
		if !present {
			t.Fatal("original descriptor missing from fixture")
		}
		intent := &api.SupervisorIntentFile{
			IntentGeneration: 1,
			Daemons:          []api.SupervisorDaemon{*descriptor},
			Stops: map[string]api.DaemonIntent{
				task: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
			},
		}
		command := api.StopBatchCommandV1{
			ProtocolVersion:  1,
			BatchID:          "stop-before-runtime-mirror",
			Targets:          []api.StopBatchTargetV1{{TaskName: task, ExpectedPort: h.target.ExpectedPort}},
			IntentGeneration: intent.IntentGeneration,
			SupervisorIntent: intent,
			UnifiedStops:     api.UnifiedStopsFile(intent, nil),
		}

		type durableOutcome struct {
			receipt api.StopSettlementReceiptV1
			err     error
		}
		durable := make(chan durableOutcome, 1)
		releaseMirror := make(chan struct{})
		openMirror := sync.OnceFunc(func() { close(releaseMirror) })
		defer openMirror()
		ctrl.tracker.persistStopBatchState = func(path string, change func(*api.SupervisorStateFile) error) error {
			if err := api.MutateSupervisorState(path, change); err != nil {
				durable <- durableOutcome{err: err}
				return err
			}
			file, err := api.ReadSupervisorState(path)
			if err != nil {
				durable <- durableOutcome{err: err}
				return err
			}
			durable <- durableOutcome{receipt: file.StopSettlements[task]}
			<-releaseMirror
			return nil
		}

		probeEntered := make(chan struct{})
		positiveProbe := make(chan struct{})
		openProbe := sync.OnceFunc(func() { close(positiveProbe) })
		defer openProbe()
		ctrl.targetLivenessProbe = func(ctx context.Context, _ api.SupervisorDaemon, _ DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
			close(probeEntered)
			select {
			case <-positiveProbe:
				return targetReadinessPositiveProbe()
			case <-ctx.Done():
				return supervisorLivenessVerdict{}
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan api.ReconcileTargetSettlement, 1)
		go func() { result <- ctrl.settleReconcileTarget(ctx, h.target) }()
		select {
		case <-probeEntered:
		case got := <-result:
			t.Fatalf("fixture did not reach positive probe: %+v", got)
		}

		admitted := make(chan stopBatchLoopResult, 1)
		if err := ctrl.eventLoop.PostCtx(t.Context(), api.LoopEvent{
			Kind: evStopBatch,
			Body: map[string]any{stopBatchRequestBodyKey: stopBatchLoopRequest{command: command, reply: admitted}},
		}); err != nil {
			t.Fatal(err)
		}
		var disk durableOutcome
		select {
		case disk = <-durable:
		case got := <-admitted:
			t.Fatalf("fixture refused before durable admission: %v", got.err)
		}
		if disk.err != nil || disk.receipt.PID != original.CurrentPID || disk.receipt.PIDGeneration != original.PIDGeneration ||
			disk.receipt.BatchID != command.BatchID || disk.receipt.Epoch == 0 {
			t.Fatalf("fixture did not publish the original receipt: %+v", disk)
		}
		if _, pending := ctrl.tracker.StopSettlementReceipt(task); pending || ctrl.stopBatchSMState(task) != api.StRunning {
			t.Fatal("fixture no longer holds the durable-write-to-mirror gap")
		}
		openProbe()
		// The controller is parked inside the real admission write, and the
		// positive probe has been released. All in-bubble pending work must
		// have reached a real wait before checking the observer's channel.
		synctest.Wait()
		select {
		case got := <-result:
			if got.State == api.ReconcileTargetSettlementReady {
				t.Fatalf("readiness returned before durable stop mirror: %+v", got)
			}
			t.Fatalf("fixture observer returned before its original cancellation: %+v", got)
		default:
		}
		cancel()
		got := <-result
		if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementCancelled ||
			got.CurrentPID != original.CurrentPID || got.PIDGeneration != original.PIDGeneration {
			t.Fatalf("blocked observation did not return original typed cancellation: %+v", got)
		}
		openMirror()
		if got := <-admitted; got.err != nil {
			t.Fatalf("fixture admission did not finish: %v", got.err)
		}
		// A cancelled observer has already left. A following barrier proves its
		// abandoned response did not block the FIFO.
		barrier, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if err := ctrl.waitForControllerBarrier(barrier); err != nil {
			t.Fatalf("abandoned readiness observation blocked the controller: %v", err)
		}
		if typedReadiness != 1 {
			t.Fatalf("processed %d abandoned typed readiness observations, want one", typedReadiness)
		}
		ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
			return targetReadinessPositiveProbe()
		}
		ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
		fresh := ctrl.settleReconcileTarget(t.Context(), h.target)
		pending, ok := ctrl.tracker.StopSettlementReceipt(task)
		current, present := ctrl.tracker.Get(task)
		if fresh.State != api.ReconcileTargetSettlementIncomplete || !ok || !sameStopSettlementAttempt(disk.receipt, pending) ||
			!present || current.CurrentPID != original.CurrentPID || current.PIDGeneration != original.PIDGeneration {
			t.Fatalf("fresh observation changed the pending original stop or its runtime: %+v, %+v, %+v", fresh, pending, current)
		}
	})
}

func TestSettleReconcileTarget_AmbiguousStopPublicationFencesReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	ctrl := h.ctrl
	task := canonicalSupervisorTaskName(h.target.TaskName)
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	unknown := errors.New("synthetic error after publication")
	ctrl.tracker.persistStopBatchState = func(path string, change func(*api.SupervisorStateFile) error) error {
		if err := api.MutateSupervisorState(path, change); err != nil {
			return err
		}
		return unknown
	}
	command := api.StopBatchCommandV1{
		ProtocolVersion: 1,
		BatchID:         "committed-before-error",
		Targets:         []api.StopBatchTargetV1{{TaskName: task, ExpectedPort: h.target.ExpectedPort}},
	}
	if _, err := ctrl.tracker.BeginStopSettlementBatch(statePath, command, map[string]int{task: h.target.ExpectedPort}); !errors.Is(err, unknown) {
		t.Fatalf("admission did not preserve the original writer error: %v", err)
	}
	file, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("fixture did not persist a stop before the writer error: %v", err)
	}
	onDisk, exists := file.StopSettlements[task]
	if !exists || onDisk.PID != 4812 || onDisk.PIDGeneration != 1 {
		t.Fatalf("fixture lacks the durable original stop: %+v", onDisk)
	}
	if _, mirrored := ctrl.tracker.StopSettlementReceipt(task); mirrored {
		t.Fatal("fixture unexpectedly mirrored the ambiguous write")
	}
	ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
	if got := ctrl.settleReconcileTarget(t.Context(), h.target); got.State != api.ReconcileTargetSettlementIncomplete {
		t.Fatalf("ambiguous stop publication was not fenced: %+v", got)
	}
	if err := ctrl.tracker.StopSettlementIntegrityError(); err == nil {
		t.Fatal("ambiguous publication was not reported as unresolved")
	}
	ctrl.tracker.HydrateFromState(file)
	pending, exists := ctrl.tracker.StopSettlementReceipt(task)
	if err := ctrl.tracker.StopSettlementIntegrityError(); err != nil || !exists || !reflect.DeepEqual(pending, onDisk) {
		t.Fatalf("hydration did not restore the original receipt before clearing the fence: %+v, %v", pending, err)
	}
	after, err := api.ReadSupervisorState(statePath)
	if err != nil || after == nil || !reflect.DeepEqual(after.StopSettlements[task], onDisk) {
		t.Fatalf("hydration erased or changed the durable original: %v", err)
	}
}

func TestSettleReconcileTarget_RejectedStopStagingPreservesReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	ctrl := h.ctrl
	task := canonicalSupervisorTaskName(h.target.TaskName)
	ctrl.tracker.persistStopBatchState = func(_ string, change func(*api.SupervisorStateFile) error) error {
		return change(&api.SupervisorStateFile{StopSettlementEpoch: ^uint64(0)})
	}
	command := api.StopBatchCommandV1{
		ProtocolVersion: 1,
		BatchID:         "refused-before-publication",
		Targets:         []api.StopBatchTargetV1{{TaskName: task, ExpectedPort: h.target.ExpectedPort}},
	}
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	if _, err := ctrl.tracker.BeginStopSettlementBatch(statePath, command, map[string]int{task: h.target.ExpectedPort}); err == nil {
		t.Fatal("overflowing fixture did not refuse before publication")
	}
	if err := ctrl.tracker.StopSettlementIntegrityError(); err != nil {
		t.Fatalf("pre-publication refusal corrupted the readiness fence: %v", err)
	}
	if got := ctrl.settleReconcileTarget(t.Context(), h.target); got.State != api.ReconcileTargetSettlementReady || got.CurrentPID != 4812 {
		t.Fatalf("pre-publication refusal changed normal readiness: %+v", got)
	}
}

func TestSettleReconcileTarget_FIFORequiresUnambiguousSelectedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*api.SupervisorIntentFile) *api.SupervisorIntentFile
	}{
		{name: "exact_selection"},
		{name: "unknown_selection", alter: func(*api.SupervisorIntentFile) *api.SupervisorIntentFile { return nil }},
		{name: "missing_task", alter: func(s *api.SupervisorIntentFile) *api.SupervisorIntentFile {
			s.Daemons = nil
			return s
		}},
		{name: "replaced_workspace", alter: func(s *api.SupervisorIntentFile) *api.SupervisorIntentFile {
			s.Daemons[0].Workspace += "-replacement"
			return s
		}},
		{name: "replaced_port", alter: func(s *api.SupervisorIntentFile) *api.SupervisorIntentFile {
			s.Daemons[0].Port++
			return s
		}},
		{name: "ambiguous_canonical_task", alter: func(s *api.SupervisorIntentFile) *api.SupervisorIntentFile {
			bare := s.Daemons[0]
			// The harness stores the canonical (leading-backslash) spelling.
			bare.TaskName = bare.TaskName[1:]
			s.Daemons = append(s.Daemons, bare)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sampled := 0
			h := newTargetSettlementHarnessWithLoop(t, func(ctrl *supervisorController, ev api.LoopEvent) bool {
				if ev.Kind != evControllerBarrier {
					return false
				}
				request, typed := ev.Body[controllerBarrierResultBodyKey].(targetReadinessLoopRequest)
				if !typed {
					return false
				}
				sampled++
				original := ctrl.intentCache.Snapshot()
				selected := *original
				selected.Daemons = append([]api.SupervisorDaemon(nil), original.Daemons...)
				if tc.alter != nil {
					ctrl.intentCache.Refresh(tc.alter(&selected))
				}
				// Restore the original selection before the off-loop reader sees
				// the reply. Only the FIFO observation can catch this mismatch.
				relay := make(chan targetReadinessObservation, 1)
				forward := request
				forward.reply = relay
				ev.Body = map[string]any{controllerBarrierResultBodyKey: forward}
				ctrl.handleLoopEvent(ev)
				ctrl.intentCache.Refresh(original)
				request.reply <- <-relay
				return true
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			// This ordinary Done-channel acknowledgement must not be mistaken
			// for a target-readiness observation.
			if err := h.ctrl.waitForControllerBarrier(ctx); err != nil {
				t.Fatalf("ordinary controller barrier no longer closes Done: %v", err)
			}
			h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
			result := h.ctrl.settleReconcileTarget(ctx, h.target)
			want := api.ReconcileTargetSettlementIncomplete
			wantSamples := 1
			if tc.alter == nil {
				want = api.ReconcileTargetSettlementReady
				wantSamples = 2
			}
			if sampled != wantSamples || result.State != want || result.CurrentPID != 4812 || result.PIDGeneration != 1 {
				t.Fatalf("sampled %d typed observations, want %d; got %+v, want %s for original generation", sampled, wantSamples, result, want)
			}
			if tc.alter != nil && result.Reason != api.ReconcileTargetReasonSettlementTimeout {
				t.Fatalf("unmatched selected identity was not held as incomplete: %+v", result)
			}
		})
	}
}

func TestSettleReconcileTarget_ResamplesRuntimeAfterRegistryRecheck(t *testing.T) {
	type firstReadinessSample struct {
		observed targetReadinessObservation
		reply    chan<- targetReadinessObservation
	}
	for _, tc := range []struct {
		name              string
		replaceRegistry   bool
		changeRuntime     func(*DaemonRuntimeTracker, string, DaemonRuntimeEntry)
		wantPID           int
		wantPIDGeneration int
	}{
		{name: "exited", changeRuntime: func(tracker *DaemonRuntimeTracker, task string, _ DaemonRuntimeEntry) {
			tracker.MarkExited(task)
		}, wantPIDGeneration: 1},
		{name: "same_pid_new_generation", changeRuntime: func(tracker *DaemonRuntimeTracker, task string, entry DaemonRuntimeEntry) {
			tracker.MarkSpawned(task, entry.CurrentPID, entry.StartedAt.Add(time.Second))
		}, wantPID: 4812, wantPIDGeneration: 2},
		{name: "registry_replacement", replaceRegistry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := make(chan firstReadinessSample, 1)
			sampled := false // FIFO goroutine only
			h := newTargetSettlementHarnessWithLoop(t, func(ctrl *supervisorController, ev api.LoopEvent) bool {
				if ev.Kind != evControllerBarrier || sampled {
					return false
				}
				request, typed := ev.Body[controllerBarrierResultBodyKey].(targetReadinessLoopRequest)
				if !typed {
					return false
				}
				sampled = true
				// Complete the original FIFO sample through its real handler.
				// Keep that reply private until the gap has been exercised.
				relay := make(chan targetReadinessObservation, 1)
				forward := request
				forward.reply = relay
				ev.Body = map[string]any{controllerBarrierResultBodyKey: forward}
				ctrl.handleLoopEvent(ev)
				observed := <-relay
				if tc.changeRuntime != nil {
					tc.changeRuntime(ctrl.tracker, request.target.TaskName, observed.entry)
				}
				first <- firstReadinessSample{observed: observed, reply: request.reply}
				return true
			})
			h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan api.ReconcileTargetSettlement, 1)
			go func() { done <- h.ctrl.settleReconcileTarget(ctx, h.target) }()
			var sample firstReadinessSample
			select {
			case sample = <-first:
			case early := <-done:
				t.Fatalf("settled before first FIFO sample: %+v", early)
			case <-ctx.Done():
				t.Fatal("first FIFO sample did not reach the relay")
			}
			if sample.observed.detail != "" || sample.observed.entry.CurrentPID != 4812 || sample.observed.entry.PIDGeneration != 1 {
				t.Fatalf("fixture did not capture the original positive FIFO sample: %+v", sample.observed)
			}
			if tc.replaceRegistry {
				replacement := h.row
				replacement.RegisteredAt = replacement.RegisteredAt.Add(time.Nanosecond)
				writeTargetSettlementRegistryRow(t, h.registry, replacement)
			}
			sample.reply <- sample.observed

			var got api.ReconcileTargetSettlement
			select {
			case got = <-done:
			case <-ctx.Done():
				t.Fatal("settlement did not complete after the FIFO sample was released")
			}
			if tc.replaceRegistry {
				if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonTargetGenerationReplaced {
					t.Fatalf("registry replacement after the first FIFO sample was not rejected: %+v", got)
				}
				return
			}
			if got.State == api.ReconcileTargetSettlementReady {
				t.Fatalf("stale readiness after registry recheck: %+v", got)
			}
			if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementTimeout ||
				got.CurrentPID != tc.wantPID || got.PIDGeneration != tc.wantPIDGeneration {
				t.Fatalf("settlement = %+v, want incomplete for runtime PID %d generation %d", got, tc.wantPID, tc.wantPIDGeneration)
			}
		})
	}
}

func targetReadinessPositiveProbe() supervisorLivenessVerdict {
	return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
}
