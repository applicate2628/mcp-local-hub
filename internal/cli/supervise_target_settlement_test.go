package cli

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

type targetSettlementHarness struct {
	ctrl       *supervisorController
	target     api.ReconcileTarget
	row        api.WorkspaceEntry
	registry   string
	loopCancel context.CancelFunc
	loopDone   chan struct{}
}

func newTargetSettlementHarness(t *testing.T) *targetSettlementHarness {
	t.Helper()
	return newTargetSettlementHarnessWithLoop(t, nil)
}

func newTargetSettlementHarnessWithLoop(t *testing.T, beforeController func(*supervisorController, api.LoopEvent) bool) *targetSettlementHarness {
	t.Helper()
	workspace := t.TempDir()
	registryPath := filepath.Join(t.TempDir(), "workspaces.yaml")
	registeredAt := time.Date(2026, 8, 2, 10, 11, 12, 123456789, time.UTC)
	row := api.WorkspaceEntry{
		WorkspaceKey:  "settle123",
		WorkspacePath: workspace,
		Language:      api.SerenaLanguageSentinel,
		Backend:       "serena",
		Port:          9311,
		TaskName:      "mcp-local-hub-serena-settle123",
		RegisteredAt:  registeredAt,
	}
	target := api.ReconcileTarget{
		WorkspaceKey:  row.WorkspaceKey,
		WorkspacePath: row.WorkspacePath,
		TaskName:      row.TaskName,
		RegisteredAt:  registeredAt.Format(time.RFC3339Nano),
		ExpectedPort:  row.Port,
	}
	writeTargetSettlementRegistryRow(t, registryPath, row)

	loop := api.NewEventLoop(16)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(target.TaskName, 4812, registeredAt.Add(time.Second))
	intentCache := newIntentCache()
	intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{{
		TaskName:  canonicalSupervisorTaskName(target.TaskName),
		Workspace: target.WorkspacePath,
		Port:      target.ExpectedPort,
		Command:   "test-daemon",
	}}})
	ctrl := &supervisorController{
		intentCache: intentCache,
		eventLoop:   loop,
		tracker:     tracker,
		targetRegistryPath: func() (string, error) {
			return registryPath, nil
		},
		targetLivenessProbe: func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
			return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
		},
	}
	loop.RegisterHandler(func(ev api.LoopEvent) {
		if beforeController == nil || !beforeController(ctrl, ev) {
			ctrl.handleLoopEvent(ev)
		}
	})
	loopCtx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		loop.Run(loopCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-loopDone
	})
	return &targetSettlementHarness{
		ctrl:       ctrl,
		target:     target,
		row:        row,
		registry:   registryPath,
		loopCancel: cancel,
		loopDone:   loopDone,
	}
}

func writeTargetSettlementRegistryRow(t *testing.T, path string, row api.WorkspaceEntry) {
	t.Helper()
	registry := api.NewRegistry(path)
	unlock, err := registry.Lock()
	if err != nil {
		t.Fatalf("lock registry: %v", err)
	}
	defer assertRegistryReleased(t, unlock)
	if err := registry.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	if err := registry.PutSerena(row); err != nil {
		t.Fatalf("put serena row: %v", err)
	}
	if err := registry.Save(); err != nil {
		t.Fatalf("save registry: %v", err)
	}
}

