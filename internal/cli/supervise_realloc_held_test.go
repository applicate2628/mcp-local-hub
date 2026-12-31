package cli

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

const heldWorkerTestTimeout = 5 * time.Second

func heldWorkerTestFixture(t *testing.T) (*supervisorController, reallocReq, string) {
	t.Helper()

	c := &supervisorController{
		intentCache:   newIntentCache(),
		tracker:       NewDaemonRuntimeTracker(),
		daemonIntent:  newDaemonIntentCache(),
		eventLoop:     api.NewEventLoop(8),
		failureWindow: respawnFailureWindow,
		ctx:           t.Context(),
	}
	d := lspWorkspaceProxyDescriptor()
	d.LSPRegistrationID = "one"
	task := canonicalSupervisorTaskName(d.TaskName)
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{d}})
	c.smStates.Store(task, api.StBackoffWaiting)
	c.nextRespawnArmGen(task)
	ticket := c.newReallocTicket(d)
	c.reallocInFlight.Store(task, ticket)
	return c, reallocReq{d: d, ticket: ticket, attempt: 1}, task
}

func startHeldWorkerTestGoroutine(t *testing.T, cancel context.CancelFunc, name string, run func()) <-chan struct{} {
	t.Helper()

	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(heldWorkerTestTimeout):
			t.Errorf("%s did not stop after cancellation", name)
		}
	})
	go func() {
		defer close(done)
		run()
	}()
	return done
}

func waitHeldWorkerTestSignal(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(heldWorkerTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestLSPReallocHeldWorkerReleasesStaleTransfer(t *testing.T) {
	c, req, task := heldWorkerTestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), heldWorkerTestTimeout)
	defer cancel()

	before := reallocCount(c, task)
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	key := api.LSPRegistrationKey{WorkspaceKey: "test", Language: "go"}
	tryLease := func() (*api.LSPRegistrationLease, bool, error) {
		lease, ok, err := api.NewRegistry(path).TryLSPRegistrationLease(key)
		if lease != nil {
			t.Cleanup(func() {
				if err := lease.Release(); err != nil {
					t.Errorf("release lease during cleanup: %v", err)
				}
			})
		}
		return lease, ok, err
	}

	held, ok, err := tryLease()
	if err != nil || !ok || held == nil {
		t.Fatalf("acquire original lease: lease present=%t, acquired=%t, err=%v", held != nil, ok, err)
	}
	c.reallocHeldFn = func(d api.SupervisorDaemon, current func() bool) (int, *api.LSPRegistrationLease, error) {
		if d.LSPRegistrationID != req.d.LSPRegistrationID || !current() {
			t.Error("held reallocation did not start with the current ticket")
			return 0, nil, errors.New("unexpected held reallocation ticket")
		}
		return 9460, held, nil
	}

	arrived := make(chan struct{})
	resume := make(chan struct{})
	consumed := make(chan struct{})
	var once sync.Once
	c.eventLoop.RegisterHandler(func(ev api.LoopEvent) {
		once.Do(func() {
			close(arrived)
			select {
			case <-resume:
				c.consumeHeldLSPRealloc(ev)
				close(consumed)
			case <-ctx.Done():
			}
		})
	})
	loopDone := startHeldWorkerTestGoroutine(t, cancel, "event loop", func() {
		c.eventLoop.Run(ctx)
	})
	workerDone := startHeldWorkerTestGoroutine(t, cancel, "reallocation worker", func() {
		c.handleReallocReq(ctx, req)
	})

	waitHeldWorkerTestSignal(t, arrived, "held transfer delivery")
	select {
	case <-workerDone:
		t.Fatal("worker returned before completion")
	default:
	}
	if probe, ok, err := tryLease(); err != nil || ok || probe != nil {
		t.Fatalf("lease before consumption: lease present=%t, acquired=%t, err=%v; want busy", probe != nil, ok, err)
	}

	successor := req.d
	successor.LSPRegistrationID = "two"
	successor.Port = 9459
	c.intentCache.Refresh(&api.SupervisorIntentFile{Daemons: []api.SupervisorDaemon{successor}})

	close(resume)

	waitHeldWorkerTestSignal(t, consumed, "stale transfer consumption")
	waitHeldWorkerTestSignal(t, workerDone, "worker settlement")
	cancel()
	waitHeldWorkerTestSignal(t, loopDone, "event loop exit")

	if got := reallocCount(c, task); got != before {
		t.Errorf("stale delivery changed reallocation count: got %v, want %v", got, before)
	}
	if pending, ok := c.reallocPending.Load(task); !ok || pending != req.ticket {
		t.Error("stale delivery failed to request reconciliation")
	}
	intent := c.intentCache.CurrentIntent()
	if intent == nil || len(intent.Daemons) != 1 {
		t.Error("stale delivery removed the successor descriptor")
	} else if got := intent.Daemons[0]; got.LSPRegistrationID != successor.LSPRegistrationID || got.Port != successor.Port {
		t.Errorf("successor after stale delivery: registration=%q, port=%v; want registration=%q, port=%v",
			got.LSPRegistrationID, got.Port, successor.LSPRegistrationID, successor.Port)
	}
	if probe, ok, err := tryLease(); err != nil || !ok || probe == nil {
		t.Fatalf("lease after consumption: lease present=%t, acquired=%t, err=%v; want acquired", probe != nil, ok, err)
	}
}

func TestLSPReallocHeldWorkerBusyDoesNotLeakBudgetOrMarkers(t *testing.T) {
	c, req, task := heldWorkerTestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), heldWorkerTestTimeout)
	defer cancel()

	before := reallocCount(c, task)
	var called, wasCurrent bool
	c.reallocHeldFn = func(_ api.SupervisorDaemon, current func() bool) (int, *api.LSPRegistrationLease, error) {
		called, wasCurrent = true, current()
		return 0, nil, api.ErrLSPRegistrationBusy
	}
	done := startHeldWorkerTestGoroutine(t, cancel, "busy reallocation worker", func() {
		c.handleReallocReq(ctx, req)
	})
	waitHeldWorkerTestSignal(t, done, "busy worker exit")

	if !called || !wasCurrent {
		t.Fatal("busy hook was not called with a current ticket")
	}
	if got := reallocCount(c, task); got != before {
		t.Errorf("busy reallocation changed budget: got %v, want %v", got, before)
	}
	if _, ok := c.reallocPending.Load(task); ok {
		t.Error("busy reallocation left a pending marker")
	}
	if _, ok := c.reallocInFlight.Load(task); ok {
		t.Error("busy reallocation left an in-flight ticket")
	}
}
