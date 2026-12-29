package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

// This checks the control dispatcher while route activation is stalled. No
// daemon or MCP transport is started. Process effects are counted at the
// controller boundary, and only the status frame is used for readback.
func TestSupervisorControlReadbackWhileRouteActivationStalls(t *testing.T) {
	const task = `\mcp-local-hub-time-default`
	const port = 9242
	d := api.SupervisorDaemon{TaskName: task, Server: "time", Daemon: "default", Port: port}
	intent := &api.SupervisorIntentFile{Version: 1, IntentGeneration: 1, Daemons: []api.SupervisorDaemon{d}}
	deps, bypassStarts, bypassStops := newRespawnTestDeps(t, intent)
	path := filepath.Join(deps.stateDir, "supervisor-intent.json")
	if err := api.WriteSupervisorIntent(path, intent); err != nil {
		t.Fatal(err)
	}
	deps.intentFilesLoaded = &atomic.Bool{}
	deps.intentFilesLoaded.Store(true)
	deps.allowDirectRespawnForTest = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recoveryStarted := make(chan context.Context, 1)
	driver := startMCPFrontRouteActivationRecoveryDriver(ctx, deps.events, func(runCtx context.Context) {
		recoveryStarted <- runCtx
		<-runCtx.Done()
	})
	defer driver.Stop()
	deps.mcpFrontRouteActivationRecovery = driver
	var recoveryDone <-chan struct{}
	driver.Trigger()
	select {
	case recoveryCtx := <-recoveryStarted:
		recoveryDone = recoveryCtx.Done()
	case <-time.After(2 * time.Second):
		t.Fatal("route recovery did not start")
	}

	var spawns, exits, pid atomic.Int32
	pid.Store(4812)
	tracker := deps.runtimeTracker
	tracker.MarkSpawned(task, int(pid.Load()), time.Now().UTC())
	defer setSupervisorLivenessProbeForTest(supervisorLivenessProbe{
		PIDAlive: func(p int) bool { return p != 0 && p == int(pid.Load()) },
		PortLive: func(p int) bool { return p == port && pid.Load() != 0 },
	})()
	oldRSS := rssByPID
	rssByPID = func(int) (uint64, bool) { return 0, false }
	defer func() { rssByPID = oldRSS }()
	loop := api.NewEventLoop(16)
	ctrl := &supervisorController{
		ctx: ctx, events: deps.events, eventLoop: loop, tracker: tracker,
		statePath:   filepath.Join(deps.stateDir, "supervisor-state.json"),
		intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
		failureWindow: respawnFailureWindow, quarantineThreshold: respawnQuarantineThreshold,
		spawn: func(row api.SupervisorDaemon) error {
			if row.TaskName != task {
				t.Errorf("unexpected spawn target: %s", row.TaskName)
			}
			spawns.Add(1)
			pid.Store(4813)
			tracker.MarkSpawned(row.TaskName, 4813, time.Now().UTC())
			return nil
		},
		terminateOutcome: func(row api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
			exits.Add(1)
			if !expected.Valid || expected.PID != int(pid.Load()) || row.TaskName != task || !tracker.MarkExitedIfCurrent(task, expected.PIDGeneration) {
				t.Errorf("unexpected termination: %+v", expected)
			}
			pid.Store(0)
			if expected.PIDGeneration == 2 {
				// The fake spawn owns this generation. Mirror the sole reaper callback
				// with the exact identity after its synthetic wait observes exit.
				if !loop.PostSelf(api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: row.TaskName, Body: map[string]any{
					"pid": expected.PID, "pid_generation": expected.PIDGeneration, "started_at": expected.StartedAt, "clean_exit": true,
				}}) {
					t.Error("posting synthetic owned child exit")
				}
			}
			return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: expected}
		},
		stoppedSettlementPortOwnersSnapshot: func(context.Context) (map[int]int, error) { return map[int]int{}, nil },
	}
	ctrl.intentCache.Refresh(intent)
	ctrl.daemonIntent.Refresh(api.UnifiedStopsFile(intent, nil))
	ctrl.smStates.Store(task, api.StRunning)
	deps.controllerProvider = func() *supervisorController { return ctrl }
	loop.RegisterHandler(ctrl.handleLoopEvent)
	done := make(chan struct{})
	go func() { defer close(done); loop.Run(ctx) }()
	defer func() { cancel(); <-done }()

	call := func(cmd string, args map[string]any) any {
		t.Helper()
		conn := newFakeIPCConn()
		if err := dispatchIPCRequest(conn, api.IPCRequest{ID: 1, Cmd: cmd, Args: args}, deps); err != nil {
			t.Fatal(err)
		}
		frame := conn.lastResponse(t)
		if !frame.OK || (cmd != "status" && !frame.Final) || frame.ID != 1 {
			t.Fatalf("%s: %+v", cmd, frame)
		}
		return frame.Result
	}
	status := func(state string, wantPID, generation, wantStarts, wantStops, queued int) {
		t.Helper()
		for i := 0; i < 2; i++ {
			body := call("status", nil).(map[string]any)
			select {
			case <-recoveryDone:
				t.Fatal("route activation completed before status readback")
			default:
			}
			rows := body["daemons"].([]any)
			if body["state"] != "running" || body["reconcile_ready"] != true || body["intent_files_loaded"] != true || len(rows) != 1 {
				t.Fatalf("owner/status: %+v", body)
			}
			row := rows[0].(map[string]any)
			if row["task_name"] != task || row["port"] != float64(port) || row["state"] != state || row["current_pid"] != float64(wantPID) || row["pid_generation"] != float64(generation) {
				t.Fatalf("status: %+v", row)
			}
			if int(spawns.Load()) != wantStarts || int(exits.Load()) != wantStops || bypassStarts.Load() != 0 || bypassStops.Load() != 0 || len(driver.triggerCh) != queued {
				t.Fatalf("spawn=%d terminate=%d direct=%d/%d queued=%d", spawns.Load(), exits.Load(), bypassStarts.Load(), bypassStops.Load(), len(driver.triggerCh))
			}
		}
	}
	status("Running", 4812, 1, 0, 0, 0)
	restart := call("respawn", map[string]any{"task_name": task, "force": false}).(map[string]any)
	if restart["task_name"] != task || restart["state"] != "spawned" || restart["route"] != "controller-manual-restart" {
		t.Fatalf("restart: %+v", restart)
	}
	status("Running", 4813, 2, 1, 1, 0)
	stopped := &api.SupervisorIntentFile{Version: 1, IntentGeneration: 2, Daemons: []api.SupervisorDaemon{d}, Stops: map[string]api.DaemonIntent{
		task: {Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: time.Now().UTC()},
	}}
	if err := api.WriteSupervisorIntent(path, stopped); err != nil {
		t.Fatal(err)
	}
	batch := api.StopBatchCommandV1{ProtocolVersion: 1, BatchID: "local-stop", Targets: []api.StopBatchTargetV1{{TaskName: task, ExpectedPort: port}}, IntentGeneration: stopped.IntentGeneration, SupervisorIntent: stopped, UnifiedStops: api.UnifiedStopsFile(stopped, nil)}
	result := call("reconcile", map[string]any{"apply": true, "stop_batch": batch})
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var reply api.ReconcileResponse
	if err := json.Unmarshal(data, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.StopBatch == nil || reply.StopBatch.BatchID != batch.BatchID || len(reply.StopBatch.Settlements) != 1 {
		t.Fatalf("stop reply: %s", data)
	}
	receipt := reply.StopBatch.Settlements[0]
	if receipt.TaskName != task || receipt.State != api.StoppedSettlementStopped || receipt.CurrentPID != 0 || receipt.PIDGeneration != 2 {
		t.Fatalf("stop settlement: %+v", receipt)
	}
	// Successful reconcile queues one route recovery. Drain the pending signal
	// while the original worker remains stalled so a new status-triggered signal
	// cannot be hidden by the single-slot coalescer.
	select {
	case <-driver.triggerCh:
	default:
		t.Fatal("stop did not queue route recovery")
	}
	status("Stopped", 0, 2, 1, 2, 0)
}
