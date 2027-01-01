package cli

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func projectAcquireTestBinding(t *testing.T) (api.SupervisorDaemon, api.WorkspaceEntry) {
	t.Helper()
	d := demandProxyFixture(t, "A", 9131)
	row := api.WorkspaceEntry{
		ProjectSelector: strings.Repeat("a", 64), WorkspaceKey: api.WorkspaceKey(d.Workspace),
		WorkspacePath: d.Workspace, Language: "go", Port: d.Port, LSPRegistrationID: "reg-A", TaskName: d.TaskName,
	}
	if !api.MatchProjectDemandBinding(row, d) {
		t.Fatal("fixture registration does not match descriptor")
	}
	return d, row
}

func projectAcquireTestGuard(_ context.Context, _ string, launch func() error) error {
	return launch()
}

func TestSupervisorAcquireBoundProjectSharesExactReadinessAfterWaiterCancels(t *testing.T) {
	a, row := projectAcquireTestBinding(t)
	b := demandProxyFixture(t, "B", 9132)
	synctest.Test(t, func(t *testing.T) {
		controllerCtx, cancelController := context.WithCancel(t.Context())
		defer cancelController()
		loop := api.NewEventLoop(16)
		var launches atomic.Int32
		ready := make(chan struct{})
		c := &supervisorController{
			ctx: controllerCtx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
			portOwnerFn: func(int) (int, bool, error) {
				if launches.Load() > 0 {
					return 50001, true, nil
				}
				return 0, false, nil
			},
			targetLivenessProbe: func(_ context.Context, _ api.SupervisorDaemon, _ DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
				proof := supervisorLivenessProofPIDIdentityAndTCP
				select {
				case <-ready:
					proof = supervisorLivenessProofPortOwnerPID
				default:
				}
				return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: proof}
			},
			targetSettlementWait: func(ctx context.Context) error {
				select {
				case <-ready:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}
		c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{a, b}})
		c.spawn = func(d api.SupervisorDaemon) error {
			launches.Add(1)
			c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
			return nil
		}
		loop.RegisterHandler(c.handleLoopEvent)
		go loop.Run(controllerCtx)
		lookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
		type result struct {
			release func(context.Context) error
			err     error
		}
		acquire := func(ctx context.Context, kind projectDemandKind, done chan<- result) {
			release, err := c.acquireBoundProjectWithResolver(ctx, row.LSPRegistrationID, row.Port, kind, func() error { return nil }, projectAcquireTestGuard, lookup, nil, false)
			done <- result{release: release, err: err}
		}
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		first, second := make(chan result, 1), make(chan result, 1)
		go acquire(firstCtx, projectDemandConsumer, first)
		synctest.Wait()
		go acquire(t.Context(), projectDemandOperation, second)
		synctest.Wait()
		if launches.Load() != 1 || len(first) != 0 || len(second) != 0 {
			t.Fatalf("expected one launch and no readiness without PID proof, got %d and %d/%d", launches.Load(), len(first), len(second))
		}
		loop.Post(api.LoopEvent{Kind: api.EvStart, TaskName: b.TaskName})
		if err := c.waitForControllerBarrier(t.Context()); err != nil {
			t.Fatal(err)
		}
		cancelFirst()
		if first := <-first; !errors.Is(first.err, context.Canceled) || first.release != nil {
			t.Fatalf("canceled waiter returned release=%t, err=%v", first.release != nil, first.err)
		}
		close(ready)
		remaining := <-second
		if remaining.err != nil || remaining.release == nil || launches.Load() != 1 {
			t.Fatalf("remaining waiter returned release=%t, err=%v, launches=%d", remaining.release != nil, remaining.err, launches.Load())
		}
		// Supply the exact terminal event before releasing the fixture's synthetic PID.
		child := terminationExpectedTupleForTask(c.tracker, a.TaskName)
		c.tracker.MarkExited(a.TaskName)
		loop.Post(api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: a.TaskName, Body: map[string]any{
			"pid": child.PID, "pid_generation": child.PIDGeneration, "started_at": child.StartedAt,
		}})
		if err := c.waitForControllerBarrier(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := remaining.release(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := remaining.release(t.Context()); err != nil || c.projectDemand.current(a.TaskName) != nil {
			t.Fatalf("duplicate release retained the exited generation: %v", err)
		}
		cancelController()
		c.projectDemandWorkers.join()
	})
}

