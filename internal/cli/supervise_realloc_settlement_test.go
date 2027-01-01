package cli

import (
	"context"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestLSPReallocHeldWorkerSuccess(t *testing.T) {
	runLSPReallocHeldWorkerLifecycleTest(t, false)
}

func TestLSPReallocHeldWorkerCanceledQueued(t *testing.T) {
	runLSPReallocHeldWorkerLifecycleTest(t, true)
}

func runLSPReallocHeldWorkerLifecycleTest(t *testing.T, cancelQueued bool) {
	t.Helper()
	const newPort = 9460

	c, req, task := heldWorkerTestFixture(t)
	workerCtx, cancelWorker := context.WithCancel(t.Context())
	loopCtx, cancelLoop := context.WithCancel(t.Context())
	stop := func() {
		cancelWorker()
		cancelLoop()
	}
	defer stop()
	c.ctx = workerCtx
	c.events = nil

	readDaemon := func() api.SupervisorDaemon {
		t.Helper()
		d := c.intentCache.CurrentIntent().FindSupervisorDaemonByTaskName(task)
		if d == nil {
			t.Fatal("missing daemon")
		}
		return *d
	}
	oldPort, ok := api.EffectiveDaemonPort(readDaemon())
	if !ok {
		t.Fatal("no fixture port")
	}
	if oldPort == newPort {
		t.Fatalf("fixture already uses port %d", newPort)
	}

	registry := api.NewRegistry(filepath.Join(t.TempDir(), "workspaces.yaml"))
	key := api.LSPRegistrationKey{WorkspaceKey: "test", Language: "go"}
	lease, acquired, err := registry.TryLSPRegistrationLease(key)
	if lease != nil {
		t.Cleanup(func() {
			if e := lease.Release(); e != nil {
				t.Error(e)
			}
		})
	}
	if err != nil || !acquired || lease == nil {
		t.Fatalf("acquire initial lease: acquired=%t, err=%v", acquired, err)
	}
	c.reallocHeldFn = func(api.SupervisorDaemon, func() bool) (int, *api.LSPRegistrationLease, error) {
		return newPort, lease, nil
	}

	checkLease := func(stage string, wantFree bool) {
		t.Helper()
		probe, free, err := registry.TryLSPRegistrationLease(key)
		if free && probe != nil {
			if e := probe.Release(); e != nil {
				t.Error(e)
			}
		}
		if err != nil || free != wantFree || (free && probe == nil) {
			t.Errorf("%s: lease available=%t, want %t; err=%v", stage, free, wantFree, err)
		}
	}

	arrived := make(chan struct{})
	resume := make(chan struct{})
	consumed := make(chan struct{})
	c.eventLoop.RegisterHandler(func(event api.LoopEvent) {
		ev := event
		if ev.Kind != evReallocApplied {
			return
		}
		close(arrived)
		select {
		case <-resume:
		case <-loopCtx.Done():
			return
		}
		c.consumeHeldLSPRealloc(ev)
		if !cancelQueued {
			c.consumeHeldLSPRealloc(ev)
		}
		close(consumed)
	})

	loopDone := startHeldWorkerTestGoroutine(t, stop, "event loop", func() {
		c.eventLoop.Run(loopCtx)
	})

	workerDone := startHeldWorkerTestGoroutine(t, stop, "reallocation worker", func() {
		c.handleReallocReq(workerCtx, req)
	})

	waitHeldWorkerTestSignal(t, arrived, "reallocation event arrival")
	checkLease("before consumption", false)
	if cancelQueued {
		cancelWorker()
		waitHeldWorkerTestSignal(t, workerDone, "canceled worker exit before consumption")
		checkLease("after worker cancellation, before consumption", true)
	}
	close(resume)
	waitHeldWorkerTestSignal(t, consumed, "reallocation event consumption")
	waitHeldWorkerTestSignal(t, workerDone, "reallocation worker exit")
	cancelLoop()
	waitHeldWorkerTestSignal(t, loopDone, "event loop exit")

	wantCount, wantPort := 1, newPort
	if cancelQueued {
		wantCount, wantPort = 0, oldPort
		if got := req.ticket.committedPort.Load(); got != newPort {
			t.Errorf("durable port %d, want %d", got, newPort)
		}
		if got, ok := c.reallocPending.Load(task); !ok || got != req.ticket {
			t.Errorf("pending ticket = (%v, %t), want (%v, true)", got, ok, req.ticket)
		}
	} else if got, ok := c.reallocInFlight.Load(task); ok {
		t.Errorf("in-flight marker remains after application: %v", got)
	}
	if got := reallocCount(c, task); int(got) != wantCount {
		t.Errorf("reallocation count = %d, want %d", got, wantCount)
	}
	checkLease("after consumption", true)
	d := readDaemon()
	port, ok := api.EffectiveDaemonPort(d)
	if !ok || d.LSPRegistrationID != req.d.LSPRegistrationID || port != wantPort {
		t.Errorf("cached port %d want %d, registration match %t", port, wantPort, d.LSPRegistrationID == req.d.LSPRegistrationID)
	}
}

func TestRefreshPendingLSPHoldsLeaseUntilConsumption(t *testing.T) {
	const newPort = 9460

	c, req, task := heldWorkerTestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), heldWorkerTestTimeout)
	defer cancel()
	c.ctx = ctx

	oldPort, ok := api.EffectiveDaemonPort(req.d)
	if !ok || oldPort == newPort {
		t.Fatalf("fixture needs a valid port distinct from %d", newPort)
	}
	c.intentCache.Refresh(&api.SupervisorIntentFile{
		IntentGeneration: 2,
		Daemons:          []api.SupervisorDaemon{req.d},
	})
	d := req.d
	d.Args = append([]string(nil), d.Args...)
	moved, ok := api.MovedLSPReallocationDescriptor(d, newPort)
	if !ok {
		t.Fatal("could not create moved descriptor")
	}
	fresh := &api.SupervisorIntentFile{
		IntentGeneration: 2,
		Daemons:          []api.SupervisorDaemon{moved},
	}
	req.ticket.committedPort.Store(newPort)
	c.reallocPending.Store(task, req.ticket)
	c.reallocInFlight.Delete(task)

	registry := api.NewRegistry(filepath.Join(t.TempDir(), "workspaces.yaml"))
	key := api.LSPRegistrationKey{WorkspaceKey: "test", Language: "go"}
	otherKey := api.LSPRegistrationKey{WorkspaceKey: "other", Language: "go"}
	lease, acquired, err := registry.TryLSPRegistrationLease(key)
	if lease != nil {
		t.Cleanup(func() {
			if err := lease.Release(); err != nil {
				t.Errorf("release refresh lease: %v", err)
			}
		})
	}
	if err != nil || !acquired || lease == nil {
		t.Fatalf("acquire refresh lease: present=%t, acquired=%t, err=%v", lease != nil, acquired, err)
	}
	c.reallocReadCurrent = func(api.SupervisorDaemon) (*api.SupervisorIntentFile, *api.LSPRegistrationLease, error) {
		return fresh, lease, nil
	}

	checkLease := func(stage string, key api.LSPRegistrationKey, wantFree bool) {
		t.Helper()
		probe, acquired, err := registry.TryLSPRegistrationLease(key)
		if probe != nil {
			if releaseErr := probe.Release(); releaseErr != nil {
				t.Errorf("%s: release probe: %v", stage, releaseErr)
			}
		}
		if err != nil || acquired != wantFree || (probe != nil) != wantFree {
			t.Errorf("%s: lease present=%t, acquired=%t, err=%v; want available=%t", stage, probe != nil, acquired, err, wantFree)
		}
	}

	arrived := make(chan struct{})
	resume := make(chan struct{})
	consumed := make(chan struct{})
	c.eventLoop.RegisterHandler(func(ev api.LoopEvent) {
		if ev.Kind != evLSPRefresh {
			return
		}
		close(arrived)
		select {
		case <-resume:
			c.consumeLSPRefresh(ev)
			close(consumed)
		case <-ctx.Done():
		}
	})
	loopDone := startHeldWorkerTestGoroutine(t, cancel, "event loop", func() {
		c.eventLoop.Run(ctx)
	})
	refreshDone := startHeldWorkerTestGoroutine(t, cancel, "pending refresh", func() {
		c.refreshPendingLSP(ctx)
	})

	waitHeldWorkerTestSignal(t, arrived, "refresh event arrival")
	if pending, ok := c.reallocPending.Load(task); !ok || pending != req.ticket {
		t.Error("pending ticket changed before refresh consumption")
	}
	checkLease("same tuple before consumption", key, false)
	checkLease("other tuple before consumption", otherKey, true)

	close(resume)
	waitHeldWorkerTestSignal(t, consumed, "refresh event consumption")
	waitHeldWorkerTestSignal(t, refreshDone, "refresh settlement")
	cancel()
	waitHeldWorkerTestSignal(t, loopDone, "event loop exit")

	if _, ok := c.reallocPending.Load(task); ok {
		t.Error("pending ticket remains after refresh settlement")
	}
	checkLease("same tuple after settlement", key, true)
	cached := c.intentCache.CurrentIntent().FindSupervisorDaemonByTaskName(task)
	if cached == nil {
		t.Fatal("refreshed daemon missing from cache")
	}
	if port, ok := api.EffectiveDaemonPort(*cached); !ok || port != newPort {
		t.Errorf("cached port = %d (valid=%t), want %d", port, ok, newPort)
	}
}
