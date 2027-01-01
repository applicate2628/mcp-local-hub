package cli

import (
	"context"
	"fmt"
	"github.com/gofrs/flock"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/scheduler"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR65ReconcileCannotDispatchAfterNewerHold(t *testing.T) {
	for _, heldDuringReconcile := range []bool{false, true} {
		name := "clear control"
		if heldDuringReconcile {
			name = "hold established before drift and apply"
		}
		t.Run(name, func(t *testing.T) {
			route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
			nextRoute := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13359)
			sibling := route
			sibling.TaskName, sibling.Server, sibling.Daemon = "\\mcp-local-hub-r65-qa-sibling", "r65-qa-sibling", "proxy"
			nextSibling := sibling
			nextSibling.Port++
			fx := newReconcileTestFixture(t, &api.SupervisorIntentFile{
				Version: 1, Daemons: []api.SupervisorDaemon{nextRoute, nextSibling},
			})
			fx.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{
				Version: 1, Daemons: []api.SupervisorDaemon{route, sibling},
			})
			fx.ctrl.smStates.Store(route.TaskName, api.StRunning)
			fx.ctrl.smStates.Store(sibling.TaskName, api.StRunning)
			path := filepath.Join(fx.deps.stateDir, mcpFrontReconcileSerenaReportLeaf)
			intake := &mcpFrontRouteIntake{reportPath: path}
			fx.deps.routeIntake = intake
			fx.ctrl.routeIntake = intake
			uninstall := setReconcileSchedulerListFnForTest(func(ctx context.Context) ([]scheduler.TaskStatus, error) {
				if heldDuringReconcile {
					if err := api.WriteStateFileBytesAtomic(path, []byte(r65PendingEnvelope)); err != nil {
						return nil, err
					}
					if err := enqueueMCPFrontRouteObservation(ctx, fx.loop, intake, intake.sample(ctx)); err != nil {
						return nil, err
					}
					if err := fx.ctrl.waitForControllerBarrier(ctx); err != nil {
						return nil, err
					}
					if !intake.routeHeld() {
						return nil, fmt.Errorf("independent observation did not establish hold")
					}
				}
				return nil, nil
			})
			t.Cleanup(uninstall)
			conn := newFakeIPCConn()
			req := api.IPCRequest{ID: 67, Cmd: "reconcile", Args: map[string]any{"apply": true}}
			if err := handleReconcile(conn, req, fx.deps); err != nil {
				t.Fatal(err)
			}
			frame, response := decodeReconcileResponse(t, conn)
			if frame.Error != nil {
				t.Fatalf("IPC error: %+v", frame.Error)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := fx.ctrl.waitForControllerBarrier(ctx); err != nil {
				t.Fatal(err)
			}
			var routeEvents, siblingEvents []api.SMEvent
			for n := len(fx.postedCh); n > 0; n-- {
				event := <-fx.postedCh
				switch event.TaskName {
				case route.TaskName:
					routeEvents = append(routeEvents, event.Kind)
				case sibling.TaskName:
					siblingEvents = append(siblingEvents, event.Kind)
				}
			}
			gotRoute, ok := fx.ctrl.intentCache.LookupCanonical(route.TaskName)
			wantPort, wantRouteEvents, wantAppliedCount := nextRoute.Port, 1, 2
			if heldDuringReconcile {
				wantPort, wantRouteEvents, wantAppliedCount = route.Port, 0, 1
			}
			if !ok || gotRoute.Port != wantPort {
				t.Fatalf("controller Route cache = %+v, want port %d", gotRoute, wantPort)
			}
			if len(siblingEvents) != 1 || siblingEvents[0] != api.EvManualRestart {
				t.Fatalf("sibling restart should still apply: %+v", siblingEvents)
			}
			if len(routeEvents) != wantRouteEvents || response.AppliedCount != wantAppliedCount {
				t.Fatalf("hold=%t cache-port=%d; applied=%d route events=%+v sibling events=%+v; want applied=%d and %d Route events",
					intake.routeHeld(), gotRoute.Port, response.AppliedCount, routeEvents, siblingEvents, wantAppliedCount, wantRouteEvents)
			}
		})
	}
}

