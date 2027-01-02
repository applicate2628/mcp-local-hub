package api

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	lspCapacityOrdinary = iota
	lspCapacityAutomatic
	lspCapacityIntent
)

type lspCapacityFixture struct {
	registry   *Registry
	intentPath string
	ordinary   LSPRuntimeWriter
	automatic  LSPRuntimeWriter
	bootstrap  ProjectProxyBootstrapV1
	dispatched ProjectDemandReservation
}

func newLSPCapacityFixture(t *testing.T) lspCapacityFixture {
	t.Helper()
	h := newRegisterHarness(t)
	t.Cleanup(h.restore)
	reg := NewRegistry(h.regPath)
	intentPath := writeDemandConfirmationIntentFixture(t)
	base := t.TempDir()
	ordinaryRoot, _ := trustedDemandRegistryProject(t, base, "ordinary")
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(ordinaryRoot), ordinaryRoot, "go", "gopls-mcp", 65000)
	ordinary.LSPRegistrationID = "ordinary-runtime-fixture"
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	root, selector := trustedDemandRegistryProject(t, base, "automatic")
	dispatched, bootstrap := confirmedLSPCapacityBootstrap(t, reg, root, selector, 1)
	return lspCapacityFixture{
		registry:   reg,
		intentPath: intentPath,
		ordinary: NewLSPRuntimeWriter(h.regPath, LSPRuntimeRegistration{
			WorkspaceKey: ordinary.WorkspaceKey, Language: ordinary.Language,
			RegistrationID: ordinary.LSPRegistrationID, Port: ordinary.Port,
		}),
		automatic:  NewProjectProxyRuntimeWriter(bootstrap),
		bootstrap:  bootstrap,
		dispatched: dispatched,
	}
}

func confirmedLSPCapacityBootstrap(t *testing.T, reg *Registry, root, selector string, creatorID uint64) (ProjectDemandReservation, ProjectProxyBootstrapV1) {
	t.Helper()
	launch := demandRegistryFixtureLaunch(creatorID)
	dispatched, bootstrap := proxyBootstrapFixture(t, reg, root, selector, launch)
	confirmed, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, creatorID, func() error { return nil })
	if err != nil || !confirmed.Confirmed() || !confirmed.SameAttempt(dispatched) {
		t.Fatalf("fixture could not confirm its original proxy attempt: %v", err)
	}
	if err := reg.CheckProjectProxyReady(t.Context(), bootstrap); err != nil {
		t.Fatalf("confirmed fixture did not qualify for proxy readiness: %v", err)
	}
	return dispatched, bootstrap
}

func (f lspCapacityFixture) snapshot(t *testing.T) [3][]byte {
	t.Helper()
	paths := [3]string{
		lspCapacityOrdinary:  f.registry.path,
		lspCapacityAutomatic: f.registry.projectDemandRegistryPath(),
		lspCapacityIntent:    f.intentPath,
	}
	var stores [3][]byte
	for i, path := range paths {
		var err error
		stores[i], err = ReadStateFileInodeAnchoredWithAuditSink(path, nil)
		if err != nil {
			t.Fatalf("read fixture store %d: %v", i, err)
		}
	}
	return stores
}

func (f lspCapacityFixture) checkStoreMutation(t *testing.T, before [3][]byte, owner int) {
	t.Helper()
	after := f.snapshot(t)
	for i := range before {
		if changed := !bytes.Equal(before[i], after[i]); changed != (i == owner) {
			t.Errorf("fixture store %d changed=%t, want changes only in store %d (-1 means none)", i, changed, owner)
		}
	}
}

func reserveLSPCapacityFixtureSlot(t *testing.T, writer LSPRuntimeWriter, hardCap, coldLimit int, live func(int) bool) LSPRuntimeWriter {
	t.Helper()
	bound, applied, err := writer.ReserveMaterializedSlot(t.Context(), hardCap, coldLimit, nil, live)
	if err != nil || !applied || bound.epoch == "" {
		t.Fatalf("fixture did not reserve a fresh backend epoch: applied=%t err=%v", applied, err)
	}
	return bound
}

func requireLSPCapacityHardLimit(t *testing.T, writer LSPRuntimeWriter, join func() bool, live func(int) bool) {
	t.Helper()
	bound, applied, err := writer.ReserveMaterializedSlot(t.Context(), 1, 0, join, live)
	if err == nil || !strings.Contains(err.Error(), "materialized LSP backend cap reached: 1 active/starting backends, cap 1") || applied || bound.epoch != "" {
		t.Fatalf("capacity-one admission result: applied=%t err=%v", applied, err)
	}
}

