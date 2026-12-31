package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func cleanupLSPRegistrationTestLease(t *testing.T, lease *LSPRegistrationLease) {
	t.Helper()
	if lease != nil {
		t.Cleanup(func() {
			if err := lease.Release(); err != nil {
				t.Errorf("cleanup lease release: %v", err)
			}
		})
	}
}

func TestLSPRegistrationLeaseContentionAndRelease(t *testing.T) {
	reg := &Registry{path: filepath.Join(t.TempDir(), "registry.yaml")}
	other := &Registry{path: reg.path}

	a := LSPRegistrationKey{WorkspaceKey: "a", Language: "go"}
	b := LSPRegistrationKey{WorkspaceKey: "b", Language: "go"}
	disjoint := LSPRegistrationKey{WorkspaceKey: b.WorkspaceKey, Language: "rust"}

	mustAcquire := func(r *Registry, keys ...LSPRegistrationKey) *LSPRegistrationLease {
		t.Helper()
		lease, ok, err := r.TryLSPRegistrationLease(keys...)
		cleanupLSPRegistrationTestLease(t, lease)
		if lease == nil || !ok || err != nil {
			t.Fatalf("try %v = (%p, %t, %v); want (non-nil, true, nil)", keys, lease, ok, err)
		}
		return lease
	}
	mustContend := func(r *Registry, keys ...LSPRegistrationKey) {
		t.Helper()
		lease, ok, err := r.TryLSPRegistrationLease(keys...)
		cleanupLSPRegistrationTestLease(t, lease)
		if lease != nil || ok || err != nil {
			t.Fatalf("try %v = (%p, %t, %v); want (nil, false, nil)", keys, lease, ok, err)
		}
	}
	release := func(lease *LSPRegistrationLease) {
		t.Helper()
		if err := lease.Release(); err != nil {
			t.Fatalf("release lease: %v", err)
		}
	}

	heldB := mustAcquire(reg, b)
	mustContend(reg, b, a, a)
	release(mustAcquire(reg, a))
	mustAcquire(reg, disjoint)
	release(heldB)

	batch := mustAcquire(reg, b, a, a)
	mustContend(other, a)
	mustContend(other, b)
	release(batch)
	release(batch)
	mustAcquire(other, a, b)
}

func TestLSPRegistrationLeaseAcquireRequiresLiveDeadline(t *testing.T) {
	reg := &Registry{path: filepath.Join(t.TempDir(), "registry.yaml")}
	a := LSPRegistrationKey{WorkspaceKey: "a", Language: "go"}
	b := LSPRegistrationKey{WorkspaceKey: "b", Language: "go"}

	lease, err := reg.AcquireLSPRegistrationLease(context.Background(), a, b)
	cleanupLSPRegistrationTestLease(t, lease)
	if err == nil {
		t.Fatal("acquire without a deadline succeeded; want an error")
	}

	cancelled, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	cancel()
	lease, err = reg.AcquireLSPRegistrationLease(cancelled, a, b)
	cleanupLSPRegistrationTestLease(t, lease)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("acquire with a canceled context: got %v; want context.Canceled", err)
	}

	live, cancelLive := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLive()
	lease, err = reg.AcquireLSPRegistrationLease(live, a, b)
	cleanupLSPRegistrationTestLease(t, lease)
	if lease == nil || err != nil {
		t.Fatalf("acquire with a live deadline = (%p, %v); want (non-nil, nil)", lease, err)
	}
}
