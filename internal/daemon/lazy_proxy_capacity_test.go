package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

type capacityLifecycle struct {
	fakeLifecycle
	retained   atomic.Bool
	allowStop  atomic.Bool
	stopErr    error
	beforeStop func()
}

func (f *capacityLifecycle) Materialize(ctx context.Context) (MCPEndpoint, error) {
	endpoint, err := f.fakeLifecycle.Materialize(ctx)
	if err == nil {
		f.retained.Store(true)
	}
	return endpoint, err
}

func (f *capacityLifecycle) Stop() error {
	f.stopCount.Add(1)
	if f.beforeStop != nil {
		f.beforeStop()
	}
	if !f.allowStop.Load() {
		return f.stopErr
	}
	f.retained.Store(false)
	return nil
}

func (f *capacityLifecycle) BackendUnsettled() bool { return f.retained.Load() }

type capacityAbandonedLifecycle struct {
	fakeLifecycle
	entered chan struct{}
	resume  <-chan struct{}
}

func (f *capacityAbandonedLifecycle) Materialize(context.Context) (MCPEndpoint, error) {
	f.materializeCount.Add(1)
	close(f.entered)
	<-f.resume
	return nil, errors.New("controlled materialization ended without creating a backend")
}

func (f *capacityAbandonedLifecycle) BackendUnsettled() bool { return false }

func capacityOrdinaryProxies(t *testing.T, first, second BackendLifecycle) (string, [2]api.WorkspaceEntry, [2]*LazyProxy) {
	t.Helper()
	root := apitest.HardenedTempDir(t)
	path := filepath.Join(root, "workspaces.yaml")
	registry := api.NewRegistry(path)
	unlock, err := registry.Lock()
	if err != nil {
		t.Fatal(err)
	}
	var rows [2]api.WorkspaceEntry
	func() {
		defer func() {
			if err := unlock(); err != nil {
				t.Error(err)
			}
		}()
		for i, label := range []string{"first", "second"} {
			workspace := filepath.Join(root, label)
			if err := os.Mkdir(workspace, 0o700); err != nil {
				t.Fatal(err)
			}
			canonical, err := api.CanonicalWorkspacePath(workspace)
			if err != nil {
				t.Fatal(err)
			}
			key := api.WorkspaceKey(canonical)
			rows[i] = api.WorkspaceEntry{
				WorkspaceKey: key, WorkspacePath: canonical, Language: "go", Backend: "gopls-mcp",
				TaskName: api.LSPTaskNameForWorkspaceLanguage(key, "go"), Port: 41001 + i,
				Lifecycle: api.LifecycleConfigured, LSPRegistrationID: "capacity-" + label,
			}
			registry.Put(rows[i])
		}
		if err := registry.Save(); err != nil {
			t.Fatal(err)
		}
	}()
	var proxies [2]*LazyProxy
	for i, backend := range []BackendLifecycle{first, second} {
		row := rows[i]
		proxies[i] = NewLazyProxy(LazyProxyConfig{
			WorkspaceKey: row.WorkspaceKey, WorkspacePath: row.WorkspacePath, Language: row.Language, BackendKind: row.Backend,
			Port: row.Port, RegistryPath: path, LSPRegistrationID: row.LSPRegistrationID, Lifecycle: backend,
			MaterializedHardCap: 1, ColdStartConcurrency: -1, ColdStartMaxProbation: -1,
		})
		stopProxyOnCleanup(t, proxies[i])
	}
	return path, rows, proxies
}

func TestLazyProxyUnsettledStopKeepsCapacityCharged(t *testing.T) {
	first := &capacityLifecycle{
		fakeLifecycle: fakeLifecycle{kind: "gopls-mcp"},
		stopErr:       errors.New("fixture could not prove original backend stopped"),
	}
	defer first.allowStop.Store(true)
	second := &fakeLifecycle{kind: "gopls-mcp"}
	registryPath, rows, proxies := capacityOrdinaryProxies(t, first, second)
	originalPortLive := materializedSlotPortLiveFn
	materializedSlotPortLiveFn = func(port int) bool {
		return port == rows[0].Port && first.retained.Load()
	}
	t.Cleanup(func() { materializedSlotPortLiveFn = originalPortLive })

	firstHandler := proxies[0].Handler()
	if response := postRPC(t, firstHandler, "tools/call", 1); parseRPC(t, response.Body.Bytes())["error"] != nil || first.materializeCount.Load() != 1 {
		t.Fatal("first proxy did not acquire and use the only backend slot")
	}
	first.sendRequestErr = errors.New("fixture backend response was lost")
	if response := postRPC(t, firstHandler, "tools/call", 2); parseRPC(t, response.Body.Bytes())["error"] == nil ||
		first.stopCount.Load() != 1 || !first.retained.Load() {
		t.Fatal("the first backend was not retained after its failed stop")
	}
	registry := api.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	failed, found := registry.Get(rows[0].WorkspaceKey, rows[0].Language)
	if !found || failed.Lifecycle != api.LifecycleFailed || !strings.Contains(failed.LastError, first.sendRequestErr.Error()) ||
		!strings.Contains(failed.LastError, first.stopErr.Error()) {
		t.Fatal("ordinary registry did not retain the original failure and stop diagnostics")
	}
	response := postRPC(t, proxies[1].Handler(), "tools/call", 3)
	if second.materializeCount.Load() != 0 || !strings.Contains(response.Body.String(), "materialized LSP backend cap reached") {
		t.Fatalf("unsettled backend released capacity: competing materializations=%d", second.materializeCount.Load())
	}
}