func TestLSPRuntimeCapacitySharesHardAndColdLimitsAcrossOwners(t *testing.T) {
	for _, first := range []string{"ordinary first", "automatic first"} {
		t.Run(first, func(t *testing.T) {
			f := newLSPCapacityFixture(t)
			winner, contender := f.ordinary, f.automatic
			winnerStore, contenderStore := lspCapacityOrdinary, lspCapacityAutomatic
			if first == "automatic first" {
				winner, contender = contender, winner
				winnerStore, contenderStore = contenderStore, winnerStore
			}
			live := func(int) bool { return true }
			sameFlight := func() bool { return true }
			before := f.snapshot(t)
			starting := reserveLSPCapacityFixtureSlot(t, winner, 1, 1, live)
			f.checkStoreMutation(t, before, winnerStore)
			before = f.snapshot(t)
			requireLSPCapacityHardLimit(t, contender, sameFlight, live)
			if winnerStore == lspCapacityOrdinary {
				requireLSPCapacityHardLimit(t, contender, nil, nil)
			}
			if bound, applied, err := contender.ReserveMaterializedSlot(t.Context(), 2, 1, nil, live); !errors.Is(err, ErrLSPColdStartSlotsBusy) || applied || bound.epoch != "" {
				t.Fatalf("other owner escaped the cold-start limit: applied=%t err=%v", applied, err)
			}
			joined, applied, err := winner.ReserveMaterializedSlot(t.Context(), 1, 1, sameFlight, live)
			if err != nil || applied || joined.epoch != starting.epoch {
				t.Fatalf("same flight did not share its charged epoch: applied=%t err=%v", applied, err)
			}
			if active, err := starting.IsStarting(t.Context()); err != nil || !active {
				t.Fatalf("reserved owner did not read back as starting: %t, %v", active, err)
			}
			f.checkStoreMutation(t, before, -1)
			if err := joined.PutLifecycle(LifecycleActive, ""); err != nil {
				t.Fatal(err)
			}
			f.checkStoreMutation(t, before, winnerStore)
			requireLSPCapacityHardLimit(t, contender, nil, live)
			if winnerStore == lspCapacityOrdinary {
				requireLSPCapacityHardLimit(t, contender, nil, nil)
			}
			before = f.snapshot(t)
			second := reserveLSPCapacityFixtureSlot(t, contender, 2, 1, live)
			f.checkStoreMutation(t, before, contenderStore)
			if err := second.PutLifecycle(LifecycleConfigured, ""); err != nil {
				t.Fatal(err)
			}
			if err := starting.PutLifecycle(LifecycleConfigured, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type lspCapacityObservedContext struct {
	context.Context
	observed func()
}

func (c lspCapacityObservedContext) Err() error {
	c.observed()
	return c.Context.Err()
}

func (c lspCapacityObservedContext) Done() <-chan struct{} {
	c.observed()
	return c.Context.Done()
}

func TestLSPRuntimeCapacityConcurrentOwnersHaveOneWinner(t *testing.T) {
	f := newLSPCapacityFixture(t)
	root, _ := trustedDemandRegistryProject(t, t.TempDir(), "incumbent")
	incumbent := newEnsuredLSPRegistration(WorkspaceKey(root), root, "go", "gopls-mcp", 65001)
	incumbent.LSPRegistrationID = "already-materialized-fixture"
	incumbent.Lifecycle = LifecycleActive
	writeOrdinaryDemandRegistryFixture(t, f.registry, incumbent)
	before := f.snapshot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	paused, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	var workers sync.WaitGroup
	defer func() {
		unblock()
		cancel()
		workers.Wait()
	}()
	pause := sync.OnceFunc(func() {
		close(paused)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	portLive := func(port int) bool {
		if port == incumbent.Port {
			pause()
		}
		return true
	}
	type result struct {
		writer  LSPRuntimeWriter
		store   int
		applied bool
		err     error
	}
	results := make(chan result, 2)
	var entrants [2]chan struct{}
	for i, writer := range []LSPRuntimeWriter{f.ordinary, f.automatic} {
		entrants[i] = make(chan struct{})
		observed := lspCapacityObservedContext{Context: ctx, observed: sync.OnceFunc(func() { close(entrants[i]) })}
		workers.Go(func() {
			bound, applied, err := writer.ReserveMaterializedSlot(observed, 2, 0, nil, portLive)
			results <- result{bound, i, applied, err}
		})
	}
	for _, entered := range append(entrants[:], paused) {
		select {
		case <-entered:
		case got := <-results:
			t.Fatalf("an allocator returned before both had entered the shared transaction: %v", got.err)
		case <-ctx.Done():
			t.Fatal("timed out establishing concurrent registry acquisition")
		}
	}
	unlock, locked, err := NewRegistry(f.registry.path).TryLock()
	if locked {
		_ = unlock()
	}
	if err != nil || locked {
		t.Fatalf("paused capacity count did not hold the common registry lock: locked=%t err=%v", locked, err)
	}
	unblock()
	var winner result
	for range 2 {
		select {
		case got := <-results:
			if got.err == nil {
				if !got.applied || got.writer.epoch == "" || winner.applied {
					t.Fatalf("concurrent capacity admitted multiple or invalid winners: applied=%t already granted=%t", got.applied, winner.applied)
				}
				winner = got
			} else if got.applied || got.writer.epoch != "" || !strings.Contains(got.err.Error(), "materialized LSP backend cap reached: 2 active/starting backends, cap 2") {
				t.Errorf("loser gave an unexpected refusal: applied=%t err=%v", got.applied, got.err)
			}
		case <-ctx.Done():
			t.Fatal("allocator did not return after shared transaction resumed")
		}
	}
	if !winner.applied {
		t.Fatal("shared capacity did not grant the last slot")
	}
	f.checkStoreMutation(t, before, winner.store)
	if err := winner.writer.PutLifecycle(LifecycleConfigured, ""); err != nil {
		t.Fatal(err)
	}
}

func TestLSPRuntimeCapacityRetainsUnsettledChargeAndFencesStaleEpoch(t *testing.T) {
	for _, owner := range []string{"ordinary", "automatic"} {
		t.Run(owner, func(t *testing.T) {
			f := newLSPCapacityFixture(t)
			writer, contender := f.ordinary, f.automatic
			store := lspCapacityOrdinary
			if owner == "automatic" {
				writer, contender = contender, writer
				store = lspCapacityAutomatic
			}
			live := func(int) bool { return true }
			noListener := func(int) bool { return false }
			first := reserveLSPCapacityFixtureSlot(t, writer, 1, 1, live)
			if err := first.PutLifecycle(LifecycleActive, ""); err != nil {
				t.Fatal(err)
			}
			if store == lspCapacityOrdinary {
				other := reserveLSPCapacityFixtureSlot(t, contender, 1, 1, noListener)
				if err := other.PutLifecycle(LifecycleConfigured, ""); err != nil {
					t.Fatal(err)
				}
			} else {
				requireLSPCapacityHardLimit(t, contender, nil, noListener)
			}
			before := f.snapshot(t)
			if err := first.PutUnsettled("original backend closure was not proved"); err != nil {
				t.Fatal(err)
			}
			f.checkStoreMutation(t, before, store)
			before = f.snapshot(t)
			requireLSPCapacityHardLimit(t, contender, nil, noListener)
			if result, applied, err := writer.ReserveMaterializedSlot(t.Context(), 1, 1, func() bool { return true }, noListener); err == nil || applied || result.epoch != "" {
				t.Fatalf("unsettled owner was allowed to replace its backend: applied=%t err=%v", applied, err)
			}
			f.checkStoreMutation(t, before, -1)
			if err := first.PutLifecycle(LifecycleConfigured, ""); err != nil {
				t.Fatal(err)
			}
			other := reserveLSPCapacityFixtureSlot(t, contender, 1, 1, live)
			if err := other.PutLifecycle(LifecycleConfigured, ""); err != nil {
				t.Fatal(err)
			}
			successor := reserveLSPCapacityFixtureSlot(t, writer, 1, 1, live)
			if successor.epoch == first.epoch {
				t.Fatal("a released backend epoch was reused")
			}
			before = f.snapshot(t)
			for _, state := range []string{LifecycleActive, LifecycleConfigured} {
				if err := first.PutLifecycle(state, "stale backend"); !errors.Is(err, ErrLSPRuntimeStale) {
					t.Errorf("stale backend epoch could update or release its successor with %s: %v", state, err)
				}
			}
			f.checkStoreMutation(t, before, -1)
			if err := successor.PutLifecycle(LifecycleConfigured, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLSPRuntimeCapacityExactProxySettlementClearsRetainedCharge(t *testing.T) {
	f := newLSPCapacityFixture(t)
	live := func(int) bool { return true }
	first := reserveLSPCapacityFixtureSlot(t, f.automatic, 1, 1, live)
	if err := first.PutUnsettled("exact backend settlement is pending"); err != nil {
		t.Fatal(err)
	}
	requireLSPCapacityHardLimit(t, f.ordinary, nil, live)
	before := f.snapshot(t)
	if err := f.registry.SettleDispatchedProjectDemandReservation(t.Context(), f.dispatched, f.bootstrap.Owner, f.bootstrap.CreatorID, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	f.checkStoreMutation(t, before, lspCapacityAutomatic)
	other := reserveLSPCapacityFixtureSlot(t, f.ordinary, 1, 1, live)
	if err := other.PutLifecycle(LifecycleConfigured, ""); err != nil {
		t.Fatal(err)
	}
}