func TestSettleReconcileTarget_ReadyRequiresProcessedBarrierAndExactOwner(t *testing.T) {
	h := newTargetSettlementHarness(t)
	priorProcessed := make(chan struct{})
	h.ctrl.eventLoop.Post(api.LoopEvent{
		Kind: evControllerBarrier,
		Body: map[string]any{controllerBarrierResultBodyKey: priorProcessed},
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got := h.ctrl.settleReconcileTarget(ctx, h.target)
	if got.State != api.ReconcileTargetSettlementReady || got.Reason != api.ReconcileTargetReasonReady {
		t.Fatalf("settlement = %+v, want ready", got)
	}
	select {
	case <-priorProcessed:
	default:
		t.Fatal("ready returned before the controller processed the preceding event")
	}
	if got.CurrentPID != 4812 || got.PIDGeneration != 1 {
		t.Fatalf("runtime identity = pid %d generation %d, want 4812/1", got.CurrentPID, got.PIDGeneration)
	}
}

func TestSettleReconcileTarget_EnqueuedBarrierWithoutProcessingTimesOut(t *testing.T) {
	loop := api.NewEventLoop(16) // deliberately not run
	ctrl := &supervisorController{eventLoop: loop}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	got := ctrl.settleReconcileTarget(ctx, api.ReconcileTarget{})
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementTimeout {
		t.Fatalf("settlement = %+v, want incomplete/settlement_timeout", got)
	}
}

func TestSettleReconcileTarget_FullLoopCancellationIsTyped(t *testing.T) {
	loop := api.NewEventLoop(16) // deliberately not run
	for loop.TryPost(api.LoopEvent{Kind: evControllerBarrier}) {
	}
	ctrl := &supervisorController{eventLoop: loop}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := ctrl.settleReconcileTarget(ctx, api.ReconcileTarget{})
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementCancelled {
		t.Fatalf("settlement = %+v, want incomplete/settlement_cancelled", got)
	}
}

func TestSettleReconcileTarget_CancellationReachesContextBoundPortOwner(t *testing.T) {
	h := newTargetSettlementHarness(t)
	entered := make(chan struct{})
	exited := make(chan struct{})
	h.ctrl.targetLivenessProbe = func(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		return targetSettlementLivenessWithContext(ctx, d, entry, now, supervisorLivenessProbe{
			PIDAlive:     func(int) bool { return true },
			PIDIdentity:  func(process.PIDIdentityProof) error { return nil },
			PortOwnerPID: supervisorPortOwnerPID,
		}, func(ctx context.Context, _ int) (int, bool, error) {
			close(entered)
			<-ctx.Done()
			close(exited)
			return 0, false, ctx.Err()
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	settlementDone := make(chan api.ReconcileTargetSettlement, 1)
	go func() {
		settlementDone <- h.ctrl.settleReconcileTarget(ctx, h.target)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("context-bound port-owner probe did not start")
	}
	cancel()

	var got api.ReconcileTargetSettlement
	select {
	case got = <-settlementDone:
	case <-time.After(time.Second):
		t.Fatal("target settlement did not return after owner-probe cancellation")
	}
	select {
	case <-exited:
	default:
		t.Fatal("target settlement returned before the context-bound owner probe exited")
	}
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementCancelled {
		t.Fatalf("settlement = %+v, want incomplete/settlement_cancelled", got)
	}
}

func TestSettleReconcileTarget_BindGraceIsNotReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		return supervisorLivenessVerdict{Live: true}
	}
	h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementTimeout {
		t.Fatalf("settlement = %+v, bind-grace live=true/bound=false must not be ready", got)
	}
}

func TestSettleReconcileTarget_TCPOnlyUnavailableStrongProofIsReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	var observed supervisorLivenessVerdict
	h.ctrl.targetLivenessProbe = func(_ context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		observed = supervisorDaemonLivenessVerdictWithProbe(d, entry, now, supervisorLivenessProbe{
			PIDAlive: func(int) bool { return true },
			PIDIdentity: func(process.PIDIdentityProof) error {
				return process.ErrProcessIdentityUnsupported
			},
			PortOwnerPID: nil,
			PortLive:     func(int) bool { return true }, // foreign/unknown listener
		}, supervisorStartupBindDeadline(d))
		return observed
	}
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if !observed.Live || !observed.PortBound || observed.OwnershipProof != supervisorLivenessProofTCPOnly || !observed.StrongOwnershipUnavailable {
		t.Fatalf("canonical operational verdict = %+v, want live TCP-only provenance with explicit capability unavailability", observed)
	}
	if got.State != api.ReconcileTargetSettlementReady || got.Reason != api.ReconcileTargetReasonReady {
		t.Fatalf("settlement = %+v, unavailable strong platform probes + live PID/TCP must be attainable readiness", got)
	}
}

func TestSupervisorLivenessVerdict_TCPOnlyWithoutCapabilityEvidenceIsNotReady(t *testing.T) {
	verdict := supervisorLivenessVerdict{
		Live:           true,
		PortBound:      true,
		OwnershipProof: supervisorLivenessProofTCPOnly,
	}
	if verdict.TargetReady() {
		t.Fatal("TCP-only verdict without explicit strong-proof unavailability became target-ready")
	}
}

func TestSettleReconcileTarget_VerifiedIdentityAndTCPIsAcceptedEquivalentProof(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(_ context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		return supervisorDaemonLivenessVerdictWithProbe(d, entry, now, supervisorLivenessProbe{
			PIDAlive:    func(int) bool { return true },
			PIDIdentity: func(process.PIDIdentityProof) error { return nil },
			PortLive:    func(int) bool { return true },
		}, supervisorStartupBindDeadline(d))
	}

	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementReady || got.Reason != api.ReconcileTargetReasonReady {
		t.Fatalf("settlement = %+v, verified PID identity + TCP is the accepted POSIX equivalent proof", got)
	}
}

func TestSettleReconcileTarget_PortOwnerMismatchFails(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortOwnerMismatch, IdentityDetail: "owner pid 9912"}
	}
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonPortOwnerMismatch || got.Error != "owner pid 9912" {
		t.Fatalf("settlement = %+v, want failed/port_owner_mismatch with detail", got)
	}
}

