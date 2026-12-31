package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func TestStopBatchSettlementRequiresControllerIdleAndFreeListener(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 1

	loop := api.NewEventLoop(8)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	tracker.MarkExited(taskName)
	ctrl := &supervisorController{
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{
		TaskName: taskName,
		Port:     port,
	}}})
	ctrl.smStates.Store(taskName, api.StIdle)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind != evControllerBarrier {
			t.Fatalf("unexpected loop event: %+v", event)
		}
		close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.Run(loopCtx)

	got := ctrl.settleStopBatchTargets(context.Background(), []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, nil)[0]
	if got.State != api.StoppedSettlementStopped || got.Reason != api.StoppedSettlementReasonStopped {
		t.Fatalf("settlement = %+v, want stopped/free", got)
	}
	if got.CurrentPID != 0 || got.PIDGeneration != 1 {
		t.Fatalf("terminal runtime identity = pid %d generation %d, want 0/1", got.CurrentPID, got.PIDGeneration)
	}
}

func TestStopBatchSettlementRejectsIdleStateWithLiveListener(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 9128

	loop := api.NewEventLoop(8)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	tracker.MarkExited(taskName)
	ctrl := &supervisorController{
		intentCache: newIntentCache(),
		eventLoop:   loop,
		tracker:     tracker,
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{port: 4812}, nil
		},
		stoppedSettlementWait: func(context.Context) error {
			return context.DeadlineExceeded
		},
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{
		TaskName: taskName,
		Port:     port,
	}}})
	ctrl.smStates.Store(taskName, api.StIdle)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind != evControllerBarrier {
			t.Fatalf("unexpected loop event: %+v", event)
		}
		close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.Run(loopCtx)

	got := ctrl.settleStopBatchTargets(context.Background(), []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, nil)[0]
	if got.State != api.StoppedSettlementFailed || got.Reason != api.StoppedSettlementReasonListenerAlive {
		t.Fatalf("settlement = %+v, want failed/listener_alive", got)
	}
	if got.CurrentPID != 4812 || got.PIDGeneration != 1 {
		t.Fatalf("live listener identity = pid %d generation %d, want 4812/1", got.CurrentPID, got.PIDGeneration)
	}
}

func TestStopBatchSettlementCommitsDurableReceiptLastAfterExactExitAndFreePort(t *testing.T) {
	stateDir := t.TempDir()
	statePath := filepath.Join(stateDir, "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 1 // matches beginStopSettlementForTest

	loop := api.NewEventLoop(8)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	if _, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", ""); err != nil {
		t.Fatalf("record exact exit observation: %v", err)
	}
	tracker.MarkExited(taskName)
	ctrl := &supervisorController{
		intentCache: newIntentCache(),
		eventLoop:   loop,
		tracker:     tracker,
		statePath:   statePath,
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{
		TaskName: taskName,
		Port:     port,
	}}})
	ctrl.smStates.Store(taskName, api.StIdle)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind == evControllerBarrier {
			close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
		}
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.Run(loopCtx)

	got := ctrl.settleStopBatchTargets(context.Background(), []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, []api.StopSettlementReceiptV1{receipt})[0]
	if got.State != api.StoppedSettlementStopped || got.Reason != api.StoppedSettlementReasonStopped {
		t.Fatalf("settlement = %+v, want stopped/free", got)
	}
	if receipt, present := tracker.StopSettlementReceipt(taskName); present {
		t.Fatalf("terminal receipt remained in runtime tracker: %+v", receipt)
	}
	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if _, present := state.StopSettlements[taskName]; present {
		t.Fatalf("terminal receipt remained durable: %+v", state.StopSettlements[taskName])
	}
}

func TestStopBatchSettlementDoesNotChangeReplacementReceipt(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	for _, tc := range []struct {
		name          string
		beforeProbe   bool
		listenerAlive bool
		nextAttempt   bool
	}{
		{name: "replaced_before_barrier_reply", beforeProbe: true},
		{name: "late_free_listener"},
		{name: "late_occupied_listener", listenerAlive: true},
		{name: "resumed_receipt_has_new_attempt", nextAttempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
			tracker := NewDaemonRuntimeTracker()
			setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateIdle, 0, 7)
			intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
				taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
			}}
			command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "original-stop", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
			var replacement api.StopSettlementReceiptV1
			replace := func() error {
				original, pending := tracker.StopSettlementReceipt(taskName)
				if !pending || original.BatchID != command.BatchID || original.Attempt != 1 {
					return errors.New("the original receipt was not admitted")
				}
				if tc.nextAttempt {
					failed, err := tracker.AdvanceStopSettlement(statePath, original, api.StopSettlementPhaseFailed, api.StopSettlementFailureListenerAlive, "test observation was retried")
					if err != nil {
						return err
					}
					replacement, err = tracker.AdvanceStopSettlement(statePath, failed, failed.ResumePhase, "", "")
					return err
				}
				released, err := tracker.AdvanceStopSettlement(statePath, original, api.StopSettlementPhasePortReleased, "", "")
				if err != nil {
					return err
				}
				if err = tracker.RemoveStopSettlement(statePath, released); err != nil {
					return err
				}
				next := command
				next.BatchID = "replacement-stop"
				receipts, err := tracker.BeginStopSettlementBatch(statePath, next, stopBatchPorts(next))
				if err != nil {
					return err
				}
				replacement = receipts[0]
				if tc.beforeProbe {
					replacement, err = tracker.AdvanceStopSettlement(statePath, replacement, api.StopSettlementPhasePortReleased, "", "")
				}
				return err
			}

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			loop := api.NewEventLoop(8)
			loopDone := make(chan struct{})
			var replaceErr error
			ctrl := &supervisorController{
				ctx:          ctx,
				intentCache:  newIntentCache(),
				daemonIntent: newDaemonIntentCache(),
				eventLoop:    loop,
				tracker:      tracker,
				statePath:    statePath,
				stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
					if !tc.beforeProbe {
						replaceErr = replace()
					}
					if tc.listenerAlive {
						return map[int]int{port: 7777}, nil
					}
					return nil, nil
				},
				stoppedSettlementWait: func(context.Context) error { return context.DeadlineExceeded },
			}
			ctrl.intentCache.Refresh(intent)
			ctrl.daemonIntent.Refresh(command.UnifiedStops)
			loop.RegisterHandler(func(event api.LoopEvent) {
				if tc.beforeProbe && event.Kind == evControllerBarrier {
					replaceErr = replace()
				}
				ctrl.handleLoopEvent(event)
			})
			go func() {
				defer close(loopDone)
				loop.Run(ctx)
			}()

			result, err := ctrl.postStopBatchAndSettle(ctx, command)
			cancel()
			<-loopDone
			if err != nil {
				t.Fatalf("test prerequisites: settlement error=%v", err)
			}
			if replaceErr != nil || replacement.Epoch == 0 {
				t.Fatalf("test prerequisites: replacement error=%v receipt=%+v", replaceErr, replacement)
			}
			if got, pending := tracker.StopSettlementReceipt(taskName); !pending || got != replacement {
				t.Fatalf("late observation changed replacement tracker receipt: got=%+v pending=%v, want %+v", got, pending, replacement)
			}
			state, err := api.ReadSupervisorState(statePath)
			if err != nil {
				t.Fatalf("read durable state: %v", err)
			}
			if got := state.StopSettlements[taskName]; got != replacement {
				t.Fatalf("late observation changed replacement durable receipt: got=%+v, want %+v", got, replacement)
			}
			if len(result.Settlements) != 1 || result.Settlements[0].State != api.StoppedSettlementIncomplete || result.Settlements[0].Reason != api.StoppedSettlementReasonIdentityUnverified {
				t.Fatalf("late observation = %+v, want one incomplete identity result", result.Settlements)
			}
		})
	}
}

func TestAdmittedStopBatchSettlementIsSupervisorOwned(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	for _, tc := range []struct {
		name     string
		join     bool
		shutdown bool
	}{
		{name: "joined_after_disconnect", join: true},
		{name: "disconnected_client_still_settles_free_listener"},
		{name: "supervisor_shutdown_ends_probe", shutdown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
			tracker := NewDaemonRuntimeTracker()
			setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateIdle, 0, 7)
			intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
				taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
			}}
			command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "disconnect-stop", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}

			supervisorCtx, cancelSupervisor := context.WithCancel(context.Background())
			testCtx, cancelTest := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelTest()
			clientCtx, cancelClient := context.WithTimeout(supervisorCtx, 10*time.Second)
			defer cancelClient()
			wantDeadline, _ := clientCtx.Deadline()
			admitted := make(chan struct{})
			releaseBarrier := make(chan struct{})
			admissionReply := make(chan stopBatchLoopResult, 1)
			var owner *stopReceiptObservation
			type observation struct {
				deadline time.Time
				err      error
			}
			probeSeen := make(chan observation, 1)

			loop := api.NewEventLoop(8)
			ctrl := &supervisorController{
				ctx:          supervisorCtx,
				intentCache:  newIntentCache(),
				daemonIntent: newDaemonIntentCache(),
				eventLoop:    loop,
				tracker:      tracker,
				statePath:    statePath,
				stoppedSettlementPortOwnersSnapshot: func(ctx context.Context) (map[int]int, error) {
					deadline, _ := ctx.Deadline()
					probeSeen <- observation{deadline: deadline, err: ctx.Err()}
					if tc.shutdown {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return nil, nil
				},
			}
			ctrl.intentCache.Refresh(intent)
			ctrl.daemonIntent.Refresh(command.UnifiedStops)
			if tc.join {
				first := ctrl.admitStopBatchOnLoop(command)
				if first.err != nil || first.joined || len(first.receipts) != 1 {
					t.Fatalf("first durable admission: %+v", first)
				}
				command.BatchID = "compatible-retry"
			}
			loop.RegisterHandler(func(event api.LoopEvent) {
				if event.Kind != evStopBatch {
					ctrl.handleLoopEvent(event)
					return
				}
				request := event.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest)
				// Hold both replies away from the client to model a
				// disconnection before the admission acknowledgement is read.
				request.reply = admissionReply
				event.Body[stopBatchRequestBodyKey] = request
				ctrl.handleLoopEvent(event)
				close(admitted)
				select {
				case <-releaseBarrier:
				case <-supervisorCtx.Done():
				}
			})
			loopDone := make(chan struct{})
			go func() {
				defer close(loopDone)
				loop.Run(supervisorCtx)
			}()
			defer func() {
				cancelSupervisor()
				<-loopDone
				ctrl.stopSettlementWorkers.Wait()
			}()
			clientDone := make(chan error, 1)
			go func() {
				_, err := ctrl.postStopBatchAndSettle(clientCtx, command)
				clientDone <- err
			}()
			select {
			case <-admitted:
			case <-testCtx.Done():
				t.Fatal("durable FIFO admission did not complete")
			}
			receipt, pending := tracker.StopSettlementReceipt(taskName)
			if !pending || receipt.Phase != api.StopSettlementPhaseExitObserved {
				t.Fatalf("before probe: receipt=%+v pending=%v", receipt, pending)
			}
			select {
			case ack := <-admissionReply:
				owner = ack.observations[0]
				if ack.err != nil || len(ack.receipts) != 1 || ack.receipts[0] != receipt {
					t.Fatalf("admission did not acknowledge the original receipt: %+v", ack)
				}
			default:
				t.Fatal("FIFO withheld admission acknowledgement until settlement")
			}
			admittedState, err := api.ReadSupervisorState(statePath)
			if err != nil || admittedState.StopSettlements[taskName] != receipt {
				t.Fatalf("ack did not follow durable admission: state=%+v err=%v", admittedState, err)
			}
			cancelClient()
			select {
			case err := <-clientDone:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("client returned %v, want cancellation", err)
				}
			case <-testCtx.Done():
				t.Fatal("client did not stop waiting")
			}

			assertProbe := func(got observation) {
				t.Helper()
				if got.err != nil || !got.deadline.Equal(wantDeadline) {
					t.Fatalf("owner context at probe: err=%v deadline=%v, want uncanceled with original deadline %v", got.err, got.deadline, wantDeadline)
				}
			}
			close(releaseBarrier)
			if tc.shutdown {
				select {
				case got := <-probeSeen:
					assertProbe(got)
				case <-owner.done:
					t.Fatal("accepted batch returned without a Supervisor-owned probe")
				case <-testCtx.Done():
					t.Fatal("accepted batch did not probe")
				}
				cancelSupervisor()
			}
			select {
			case <-owner.done:
				rows := []api.StoppedSettlement{owner.row}
				want := api.StoppedSettlementStopped
				if tc.shutdown {
					want = api.StoppedSettlementIncomplete
				}
				if len(rows) != 1 || rows[0].TaskName != taskName || rows[0].State != want {
					t.Fatalf("Supervisor settlement: %+v, want %s", rows, want)
				}
			case <-testCtx.Done():
				t.Fatal("bounded owner did not return")
			}

			ctrl.stopSettlementWorkers.Wait()
			if _, active := ctrl.stopSettlementObservers.Load(taskName); active {
				t.Fatal("completed observation retained a slot")
			}
			state, err := api.ReadSupervisorState(statePath)
			if err != nil {
				t.Fatalf("read durable state: %v", err)
			}
			got, pending := tracker.StopSettlementReceipt(taskName)
			durable, durablePending := state.StopSettlements[taskName]
			if tc.shutdown {
				if !pending || got != receipt || !durablePending || durable != receipt {
					t.Fatalf("Supervisor shutdown did not retain exact receipt: tracker=%+v durable=%+v want=%+v", got, durable, receipt)
				}
				if _, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName); armed {
					t.Fatal("Supervisor shutdown armed another recovery")
				}
			} else {
				if pending || durablePending {
					t.Fatalf("accepted stop lost its owner after client cancellation: tracker=%+v durable=%+v", got, durable)
				}
				select {
				case probe := <-probeSeen:
					assertProbe(probe)
				default:
					t.Fatal("receipt committed without a Supervisor-owned probe")
				}
			}
		})
	}
}