func TestSupervisorAcquireBoundProjectCurrentRouteCanJoinStaleLeaderBeforeLaunch(t *testing.T) {
	d, row := projectAcquireTestBinding(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		loop := api.NewEventLoop(16)
		beforeLaunch, continueLaunch := make(chan struct{}), make(chan struct{})
		var launches atomic.Int32
		var route atomic.Int32
		route.Store(1)
		c := &supervisorController{
			ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
			portOwnerFn: func(int) (int, bool, error) {
				if launches.Load() == 0 {
					close(beforeLaunch)
					<-continueLaunch
					return 0, false, nil
				}
				return 50001, true, nil
			},
			targetLivenessProbe: func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
				return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
			},
		}
		c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
		c.spawn = func(d api.SupervisorDaemon) error {
			launches.Add(1)
			c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
			return nil
		}
		loop.RegisterHandler(c.handleLoopEvent)
		go loop.Run(ctx)
		type result struct {
			release func(context.Context) error
			err     error
		}
		lookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
		acquire := func(generation int32, kind projectDemandKind, done chan<- result) {
			currentRoute := func() error {
				if route.Load() != generation {
					return errAggregatePeerChanged
				}
				return nil
			}
			release, err := c.acquireBoundProjectWithResolver(ctx, row.LSPRegistrationID, row.Port, kind, currentRoute, projectAcquireTestGuard, lookup, nil, false)
			done <- result{release, err}
		}
		oldRoute, newRoute := make(chan result, 1), make(chan result, 1)
		go acquire(1, projectDemandConsumer, oldRoute)
		<-beforeLaunch
		route.Store(2)
		go acquire(2, projectDemandOperation, newRoute)
		synctest.Wait()
		close(continueLaunch)
		newResult, oldResult := <-newRoute, <-oldRoute
		if newResult.err != nil || newResult.release == nil || launches.Load() != 1 {
			t.Fatalf("current Route did not get the sole launch: release=%t, err=%v, launches=%d", newResult.release != nil, newResult.err, launches.Load())
		}
		if oldResult.release != nil || !errors.Is(oldResult.err, errAggregatePeerChanged) {
			t.Fatalf("stale Route acquired demand: release=%t, err=%v", oldResult.release != nil, oldResult.err)
		}
		child := terminationExpectedTupleForTask(c.tracker, d.TaskName)
		c.tracker.MarkExited(d.TaskName)
		loop.Post(api.LoopEvent{Kind: evOwnedChildWaitExit, TaskName: d.TaskName, Body: map[string]any{
			"pid": child.PID, "pid_generation": child.PIDGeneration, "started_at": child.StartedAt,
		}})
		if err := c.waitForControllerBarrier(ctx); err != nil {
			t.Fatal(err)
		}
		if err := newResult.release(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		c.projectDemandWorkers.join()
	})
}

func TestSupervisorAcquireBoundProjectRejectsStalePortOrRegistrationBeforeDemand(t *testing.T) {
	d, row := projectAcquireTestBinding(t)
	c := &supervisorController{eventLoop: api.NewEventLoop(16), tracker: NewDaemonRuntimeTracker(), intentCache: newIntentCache()}
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
	lookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
	for _, test := range []struct {
		registration string
		port         int
		want         string
	}{
		{row.LSPRegistrationID, row.Port + 1, "port changed"},
		{"old-registration", row.Port, "registration changed"},
	} {
		release, err := c.acquireBoundProjectWithResolver(t.Context(), test.registration, test.port, projectDemandConsumer, func() error { return nil }, projectAcquireTestGuard, lookup, nil, false)
		if release != nil || err == nil || !strings.Contains(err.Error(), test.want) || c.projectDemand.current(d.TaskName) != nil {
			t.Fatalf("stale acquisition reached controller demand, release=%t, err=%v, want %q", release != nil, err, test.want)
		}
	}
}