func TestSettleReconcileTarget_PortUnboundIsExplicitIncomplete(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortUnbound}
	}
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonPortUnbound {
		t.Fatalf("settlement = %+v, want incomplete/port_unbound", got)
	}
}

func TestSettleReconcileTarget_SpawnFailurePreservesCause(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.tracker.MarkSpawnFailed(h.target.TaskName, errors.New("ScriptEnv launch failed"))
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonBackoff || got.Error != "ScriptEnv launch failed" {
		t.Fatalf("settlement = %+v, want failed/backoff with spawn cause", got)
	}
}

func TestSettleReconcileTarget_QuarantineAndMissingIntentAreTerminal(t *testing.T) {
	t.Run("quarantined", func(t *testing.T) {
		h := newTargetSettlementHarness(t)
		h.ctrl.tracker.MarkQuarantined(h.target.TaskName)
		got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
		if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonQuarantined {
			t.Fatalf("settlement = %+v, want failed/quarantined", got)
		}
	})
	t.Run("intent missing", func(t *testing.T) {
		h := newTargetSettlementHarness(t)
		h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{})
		got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
		if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonIntentMissing {
			t.Fatalf("settlement = %+v, want failed/intent_missing", got)
		}
	})
}

func TestSettleReconcileTarget_RegistryReplacementDuringProbeCannotReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		replaced := h.row
		replaced.RegisteredAt = replaced.RegisteredAt.Add(time.Nanosecond)
		writeTargetSettlementRegistryRow(t, h.registry, replaced)
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State != api.ReconcileTargetSettlementFailed || got.Reason != api.ReconcileTargetReasonTargetGenerationReplaced {
		t.Fatalf("settlement = %+v, want failed/target_generation_replaced", got)
	}
}

func TestSettleReconcileTarget_PIDGenerationReplacementDuringProbeCannotReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		h.ctrl.tracker.MarkSpawned(h.target.TaskName, 5923, h.row.RegisteredAt.Add(2*time.Second))
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }
	got := h.ctrl.settleReconcileTarget(context.Background(), h.target)
	if got.State == api.ReconcileTargetSettlementReady || got.Reason != api.ReconcileTargetReasonSettlementTimeout {
		t.Fatalf("settlement = %+v, changed PID generation must not be ready", got)
	}
	if got.CurrentPID != 5923 || got.PIDGeneration != 2 {
		t.Fatalf("settlement retained stale runtime identity: %+v", got)
	}
}

