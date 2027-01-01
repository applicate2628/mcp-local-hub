//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

// Real Windows pipe, native peer validation, production IPC dispatcher/FIFO,
// original creator/Job and original waiter. Only unrelated port enumeration and
// the timing of reap's confirming scan are controlled; no native receipt is
// modeled. This is a transport/lifecycle fixture, not installed-Product evidence.
func TestForceStopAuthenticatedWindowsPipeOriginalCompletion(t *testing.T) {
	for _, mode := range []string{"explicit", "removed-client-first", "removed-reconcile-first", "readded", "readded-bare", "conflicting-writer", "changed-descriptor"} {
		t.Run(mode, func(t *testing.T) {
			runOriginalCompletionPipe(t, mode, apitest.HardenedTempDir(t), nil)
		})
	}
}

// The additional source-qualified caller supplies the actual typed rows and
// install operation. The ordinary pipe controls never prepare a workspace.
type preparedRemovalCase struct {
	prior            *api.SupervisorIntentFile
	droppedWorkspace string
	prepare          func() func(context.Context)
}

func runOriginalCompletionPipe(t *testing.T, mode, dir string, prepared *preparedRemovalCase) {
	t.Helper()
	t.Cleanup(api.SetDaemonStateRootForTest(dir))
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", dir)
	address := api.SupervisorIPCAddress(dir)
	if !strings.Contains(address, "-test-") {
		t.Fatal("isolated named pipe prerequisite missing")
	}
	events, err := api.OpenSupervisorEventLog(filepath.Join(dir, "events.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	ctx, cancel := context.WithCancel(context.Background())
	workers := &fixtureSpawnWorkers{}
	held, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	var publications atomic.Int32
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	workers.beforeEmit = func() {
		if publications.Add(1) == 1 {
			close(held)
		}
		<-release
	}
	defer func() { unblock(); settleFixtureSpawnWorkers(t, workers, cancel) }()
	records, tracker := &daemonCreatorRecords{}, NewDaemonRuntimeTracker()
	crashCh := make(chan crashEvent, 2)
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := api.SupervisorDaemon{TaskName: `\mcp-local-hub-force-fixture-default`, Server: "force-fixture", Daemon: "default", Command: image,
		Args: []string{"-test.run=^TestProductionTerminateFn_HelperSleep$"}, Env: map[string]string{"MCPHUB_PRODUCTION_TERMINATE_HELPER": "1"}}
	negative := mode == "readded" || mode == "readded-bare" || mode == "conflicting-writer" || mode == "changed-descriptor"
	releasePath := filepath.Join(dir, "child.release")
	if negative {
		descriptor.Args = []string{"-test.run=^TestStaleExitReleaseHelper$"}
		descriptor.Env = map[string]string{staleExitHelperSentinelEnv: "1", staleExitHelperReadyEnv: "1", staleExitHelperReleaseEnv: releasePath, staleExitCustodyFixtureEnv: ""}
	}
	intent := &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{descriptor}}
	if prepared != nil {
		descriptor.Server = "serena"
		descriptor.Workspace = prepared.droppedWorkspace
		descriptor.TaskName = api.SerenaTaskNameForWorkspace(descriptor.Workspace)
		descriptor.Daemon = api.WorkspaceKey(descriptor.Workspace)
		intent = prepared.prior
		intent.Daemons = append(intent.Daemons, descriptor)
	}
	intentPath := filepath.Join(dir, "supervisor-intent.json")
	records.removalIntentPath = intentPath
	if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatal(err)
	}
	var apply func(context.Context)
	if prepared != nil {
		apply = prepared.prepare()
	}
	lock, err := api.AcquireSupervisorLock(filepath.Join(dir, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	spawn := makeProductionSpawnFnWithCreatorRecords(events, tracker, "", nil, "", crashCh, ctx, nil, false, workers, records)
	if err := spawn(descriptor); err != nil {
		t.Fatal(err)
	}
	entry, found := tracker.Get(descriptor.TaskName)
	if !found || entry.CurrentPID <= 0 {
		t.Fatal("original child missing")
	}
	target := api.ForceStopTargetV1{TaskName: descriptor.TaskName, PID: entry.CurrentPID, StartedAt: entry.StartedAt.UTC().Format(time.RFC3339Nano), PIDGeneration: entry.PIDGeneration}
	loop := api.NewEventLoop(16)
	controller := &supervisorController{ctx: ctx, events: events, eventLoop: loop, tracker: tracker, intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), daemonCreators: records,
		reapIntentReader: func() (*api.SupervisorIntentFile, error) { return api.ReadSupervisorIntent(intentPath) },
		// Confirming scans below are causal barriers, not wall-clock races.
		reapAfterFunc: func(time.Duration, func()) reapTimer { return noopReapTimer{} }}
	controller.intentCache.Refresh(intent)
	controller.smStates.Store(descriptor.TaskName, api.StRunning)
	controller.ownSpawned.Store(descriptor.TaskName, true)
	controller.reaperOutstanding.Store(descriptor.TaskName, true)
	var legacyActions atomic.Int32
	controller.terminateOutcome = guardForceStopTermination(records, func(api.SupervisorDaemon, terminationExpectedTuple) terminationOutcome {
		legacyActions.Add(1)
		return terminationOutcome{Kind: terminationOutcomeFailed, Cause: errors.New("legacy PID action forbidden in retained fixture")}
	})
	loop.RegisterHandler(controller.handleLoopEvent)
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); loop.Run(ctx) }()
	defer func() { cancel(); <-loopDone }()
	var ready, loaded atomic.Bool
	ready.Store(true)
	loaded.Store(true)
	coalescer := newStatusPortOwnersCoalescer(tracker)
	coalescer.snapshotFn = func(context.Context) (map[int]int, error) { return map[int]int{}, nil }
	deps := ipcDispatchDeps{stateDir: dir, events: events, supervisorLock: lock, runtimeTracker: tracker, statusCoalescer: coalescer,
		reconcileReady: &ready, intentFilesLoaded: &loaded, controllerProvider: func() *supervisorController { return controller }}
	listener, err := NewSupervisorIPCListener(address, lock.Owner())
	if err != nil {
		t.Fatal(err)
	}
	session := newIPCSession(listener, nil)
	session.acceptDone = make(chan struct{})
	var accepted atomic.Int32
	go func() {
		defer close(session.acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if !session.register(conn) {
				_ = conn.Close()
				return
			}
			accepted.Add(1)
			go func() { defer session.finish(conn); serveIPCConn(conn, listener, deps, ipcAcceptTiming{}) }()
		}
	}()
	defer session.stop()

	callCtx, stopCall := context.WithTimeout(ctx, 20*time.Second)
	defer stopCall()
	if prepared != nil {
		apply(callCtx)
		session.stop()
		records.mu.Lock()
		op := records.operations[0]
		target.DescriptorFingerprint = ""
		if op.forceStopTarget != nil {
			target.DescriptorFingerprint = op.forceStopTarget.DescriptorFingerprint
		}
		closed := op.terminal != nil && op.terminal.Closure() != nil && op.terminalErr == nil && op.removalRetainers == 0 && op.forceStopTarget != nil && *op.forceStopTarget == target && api.ForceStopDescriptorMatches(target, &descriptor)
		if closed {
			root := op.terminal.Snapshot().Root
			closed = root.Known && root.OriginalPID == target.PID && root.OriginalStartedAt == target.StartedAt
		}
		records.mu.Unlock()
		if !closed || legacyActions.Load() != 0 || accepted.Load() < 2 {
			t.Fatalf("prepared removal: closed=%t legacy=%d connections=%d", closed, legacyActions.Load(), accepted.Load())
		}
	} else {
		// A real but wrong owner generation must fail before the native action.
		owner := lock.Owner()
		badOwner := owner
		badOwner.StartedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
		if err := api.WriteStateFileAtomic(filepath.Join(dir, "supervisor.lock.owner.json"), badOwner); err != nil {
			t.Fatal(err)
		}
		_, badErr := api.DialSupervisorIPCForceStop(callCtx, descriptor)
		if err := api.WriteStateFileAtomic(filepath.Join(dir, "supervisor.lock.owner.json"), owner); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(badErr, api.ErrSupervisorControlPeerIdentity) || accepted.Load() != 0 {
			t.Fatalf("wrong native owner generation reached the pipe: accepted=%d err=%v", accepted.Load(), badErr)
		}

		if negative {
			var pid int
			if err := staleExitCustodyReceive(callCtx, releasePath+".ready", &pid); err != nil || pid != entry.CurrentPID {
				t.Fatalf("fixture did not start: %v", err)
			}
			requested := descriptor
			if mode == "changed-descriptor" {
				requested.Command += ".replacement"
			}
			capture, err := api.PrepareSupervisorIPCRemovedForceStop(callCtx, requested)
			if mode == "changed-descriptor" {
				if capture != nil || err == nil {
					if capture != nil {
						capture.Close()
					}
					t.Fatal("changed descriptor captured original")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				defer capture.Close()
				removed := &api.SupervisorIntentFile{Version: 1}
				if err := api.WriteSupervisorIntent(intentPath, removed); err != nil {
					t.Fatal(err)
				}
				if err := controller.refreshSupervisorIntentSync(removed, removed.StopsAsDaemonIntentFile(), mcpFrontRouteObservation{}); err != nil {
					t.Fatal(err)
				}
				if mode == "readded" || mode == "readded-bare" {
					if mode == "readded-bare" {
						intent.Daemons[0].TaskName = strings.TrimPrefix(descriptor.TaskName, string(filepath.Separator))
					}
					// The cache still describes absence. Re-add the same task on disk.
					if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
						t.Fatal(err)
					}
				} else {
					lease, err := api.AcquireStateFileObservedLease(callCtx, intentPath)
					if lease != nil {
						defer func() {
							obs, closeErr := lease.CloseObserved()
							if err := errors.Join(closeErr, obs.Validate(lease)); err != nil {
								t.Error(err)
							}
						}()
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				got, err := capture.Complete(callCtx)
				if err != nil || got.State == api.ForceStopClosed || got.Error == "" {
					t.Fatalf("missing refusal: %+v %v", got, err)
				}
			}
			session.stop()
			records.mu.Lock()
			op := records.operations[0]
			unchanged := op.removalRetainers == 0 && op.forceStopTarget == nil && op.terminalAttempt == nil
			records.mu.Unlock()
			if !unchanged || accepted.Load() != 1 || legacyActions.Load() != 0 || publications.Load() != 0 {
				t.Fatal("refusal modified original or retried")
			}
			identity, err := op.owner.ObserveCreatorIdentity(callCtx)
			if err != nil {
				t.Fatal(err)
			}
			held := identity.Snapshot()
			if !held.RootAlive || !held.OriginalJobBound || held.OriginalPID != target.PID || held.OriginalStartedAt != target.StartedAt {
				t.Fatal("original was not alive after refusal")
			}
			if err := os.WriteFile(releasePath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			unblock()
			select {
			case event := <-crashCh:
				if event.PID != entry.CurrentPID || event.ExitCode != 0 || event.WaitErr != nil {
					t.Fatalf("expected natural exit: %+v", event)
				}
			case <-callCtx.Done():
				t.Fatal("helper did not exit")
			}
			return
		}
		var result api.ForceStopResultV1
		if mode == "explicit" {
			result, err = api.DialSupervisorIPCForceStop(callCtx, descriptor)
		} else {
			capture, prepareErr := api.PrepareSupervisorIPCRemovedForceStop(callCtx, descriptor)
			if prepareErr != nil {
				t.Fatal(prepareErr)
			}
			defer capture.Close()
			records.mu.Lock()
			operation := records.operations[0]
			preparedWithoutAction := operation.removalRetainers == 1 && operation.forceStopTarget == nil && operation.terminalAttempt == nil
			records.mu.Unlock()
			if !preparedWithoutAction {
				t.Fatal("preparation performed native termination")
			}
			removed := &api.SupervisorIntentFile{Version: 1}
			if err := api.WriteSupervisorIntent(intentPath, removed); err != nil {
				t.Fatal(err)
			}
			if err := controller.refreshSupervisorIntentSync(removed, removed.StopsAsDaemonIntentFile(), mcpFrontRouteObservation{}); err != nil {
				t.Fatal(err)
			}
			if mode == "removed-reconcile-first" {
				if err := controller.refreshSupervisorIntentSync(removed, removed.StopsAsDaemonIntentFile(), mcpFrontRouteObservation{}); err != nil {
					t.Fatal(err)
				}
				records.mu.Lock()
				closedByReconcile := operation.terminal != nil && operation.terminal.Closure() != nil && operation.terminalErr == nil
				records.mu.Unlock()
				if !closedByReconcile {
					t.Fatal("reconcile did not use original creator completion")
				}
				// A subsequent re-add is not permission to select a new
				// process, nor can it erase the original completion.
				if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
					t.Fatal(err)
				}
				controller.intentCache.Refresh(intent)
				// Unrelated configuration activity may begin after the reaper
				// settled. Delivery of the completed receipt needs no new lease.
				writer, writerErr := api.AcquireStateFileObservedLease(callCtx, intentPath)
				if writer != nil {
					defer func() {
						proof, closeErr := writer.CloseObserved()
						if err := errors.Join(closeErr, proof.Validate(writer)); err != nil {
							t.Error(err)
						}
					}()
				}
				if writerErr != nil {
					t.Fatal(writerErr)
				}
			}
			result, err = capture.Complete(callCtx)
			if _, secondErr := capture.Complete(callCtx); secondErr == nil {
				t.Fatal("consumed capture allowed a second exchange")
			}
		}
		target.DescriptorFingerprint = result.Target.DescriptorFingerprint
		if err != nil || !api.ForceStopDescriptorMatches(result.Target, &descriptor) || result.Target != target || result.State != api.ForceStopClosed || !result.RootExited || !result.TreeClosed || !result.HandlesClosed || result.Action != "request-succeeded" {
			t.Fatalf("real pipe did not return original native closure: %+v err=%v", result, err)
		}
		if accepted.Load() != 1 || legacyActions.Load() != 0 {
			t.Fatalf("redial or PID fallback: connections=%d legacy=%d", accepted.Load(), legacyActions.Load())
		}
	}
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("original waiter missed closure barrier")
	}
	select {
	case event := <-crashCh:
		t.Fatalf("exit published before original waiter release: %+v", event)
	default:
	}
	unblock()
	select {
	case event := <-crashCh:
		if event.PID != target.PID || event.PIDGeneration != target.PIDGeneration || (event.ExitCode == 0 && event.WaitErr == nil) {
			t.Fatalf("wrong original exit: %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("original child exit lost")
	}
	session.stop()
	settleFixtureSpawnWorkers(t, workers, cancel)
	if publications.Load() != 1 {
		t.Fatalf("exit publications=%d", publications.Load())
	}
	records.mu.Lock()
	retainers := records.operations[0].removalRetainers
	records.mu.Unlock()
	if retainers != 0 {
		t.Fatalf("connection closure leaked %d removal references", retainers)
	}
	select {
	case event := <-crashCh:
		t.Fatalf("duplicate original exit: %+v", event)
	default:
	}
}