// The wire handler only emits top-level STOP_BATCH_INCOMPLETE before an
// acknowledgement. After admission the client expects an exact ordered echo;
// waiting for an absent result must not turn the echo into success.
func TestStopBatchTimeoutRetainsOnlyAcknowledgedTargets(t *testing.T) {
	for _, tc := range []struct {
		name string
		ack  bool
	}{
		{name: "before_ack"},
		{name: "after_ack", ack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loopCtx, halt := context.WithCancel(t.Context())
				loop := api.NewEventLoop(4)
				loopDone := make(chan struct{})
				defer func() {
					halt()
					<-loopDone
				}()
				command := api.StopBatchCommandV1{
					ProtocolVersion: 1,
					BatchID:         "ordered-deadline",
					Targets: []api.StopBatchTargetV1{
						{TaskName: `\mcp-local-hub-time-default`, ExpectedPort: 9242},
						{TaskName: `\mcp-local-hub-tasks-default`, ExpectedPort: 9243},
					},
				}
				loop.RegisterHandler(func(event api.LoopEvent) {
					if tc.ack && event.Kind == evStopBatch {
						request := event.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest)
						request.reply <- stopBatchLoopResult{observations: []*stopReceiptObservation{{}, {}}}
					}
				})
				go func() {
					defer close(loopDone)
					loop.Run(loopCtx)
				}()

				ctrl := &supervisorController{ctx: loopCtx, eventLoop: loop, tracker: NewDaemonRuntimeTracker()}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				result, err := ctrl.postStopBatchAndSettle(ctx, command)
				if !tc.ack {
					if !errors.Is(err, context.DeadlineExceeded) || len(result.Settlements) != 0 {
						t.Fatalf("before ack: rows=%+v err=%v, want only a deadline error", result.Settlements, err)
					}
					return
				}
				if err != nil || result.BatchID != command.BatchID || len(result.Settlements) != len(command.Targets) {
					t.Fatalf("after ack: result=%+v err=%v, want the original ordered target rows", result, err)
				}
				for i, row := range result.Settlements {
					if row.TaskName != command.Targets[i].TaskName || row.State != api.StoppedSettlementIncomplete || row.Reason != api.StoppedSettlementReasonSettlementTimeout {
						t.Fatalf("row %d = %+v, want same-order incomplete/settlement_timeout", i, row)
					}
				}
			})
		})
	}
}

func TestAdmittedStopBatchDeadlineHandsOffExactRecovery(t *testing.T) {
	for _, tc := range []struct {
		name             string
		holdProbe        bool
		recoveryTimeout  bool
		replaceBeforeRun bool
	}{
		{name: "fifo_barrier"},
		{name: "timeout_during_recovery", recoveryTimeout: true},
		{name: "listener_probe", holdProbe: true},
		{name: "replacement_not_recovered", replaceBeforeRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const taskName = `\mcp-local-hub-time-default`
				const port = 9242
				statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
				tracker := NewDaemonRuntimeTracker()
				setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateIdle, 0, 7)
				intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
					taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
				}}
				command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "deadline-stop", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: 1, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
				loop := api.NewEventLoop(8)
				loopCtx, stop := context.WithCancel(t.Context())
				loopDone := make(chan struct{})
				defer func() {
					stop()
					<-loopDone
				}()
				held := make(chan struct{})
				releaseBarrier := make(chan struct{})
				ownerDone := make(chan *stopReceiptObservation, 1)
				recovery := make(chan string, 1)
				var requests, barriers, probes, recoveries atomic.Int32
				noProcessWork := func(api.SupervisorDaemon) error {
					t.Error("idle port-fence recovery attempted process work")
					return errors.New("unexpected process operation")
				}
				ctrl := &supervisorController{
					ctx:          loopCtx,
					intentCache:  newIntentCache(),
					daemonIntent: newDaemonIntentCache(),
					eventLoop:    loop,
					tracker:      tracker,
					statePath:    statePath,
					terminate:    noProcessWork,
					spawn:        noProcessWork,
					stoppedSettlementPortOwnersSnapshot: func(ctx context.Context) (map[int]int, error) {
						sweep := probes.Add(1)
						if tc.recoveryTimeout && sweep == 1 {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						if sweep == 1 && tc.holdProbe {
							close(held)
							<-ctx.Done()
							return nil, ctx.Err()
						}
						return nil, nil
					},
				}
				ctrl.intentCache.Refresh(intent)
				ctrl.daemonIntent.Refresh(command.UnifiedStops)
				loop.RegisterHandler(func(event api.LoopEvent) {
					switch event.Kind {
					case evStopBatch:
						requests.Add(1)
						request := event.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest)
						clientReply := request.reply
						request.reply = make(chan stopBatchLoopResult, 1)
						ctrl.handleStopBatchOnLoop(request)
						outcome := <-request.reply
						clientReply <- outcome
						ownerDone <- outcome.observations[0]
						return
					case evControllerBarrier:
						if barriers.Add(1) == 1 && !tc.holdProbe {
							close(held)
							select {
							case <-releaseBarrier:
							case <-loopCtx.Done():
							}
						}
					case evStopSettlementRecovery:
						if recoveries.Add(1) == 1 {
							recovery <- event.TaskName
						}
					}
					ctrl.handleLoopEvent(event)
				})
				go func() {
					defer close(loopDone)
					loop.Run(loopCtx)
				}()

				type batchReply struct {
					result api.StopBatchResultV1
					err    error
				}
				clientDone := make(chan batchReply, 1)
				clientCtx, cancel := context.WithTimeout(loopCtx, 100*time.Millisecond)
				defer cancel()
				go func() {
					got, err := ctrl.postStopBatchAndSettle(clientCtx, command)
					clientDone <- batchReply{result: got, err: err}
				}()

				awaitStopSettlementSignal(t, "original observation blocked under its deadline", held)
				original, pending := tracker.StopSettlementReceipt(taskName)
				if !pending || original.Mode != "port_fence" || original.Phase != api.StopSettlementPhaseExitObserved {
					t.Fatalf("did not admit an exact idle fence: %+v pending=%v", original, pending)
				}
				assertIncomplete := func(rows []api.StoppedSettlement) {
					t.Helper()
					if len(rows) != 1 || rows[0].TaskName != taskName || rows[0].State != api.StoppedSettlementIncomplete || rows[0].Reason != api.StoppedSettlementReasonSettlementTimeout {
						t.Fatalf("initial observation reported %+v, want same target incomplete at the original deadline", rows)
					}
				}
				beforeRecovery := <-clientDone
				if beforeRecovery.err != nil || beforeRecovery.result.BatchID != command.BatchID {
					t.Fatalf("durably admitted request did not return its own echo: %+v", beforeRecovery)
				}
				assertIncomplete(beforeRecovery.result.Settlements)
				owner := <-ownerDone
				<-owner.done
				assertIncomplete([]api.StoppedSettlement{owner.row})
				state, err := api.ReadSupervisorState(statePath)
				if err != nil || state.StopSettlements[taskName] != original {
					t.Fatalf("expired observation changed original receipt: state=%+v err=%v", state, err)
				}

				var replacement api.StopSettlementReceiptV1
				if tc.replaceBeforeRun {
					released, err := tracker.AdvanceStopSettlement(statePath, original, api.StopSettlementPhasePortReleased, "", "")
					if err != nil {
						t.Fatal(err)
					}
					if err := tracker.RemoveStopSettlement(statePath, released); err != nil {
						t.Fatal(err)
					}
					command.BatchID = "replacement-stop"
					rows, err := tracker.BeginStopSettlementBatch(statePath, command, map[string]int{taskName: port})
					if err != nil {
						t.Fatal(err)
					}
					replacement = rows[0]
				}
				close(releaseBarrier)
				select {
				case got := <-recovery:
					if got != taskName {
						t.Fatalf("recovery was scheduled for %q instead of %q", got, taskName)
					}
				case <-time.After(2 * stopSettlementRecoveryRetryDelay):
					t.Fatal("deadline left an accepted idle fence without a recovery owner")
				}
				synctest.Wait()
				wantRecoveries := int32(1)
				if tc.recoveryTimeout {
					time.Sleep(api.DefaultTargetedReconcileTimeout + 2*stopSettlementRecoveryRetryDelay)
					synctest.Wait()
					wantRecoveries++
				}
				state, err = api.ReadSupervisorState(statePath)
				if err != nil || requests.Load() != 1 || recoveries.Load() != wantRecoveries {
					t.Fatalf("recovery required a second request or sweep: requests=%d recoveries=%d err=%v", requests.Load(), recoveries.Load(), err)
				}
				current, pending := tracker.StopSettlementReceipt(taskName)
				durable, persisted := state.StopSettlements[taskName]
				if tc.replaceBeforeRun {
					if !pending || current != replacement || !persisted || durable != replacement || probes.Load() != 0 {
						t.Fatalf("stale recovery used the replacement: current=%+v durable=%+v probes=%d", current, durable, probes.Load())
					}
					return
				}
				wantProbes := wantRecoveries
				if tc.holdProbe {
					wantProbes++
				}
				if pending || persisted || state.StopSettlementEpoch != original.Epoch || probes.Load() != wantProbes {
					t.Fatalf("existing recovery did not settle exactly the original fence: current=%+v durable=%+v epoch=%d probes=%d", current, durable, state.StopSettlementEpoch, probes.Load())
				}
			})
		})
	}
}