func TestParseReconcileArgs_SettleTargetValidation(t *testing.T) {
	valid := map[string]any{
		"apply": true,
		"settle_target": map[string]any{
			"workspace_key":  "settle123",
			"workspace_path": "testdata/workspace",
			"task_name":      "mcp-local-hub-serena-settle123",
			"registered_at":  "2026-08-02T10:11:12.123456789Z",
			"expected_port":  9311,
		},
	}
	args, err := parseReconcileArgs(valid)
	if err != nil || args.SettleTarget == nil {
		t.Fatalf("valid settle target rejected: args=%+v err=%v", args, err)
	}
	valid["apply"] = false
	if _, err := parseReconcileArgs(valid); err == nil {
		t.Fatal("settle_target with apply=false accepted")
	}
}

func TestReconcileIPC_TargetSettlementIsReturnedForExactGeneration(t *testing.T) {
	workspace := t.TempDir()
	registeredAt := time.Date(2026, 8, 2, 13, 14, 15, 987654321, time.UTC)
	target := api.ReconcileTarget{
		WorkspaceKey:  "handler123",
		WorkspacePath: workspace,
		TaskName:      "mcp-local-hub-serena-handler123",
		RegisteredAt:  registeredAt.Format(time.RFC3339Nano),
		ExpectedPort:  9322,
	}
	intent := &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{{
		TaskName:  canonicalSupervisorTaskName(target.TaskName),
		Workspace: workspace,
		Port:      target.ExpectedPort,
	}}}
	fx := newReconcileTestFixture(t, intent)
	registryPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("DefaultRegistryPath: %v", err)
	}
	writeTargetSettlementRegistryRow(t, registryPath, api.WorkspaceEntry{
		WorkspaceKey:  target.WorkspaceKey,
		WorkspacePath: target.WorkspacePath,
		Language:      api.SerenaLanguageSentinel,
		Backend:       "serena",
		Port:          target.ExpectedPort,
		TaskName:      target.TaskName,
		RegisteredAt:  registeredAt,
	})
	fx.ctrl.tracker = fx.deps.runtimeTracker
	fx.ctrl.targetRegistryPath = func() (string, error) { return registryPath, nil }
	fx.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	fx.ctrl.tracker.MarkSpawned(target.TaskName, 6042, registeredAt.Add(time.Second))
	installSchedulerListFake(t, nil)

	conn := newFakeIPCConn()
	req := api.IPCRequest{
		ID:  771,
		Cmd: "reconcile",
		Args: map[string]any{
			"apply":         true,
			"settle_target": target,
		},
	}
	if err := handleReconcile(conn, req, fx.deps); err != nil {
		t.Fatalf("handleReconcile: %v", err)
	}
	_, body := decodeReconcileResponse(t, conn)
	if body.TargetSettlement == nil {
		t.Fatal("TargetSettlement absent for requested target")
	}
	if body.TargetSettlement.State != api.ReconcileTargetSettlementReady || body.TargetSettlement.Target != target {
		t.Fatalf("TargetSettlement = %+v, want ready exact target", body.TargetSettlement)
	}
}