func TestR65DelayedClearCannotReplaceQueuedHold(t *testing.T) {
	fx := newReconcileTestFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path := filepath.Join(fx.deps.stateDir, mcpFrontReconcileSerenaReportLeaf)
	intake := &mcpFrontRouteIntake{reportPath: path}
	fx.ctrl.routeIntake = intake
	earlierClear := intake.sample(ctx)
	writeR65Report(t, path, r65PendingEnvelope)
	if err := enqueueMCPFrontRouteObservation(ctx, fx.loop, intake, intake.sample(ctx)); err != nil {
		t.Fatal(err)
	}
	if err := fx.loop.PostCtx(ctx, fx.ctrl.reapScanEvent(nil, nil, earlierClear)); err != nil {
		t.Fatal(err)
	}
	if err := fx.ctrl.waitForControllerBarrier(ctx); err != nil {
		t.Fatal(err)
	}
	if !intake.routeHeld() {
		t.Fatal("late clear replaced the earlier queued hold")
	}
}

func TestR65BoundParentDriftHasDistinctRefusal(t *testing.T) {
	ctx := context.Background()
	dir := apitest.HardenedTempDir(t)
	parent := filepath.Join(dir, "current")
	path := filepath.Join(parent, mcpFrontReconcileSerenaReportLeaf)
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	intake := &mcpFrontRouteIntake{reportPath: path}
	if intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("known parent without a journal held Route")
	}
	if err := os.Rename(parent, filepath.Join(dir, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if !intake.acceptObservation(intake.sample(ctx)) || intake.decision.Load().refusal != mcpFrontRouteParentRefusal {
		t.Fatal("substituting a bound root had no distinct scoped refusal")
	}
}

func TestR65InFlightRestartAndExitAfterHold(t *testing.T) {
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	path := filepath.Join(apitest.HardenedTempDir(t), mcpFrontReconcileSerenaReportLeaf)
	intake := &mcpFrontRouteIntake{reportPath: path}
	ctrl := &supervisorController{intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), routeIntake: intake, tracker: NewDaemonRuntimeTracker()}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{route}})
	ctrl.smStates.Store(route.TaskName, api.StRunning)
	// These were accepted by producers before an independent observation.
	queued := api.LoopEvent{TaskName: route.TaskName, Kind: api.EvManualRestart}
	writeR65Report(t, path, r65PendingEnvelope)
	if !intake.acceptObservation(intake.sample(context.Background())) {
		t.Fatal("did not observe pending Route")
	}
	ctrl.handleLoopEvent(queued)
	if state, _ := ctrl.GetSMState(route.TaskName); state != api.StRunning {
		t.Fatalf("pre-queued restart changed held Route state to %s", state)
	}
	ctrl.smStates.Store(route.TaskName, api.StExiting)
	ctrl.queuedActions.Store(route.TaskName, "respawn")
	ctrl.reaperOutstanding.Store(route.TaskName, true)
	ctrl.handleLoopEvent(api.LoopEvent{TaskName: route.TaskName, Kind: evOwnedChildWaitExit})
	if state, _ := ctrl.GetSMState(route.TaskName); state != api.StIdle {
		t.Fatalf("held child exit did not settle idle: %s", state)
	}
	if action, _ := ctrl.queuedActions.Load(route.TaskName); action != "" {
		t.Fatalf("settled exit retained a respawn: %v", action)
	}
	if _, outstanding := ctrl.reaperOutstanding.Load(route.TaskName); outstanding {
		t.Fatal("settled exit retained the old reaper")
	}
}

