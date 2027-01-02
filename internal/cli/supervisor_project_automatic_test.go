package cli

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestSupervisorAutomaticProjectReadyOnlyAndFixedPortControl(t *testing.T) {
	d, row := projectAcquireTestBinding(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loop := api.NewEventLoop(16)
	intent := &api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}}
	var launches atomic.Int32
	c := &supervisorController{
		ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
		reapIntentReader: func() (*api.SupervisorIntentFile, error) { return intent, nil },
		portOwnerFn:      func(int) (int, bool, error) { return 50001, true, nil },
		targetLivenessProbe: func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
			return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
		},
		spawn: func(api.SupervisorDaemon) error {
			launches.Add(1)
			return errors.New("unexpected launch")
		},
	}
	c.intentCache.Refresh(intent)
	loop.RegisterHandler(c.handleLoopEvent)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		loop.Run(ctx)
	}()
	defer func() {
		cancel()
		<-loopDone
		c.projectDemandWorkers.join()
	}()
	peer := projectDemandPeer{original: &daemonCreatorOperation{}, generation: 1, pid: 101}
	project := api.ProjectDemandEnrollment{Directory: row.WorkspacePath, Selector: row.ProjectSelector, Language: row.Language}
	var revoked atomic.Bool
	trustErr := errors.New("test locator's trust was revoked")
	lookup := func(_ context.Context, in api.ProjectDemandEnrollment) (api.WorkspaceEntry, error) {
		if in != project {
			return api.WorkspaceEntry{}, errors.New("different locator")
		}
		if revoked.Load() {
			return api.WorkspaceEntry{}, trustErr
		}
		return row, nil
	}
	currentRoute := func() error { return nil }
	open := api.AutomaticProjectRequest{Project: project}
	acquire := func(req api.AutomaticProjectRequest) (api.AutomaticProjectTarget, func(context.Context) error, error) {
		return c.acquireReadyAutomaticProject(ctx, req, peer, currentRoute, lookup)
	}
	expectRefusal := func(req api.AutomaticProjectRequest, expected error) {
		t.Helper()
		prior := c.projectDemand.current(d.TaskName)
		target, release, err := acquire(req)
		if err == nil || (expected != nil && !errors.Is(err, expected)) || release != nil || target != (api.AutomaticProjectTarget{}) ||
			launches.Load() != 0 || c.projectDemand.current(d.TaskName) != prior {
			t.Fatalf("unexpected acquisition outcome: target=%+v release=%t err=%v launches=%d", target, release != nil, err, launches.Load())
		}
	}
	expectRefusal(open, nil) // A saved descriptor alone is cold.
	key, _ := projectDemandKeyFor(&d)
	seed, activation, err := c.projectDemand.acquireWithRoute(ctx, key, projectDemandOperation, currentRoute)
	if err != nil || activation == nil {
		t.Fatalf("prepare generation: %v", err)
	}
	expectRefusal(open, nil) // A starting generation is not a prepared runtime.
	c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
	child := terminationExpectedTupleForTask(c.tracker, d.TaskName)
	c.projectDemand.recordLaunch(&d, child)
	c.smStates.Store(key.taskName, api.StRunning)
	activation.complete(nil, false)
	defer func() {
		c.tracker.MarkExited(d.TaskName)
		loop.Post(boundProjectTestExit(evOwnedChildWaitExit, child))
		if err := c.waitForControllerBarrier(ctx); err != nil {
			t.Error(err)
		}
		if drain := seed.release(); drain != nil {
			t.Error("exact fixture exit did not settle before final release")
		}
	}()
	c.portOwnerFn = func(int) (int, bool, error) {
		revoked.Store(true)
		return 50001, true, nil
	}
	expectRefusal(open, trustErr) // The post-FIFO lookup must see revocation.
	c.projectDemand.mu.Lock()
	leaked := len(seed.generation.consumers)
	c.projectDemand.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("failed automatic acquisition leaked %d consumer claims", leaked)
	}
	revoked.Store(false)
	c.portOwnerFn = func(int) (int, bool, error) { return 50001, true, nil }
	target, consumer, err := acquire(open)
	if err != nil || consumer == nil || target.RegistrationID != row.LSPRegistrationID || target.Port != row.Port || target.ConsumerRef == "" {
		t.Fatalf("automatic consumer got target=%+v release=%t err=%v", target, consumer != nil, err)
	}
	defer func() { _ = consumer(ctx) }()
	badJoin := target
	badJoin.ConsumerRef = ""
	expectRefusal(api.AutomaticProjectRequest{Project: project, Join: &badJoin}, nil)
	joined, operation, err := acquire(api.AutomaticProjectRequest{Project: project, Join: &target})
	if err != nil || operation == nil || joined != (api.AutomaticProjectTarget{}) {
		t.Fatalf("automatic operation got target=%+v release=%t err=%v", joined, operation != nil, err)
	}
	defer func() { _ = operation(ctx) }()
	boundLookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
	if release, err := c.acquireBoundProjectWithResolver(ctx, row.LSPRegistrationID, row.Port+1, projectDemandOperation, currentRoute, projectAcquireTestGuard, boundLookup, nil, false); err == nil || release != nil {
		t.Fatalf("explicit fixed-port control accepted a different port: %v", err)
	}
	if launches.Load() != 0 {
		t.Fatalf("ready-only or wrong fixed-port acquisition launched %d processes", launches.Load())
	}
}