func TestAdmittedTrackedStopResumesOnMatchingOwnedWait(t *testing.T) {
	for _, tc := range []struct {
		name     string
		freeNow  bool
		occupied bool
		replace  bool
		shutdown bool
	}{
		{name: "late_matching_wait"},
		{name: "free_before_matching_wait", freeNow: true},
		{name: "occupied_before_matching_wait", occupied: true},
		{name: "replacement", replace: true},
		{name: "shutdown", shutdown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const taskName = `\mcp-local-hub-time-default`
				const port, pid, listenerPID = 9242, 4812, 9412
				started := time.Now().UTC()
				statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
				tracker := NewDaemonRuntimeTracker()
				generation := tracker.MarkSpawned(taskName, pid, started)
				intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
					taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
				}}
				command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "delayed-owned-wait", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: 1, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
				loop := api.NewEventLoop(8)
				loopCtx, stop := context.WithCancel(t.Context())
				loopDone := make(chan struct{})
				defer func() {
					stop()
					<-loopDone
				}()
				var terminates, probes, ticks atomic.Int32
				firstTick := make(chan struct{})
				busyObservation := make(chan *stopReceiptObservation, 1)
				var ctrl *supervisorController
				ctrl = &supervisorController{
					ctx:          loopCtx,
					intentCache:  newIntentCache(),
					daemonIntent: newDaemonIntentCache(),
					eventLoop:    loop,
					tracker:      tracker,
					statePath:    statePath,
					terminateOutcome: func(_ api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
						if terminates.Add(1) != 1 || !tracker.MarkExitedIfCurrent(taskName, expected.PIDGeneration) {
							t.Error("did not terminate only the original owned generation")
						}
						return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: expected}
					},
					spawn: func(api.SupervisorDaemon) error {
						t.Error("owned stop recovery attempted to spawn")
						return errors.New("unexpected spawn")
					},
					stoppedSettlementPortOwnersSnapshot: func(ctx context.Context) (map[int]int, error) {
						if probes.Add(1) == 1 {
							if tc.occupied {
								slot, _ := ctrl.stopSettlementObservers.Load(taskName)
								owner, _ := slot.(*stopReceiptObservation)
								busyObservation <- owner
								return map[int]int{port: listenerPID}, nil
							}
							if !tc.freeNow {
								<-ctx.Done()
								return nil, ctx.Err()
							}
						}
						return nil, nil
					},
					stoppedSettlementWait: func(ctx context.Context) error {
						if tc.occupied {
							<-ctx.Done()
							return ctx.Err()
						}
						return waitForNextTargetSettlementProbe(ctx)
					},
				}
				ctrl.intentCache.Refresh(intent)
				ctrl.daemonIntent.Refresh(command.UnifiedStops)
				ctrl.smStates.Store(taskName, api.StRunning)
				ctrl.ownSpawned.Store(taskName, true)
				ctrl.reaperOutstanding.Store(taskName, true)
				loop.RegisterHandler(func(event api.LoopEvent) {
					ctrl.handleLoopEvent(event)
					if event.Kind == evStopSettlementRecovery && ticks.Add(1) == 1 {
						close(firstTick)
					}
				})
				go func() {
					defer close(loopDone)
					loop.Run(loopCtx)
				}()

				ctx, cancel := context.WithTimeout(loopCtx, 100*time.Millisecond)
				defer cancel()
				result, err := ctrl.postStopBatchAndSettle(ctx, command)
				if err != nil || len(result.Settlements) != 1 {
					t.Fatalf("initial response before exact wait: %+v err=%v", result, err)
				}
				row := result.Settlements[0]
				if row.State != api.StoppedSettlementIncomplete &&
					!(tc.occupied && row.State == api.StoppedSettlementFailed && row.Reason == api.StoppedSettlementReasonListenerAlive) {
					t.Fatalf("initial response before exact wait: %+v", row)
				}
				select {
				case <-firstTick:
				case <-time.After(2 * stopSettlementRecoveryRetryDelay):
					t.Fatal("an unresolved accepted stop did not hand off to existing recovery")
				}
				original, pending := tracker.StopSettlementReceipt(taskName)
				entry, _ := tracker.Get(taskName)
				if !pending || original.Phase != api.StopSettlementPhaseStopRequested || entry.CurrentPID != 0 || probes.Load() != 1 || terminates.Load() != 1 {
					t.Fatalf("early tick ran without matching exit: receipt=%+v runtime=%+v probes=%d terminates=%d", original, entry, probes.Load(), terminates.Load())
				}
				if tc.occupied {
					var owner *stopReceiptObservation
					select {
					case owner = <-busyObservation:
					default:
						t.Fatal("busy listener probe was not reached")
					}
					if owner == nil {
						t.Fatal("busy listener probe had no shared receipt observer")
					}
					awaitStopSettlementSignal(t, "busy observation terminal result", owner.done)
					row := owner.row
					if row.State != api.StoppedSettlementFailed || row.Reason != api.StoppedSettlementReasonListenerAlive ||
						row.CurrentPID != listenerPID || row.PIDGeneration != generation {
						t.Fatalf("busy observation did not preserve its diagnostic: %+v", row)
					}
					state, err := api.ReadSupervisorState(statePath)
					if err != nil || original != owner.receipt || state.StopSettlements[taskName] != original {
						t.Fatalf("deadline changed the original receipt before exact Wait: tracker=%+v state=%+v err=%v", original, state, err)
					}
				}
				var replacement api.StopSettlementReceiptV1
				if tc.replace {
					exited, err := tracker.AdvanceStopSettlement(statePath, original, api.StopSettlementPhaseExitObserved, "", "")
					if err != nil {
						t.Fatal(err)
					}
					released, err := tracker.AdvanceStopSettlement(statePath, exited, api.StopSettlementPhasePortReleased, "", "")
					if err != nil {
						t.Fatal(err)
					}
					if err := tracker.RemoveStopSettlement(statePath, released); err != nil {
						t.Fatal(err)
					}
					tracker.MarkSpawned(taskName, pid+1, started.Add(time.Second))
					command.BatchID = "replacement-owned-stop"
					rows, err := tracker.BeginStopSettlementBatch(statePath, command, map[string]int{taskName: port})
					if err != nil {
						t.Fatal(err)
					}
					replacement = rows[0]
				}
				exit := api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: taskName, Body: map[string]any{
					"pid": pid, "pid_generation": generation, "started_at": started.Format(time.RFC3339Nano), supervisorCleanExitBodyKey: true,
				}}
				if tc.shutdown {
					stop()
					<-loopDone
					// Model the matching exit at the shutdown boundary with
					// no running loop; a new observer would violate the stop.
					ctrl.handleLoopEvent(exit)
				} else if err := loop.PostCtx(loopCtx, exit); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()

				state, err := api.ReadSupervisorState(statePath)
				if err != nil || ticks.Load() != 1 || terminates.Load() != 1 {
					t.Fatalf("owned exit used another timer or terminate: ticks=%d terminates=%d err=%v", ticks.Load(), terminates.Load(), err)
				}
				current, pending := tracker.StopSettlementReceipt(taskName)
				durable, persisted := state.StopSettlements[taskName]
				switch {
				case tc.replace:
					if !pending || current != replacement || !persisted || durable != replacement || probes.Load() != 1 {
						t.Fatalf("superseded wait affected replacement: tracker=%+v file=%+v probes=%d", current, durable, probes.Load())
					}
				case tc.shutdown:
					if !pending || !persisted || durable != current || !sameStopSettlementAttempt(original, current) || probes.Load() != 1 {
						t.Fatalf("shutdown did not preserve the recovery obligation: tracker=%+v file=%+v probes=%d", current, durable, probes.Load())
					}
				default:
					if pending || persisted || state.StopSettlementEpoch != original.Epoch || probes.Load() != 2 {
						t.Fatalf("matching owned exit lost its finish-only recovery: tracker=%+v file=%+v epoch=%d probes=%d", current, durable, state.StopSettlementEpoch, probes.Load())
					}
				}
			})
		})
	}
}

func TestStopSettlementPersistenceWaitHonorsCancellation(t *testing.T) {
	for _, phase := range []api.StopSettlementPhase{api.StopSettlementPhaseExitObserved, api.StopSettlementPhasePortReleased} {
		t.Run(string(phase), func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
			const taskName = `\mcp-local-hub-time-default`
			tracker := NewDaemonRuntimeTracker()
			tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
			receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
			exited, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", "")
			if err != nil {
				t.Fatal(err)
			}
			receipt = exited
			if phase == api.StopSettlementPhasePortReleased {
				receipt, err = tracker.AdvanceStopSettlement(statePath, receipt, phase, "", "")
				if err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}

			tracker.persistMu.Lock()
			defer tracker.persistMu.Unlock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			waiting := make(chan struct{}, 1)
			witness := stopSettlementPersistenceWaitContext{Context: ctx, waiting: waiting}
			done := make(chan api.StoppedSettlement, 1)
			controller := &supervisorController{ctx: ctx, statePath: statePath, tracker: tracker}
			free := api.StoppedSettlement{TaskName: taskName, State: api.StoppedSettlementStopped, Reason: api.StoppedSettlementReasonStopped, PIDGeneration: receipt.PIDGeneration}
			go func() {
				done <- controller.finalizeStoppedSettlementReceipt(witness, receipt, free)
			}()
			awaitStopSettlementSignal(t, "cancellable wait at held persistence gate", waiting)
			cancel()
			select {
			case got := <-done:
				if got.State != api.StoppedSettlementIncomplete || got.Reason != api.StoppedSettlementReasonSettlementCancelled {
					t.Fatalf("waiting on %s returned %+v, want incomplete/cancelled", phase, got)
				}
			case <-time.After(time.Second):
				t.Fatal("settlement waited for the held tracker gate after cancellation")
			}
			after, err := os.ReadFile(statePath)
			current, pending := tracker.StopSettlementReceipt(taskName)
			if err != nil || string(after) != string(before) || !pending || current != receipt {
				t.Fatalf("cancelled wait changed durable state or mirror: err=%v got=%+v pending=%v", err, current, pending)
			}
		})
	}
}