func TestSettleReconcileTarget_ExitingActorCannotReady(t *testing.T) {
	for _, duringProbe := range []bool{false, true} {
		name := "exit already in flight"
		if duringProbe {
			name = "exit started during liveness probe"
		}
		t.Run(name, func(t *testing.T) {
			h := newTargetSettlementHarness(t)
			task := canonicalSupervisorTaskName(h.target.TaskName)
			h.ctrl.smStates.Store(task, api.StRunning)

			terminating := make(chan struct{})
			releaseTerminate := make(chan struct{})
			defer close(releaseTerminate)
			h.ctrl.terminate = func(api.SupervisorDaemon) error {
				close(terminating)
				if duringProbe {
					<-releaseTerminate
				}
				return errors.New("synthetic termination remains unconfirmed")
			}
			requestExit := func() {
				h.ctrl.eventLoop.Post(api.LoopEvent{Kind: api.EvRequestGraceful, TaskName: h.target.TaskName})
			}
			if !duringProbe {
				requestExit()
			}
			probes := 0
			h.ctrl.targetLivenessProbe = func(ctx context.Context, _ api.SupervisorDaemon, _ DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
				probes++
				if duringProbe {
					requestExit()
					select {
					case <-terminating:
					case <-ctx.Done():
						t.Fatalf("controller did not enter termination during the probe: %v", ctx.Err())
					}
				}
				return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
			}
			h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			got := h.ctrl.settleReconcileTarget(ctx, h.target)
			current, _ := h.ctrl.tracker.Get(h.target.TaskName)
			state, _ := h.ctrl.GetSMState(task)
			if state != api.StExiting || current.State != daemonRuntimeStateRunning || current.CurrentPID != 4812 {
				t.Fatalf("fixture lost the terminating actor: controller=%v tracker=%+v", state, current)
			}
			if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementTimeout || got.CurrentPID != current.CurrentPID {
				t.Fatalf("an exiting actor with a live listener cannot settle Ready: %+v", got)
			}
			wantProbes := 0
			if duringProbe {
				wantProbes = 1
			}
			if probes != wantProbes {
				t.Fatalf("liveness probes = %d, want %d", probes, wantProbes)
			}
		})
	}
}

func TestSettleReconcileTarget_StopReceiptDuringProbeCannotReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	task := canonicalSupervisorTaskName(h.target.TaskName)
	h.ctrl.smStates.Store(task, api.StRunning)
	statePath := filepath.Join(t.TempDir(), "supervisor-state.json")
	h.ctrl.targetLivenessProbe = func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
		port := h.target.ExpectedPort
		_, err := h.ctrl.tracker.BeginStopSettlementBatch(statePath, api.StopBatchCommandV1{
			ProtocolVersion: 1,
			BatchID:         "selected-proxy-stop",
			Targets:         []api.StopBatchTargetV1{{TaskName: task, ExpectedPort: port}},
		}, map[string]int{task: port})
		if err != nil {
			t.Fatalf("persist original stop registration: %v", err)
		}
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	h.ctrl.targetSettlementWait = func(context.Context) error { return context.DeadlineExceeded }

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got := h.ctrl.settleReconcileTarget(ctx, h.target)
	receipt, pending := h.ctrl.tracker.StopSettlementReceipt(task)
	if !pending || receipt.PID != 4812 || receipt.PIDGeneration != 1 {
		t.Fatalf("fixture has no stop registration for the original actor: %+v", receipt)
	}
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementTimeout || got.CurrentPID != receipt.PID {
		t.Fatalf("a live actor with an unresolved stop registration cannot settle Ready: %+v", got)
	}
}

func TestSettleReconcileTarget_CanceledAfterPositiveLivenessCannotReady(t *testing.T) {
	h := newTargetSettlementHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.ctrl.targetLivenessProbe = func(probeCtx context.Context, _ api.SupervisorDaemon, _ DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
		if err := probeCtx.Err(); err != nil {
			t.Fatalf("liveness probe started with an invalid context: %v", err)
		}
		cancel()
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}

	got := h.ctrl.settleReconcileTarget(ctx, h.target)
	if got.State != api.ReconcileTargetSettlementIncomplete || got.Reason != api.ReconcileTargetReasonSettlementCancelled || got.Error != context.Canceled.Error() {
		t.Fatalf("settlement after cancellation = %+v, want incomplete/cancelled", got)
	}
	if got.Target != h.target || got.CurrentPID != 4812 || got.PIDGeneration != 1 {
		t.Fatalf("cancellation lost the observed target identity: %+v", got)
	}
}