func TestLazyProxyPostSaveRefusalReleasesCapacity(t *testing.T) {
	first := &fakeLifecycle{kind: "gopls-mcp"}
	competing := &fakeLifecycle{kind: "gopls-mcp"}
	registryPath, rows, proxies := capacityOrdinaryProxies(t, first, competing)
	refused := proxies[0]
	originalPortLive := materializedSlotPortLiveFn
	materializedSlotPortLiveFn = func(port int) bool { return port == rows[0].Port }
	t.Cleanup(func() { materializedSlotPortLiveFn = originalPortLive })

	refused.reserveRuntimeSlotFn = func(ctx context.Context) (api.LSPRuntimeWriter, bool, error) {
		writer, applied, err := saveCapacityFixtureStarting(ctx, refused)
		if err != nil {
			return writer, applied, err
		}
		return writer, applied, context.DeadlineExceeded
	}
	endpoint, _, err := refused.ensureMaterialized(context.Background())
	if endpoint != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("post-save timeout did not refuse materialization: err=%v", err)
	}
	if first.materializeCount.Load() != 0 {
		t.Fatal("the refused proxy entered materialization")
	}
	settled := readCapacityRuntimeRow(t, registryPath, rows[0])
	if settled.Lifecycle != api.LifecycleConfigured || settled.LSPRuntimeEpoch != "" || settled.LSPUnsettledCharge != "" {
		t.Fatal("the refused proxy kept its capacity charge after proving no backend started")
	}
	response := postRPC(t, proxies[1].Handler(), "tools/call", 1)
	if parseRPC(t, response.Body.Bytes())["error"] != nil || competing.materializeCount.Load() != 1 {
		t.Fatal("competing proxy could not reuse the released capacity")
	}
}