type stopSettlementPersistenceWaitContext struct {
	context.Context
	waiting chan<- struct{}
}

func (c stopSettlementPersistenceWaitContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestRecoverPendingStopReceiptsOwnsOneBoundedRecoverySweep(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 1
	loop := api.NewEventLoop(8)
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	var err error
	receipt, err = tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", "")
	if err != nil {
		t.Fatalf("record exact exit: %v", err)
	}
	tracker.MarkExited(taskName)
	ctrl := &supervisorController{
		ctx:          loopCtx,
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}})
	ctrl.daemonIntent.Refresh(&api.DaemonIntentFile{Tasks: map[string]api.DaemonIntent{taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()}}})
	ctrl.smStates.Store(taskName, api.StIdle)
	entry, present := tracker.Get(taskName)
	if !present || !stopReceiptRecoveryIdentityMatches(receipt, receipt.Phase, entry) {
		t.Fatalf("exit-observed recovery identity mismatch: receipt=%+v entry=%+v present=%v", receipt, entry, present)
	}
	recoveryDelivered := make(chan api.LoopEvent, 1)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind == evStopSettlementRecovery {
			recoveryDelivered <- event
		}
		ctrl.handleLoopEvent(event)
	})
	go loop.Run(loopCtx)

	if err := ctrl.enqueueStopSettlementRecovery(context.Background(), taskName); err != nil {
		t.Fatalf("enqueue recovery: %v", err)
	}
	select {
	case event := <-recoveryDelivered:
		if event.TaskName != taskName {
			t.Fatalf("recovery event task = %q, want %q", event.TaskName, taskName)
		}
	case <-time.After(time.Second):
		t.Fatal("FIFO recovery event was not delivered")
	}
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	for {
		if _, pending := tracker.StopSettlementReceipt(taskName); !pending {
			break
		}
		select {
		case <-timeout.C:
			current, _ := tracker.StopSettlementReceipt(taskName)
			currentEntry, currentPresent := tracker.Get(taskName)
			_, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName)
			t.Fatalf("FIFO recovery left receipt pending: phase=%s mode=%s failure=%s resume=%s receipt=%+v entry=%+v entry_present=%v armed=%v", current.Phase, current.Mode, current.FailureClass, current.ResumePhase, current, currentEntry, currentPresent, armed)
		default:
			runtime.Gosched()
		}
	}
}

func TestControllerRealChildExitAdvancesOnlyMatchingStopReceipt(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	ctrl := &supervisorController{
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		tracker:      tracker,
		statePath:    statePath,
		terminate:    func(api.SupervisorDaemon) error { return nil },
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: 9128}}})
	ctrl.daemonIntent.Refresh(&api.DaemonIntentFile{Tasks: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped},
	}})
	ctrl.smStates.Store(taskName, api.StExiting)

	ctrl.handleLoopEvent(api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: taskName, Body: map[string]any{
		"pid":            4812,
		"pid_generation": 1,
		"started_at":     "2026-08-31T12:00:00Z",
		"clean_exit":     true,
	}})
	got, present := tracker.StopSettlementReceipt(taskName)
	if !present || got.Phase != api.StopSettlementPhaseExitObserved || got.Epoch != receipt.Epoch || got.PID != receipt.PID || got.PIDGeneration != receipt.PIDGeneration {
		t.Fatalf("receipt after exact real exit = %+v present=%v, want matching exit-observed receipt", got, present)
	}
}

func TestSupervisorStatusDaemons_ProjectsPendingStopReceiptAsStopping(t *testing.T) {
	stateDir := t.TempDir()
	const taskName = `\mcp-local-hub-time-default`
	const port = 9128
	if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{{
		TaskName: taskName,
		Port:     port,
	}}}); err != nil {
		t.Fatalf("write intent: %v", err)
	}
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	_ = beginStopSettlementForTest(t, tracker, filepath.Join(stateDir, "supervisor-state.json"), taskName)
	oldSnapshot := loopbackPortOwnersSnapshotFn
	loopbackPortOwnersSnapshotFn = func() (map[int]int, error) { return map[int]int{port: 4812}, nil }
	t.Cleanup(func() { loopbackPortOwnersSnapshotFn = oldSnapshot })

	rows, err := supervisorStatusDaemons(stateDir, tracker, nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(rows) != 1 || rows[0]["state"] != "Stopping" {
		t.Fatalf("status rows = %+v, want one Stopping row", rows)
	}
	diagnostic, ok := rows[0]["stop_settlement"].(map[string]any)
	if !ok || diagnostic["phase"] != string(api.StopSettlementPhaseStopRequested) || diagnostic["observed_port_owner_pid"] != 4812 {
		t.Fatalf("stop settlement diagnostic = %#v, want stop-requested receipt and owner pid", rows[0]["stop_settlement"])
	}
}

func TestStopBatchAdmissionDurablyMirrorsWholeBatchBeforeTransitions(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const first = `\mcp-local-hub-time-default`
	const second = `\mcp-local-hub-fetch-default`
	tracker := NewDaemonRuntimeTracker()
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	tracker.MarkSpawned(first, 4812, started)
	tracker.MarkSpawned(second, 4813, started)
	stops := map[string]api.DaemonIntent{
		first:  {Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: time.Now().UTC()},
		second: {Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: time.Now().UTC()},
	}
	intent := &api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: first, Port: 9242}, {TaskName: second, Port: 9243}}, Stops: stops}
	ctrl := &supervisorController{
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		tracker:      tracker,
		statePath:    statePath,
		terminate:    func(api.SupervisorDaemon) error { return nil },
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(first, api.StRunning)
	ctrl.smStates.Store(second, api.StRunning)
	intent.IntentGeneration = 1
	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "admission-whole-batch", Targets: []api.StopBatchTargetV1{{TaskName: first, ExpectedPort: 9242}, {TaskName: second, ExpectedPort: 9243}}, IntentGeneration: 1, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	if outcome := ctrl.admitStopBatchOnLoop(command); outcome.err != nil {
		t.Fatalf("batch admission: %v", outcome.err)
	}
	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read batch state: %v", err)
	}
	if len(state.StopSettlements) != 2 {
		t.Fatalf("state receipts = %+v, want full batch", state.StopSettlements)
	}
	for _, taskName := range []string{first, second} {
		receipt, ok := tracker.StopSettlementReceipt(taskName)
		if !ok || receipt.BatchID != command.BatchID || receipt.Phase != api.StopSettlementPhaseStopRequested || state.StopSettlements[taskName] != receipt {
			t.Fatalf("receipt %s memory=%+v durable=%+v, want exact stop_requested mirror", taskName, receipt, state.StopSettlements[taskName])
		}
	}
}