func TestR65WatcherQueueRetainsFullRouteDelta(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	old := &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{route}}
	next := *old
	next.Stops = map[string]api.DaemonIntent{route.TaskName: r65Stop()}
	const queueCapacity = 16
	loop := api.NewEventLoop(queueCapacity)
	ctrl := &supervisorController{ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache()}
	ctrl.intentCache.Refresh(old)
	// Reconcile already selected the stop, without dispatching its intent
	// event. The watcher still owes the file-derived delta.
	ctrl.daemonIntent.Refresh(next.StopsAsDaemonIntentFile())
	ctrl.smStates.Store(route.TaskName, api.StRunning)
	var terminated []string
	ctrl.terminate = func(d api.SupervisorDaemon) error {
		terminated = append(terminated, d.TaskName)
		return nil
	}
	ctrl.ownSpawned.Store(route.TaskName, true)
	previous := old.StopsAsDaemonIntentFile()
	loop.Post(api.LoopEvent{Kind: api.EvQuiesceComplete})
	for range queueCapacity - 1 {
		loop.Post(api.LoopEvent{Kind: api.EvStart})
	}
	if baseline, queued := applyWatcherIntentSnapshot(ctrl, loop, &next, nil, false, false, previous, mcpFrontRouteObservation{}); queued || baseline != previous {
		t.Fatal("full queue acknowledged the file generation")
	}
	started, unblock, drained := make(chan struct{}), make(chan struct{}), make(chan struct{})
	loop.RegisterHandler(func(ev api.LoopEvent) {
		if ev.Kind == api.EvQuiesceComplete {
			close(started)
			<-unblock
			return
		}
		ctrl.handleLoopEvent(ev)
	})
	go func() { defer close(drained); loop.Run(ctx) }()
	unblocked := false
	defer func() {
		if !unblocked {
			close(unblock)
		}
		cancel()
		<-drained
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("full queue did not begin draining")
	}
	baseline, queued := applyWatcherIntentSnapshot(ctrl, loop, &next, nil, false, false, previous, mcpFrontRouteObservation{})
	if !queued || baseline.Tasks[route.TaskName].Desired != api.IntentDesiredStopped {
		t.Fatal("accepted snapshot did not acknowledge the file")
	}
	close(unblock)
	unblocked = true
	if err := ctrl.waitForControllerBarrier(ctx); err != nil {
		t.Fatal(err)
	}
	if len(terminated) != 1 || terminated[0] != route.TaskName {
		t.Fatalf("delayed accepted delta did not deliver the Route stop: %v", terminated)
	}
}

func TestR65StopBatchUsesAcceptedRouteAndPreservesSiblingIntake(t *testing.T) {
	for _, test := range []struct {
		name        string
		targetRoute bool
	}{
		{"sibling stop", false},
		{"exact Route stop", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := apitest.HardenedTempDir(t)
			path := filepath.Join(dir, mcpFrontReconcileSerenaReportLeaf)
			intake := &mcpFrontRouteIntake{reportPath: path}
			route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
			sibling := route
			sibling.TaskName, sibling.Server, sibling.Daemon = "\\mcp-local-hub-r65-sibling", "r65-sibling", "proxy"
			target := sibling
			if test.targetRoute {
				target = route
			}
			tracker := NewDaemonRuntimeTracker()
			tracker.MarkSpawned(target.TaskName, 4812, time.Now().UTC())
			ctrl := &supervisorController{
				intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(), routeIntake: intake,
				tracker: tracker, statePath: filepath.Join(dir, "supervisor-state.json"),
			}
			ctrl.intentCache.Refresh(&api.SupervisorIntentFile{
				IntentGeneration: 1, Daemons: []api.SupervisorDaemon{route, sibling},
			})
			ctrl.smStates.Store(target.TaskName, api.StRunning)
			ctrl.ownSpawned.Store(target.TaskName, true)
			var terminated []api.SupervisorDaemon
			ctrl.terminate = func(daemon api.SupervisorDaemon) error {
				terminated = append(terminated, daemon)
				return nil
			}
			ctrl.spawn = func(api.SupervisorDaemon) error {
				t.Error("explicit stop attempted to spawn")
				return nil
			}
			nextRoute := route
			if !test.targetRoute {
				nextRoute.Port++
			}
			next := &api.SupervisorIntentFile{
				IntentGeneration: 2, Daemons: []api.SupervisorDaemon{nextRoute, sibling},
				Stops: map[string]api.DaemonIntent{target.TaskName: r65Stop()},
			}
			writeR65Report(t, path, r65PendingEnvelope)
			if !intake.acceptObservation(intake.sample(context.Background())) {
				t.Fatal("linked hold not established")
			}
			result := ctrl.admitStopBatchOnLoop(api.StopBatchCommandV1{
				ProtocolVersion: 1, BatchID: "r65-test-explicit-stop", IntentGeneration: 2,
				Targets:          []api.StopBatchTargetV1{{TaskName: target.TaskName, ExpectedPort: target.Port}},
				SupervisorIntent: next, UnifiedStops: next.StopsAsDaemonIntentFile(),
			})
			if result.err != nil || len(result.applicationErrors) != 0 || len(terminated) != 1 ||
				terminated[0].TaskName != target.TaskName || terminated[0].Port != target.Port {
				t.Fatalf("wrong explicit stop result: err=%v result=%+v effects=%+v", result.err, result, terminated)
			}
			gotRoute, found := ctrl.intentCache.LookupCanonical(route.TaskName)
			if !found || gotRoute.Port != route.Port {
				t.Fatalf("stop batch replaced accepted Route: %+v", gotRoute)
			}
			stop := ctrl.daemonIntent.Lookup(route.TaskName)
			if got := stop.Desired == api.IntentDesiredStopped; got != test.targetRoute {
				t.Fatalf("wrong scoped Route stop: %+v", stop)
			}
		})
	}
}