func TestLazyProxyUncertainReservationSettlesOnlyItsEpoch(t *testing.T) {
	for _, tc := range []struct {
		name                string
		readbackUnavailable bool
		newOwner            bool
	}{
		{name: "first refusal reconciles readable charge"},
		{name: "stop reconciles after readback recovers", readbackUnavailable: true},
		{name: "stop preserves a newer owner", readbackUnavailable: true, newOwner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := &fakeLifecycle{kind: "gopls-mcp"}
			competing := &fakeLifecycle{kind: "gopls-mcp"}
			registryPath, rows, proxies := capacityOrdinaryProxies(t, first, competing)
			refused := proxies[0]
			uncertain := errors.New("fixture reservation acknowledgement was lost")
			type savedReservation struct {
				writer   api.LSPRuntimeWriter
				registry []byte
			}
			saved := make(chan savedReservation, 1)
			refused.reserveRuntimeSlotFn = func(ctx context.Context) (api.LSPRuntimeWriter, bool, error) {
				writer, applied, err := saveCapacityFixtureStarting(ctx, refused)
				if err != nil {
					return writer, applied, err
				}
				candidate := savedReservation{writer: writer}
				if tc.readbackUnavailable {
					candidate.registry, err = os.ReadFile(registryPath)
					if err != nil {
						return writer, applied, err
					}
					// The reservation reached durable storage, but its first
					// reconciliation cannot read the private registry.
					if err := os.WriteFile(registryPath, []byte("{"), 0o600); err != nil {
						return writer, applied, err
					}
				}
				saved <- candidate
				return writer, false, uncertain
			}
			endpoint, _, err := refused.ensureMaterialized(context.Background())
			var candidate savedReservation
			select {
			case candidate = <-saved:
			default:
				t.Fatalf("reservation seam did not reach the lost acknowledgement: %v", err)
			}
			if tc.readbackUnavailable {
				if err := os.WriteFile(registryPath, candidate.registry, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if endpoint != nil || !errors.Is(err, uncertain) || first.materializeCount.Load() != 0 {
				t.Fatalf("uncertain reservation did not refuse before materialization: err=%v", err)
			}
			if tc.readbackUnavailable {
				before := readCapacityRuntimeRow(t, registryPath, rows[0])
				if before.Lifecycle != api.LifecycleStarting || before.LSPRuntimeEpoch == "" {
					t.Fatal("the restored registry lacked the candidate epoch")
				}
				if tc.newOwner {
					// The fixture proves no backend entered and settles the old
					// candidate before a successor on the same registration.
					if err := candidate.writer.PutLifecycle(api.LifecycleConfigured, ""); err != nil {
						t.Fatal(err)
					}
					cfg := refused.cfg
					cfg.Lifecycle = competing
					successor := NewLazyProxy(cfg)
					stopProxyOnCleanup(t, successor)
					response := postRPC(t, successor.Handler(), "tools/call", 1)
					if parseRPC(t, response.Body.Bytes())["error"] != nil || competing.materializeCount.Load() != 1 {
						t.Fatal("same-registration successor could not materialize")
					}
					after := readCapacityRuntimeRow(t, registryPath, rows[0])
					if after.Lifecycle != api.LifecycleActive || after.LSPRuntimeEpoch == "" || after.LSPRuntimeEpoch == before.LSPRuntimeEpoch {
						t.Fatal("same-registration successor did not establish an active, distinct epoch")
					}
					before = after
				}
				stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := refused.Stop(stopCtx); err != nil {
					t.Fatalf("settle candidate after readback recovers: %v", err)
				}
				if tc.newOwner {
					after := readCapacityRuntimeRow(t, registryPath, rows[0])
					if after.LSPRuntimeEpoch != before.LSPRuntimeEpoch || after.Lifecycle != before.Lifecycle ||
						after.LSPUnsettledCharge != before.LSPUnsettledCharge || after.LastError != before.LastError {
						t.Fatal("retired candidate changed the successor's persisted state")
					}
					return
				}
			}
			settled := readCapacityRuntimeRow(t, registryPath, rows[0])
			if settled.Lifecycle != api.LifecycleConfigured || settled.LSPRuntimeEpoch != "" || settled.LSPUnsettledCharge != "" {
				t.Fatal("pre-creation reservation left a capacity charge after reconciliation")
			}
			response := postRPC(t, proxies[1].Handler(), "tools/call", 2)
			if parseRPC(t, response.Body.Bytes())["error"] != nil || competing.materializeCount.Load() != 1 {
				t.Fatal("competing proxy could not reuse reconciled capacity")
			}
		})
	}
}

func saveCapacityFixtureStarting(ctx context.Context, p *LazyProxy) (api.LSPRuntimeWriter, bool, error) {
	writer, applied, err := p.runtimeWriter().ReserveMaterializedSlot(
		ctx, p.cfg.MaterializedHardCap, p.cfg.ColdStartConcurrency, nil, func(port int) bool { return port == p.cfg.Port },
	)
	if err != nil || !applied {
		return writer, applied, errors.Join(err, errors.New("fixture could not save the initial capacity charge"))
	}
	registry := api.NewRegistry(p.cfg.RegistryPath)
	if err := registry.Load(); err != nil {
		return writer, applied, err
	}
	row, found := registry.Get(p.cfg.WorkspaceKey, p.cfg.Language)
	if !found || row.Lifecycle != api.LifecycleStarting || row.LSPRuntimeEpoch == "" {
		return writer, applied, errors.New("fixture did not observe the saved Starting epoch")
	}
	return writer, applied, nil
}

func TestLazyProxyRetiringEpochCannotReleaseReplacement(t *testing.T) {
	for _, phase := range []string{"late stop", "abandoned materialization"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checkRetiringCapacityEpoch(t, phase == "late stop")
			})
		})
	}
}