// TestStopBatchJoinsCompatiblePendingReceipt proves the duplicate-stop race is
// a JOIN, not a second lifecycle transaction.  The second caller reaches the
// FIFO while the first owned child exit is deliberately held: it must reuse the
// first durable receipt, issue no second terminate, then settle after that
// exact exit and listener release.
func TestStopBatchJoinsCompatiblePendingReceipt(t *testing.T) {
	t.Run("both_waiting", func(t *testing.T) { testStopBatchCompatiblePendingReceipt(t, false) })
	t.Run("after_disconnect", func(t *testing.T) { testStopBatchCompatiblePendingReceipt(t, true) })
}
func testStopBatchCompatiblePendingReceipt(t *testing.T, disconnect bool) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	started := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	loop := api.NewEventLoop(16)
	loopCtx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	defer func() {
		cancel()
		<-loopDone
	}()
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, started)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
	}}
	var terminateCalls atomic.Int32
	terminateIssued := make(chan struct{})
	snapshotEntered := make(chan struct{})
	secondAdmitted := make(chan struct{})
	releaseSnapshots := make(chan struct{})
	var snapshotCalls atomic.Int32
	ctrl := &supervisorController{
		ctx:          loopCtx,
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		terminate: func(api.SupervisorDaemon) error {
			if got := terminateCalls.Add(1); got != 1 {
				t.Errorf("terminate calls = %d, want exactly one", got)
			}
			close(terminateIssued)
			return nil // exact owned-child exit remains held below.
		},
		stoppedSettlementPortOwnersSnapshot: func(ctx context.Context) (map[int]int, error) {
			if snapshotCalls.Add(1) == 1 {
				close(snapshotEntered)
			}
			select {
			case <-releaseSnapshots:
				return map[int]int{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(taskName, api.StRunning)
	loop.RegisterHandler(func(ev api.LoopEvent) {
		ctrl.handleLoopEvent(ev)
		if ev.Kind == evStopBatch && ev.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest).command.BatchID == "second-stop" {
			close(secondAdmitted)
		}
	})
	go func() {
		defer close(loopDone)
		loop.Run(loopCtx)
	}()

	first := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "first-stop", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	second := first
	second.BatchID = "second-stop"
	firstResult := make(chan api.StopBatchResultV1, 1)
	firstErr := make(chan error, 1)
	firstCtx, detach := context.WithCancel(loopCtx)
	defer detach()
	go func() {
		result, err := ctrl.postStopBatchAndSettle(firstCtx, first)
		firstResult <- result
		firstErr <- err
	}()
	awaitStopSettlementSignal(t, "first terminate", terminateIssued)
	awaitStopSettlementSignal(t, "first settlement snapshot", snapshotEntered)

	pinned, exists := tracker.StopSettlementReceipt(taskName)
	if !exists {
		t.Fatal("missing initial receipt")
	}
	if disconnect {
		detach()
		select {
		case err := <-firstErr:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("first client continued waiting after disconnection")
		}
		if got := <-firstResult; len(got.Settlements) != 1 || got.Settlements[0].Reason != api.StoppedSettlementReasonSettlementCancelled {
			t.Fatalf("disconnect result: %+v", got)
		}
	}

	secondResult := make(chan api.StopBatchResultV1, 1)
	secondErr := make(chan error, 1)
	go func() {
		result, err := ctrl.postStopBatchAndSettle(context.Background(), second)
		secondResult <- result
		secondErr <- err
	}()
	awaitStopSettlementSignal(t, "second joined FIFO admission", secondAdmitted)
	if got := snapshotCalls.Load(); got != 1 {
		t.Fatalf("JOIN started an extra observation: %d snapshots", got)
	}

	if current, ok := tracker.StopSettlementReceipt(taskName); !ok || current != pinned {
		t.Fatal("JOIN changed the admitted receipt")
	}
	if !tracker.MarkExitedIfCurrent(taskName, 1) {
		t.Fatal("held child exit did not match the first runtime generation")
	}
	if err := loop.PostCtx(context.Background(), api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: taskName, Body: map[string]any{
		"pid": 4812, "pid_generation": 1, "started_at": started.UTC().Format(time.RFC3339Nano), "clean_exit": true,
	}}); err != nil {
		t.Fatalf("post held child exit: %v", err)
	}
	if err := ctrl.waitForControllerBarrier(context.Background()); err != nil {
		t.Fatalf("wait for held child exit: %v", err)
	}
	close(releaseSnapshots)

	type outcome struct {
		name   string
		result <-chan api.StopBatchResultV1
		err    <-chan error
		batch  string
	}
	calls := []outcome{{name: "second", result: secondResult, err: secondErr, batch: second.BatchID}}
	if !disconnect {
		calls = append(calls, outcome{name: "first", result: firstResult, err: firstErr, batch: first.BatchID})
	}
	for _, call := range calls {
		select {
		case err := <-call.err:
			if err != nil {
				t.Fatalf("%s stop: %v", call.name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %s stop", call.name)
		}
		result := <-call.result
		if result.BatchID != call.batch || len(result.Settlements) != 1 || result.Settlements[0].State != api.StoppedSettlementStopped {
			t.Fatalf("%s result = %+v, want its own batch ID and terminal stop", call.name, result)
		}
	}
	ctrl.stopSettlementWorkers.Wait()
	if got := snapshotCalls.Load(); got != 1 {
		t.Fatalf("JOIN used %d listener observations, want one", got)
	}
	ctrl.stopSettlementWorkers.Wait()
	if got := snapshotCalls.Load(); got != 1 {
		t.Fatalf("concurrent JOIN issued %d probes for one held attempt", got)
	}
	if got := terminateCalls.Load(); got != 1 {
		t.Fatalf("terminate calls after JOIN = %d, want one", got)
	}
	if _, pending := tracker.StopSettlementReceipt(taskName); pending {
		t.Fatal("joined stop left a receipt after exact exit and free listener")
	}
	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read joined stop state: %v", err)
	}
	if state.StopSettlementEpoch != 1 || len(state.StopSettlements) != 0 {
		t.Fatalf("joined stop durable state = %+v, want one admitted epoch and no terminal receipt", state)
	}
}

func TestStopBatchJoinRefusesIncompatiblePendingReceipt(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	started := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, tracker *DaemonRuntimeTracker, ctrl *supervisorController, command *api.StopBatchCommandV1, statePath string)
	}{
		{
			name: "failed_receipt",
			mutate: func(t *testing.T, tracker *DaemonRuntimeTracker, _ *supervisorController, _ *api.StopBatchCommandV1, statePath string) {
				t.Helper()
				receipt, _ := tracker.StopSettlementReceipt(taskName)
				if _, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseFailed, api.StopSettlementFailureProcessAlive, "first stop remains active"); err != nil {
					t.Fatalf("fail pending receipt: %v", err)
				}
			},
		},
		{
			name: "re_enabled_current_intent",
			mutate: func(t *testing.T, _ *DaemonRuntimeTracker, ctrl *supervisorController, _ *api.StopBatchCommandV1, _ string) {
				t.Helper()
				ctrl.intentCache.Refresh(&api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
					taskName: {Desired: "running", UpdatedAt: time.Now().UTC()},
				}})
			},
		},
		{
			name: "runtime_generation_replaced",
			mutate: func(t *testing.T, tracker *DaemonRuntimeTracker, _ *supervisorController, _ *api.StopBatchCommandV1, _ string) {
				t.Helper()
				tracker.MarkSpawned(taskName, 4813, started.Add(time.Second))
			},
		},
		{
			name: "current_descriptor_port_mismatch",
			mutate: func(t *testing.T, _ *DaemonRuntimeTracker, ctrl *supervisorController, command *api.StopBatchCommandV1, _ string) {
				t.Helper()
				const changedPort = port + 1
				changed := &api.SupervisorIntentFile{IntentGeneration: 2, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: changedPort}}, Stops: map[string]api.DaemonIntent{
					taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
				}}
				command.IntentGeneration = changed.IntentGeneration
				command.SupervisorIntent = changed
				command.UnifiedStops = api.UnifiedStopsFile(changed, nil)
				command.Targets[0].ExpectedPort = changedPort
				ctrl.intentCache.Refresh(changed)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
			tracker := NewDaemonRuntimeTracker()
			tracker.MarkSpawned(taskName, 4812, started)
			intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
				taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: time.Now().UTC()},
			}}
			command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "new-stop", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
			if _, err := tracker.BeginStopSettlementBatch(statePath, api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "pending-stop", Targets: command.Targets}, map[string]int{taskName: port}); err != nil {
				t.Fatalf("seed pending stop receipt: %v", err)
			}
			ctrl := &supervisorController{intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), tracker: tracker, statePath: statePath, terminate: func(api.SupervisorDaemon) error { t.Fatal("incompatible pending receipt issued terminate"); return nil }}
			ctrl.intentCache.Refresh(intent)
			ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
			ctrl.smStates.Store(taskName, api.StRunning)
			tc.mutate(t, tracker, ctrl, &command, statePath)

			joined, err := ctrl.joinPendingStopBatch(command)
			if err == nil || joined != nil {
				t.Fatalf("join incompatible pending receipt = joined=%v err=%v, want refusal", joined, err)
			}
			if _, pending := tracker.StopSettlementReceipt(taskName); !pending {
				t.Fatal("incompatible JOIN removed or replaced pending receipt")
			}
		})
	}
}

func TestStopBatchObserverSharesSubsetAndKeepsTargetOrder(t *testing.T) {
	const first = `\mcp-local-hub-time-default`
	const other = `\mcp-local-hub-fetch-default`
	tracker := NewDaemonRuntimeTracker()
	setStopSettlementTestEntry(tracker, first, daemonRuntimeStateIdle, 0, 1)
	setStopSettlementTestEntry(tracker, other, daemonRuntimeStateIdle, 0, 2)
	intent := &api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: first, Port: 9242}, {TaskName: other, Port: 9243}}}
	cmd := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "overlap", Targets: []api.StopBatchTargetV1{{TaskName: first, ExpectedPort: 9242}, {TaskName: other, ExpectedPort: 9243}}}
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	receipts, err := tracker.BeginStopSettlementBatch(statePath, cmd, stopBatchPorts(cmd))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	loop := api.NewEventLoop(8)
	release := make(chan struct{})
	var calls atomic.Int32
	ctrl := &supervisorController{ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), tracker: tracker, statePath: statePath,
		stoppedSettlementPortOwnersSnapshot: func(ctx context.Context) (map[int]int, error) {
			calls.Add(1)
			select {
			case <-release:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	ctrl.intentCache.Refresh(intent)
	loop.RegisterHandler(ctrl.handleLoopEvent)
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); loop.Run(ctx) }()
	defer func() { cancel(); <-loopDone; ctrl.stopSettlementWorkers.Wait() }()
	deadline, _ := ctx.Deadline()
	held := ctrl.observeStopReceiptsOnLoop(receipts[:1], deadline)[0]
	reversed := ctrl.observeStopReceiptsOnLoop([]api.StopSettlementReceiptV1{receipts[1], receipts[0]}, deadline)
	subset := ctrl.observeStopReceiptsOnLoop(receipts[1:], deadline)
	if reversed[1] != held || reversed[0] != subset[0] {
		t.Fatal("overlapping commands did not attach to the exact existing rows")
	}
	close(release)
	for i, want := range []string{other, first} {
		awaitStopSettlementSignal(t, "overlapping row", reversed[i].done)
		row := reversed[i].row
		if row.TaskName != want || row.State != api.StoppedSettlementStopped {
			t.Fatalf("row %d: %+v, want stopped for %s", i, row, want)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("snapshot calls=%d, want one per newly owned subset", got)
	}
}

func TestStopBatchMixedTrackedAndIdlePortFenceAdmitsInOrder(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const tracked = `\mcp-local-hub-time-default`
	const fenced = `\mcp-local-hub-fetch-default`
	tracker := NewDaemonRuntimeTracker()
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	tracker.MarkSpawned(tracked, 4812, started)
	tracker.MarkSpawned(fenced, 4813, started)
	tracker.MarkExited(fenced)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: tracked, Port: 9242}, {TaskName: fenced, Port: 9243}}, Stops: map[string]api.DaemonIntent{
		tracked: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
		fenced:  {Desired: api.IntentDesiredStopped, UpdatedAt: started},
	}}
	terminated := 0
	ctrl := &supervisorController{intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), tracker: tracker, statePath: statePath, terminate: func(api.SupervisorDaemon) error { terminated++; return nil }}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(tracked, api.StRunning)
	ctrl.smStates.Store(fenced, api.StIdle)
	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "mixed-port-fence", Targets: []api.StopBatchTargetV1{{TaskName: tracked, ExpectedPort: 9242}, {TaskName: fenced, ExpectedPort: 9243}}, IntentGeneration: 1, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	if result := ctrl.admitStopBatchOnLoop(command); result.err != nil {
		t.Fatalf("admit mixed batch: %v", result.err)
	}
	if terminated != 1 {
		t.Fatalf("terminate calls = %d, want one tracked target only", terminated)
	}
	trackedReceipt, trackedOK := tracker.StopSettlementReceipt(tracked)
	fencedReceipt, fencedOK := tracker.StopSettlementReceipt(fenced)
	if !trackedOK || trackedReceipt.Phase != api.StopSettlementPhaseStopRequested || trackedReceipt.Mode != "stop" {
		t.Fatalf("tracked receipt = %+v present=%v", trackedReceipt, trackedOK)
	}
	if !fencedOK || fencedReceipt.Phase != api.StopSettlementPhaseExitObserved || fencedReceipt.Mode != "port_fence" || fencedReceipt.PID != 0 {
		t.Fatalf("port fence receipt = %+v present=%v", fencedReceipt, fencedOK)
	}
}