func TestR65HeldReapFollowupKeepsShadowWithoutRearm(t *testing.T) {
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	path := filepath.Join(apitest.HardenedTempDir(t), mcpFrontReconcileSerenaReportLeaf)
	intake := &mcpFrontRouteIntake{reportPath: path}
	writeR65Report(t, path, r65PendingEnvelope)
	intake.acceptObservation(intake.sample(context.Background()))
	ctrl := &supervisorController{routeIntake: intake, reapIntentReader: func() (*api.SupervisorIntentFile, error) {
		t.Fatal("held Route follow-up read intent")
		return nil, nil
	}}
	ctrl.reapGeneration.Store(route.TaskName, 1)
	ctrl.reapFollowupArmed.Store(route.TaskName, 1)
	ctrl.pendingReap.Store(route.TaskName, &route)
	ctrl.reapShadow.Store(route.TaskName, &route)
	ctrl.handleReapFollowup(route.TaskName, 1)
	if _, armed := ctrl.reapFollowupArmed.Load(route.TaskName); armed {
		t.Fatal("held follow-up armed another timer")
	}
	if _, shadow := ctrl.reapShadow.Load(route.TaskName); !shadow {
		t.Fatal("held follow-up dropped exit-settlement shadow")
	}
}

func TestR65EarlierRestartSettlesBeforeQueuedHold(t *testing.T) {
	dir := apitest.HardenedTempDir(t)
	path := filepath.Join(dir, mcpFrontReconcileSerenaReportLeaf)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	intake := &mcpFrontRouteIntake{reportPath: path}
	if intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("clear fixture held Route")
	}
	loop := api.NewEventLoop(16)
	tracker := NewDaemonRuntimeTracker()
	tracker.MarkSpawned(route.TaskName, 46068, time.Now().UTC())
	var killed []bool
	ctrl := &supervisorController{
		ctx: ctx, routeIntake: intake, eventLoop: loop, intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
		tracker: tracker, statePath: filepath.Join(dir, "supervisor-state.json"),
		terminate: func(api.SupervisorDaemon) error { killed = append(killed, intake.routeHeld()); return nil },
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{route}})
	ctrl.smStates.Store(route.TaskName, api.StRunning)
	ctrl.ownSpawned.Store(route.TaskName, true)
	ctrl.reaperOutstanding.Store(route.TaskName, true)
	loop.RegisterHandler(ctrl.handleLoopEvent)
	done := make(chan struct{})
	go func() { defer close(done); loop.Run(ctx) }()
	defer func() { cancel(); <-done }()
	tracker.persistMu.Lock()
	locked := true
	defer func() {
		if locked {
			tracker.persistMu.Unlock()
		}
	}()
	restart := api.LoopEvent{TaskName: route.TaskName, Kind: api.EvManualRestart}
	if err := loop.PostCtx(ctx, restart); err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for st, _ := ctrl.GetSMState(route.TaskName); st != api.StExiting; st, _ = ctrl.GetSMState(route.TaskName) {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("restart did not reach persist-before-terminate")
		}
	}
	writeR65Report(t, path, r65PendingEnvelope)
	observation := intake.sample(ctx)
	if !intake.wouldHold(observation) {
		t.Fatal("linked observation was not acquired")
	}
	if err := enqueueMCPFrontRouteObservation(ctx, loop, intake, observation); err != nil {
		t.Fatal(err)
	}
	if intake.routeHeld() {
		t.Fatal("off-loop observation published inside an earlier controller turn")
	}
	if err := loop.PostCtx(ctx, restart); err != nil {
		t.Fatal(err)
	}
	tracker.persistMu.Unlock()
	locked = false
	if err := ctrl.waitForControllerBarrier(ctx); err != nil {
		t.Fatal(err)
	}
	if !intake.routeHeld() || len(killed) != 1 || killed[0] {
		t.Fatalf("wrong FIFO order: published=%t held during termination=%v", intake.routeHeld(), killed)
	}
}