func TestSupervisorProjectLaunchTrustGuardSettlesCancellation(t *testing.T) {
	d, row := projectAcquireTestBinding(t)
	for _, mode := range []string{"queued", "claimed"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loopCtx, stopLoop := context.WithCancel(t.Context())
				defer stopLoop()
				launchCtx, stopLaunch := context.WithCancel(loopCtx)
				defer stopLaunch()
				loop := api.NewEventLoop(16)
				c := &supervisorController{
					ctx: loopCtx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
					portOwnerFn: func(int) (int, bool, error) { return 0, false, nil },
				}
				c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
				var held, launched, releasedEarly atomic.Bool
				spawnStarted, finishSpawn := make(chan struct{}), make(chan struct{})
				c.spawn = func(d api.SupervisorDaemon) error {
					launched.Store(true)
					close(spawnStarted)
					<-finishSpawn
					releasedEarly.Store(!held.Load())
					c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
					return nil
				}
				loop.RegisterHandler(c.handleLoopEvent)
				key, _ := projectDemandKeyFor(&d)
				_, activation, err := c.projectDemand.acquireWithRoute(t.Context(), key, projectDemandConsumer, func() error { return nil })
				if err != nil || activation == nil {
					t.Fatalf("acquire activation ticket: %v", err)
				}
				guard := func(_ context.Context, root string, launch func() error) error {
					if root != row.WorkspacePath {
						return errors.New("guard received a different workspace root")
					}
					held.Store(true)
					defer held.Store(false)
					return launch()
				}
				lookup := func(context.Context) (api.WorkspaceEntry, error) {
					if !held.Load() {
						return api.WorkspaceEntry{}, errors.New("binding recheck escaped the trust guard")
					}
					return row, nil
				}
				result := make(chan error, 1)
				go func() { result <- c.startBoundProject(launchCtx, row.WorkspacePath, guard, lookup, d, activation) }()
				if mode == "claimed" {
					go loop.Run(loopCtx)
					<-spawnStarted
					stopLoop()
					synctest.Wait()
					stillHeld, finished := held.Load(), len(result) != 0
					close(finishSpawn)
					if !stillHeld || finished {
						t.Fatal("shutdown returned a claimed launch before native creation settled")
					}
				} else {
					synctest.Wait()
					if !held.Load() {
						t.Fatal("queued launch did not enter the guard")
					}
					stopLaunch()
					synctest.Wait()
					if held.Load() || len(result) == 0 {
						t.Fatal("cancellation waited for a queued launch the controller had never claimed")
					}
					close(finishSpawn)
					go loop.Run(loopCtx)
					if err := c.waitForControllerBarrier(loopCtx); err != nil {
						t.Fatal(err)
					}
				}
				if err := <-result; !errors.Is(err, context.Canceled) {
					t.Fatalf("launch cancellation returned %v", err)
				}
				if held.Load() || releasedEarly.Load() || launched.Load() != (mode == "claimed") {
					t.Fatalf("guard held=%t released before spawn completed=%t spawned=%t", held.Load(), releasedEarly.Load(), launched.Load())
				}
			})
		})
	}
}

func TestSupervisorAcquireBoundProjectRechecksTrustAfterListenerProof(t *testing.T) {
	d, row := projectAcquireTestBinding(t)
	c := &supervisorController{tracker: NewDaemonRuntimeTracker(), intentCache: newIntentCache()}
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
	key, _ := projectDemandKeyFor(&d)
	claim, start, err := c.projectDemand.acquire(t.Context(), key, projectDemandConsumer)
	if start == nil || err != nil {
		t.Fatalf("acquire ticket: %v", err)
	}
	c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
	c.projectDemand.recordLaunch(&d, terminationExpectedTupleForTask(c.tracker, d.TaskName))
	trusted := true
	c.targetLivenessProbe = func(_ context.Context, _ api.SupervisorDaemon, _ DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
		trusted = false
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	revoked := errors.New("fixture root trust revoked")
	lookup := func(context.Context) (api.WorkspaceEntry, error) {
		if !trusted {
			return api.WorkspaceEntry{}, revoked
		}
		return row, nil
	}
	err = c.confirmBoundProject(t.Context(), lookup, d, claim.generation, start)
	if !errors.Is(err, revoked) {
		t.Fatalf("listener proof bypassed current trust: %v", err)
	}
	start.complete(err, false)
	claim.release().complete(nil)
}