func checkRetiringCapacityEpoch(t *testing.T, lateStop bool) {
	t.Helper()
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	stopping := &capacityLifecycle{
		fakeLifecycle: fakeLifecycle{kind: "gopls-mcp"},
		beforeStop: sync.OnceFunc(func() {
			close(entered)
			<-resume
		}),
	}
	defer stopping.allowStop.Store(true)
	var retiring BackendLifecycle = stopping
	if !lateStop {
		retiring = &capacityAbandonedLifecycle{
			fakeLifecycle: fakeLifecycle{kind: "gopls-mcp"}, entered: entered, resume: resume,
		}
	}
	competing := &fakeLifecycle{kind: "gopls-mcp"}
	registryPath, rows, proxies := capacityOrdinaryProxies(t, retiring, competing)
	old := proxies[0]
	originalPortLive := materializedSlotPortLiveFn
	materializedSlotPortLiveFn = func(port int) bool { return port == rows[0].Port }
	t.Cleanup(func() { materializedSlotPortLiveFn = originalPortLive })

	waitCtx, cancelWaiter := context.WithCancel(context.Background())
	defer cancelWaiter()
	waiterDone := make(chan error, 1)
	stopDone := make(chan struct{})
	if lateStop {
		if response := postRPC(t, old.Handler(), "tools/call", 1); parseRPC(t, response.Body.Bytes())["error"] != nil {
			t.Fatal("first proxy failed to materialize")
		}
		stopping.sendRequestErr = errors.New("controlled send failure")
		go func() {
			defer close(stopDone)
			postRPC(t, old.Handler(), "tools/call", 2)
		}()
	} else {
		go func() {
			_, _, err := old.ensureMaterialized(waitCtx)
			waiterDone <- err
		}()
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("retiring callback did not reach its barrier")
	}
	if !lateStop {
		cancelWaiter()
		synctest.Wait()
		select {
		case err := <-waiterDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("materialization waiter returned %v, want cancellation", err)
			}
		default:
			t.Fatal("the canceled waiter stayed inside the retired materialization")
		}
	}

	old.mu.Lock()
	var oldCharge api.LSPRuntimeWriter
	hasCharge := old.runtimeCharge != nil
	if hasCharge {
		oldCharge = *old.runtimeCharge
	}
	old.mu.Unlock()
	before := readCapacityRuntimeRow(t, registryPath, rows[0])
	if !hasCharge || before.LSPRuntimeEpoch == "" || (!lateStop && before.Lifecycle != api.LifecycleStarting) {
		t.Fatal("retiring lifecycle did not preserve its original charge before settlement")
	}
	// The controlled backend has exited (or was never created). Settle that
	// exact epoch while its Stop or Materialize completion is still paused.
	stopping.retained.Store(false)
	stopping.allowStop.Store(true)
	if err := oldCharge.PutLifecycle(api.LifecycleConfigured, ""); err != nil {
		t.Fatalf("settle retired backend epoch: %v", err)
	}

	newBackend := &fakeLifecycle{kind: "gopls-mcp"}
	replacementConfig := old.cfg
	replacementConfig.Lifecycle = newBackend
	replacement := NewLazyProxy(replacementConfig)
	stopProxyOnCleanup(t, replacement)
	if response := postRPC(t, replacement.Handler(), "tools/call", 3); parseRPC(t, response.Body.Bytes())["error"] != nil || newBackend.materializeCount.Load() != 1 {
		t.Fatal("replacement did not materialize on the same registration")
	}
	newEpoch := readCapacityRuntimeRow(t, registryPath, rows[0])
	if newEpoch.Lifecycle != api.LifecycleActive || newEpoch.LSPRuntimeEpoch == "" || newEpoch.LSPRuntimeEpoch == before.LSPRuntimeEpoch {
		t.Fatal("replacement did not establish a fresh active epoch")
	}
	unblock()
	synctest.Wait()
	if lateStop {
		select {
		case <-stopDone:
		default:
			t.Fatal("retiring stop did not return")
		}
	} else if old.gate.HasActiveFlight(old.inflightKey()) {
		t.Fatal("abandoned materialization did not settle")
	}
	after := readCapacityRuntimeRow(t, registryPath, rows[0])
	if after.Lifecycle != newEpoch.Lifecycle || after.LSPRuntimeEpoch != newEpoch.LSPRuntimeEpoch ||
		after.LSPUnsettledCharge != newEpoch.LSPUnsettledCharge || after.LastError != newEpoch.LastError {
		t.Fatal("retiring callback changed the replacement's runtime charge or diagnostics")
	}
	response := postRPC(t, proxies[1].Handler(), "tools/call", 4)
	if competing.materializeCount.Load() != 0 || !strings.Contains(response.Body.String(), "materialized LSP backend cap reached") {
		t.Fatal("retiring callback freed capacity occupied by the replacement")
	}
}

func readCapacityRuntimeRow(t *testing.T, registryPath string, want api.WorkspaceEntry) api.WorkspaceEntry {
	t.Helper()
	registry := api.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	row, found := registry.Get(want.WorkspaceKey, want.Language)
	if !found || row.LSPRegistrationID != want.LSPRegistrationID || row.Port != want.Port {
		t.Fatal("runtime row no longer has the fixture's registration and port")
	}
	return row
}