func TestR65OrdinaryReconcileCountsPostedRouteWithoutReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	loop := api.NewEventLoop(16)
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	ctrl := &supervisorController{
		ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
		routeIntake: &mcpFrontRouteIntake{},
	}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{route}})
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	loop.RegisterHandler(func(ev api.LoopEvent) {
		if ev.Kind == api.EvManualRestart {
			close(started)
			<-release
			return
		}
		ctrl.handleLoopEvent(ev)
	})
	go func() { defer close(done); loop.Run(ctx) }()
	defer func() { close(release); cancel(); <-done }()
	type result struct {
		applied int
		err     error
	}
	returned := make(chan result, 1)
	go func() {
		deps := ipcDispatchDeps{routeIntake: ctrl.routeIntake, controllerProvider: func() *supervisorController { return ctrl }}
		drift := []api.DriftEntry{{TaskName: route.TaskName, Action: reconcileActionPostEvManualRestart}}
		applied, err := applyReconcileDriftWithContextAndObserver(ctx, deps, drift, nil, nil, false, mcpFrontRouteObservation{}, nil)
		returned <- result{applied, err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("ordinary reconcile did not post Route event")
	}
	select {
	case got := <-returned:
		if got.applied != 1 || got.err != nil {
			t.Fatalf("posted event was not counted: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("ordinary reconcile waited for a controller receipt")
	}
}

func TestR65HoldCommitDoesNotWaitForContendedEventSink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path := filepath.Join(apitest.HardenedTempDir(t), api.SupervisorEventLogFileLeaf)
	sink, err := api.OpenSupervisorEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	gate := flock.New(path + ".lock")
	ok, err := gate.TryLock()
	if !ok || err != nil {
		t.Fatalf("contend event sink: locked=%t err=%v", ok, err)
	}

	intake := &mcpFrontRouteIntake{}
	loop := api.NewEventLoop(16)
	ctrl := &supervisorController{
		ctx: ctx, eventLoop: loop, events: sink, routeIntake: intake,
		intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
	}
	sibling := api.SupervisorDaemon{TaskName: "\\mcp-local-hub-r65-sibling", Port: 13356}
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{sibling}})
	loop.RegisterHandler(ctrl.handleLoopEvent)
	stopped := make(chan struct{})
	go func() { defer close(stopped); loop.Run(ctx) }()
	defer func() {
		if err := gate.Unlock(); err != nil {
			t.Errorf("release event sink: %v", err)
		}
		cancel()
		<-stopped
	}()

	sibling.Port++
	observed := mcpFrontRouteObservation{status: mcpFrontRouteIntakeLinkedPending, parent: "test-owned-parent"}
	if err := loop.PostCtx(ctx, ctrl.reapScanEvent(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{sibling}}, nil, observed)); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.waitForControllerBarrier(ctx); err != nil {
		t.Fatalf("contended event sink blocked FIFO completion: %v", err)
	}
	accepted, found := ctrl.intentCache.LookupCanonical(sibling.TaskName)
	if !intake.routeHeld() || !found || accepted.Port != sibling.Port {
		t.Fatalf("hold or sibling intake did not complete: held=%t sibling=%+v", intake.routeHeld(), accepted)
	}
}