func TestStopBatchCrashedBackoffWithNoPIDSettlesThroughIdlePortFence(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-paper-search-mcp-default`
	const port = 9127
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	loop := api.NewEventLoop(8)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, started)
	tracker.MarkBackoff(taskName)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
	}}
	terminateCalls := 0
	spawnCalls := 0
	ctrl := &supervisorController{
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		terminate: func(api.SupervisorDaemon) error {
			terminateCalls++
			return nil
		},
		spawn: func(api.SupervisorDaemon) error {
			spawnCalls++
			return nil
		},
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(taskName, api.StBackoffWaiting)
	loop.RegisterHandler(func(event api.LoopEvent) {
		switch event.Kind {
		case evStopBatch:
			ctrl.handleStopBatchOnLoop(event.Body[stopBatchRequestBodyKey].(stopBatchLoopRequest))
		case api.EvTimerDue:
			// A timer queued before the stopped-intent transition is stale: the
			// backoff was cancelled, so it cannot respawn.
			ctrl.handleLoopEvent(event)
		case evControllerBarrier:
			close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
		}
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl.ctx = loopCtx
	go loop.Run(loopCtx)

	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "crashed-backoff-port-fence", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	result, err := ctrl.postStopBatchAndSettle(context.Background(), command)
	if err != nil {
		t.Fatalf("stop crashed backoff daemon: %v", err)
	}
	if len(result.Settlements) != 1 || result.Settlements[0].State != api.StoppedSettlementStopped || result.Settlements[0].Reason != api.StoppedSettlementReasonStopped {
		t.Fatalf("stop settlement = %+v, want stopped after idle port fence", result.Settlements)
	}
	if terminateCalls != 0 {
		t.Fatalf("terminate calls = %d, want 0 for absent crashed child", terminateCalls)
	}
	if state, ok := ctrl.GetSMState(taskName); !ok || state != api.StIdle {
		t.Fatalf("controller state = %q present=%v, want idle after stopped intent", state, ok)
	}
	if entry, ok := tracker.Get(taskName); !ok || entry.State != daemonRuntimeStateIdle || entry.CurrentPID != 0 {
		t.Fatalf("runtime entry = %+v present=%v, want idle without process", entry, ok)
	}
	if receipt, pending := tracker.StopSettlementReceipt(taskName); pending {
		t.Fatalf("terminal port-fence receipt remained pending: %+v", receipt)
	}
	if !loop.TryPost(api.LoopEvent{Kind: api.EvTimerDue, TaskName: taskName}) {
		t.Fatal("post stale backoff timer event")
	}
	if err := ctrl.waitForControllerBarrier(context.Background()); err != nil {
		t.Fatalf("wait for stale timer processing: %v", err)
	}
	if spawnCalls != 0 {
		t.Fatalf("stale backoff timer spawned %d child processes after stop", spawnCalls)
	}
	if state, ok := ctrl.GetSMState(taskName); !ok || state != api.StIdle {
		t.Fatalf("controller state after stale timer = %q present=%v, want idle", state, ok)
	}
	if entry, ok := tracker.Get(taskName); !ok || entry.State != daemonRuntimeStateIdle || entry.CurrentPID != 0 {
		t.Fatalf("runtime entry after stale timer = %+v present=%v, want idle without process", entry, ok)
	}
	retry := command
	retry.BatchID = "crashed-backoff-port-fence-retry"
	retried, err := ctrl.postStopBatchAndSettle(context.Background(), retry)
	if err != nil {
		t.Fatalf("repeat stop after settled crash: %v", err)
	}
	if len(retried.Settlements) != 1 || retried.Settlements[0].State != api.StoppedSettlementStopped || retried.Settlements[0].Reason != api.StoppedSettlementReasonStopped {
		t.Fatalf("repeat stop settlement = %+v, want idempotent stopped", retried.Settlements)
	}
	if terminateCalls != 0 {
		t.Fatalf("terminate calls after repeat = %d, want 0", terminateCalls)
	}
}

func TestStopBatchApplicationFailureContinuesRemainingTargets(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const failed = `\mcp-local-hub-time-default`
	const continued = `\mcp-local-hub-fetch-default`
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(failed, 4812, started)
	tracker.MarkSpawned(continued, 4813, started)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: failed, Port: 9242}, {TaskName: continued, Port: 9243}}, Stops: map[string]api.DaemonIntent{failed: {Desired: api.IntentDesiredStopped, UpdatedAt: started}, continued: {Desired: api.IntentDesiredStopped, UpdatedAt: started}}}
	terminated := make([]string, 0, 2)
	ctrl := &supervisorController{intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), tracker: tracker, statePath: statePath, terminate: func(d api.SupervisorDaemon) error {
		terminated = append(terminated, d.TaskName)
		if d.TaskName == failed {
			return errors.New("terminate failed")
		}
		return nil
	}}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(failed, api.StRunning)
	ctrl.smStates.Store(continued, api.StRunning)
	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "continue-after-application-failure", Targets: []api.StopBatchTargetV1{{TaskName: failed, ExpectedPort: 9242}, {TaskName: continued, ExpectedPort: 9243}}, IntentGeneration: 1, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	result := ctrl.admitStopBatchOnLoop(command)
	if result.err != nil {
		t.Fatalf("admitted batch returned transport error: %v", result.err)
	}
	if len(terminated) != 2 || terminated[1] != continued {
		t.Fatalf("application did not continue in order: %v", terminated)
	}
	if result.applicationErrors[failed] == "" {
		t.Fatalf("missing causal application error: %+v", result.applicationErrors)
	}
	if receipt, ok := tracker.StopSettlementReceipt(failed); !ok || receipt.Phase != api.StopSettlementPhaseFailed {
		t.Fatalf("failed target receipt = %+v present=%v", receipt, ok)
	}
	if receipt, ok := tracker.StopSettlementReceipt(continued); !ok || receipt.Phase != api.StopSettlementPhaseStopRequested {
		t.Fatalf("continued target receipt = %+v present=%v", receipt, ok)
	}
}

func TestStopBatchPreflightRejectsInvalidLaterTargetWithoutMutatingIntentOrReceipts(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const first = `\mcp-local-hub-time-default`
	const missing = `\mcp-local-hub-missing-default`
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(first, 4812, started)
	tracker.MarkSpawned(missing, 4813, started)
	oldIntent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: first, Port: 9242}}}
	commandIntent := &api.SupervisorIntentFile{
		IntentGeneration: 2,
		Daemons:          []api.SupervisorDaemon{{TaskName: first, Port: 9242}},
		Stops: map[string]api.DaemonIntent{
			first:   {Desired: api.IntentDesiredStopped, UpdatedAt: started},
			missing: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
		},
	}
	ctrl := &supervisorController{
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		tracker:      tracker,
		statePath:    statePath,
	}
	ctrl.intentCache.Refresh(oldIntent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(oldIntent, nil))
	ctrl.smStates.Store(first, api.StRunning)
	ctrl.smStates.Store(missing, api.StRunning)
	command := api.StopBatchCommandV1{
		ProtocolVersion:  1,
		BatchID:          "reject-later-target-without-mutation",
		Targets:          []api.StopBatchTargetV1{{TaskName: first, ExpectedPort: 9242}, {TaskName: missing, ExpectedPort: 9243}},
		IntentGeneration: commandIntent.IntentGeneration,
		SupervisorIntent: commandIntent,
		UnifiedStops:     api.UnifiedStopsFile(commandIntent, nil),
	}
	if outcome := ctrl.admitStopBatchOnLoop(command); outcome.err == nil {
		t.Fatal("invalid later target admitted stop batch")
	}
	if got := ctrl.intentCache.Snapshot(); got == nil || got.IntentGeneration != oldIntent.IntentGeneration {
		t.Fatalf("preflight changed intent cache to %+v, want generation %d", got, oldIntent.IntentGeneration)
	}
	if _, pending := tracker.StopSettlementReceipt(first); pending {
		t.Fatal("preflight failure wrote receipt for valid earlier target")
	}
	if _, pending := tracker.StopSettlementReceipt(missing); pending {
		t.Fatal("preflight failure wrote receipt for invalid later target")
	}
}

func TestHandleRespawnIdleDoesNotSpawnBeforeStoppedSettlement(t *testing.T) {
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	intent := &api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{
		TaskName: taskName,
		Server:   "time",
		Daemon:   "default",
		Port:     port,
	}}}
	deps, spawnCalls, _ := newRespawnTestDeps(t, intent)

	loop := api.NewEventLoop(8)
	ctrl := &supervisorController{
		intentCache: newIntentCache(),
		eventLoop:   loop,
		tracker:     deps.runtimeTracker,
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{port: 4812}, nil
		},
		stoppedSettlementWait: func(context.Context) error {
			return context.DeadlineExceeded
		},
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	ctrl.tracker.MarkExited(taskName)
	ctrl.smStates.Store(taskName, api.StIdle)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind != evControllerBarrier {
			return
		}
		close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.Run(loopCtx)
	deps.controllerProvider = func() *supervisorController { return ctrl }

	conn := newFakeIPCConn()
	if err := handleRespawn(conn, api.IPCRequest{
		ID:   908,
		Cmd:  "respawn",
		Args: map[string]any{"task_name": taskName, "force": false},
	}, deps); err != nil {
		t.Fatalf("handleRespawn: %v", err)
	}
	resp := conn.lastResponse(t)
	if resp.Error == nil || resp.Error.Code != "RESPAWN_STOP_SETTLEMENT_INCOMPLETE" {
		t.Fatalf("respawn response = %+v, want settlement refusal", resp)
	}
	if spawnCalls.Load() != 0 {
		t.Fatalf("spawn calls = %d, want 0 while prior listener remains bound", spawnCalls.Load())
	}
}

func TestSettleStopBatchTargetsQuarantinedPIDZeroUsesExistingPortFence(t *testing.T) {
	const taskName = `\mcp-local-hub-graphify-project-671a9214-default`
	const port = 9307
	tests := []struct {
		name       string
		configure  func(*DaemonRuntimeTracker)
		portOwners map[int]int
		wantState  api.StoppedSettlementState
		wantReason string
	}{
		{
			name: "quarantined pid zero and free port settles",
			configure: func(tracker *DaemonRuntimeTracker) {
				tracker.HydrateFromState(&api.SupervisorStateFile{Daemons: map[string]api.SupervisorDaemonState{
					taskName: {State: daemonRuntimeStateIdle, CurrentPID: 0, PIDGeneration: 68},
				}})
				tracker.MarkQuarantined(taskName)
			},
			wantState: api.StoppedSettlementStopped, wantReason: api.StoppedSettlementReasonStopped,
		},
		{
			name: "quarantined nonzero pid refuses",
			configure: func(tracker *DaemonRuntimeTracker) {
				setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateQuarantine, 4812, 68)
			},
			wantState: api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonProcessAlive,
		},
		{
			name: "quarantined pid zero occupied port refuses",
			configure: func(tracker *DaemonRuntimeTracker) {
				setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateQuarantine, 0, 68)
			},
			portOwners: map[int]int{port: 4812},
			wantState:  api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonListenerAlive,
		},
		{name: "starting pid zero refuses", configure: func(tracker *DaemonRuntimeTracker) {
			setStopSettlementTestEntry(tracker, taskName, "starting", 0, 68)
		}, wantState: api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonProcessAlive},
		{name: "backoff pid zero refuses", configure: func(tracker *DaemonRuntimeTracker) {
			setStopSettlementTestEntry(tracker, taskName, daemonRuntimeStateBackoff, 0, 68)
		}, wantState: api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonProcessAlive},
		{name: "failed pid zero refuses", configure: func(tracker *DaemonRuntimeTracker) {
			setStopSettlementTestEntry(tracker, taskName, "failed", 0, 68)
		}, wantState: api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonProcessAlive},
		{name: "unknown pid zero refuses", configure: func(tracker *DaemonRuntimeTracker) {
			setStopSettlementTestEntry(tracker, taskName, "future-state", 0, 68)
		}, wantState: api.StoppedSettlementFailed, wantReason: api.StoppedSettlementReasonProcessAlive},
		{name: "missing tracker row refuses", configure: func(*DaemonRuntimeTracker) {}, wantState: api.StoppedSettlementIncomplete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := NewDaemonRuntimeTracker()
			tc.configure(tracker)
			intent := &api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: taskName, Server: "graphify-project-671a9214", Daemon: "default", Port: port}}}
			loop := api.NewEventLoop(4)
			loop.RegisterHandler(func(event api.LoopEvent) {
				if event.Kind == evControllerBarrier {
					close(event.Body[controllerBarrierResultBodyKey].(chan struct{}))
				}
			})
			loopCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go loop.Run(loopCtx)
			ctrl := &supervisorController{
				intentCache: newIntentCache(), eventLoop: loop, tracker: tracker,
				stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) { return tc.portOwners, nil },
				stoppedSettlementWait:               func(context.Context) error { return context.DeadlineExceeded },
			}
			ctrl.intentCache.Refresh(intent)
			got := ctrl.settleStopBatchTargets(context.Background(), []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, nil)[0]
			if got.State != tc.wantState || (tc.wantReason != "" && got.Reason != tc.wantReason) {
				t.Fatalf("settlement = %+v, want state=%s reason=%s", got, tc.wantState, tc.wantReason)
			}
		})
	}
}

func setStopSettlementTestEntry(tracker *DaemonRuntimeTracker, taskName, state string, pid, generation int) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	entry := DaemonRuntimeEntry{State: state, CurrentPID: pid, PIDGeneration: generation}
	if pid > 0 {
		entry.StartedAt = time.Date(2026, 9, 20, 1, 2, 3, 0, time.UTC)
	}
	tracker.entries[canonicalSupervisorTaskName(taskName)] = entry
}

func TestAdmitCreateProcessRejectsEveryPendingReceiptUntilCommitRemoval(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	ctrl := &supervisorController{tracker: tracker}
	for _, origin := range []string{"idle", "backoff", "quarantine", "exiting"} {
		if err := ctrl.admitCreateProcess(taskName); err == nil {
			t.Fatalf("%s spawn origin admitted while receipt %s remains", origin, receipt.Phase)
		}
	}
	exited, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", "")
	if err != nil {
		t.Fatalf("exit observed: %v", err)
	}
	released, err := tracker.AdvanceStopSettlement(statePath, exited, api.StopSettlementPhasePortReleased, "", "")
	if err != nil {
		t.Fatalf("port released: %v", err)
	}
	if err := ctrl.admitCreateProcess(taskName); err == nil {
		t.Fatal("spawn admitted before commit-last removal")
	}
	if err := tracker.RemoveStopSettlement(statePath, released); err != nil {
		t.Fatalf("commit removal: %v", err)
	}
	if err := ctrl.admitCreateProcess(taskName); err != nil {
		t.Fatalf("spawn remained fenced after committed removal: %v", err)
	}
}

// TestStopSettlementPortFencePersistsExitReleaseAndRemoval proves that a
// stopped-but-still-bound listener has its own complete receipt lifecycle.  A
// port fence has no PID exit to wait for, but it must still durably pass
// exit_observed -> port_released before the commit-last removal.
func TestStopSettlementPortFencePersistsExitReleaseAndRemoval(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
	tracker.MarkExited(taskName)
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	if receipt.Mode != "port_fence" || receipt.Phase != api.StopSettlementPhaseExitObserved {
		t.Fatalf("port-fence admission = %+v, want exit_observed port_fence", receipt)
	}

	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read durable port-fence receipt: %v", err)
	}
	hydrated := NewDaemonRuntimeTracker()
	hydrated.HydrateFromState(state)
	if got, ok := hydrated.StopSettlementReceipt(taskName); !ok || got != receipt || hydrated.StopSettlementIntegrityError() != nil {
		t.Fatalf("hydrated port-fence receipt = %+v present=%v integrity=%v, want exact valid receipt", got, ok, hydrated.StopSettlementIntegrityError())
	}

	released, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhasePortReleased, "", "")
	if err != nil {
		t.Fatalf("persist port release after port-fence exit observation: %v", err)
	}
	if err := tracker.RemoveStopSettlement(statePath, released); err != nil {
		t.Fatalf("commit port-fence receipt removal: %v", err)
	}
	if _, pending := tracker.StopSettlementReceipt(taskName); pending {
		t.Fatal("port-fence receipt remained pending after commit-last removal")
	}
	state, err = api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read terminal port-fence state: %v", err)
	}
	if _, pending := state.StopSettlements[taskName]; pending {
		t.Fatalf("durable port-fence receipt remained after removal: %+v", state.StopSettlements[taskName])
	}
}

func TestStopSettlementPortFenceLiveListenerDoesNoProcessWorkThenRecovers(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, started)
	tracker.MarkExited(taskName)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
	}}
	loop := api.NewEventLoop(8)
	ctrlCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go loop.Run(ctrlCtx)
	terminateCalls := 0
	spawnCalls := 0
	listenerLive := true
	ctrl := &supervisorController{
		ctx:          ctrlCtx,
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		terminate: func(api.SupervisorDaemon) error {
			terminateCalls++
			return nil
		},
		spawn: func(api.SupervisorDaemon) error {
			spawnCalls++
			return nil
		},
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			if listenerLive {
				return map[int]int{port: 7777}, nil
			}
			return map[int]int{}, nil
		},
		stoppedSettlementWait: func(context.Context) error { return context.DeadlineExceeded },
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(taskName, api.StIdle)
	loop.RegisterHandler(ctrl.handleLoopEvent)
	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "port-fence-live-listener", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	outcome, err := ctrl.postStopBatchAndSettle(ctrlCtx, command)
	if err != nil || len(outcome.Settlements) != 1 {
		t.Fatalf("settle port fence: outcome=%+v err=%v", outcome, err)
	}
	first := outcome.Settlements[0]
	if first.State != api.StoppedSettlementFailed || first.Reason != api.StoppedSettlementReasonListenerAlive {
		t.Fatalf("live listener settlement = %+v, want failed/listener_alive", first)
	}
	if terminateCalls != 0 || spawnCalls != 0 {
		t.Fatalf("port fence process operations: terminate=%d spawn=%d, want zero/zero", terminateCalls, spawnCalls)
	}
	failed, pending := tracker.StopSettlementReceipt(taskName)
	if !pending || failed.Mode != "port_fence" || failed.Phase != api.StopSettlementPhaseFailed || failed.FailureClass != api.StopSettlementFailureListenerAlive {
		t.Fatalf("live-listener receipt = %+v pending=%v, want retained typed port-fence failure", failed, pending)
	}
	if _, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName); !armed {
		t.Fatal("live listener failure did not arm one recovery sweep")
	}

	listenerLive = false
	if err := ctrl.enqueueStopSettlementRecovery(context.Background(), taskName); err != nil {
		t.Fatalf("enqueue free-port recovery: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, pending := tracker.StopSettlementReceipt(taskName); !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("free-port FIFO recovery retained receipt")
		}
		time.Sleep(time.Millisecond)
	}
	if terminateCalls != 0 || spawnCalls != 0 {
		t.Fatalf("port-fence recovery process operations: terminate=%d spawn=%d, want zero/zero", terminateCalls, spawnCalls)
	}
}

func TestStopSettlementPersistenceFailureRetainsReceiptAndArmsRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prepare    func(*testing.T, *DaemonRuntimeTracker, string, string) api.StopSettlementReceiptV1
		wantPrefix string
	}{
		{
			name: "advance_port_release",
			prepare: func(t *testing.T, tracker *DaemonRuntimeTracker, statePath, taskName string) api.StopSettlementReceiptV1 {
				t.Helper()
				receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
				exited, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", "")
				if err != nil {
					t.Fatalf("record exit: %v", err)
				}
				return exited
			},
			wantPrefix: "persist released stop listener:",
		},
		{
			name: "remove_committed_port_release",
			prepare: func(t *testing.T, tracker *DaemonRuntimeTracker, statePath, taskName string) api.StopSettlementReceiptV1 {
				t.Helper()
				receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
				exited, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseExitObserved, "", "")
				if err != nil {
					t.Fatalf("record exit: %v", err)
				}
				released, err := tracker.AdvanceStopSettlement(statePath, exited, api.StopSettlementPhasePortReleased, "", "")
				if err != nil {
					t.Fatalf("record release: %v", err)
				}
				return released
			},
			wantPrefix: "commit recovered stop settlement:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
			const taskName = `\mcp-local-hub-time-default`
			const port = 1 // matches beginStopSettlementForTest
			tracker := NewDaemonRuntimeTracker()
			tracker.MarkSpawned(taskName, 4812, time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC))
			receipt := tc.prepare(t, tracker, statePath, taskName)
			tracker.MarkExited(taskName)
			if err := os.Remove(statePath); err != nil {
				t.Fatalf("remove state file before persistence failure: %v", err)
			}
			if err := os.Mkdir(statePath, 0o700); err != nil {
				t.Fatalf("replace state file with directory: %v", err)
			}

			ctrlCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			loop := api.NewEventLoop(1)
			loop.RegisterHandler(stopSettlementTestBarrierHandler(t))
			go loop.Run(ctrlCtx)
			ctrl := &supervisorController{
				ctx:                                 ctrlCtx,
				intentCache:                         newIntentCache(),
				eventLoop:                           loop,
				tracker:                             tracker,
				statePath:                           statePath,
				stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) { return map[int]int{}, nil },
			}
			ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}})
			ctrl.smStates.Store(taskName, api.StIdle)

			got := ctrl.settleStopBatchTargets(context.Background(), []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, []api.StopSettlementReceiptV1{receipt})[0]
			if got.State != api.StoppedSettlementIncomplete || got.Reason != api.StoppedSettlementReasonIdentityUnverified || !strings.HasPrefix(got.Error, tc.wantPrefix) {
				t.Fatalf("persistence failure row = %+v, want incomplete/identity_unverified with %q", got, tc.wantPrefix)
			}
			if current, pending := tracker.StopSettlementReceipt(taskName); !pending || current != receipt {
				t.Fatalf("persistence failure changed in-memory receipt: current=%+v pending=%v want=%+v", current, pending, receipt)
			}
			if _, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName); !armed {
				t.Fatal("persistence failure did not arm recovery")
			}
		})
	}
}

func stopSettlementTestBarrierHandler(t *testing.T) func(api.LoopEvent) {
	t.Helper()
	return func(event api.LoopEvent) {
		if event.Kind == evStopSettlementRecovery {
			return
		}
		if event.Kind != evControllerBarrier {
			t.Errorf("unexpected test event loop event: %+v", event)
			return
		}
		barrier, ok := event.Body[controllerBarrierResultBodyKey].(chan struct{})
		if !ok {
			t.Errorf("invalid test barrier body: %+v", event.Body)
			return
		}
		close(barrier)
	}
}

// TestEnqueueStopSettlementRecoveryBlocksOnFullFIFOAndRecoversOnce locks the
// recovery trigger to the EventLoop's minimum-capacity boundary.  A full FIFO
// must retain its single armed token and block the producer; once drained, it
// delivers exactly one recovery command rather than silently dropping it.
func TestEnqueueStopSettlementRecoveryBlocksOnFullFIFOAndRecoversOnce(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 1 // beginStopSettlementForTest's canonical descriptor port.
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, started)
	receipt := beginStopSettlementForTest(t, tracker, statePath, taskName)
	if _, err := tracker.AdvanceStopSettlement(statePath, receipt, api.StopSettlementPhaseFailed, api.StopSettlementFailureProcessAlive, "first observed process still alive"); err != nil {
		t.Fatalf("seed retryable receipt: %v", err)
	}
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
	}}
	loop := api.NewEventLoop(1) // EventLoop clamps this to its minimum FIFO capacity.
	loopCtx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	defer func() {
		cancel()
		<-loopDone
	}()
	var recoveryEvents atomic.Int32
	var terminateCalls atomic.Int32
	var spawnCalls atomic.Int32
	recoveryDelivered := make(chan struct{})
	terminated := make(chan struct{})
	ctrl := &supervisorController{
		ctx:          loopCtx,
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		terminateOutcome: func(_ api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
			if got := terminateCalls.Add(1); got != 1 {
				t.Errorf("recovery terminate calls = %d, want exactly one", got)
			}
			tracker.MarkExitedIfCurrent(taskName, expected.PIDGeneration)
			close(terminated)
			return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: expected}
		},
		spawn: func(api.SupervisorDaemon) error {
			spawnCalls.Add(1)
			return nil
		},
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(taskName, api.StRunning)
	loop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind == evStopSettlementRecovery {
			recoveryEvents.Add(1)
			close(recoveryDelivered)
		}
		ctrl.handleLoopEvent(event)
	})

	for i := 0; i < 16; i++ { // NewEventLoop's documented minimum capacity.
		if !loop.TryPost(api.LoopEvent{Kind: api.SMEvent("test-fifo-fill")}) {
			t.Fatalf("minimum-capacity FIFO filled early at %d", i)
		}
	}
	if loop.TryPost(api.LoopEvent{Kind: api.SMEvent("test-fifo-overflow")}) {
		t.Fatal("minimum-capacity FIFO accepted an overflow event")
	}

	enqueueStarted := make(chan struct{})
	enqueueDone := make(chan error, 1)
	go func() {
		close(enqueueStarted)
		enqueueDone <- ctrl.enqueueStopSettlementRecovery(loopCtx, taskName)
	}()
	<-enqueueStarted
	awaitStopSettlementPredicate(t, "armed recovery token while FIFO is full", func() bool {
		_, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName)
		return armed
	})
	select {
	case err := <-enqueueDone:
		t.Fatalf("full FIFO enqueue returned before drain: %v", err)
	default:
	}
	if err := ctrl.enqueueStopSettlementRecovery(loopCtx, taskName); err != nil {
		t.Fatalf("duplicate enqueue while token armed: %v", err)
	}

	go func() {
		defer close(loopDone)
		loop.Run(loopCtx)
	}()
	awaitStopSettlementSignal(t, "recovery FIFO delivery after drain", recoveryDelivered)
	awaitStopSettlementSignal(t, "recovery termination after FIFO drain", terminated)
	if err := <-enqueueDone; err != nil {
		t.Fatalf("drained FIFO enqueue: %v", err)
	}
	if _, armed := ctrl.stopSettlementRecoveryArmed.Load(taskName); armed {
		t.Fatal("recovery handler did not clear its armed token")
	}
	if got := recoveryEvents.Load(); got != 1 {
		t.Fatalf("recovery FIFO events = %d, want exactly one", got)
	}
	if got := terminateCalls.Load(); got != 1 {
		t.Fatalf("recovery terminate calls = %d, want exactly one", got)
	}
	if got := spawnCalls.Load(); got != 0 {
		t.Fatalf("recovery spawn calls = %d, want zero", got)
	}
}

// TestStopSettlementRecoveryFIFORevalidatesAndRetriesTrackedTerminationOnce
// proves a failed tracked termination cannot devolve into a process_alive
// observation loop: the one listener observation is reached only after the
// FIFO recovery has revalidated the stopped intent and retried termination.
func TestStopSettlementRecoveryFIFORevalidatesAndRetriesTrackedTerminationOnce(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	const taskName = `\mcp-local-hub-time-default`
	const port = 9242
	started := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(taskName, 4812, started)
	intent := &api.SupervisorIntentFile{IntentGeneration: 1, Daemons: []api.SupervisorDaemon{{TaskName: taskName, Port: port}}, Stops: map[string]api.DaemonIntent{
		taskName: {Desired: api.IntentDesiredStopped, UpdatedAt: started},
	}}
	loop := api.NewEventLoop(16)
	loopCtx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	defer func() {
		cancel()
		<-loopDone
	}()
	var terminateCalls atomic.Int32
	var spawnCalls atomic.Int32
	var observations atomic.Int32
	secondTermination := make(chan struct{})
	ctrl := &supervisorController{
		// Keep the initial failure free of a timer; this test drives the
		// production FIFO helper explicitly after establishing the receipt.
		intentCache:  newIntentCache(),
		daemonIntent: newDaemonIntentCache(),
		eventLoop:    loop,
		tracker:      tracker,
		statePath:    statePath,
		terminateOutcome: func(_ api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
			switch got := terminateCalls.Add(1); got {
			case 1:
				return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: errors.New("first terminate failed")}
			case 2:
				tracker.MarkExitedIfCurrent(taskName, expected.PIDGeneration)
				close(secondTermination)
				return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: expected}
			default:
				t.Errorf("tracked terminate calls = %d, want exactly two", got)
				return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: errors.New("unexpected retry")}
			}
		},
		spawn: func(api.SupervisorDaemon) error {
			spawnCalls.Add(1)
			return nil
		},
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) {
			if got := terminateCalls.Load(); got != 2 {
				t.Errorf("listener observation began after %d termination attempts, want retry attempt 2", got)
			}
			observations.Add(1)
			return map[int]int{}, nil
		},
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(taskName, api.StRunning)
	loop.RegisterHandler(ctrl.handleLoopEvent)
	go func() {
		defer close(loopDone)
		loop.Run(loopCtx)
	}()

	command := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "tracked-termination-retry", Targets: []api.StopBatchTargetV1{{TaskName: taskName, ExpectedPort: port}}, IntentGeneration: intent.IntentGeneration, SupervisorIntent: intent, UnifiedStops: api.UnifiedStopsFile(intent, nil)}
	if result := ctrl.admitStopBatchOnLoop(command); result.err != nil || result.applicationErrors[taskName] == "" {
		t.Fatalf("first tracked termination result = %+v, want admitted causal failure", result)
	}
	failed, pending := tracker.StopSettlementReceipt(taskName)
	if !pending || failed.Phase != api.StopSettlementPhaseFailed || failed.FailureClass != api.StopSettlementFailureTerminationFailed {
		t.Fatalf("first termination receipt = %+v pending=%v, want typed termination_failed", failed, pending)
	}
	if got := terminateCalls.Load(); got != 1 {
		t.Fatalf("initial terminate calls = %d, want one", got)
	}

	ctrl.ctx = loopCtx
	if err := ctrl.enqueueStopSettlementRecovery(loopCtx, taskName); err != nil {
		t.Fatalf("enqueue tracked retry: %v", err)
	}
	awaitStopSettlementSignal(t, "tracked termination retry", secondTermination)
	awaitStopSettlementPredicate(t, "exact exit, free-port settlement, and receipt removal", func() bool {
		_, pending := tracker.StopSettlementReceipt(taskName)
		return !pending
	})
	if got := terminateCalls.Load(); got != 2 {
		t.Fatalf("tracked terminate calls after recovery = %d, want exactly two", got)
	}
	if got := observations.Load(); got != 1 {
		t.Fatalf("process/listener observations = %d, want exactly one only after retry", got)
	}
	if got := spawnCalls.Load(); got != 0 {
		t.Fatalf("tracked recovery spawn calls = %d, want zero", got)
	}
	state, err := api.ReadSupervisorState(statePath)
	if err != nil {
		t.Fatalf("read converged state: %v", err)
	}
	if _, pending := state.StopSettlements[taskName]; pending {
		t.Fatalf("durable receipt remained after exact exit and free port: %+v", state.StopSettlements[taskName])
	}
}

func awaitStopSettlementSignal(t *testing.T, name string, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func awaitStopSettlementPredicate(t *testing.T, name string, predicate func() bool) {
	t.Helper()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	for !predicate() {
		select {
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", name)
		default:
			runtime.Gosched()
		}
	}
}

func TestStopBatchMatchedTransitionState(t *testing.T) {
	const task = `\mcp-local-hub-time-default`
	for _, tc := range []struct {
		from, to            api.SMState
		queue               string
		wantGate, wantDwell bool
		calls               int
	}{
		// An exiting task can have a pending termination retry. Receipt
		// recovery tests own that dispatch contract, not this state mirror.
		{api.StExiting, api.StExiting, "", false, true, -1},
		{api.StRunning, api.StExiting, "", false, false, 1},
		{api.StBackoffWaiting, api.StIdle, "respawn", false, true, 0},
		{api.StSpawning, api.StSpawning, "stop", true, true, 0},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			calls := 0
			ctrl := &supervisorController{}
			ctrl.terminate = func(api.SupervisorDaemon) error {
				calls++
				queued, _ := ctrl.queuedActions.Load(task)
				if queued != tc.queue {
					t.Errorf("terminate observed stale queue %q, want %q", queued, tc.queue)
				}
				return nil
			}
			ctrl.spawn = func(api.SupervisorDaemon) error {
				t.Fatal("stop fired a spawn")
				return nil
			}
			ctrl.ownSpawned.Store(task, true)
			ctrl.smStates.Store(task, tc.from)
			ctrl.queuedActions.Store(task, "respawn")
			ctrl.gateCleared.Store(task, true)
			dwell := &reallocDwellEntry{healthySince: time.Unix(1, 0)}
			ctrl.reallocDwell.Store(canonicalSupervisorTaskName(task), dwell)
			if err := ctrl.applyAuthoritativeStopTransition(task, &api.SupervisorDaemon{TaskName: task}); err != nil {
				t.Fatal(err)
			}
			state, _ := ctrl.smStates.Load(task)
			queued, _ := ctrl.queuedActions.Load(task)
			_, gate := ctrl.gateCleared.Load(task)
			healthy := !dwell.healthySince.IsZero()
			if state != tc.to || queued != tc.queue || gate != tc.wantGate || healthy != tc.wantDwell || (tc.calls >= 0 && calls != tc.calls) {
				t.Fatalf("state=%v queue=%q gate=%v dwell=%v terminate calls=%d, want %+v", state, queued, gate, healthy, calls, tc)
			}
		})
	}
}