func TestR65RejectedReconcileScanDoesNotPostRouteDrift(t *testing.T) {
	logPath := filepath.Join(apitest.HardenedTempDir(t), api.SupervisorEventLogFileLeaf)
	events, err := api.OpenSupervisorEventLog(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	const capacity = 16
	loop := api.NewEventLoop(capacity)
	for range capacity {
		loop.Post(api.LoopEvent{})
	}
	ctrl := &supervisorController{
		ctx: ctx, eventLoop: loop, events: events, routeIntake: &mcpFrontRouteIntake{},
		intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
	}
	deps := ipcDispatchDeps{routeIntake: ctrl.routeIntake, controllerProvider: func() *supervisorController { return ctrl }}
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	sibling := api.SupervisorDaemon{TaskName: "\\mcp-local-hub-r65-sibling", Port: 13356}
	drift := []api.DriftEntry{
		{TaskName: route.TaskName, Action: reconcileActionPostEvManualRestart},
		{TaskName: sibling.TaskName, Action: api.ReconcileActionPostEvIntentUpdate},
	}
	var posted []string
	finished := make(chan int, 1)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		count, _ := applyReconcileDriftWithContextAndObserver(nil, deps, drift,
			&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{route, sibling}}, nil, false, mcpFrontRouteObservation{},
			func(ev api.LoopEvent) error {
				posted = append(posted, ev.TaskName)
				return nil
			})
		finished <- count
	}()

	// Keep the queue full until the existing failure diagnostic proves the
	// scan was rejected. Starting the loop earlier changes the case.
	drainCtx, drain := context.WithCancel(context.Background())
	running := make(chan struct{})
	started := false
	start := func() {
		if !started {
			started = true
			go func() { defer close(running); loop.Run(drainCtx) }()
		}
	}
	defer func() {
		start()
		<-workerDone
		drain()
		<-running
	}()
	awaitStopSettlementPredicate(t, "full-queue scan refusal", func() bool {
		raw, _ := os.ReadFile(logPath)
		return strings.Contains(string(raw), "reconcile-apply-cache-barrier-enqueue-timeout")
	})
	start()
	select {
	case count := <-finished:
		if count != 1 || len(posted) != 1 || posted[0] != sibling.TaskName {
			t.Fatalf("rejected scan posted dependent Route drift: count=%d posted=%v", count, posted)
		}
		if drift[0].Action != api.ReconcileActionNeedsManualReview {
			t.Fatalf("rejected Route action was not shown for review: %+v", drift[0])
		}
	case <-time.After(time.Second):
		t.Fatal("sibling drift did not post")
	}
}

func TestR65AcceptedDelayedReconcileScanKeepsRouteDrift(t *testing.T) {
	barrierCtx, cancelBarrier := context.WithCancel(context.Background())
	defer cancelBarrier()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	loop := api.NewEventLoop(16)
	ctrl := &supervisorController{
		ctx: barrierCtx, eventLoop: loop, routeIntake: &mcpFrontRouteIntake{},
		intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
	}
	deps := ipcDispatchDeps{routeIntake: ctrl.routeIntake, controllerProvider: func() *supervisorController { return ctrl }}
	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	next := route
	next.Port++
	ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{route}})
	entered, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	delivery := make(chan int, 1)
	loop.RegisterHandler(func(ev api.LoopEvent) {
		if ev.Kind == evReapScan {
			close(entered)
			<-release
			ctrl.handleLoopEvent(ev)
		} else if ev.TaskName == route.TaskName {
			current, found := ctrl.intentCache.LookupCanonical(route.TaskName)
			if !found {
				delivery <- 0
				return
			}
			delivery <- current.Port
		}
	})
	go func() { defer close(stopped); loop.Run(ctx) }()
	released := false
	defer func() {
		if !released {
			close(release)
		}
		cancel()
		<-stopped
	}()
	drift := []api.DriftEntry{{TaskName: route.TaskName, Action: reconcileActionPostEvManualRestart}}
	finished := make(chan int, 1)
	go func() {
		count, _ := applyReconcileDriftWithContextAndObserver(nil, deps, drift,
			&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{next}}, nil, false, mcpFrontRouteObservation{}, nil)
		finished <- count
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("scan was not accepted")
	}
	cancelBarrier()
	select {
	case count := <-finished:
		if count != 1 || drift[0].Action != reconcileActionPostEvManualRestart {
			t.Fatalf("accepted scan lost its queued Route drift: applied=%d drift=%+v", count, drift)
		}
	case <-ctx.Done():
		t.Fatal("accepted delayed scan added another blocking wait")
	}
	close(release)
	released = true
	select {
	case port := <-delivery:
		if port != next.Port {
			t.Fatalf("Route drift overtook its scan: port=%d expected=%d", port, next.Port)
		}
	case <-ctx.Done():
		t.Fatal("Route drift did not arrive after the accepted scan")
	}
}
