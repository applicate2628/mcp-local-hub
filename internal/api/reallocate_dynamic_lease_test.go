package api

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newReallocateLSPLeaseFixture(t *testing.T) (string, string, WorkspaceEntry, SupervisorDaemon) {
	t.Helper()

	dir, err := CanonicalWorkspacePathForCleanup(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	regPath := filepath.Join(dir, "workspaces.yaml")
	intentPath := filepath.Join(dir, "supervisor-intent.json")
	key := WorkspaceKey(dir)
	e := WorkspaceEntry{
		WorkspaceKey:      key,
		WorkspacePath:     dir,
		Language:          "go",
		Backend:           "mcp-language-server",
		TaskName:          LSPTaskNameForWorkspaceLanguage(key, "go"),
		Port:              9401,
		LSPRegistrationID: "original",
	}
	d := BuildSupervisorDaemonForLSP(e, filepath.Join(dir, "hub-test"))
	seedReallocIntent(t, intentPath, d)
	reg := NewRegistry(regPath)
	reg.Put(e)
	if err := reg.Save(); err != nil {
		t.Fatalf("save registry: %v", err)
	}
	setPortAvailableForTest(t, map[int]bool{9401: false}, true)
	return regPath, intentPath, e, d
}

func readReallocateLSPLeaseFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return data
}

func checkReallocateLSPLeaseFileUnchanged(t *testing.T, path string, before []byte) {
	t.Helper()
	if !bytes.Equal(readReallocateLSPLeaseFile(t, path), before) {
		t.Errorf("%s changed", filepath.Base(path))
	}
}

func releaseReallocateLSPTestLease(t *testing.T, lease *LSPRegistrationLease) {
	t.Helper()
	if err := lease.Release(); err != nil {
		t.Errorf("release registration lease: %v", err)
	}
}

func tryReallocateLSPTestLease(t *testing.T, regPath string, key LSPRegistrationKey, wantAcquired bool) *LSPRegistrationLease {
	t.Helper()
	lease, acquired, err := NewRegistry(regPath).TryLSPRegistrationLease(key)
	if acquired && lease != nil {
		t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
	}
	if err != nil || acquired != wantAcquired || (acquired && lease == nil) {
		t.Fatalf("try lease for %s: acquired=%t, lease present=%t, err=%v; want acquired=%t",
			key.Language, acquired, lease != nil, err, wantAcquired)
	}
	return lease
}

func TestReallocateLSPContended(t *testing.T) {
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: "go"}
	tryReallocateLSPTestLease(t, regPath, key, true)
	regBefore := readReallocateLSPLeaseFile(t, regPath)
	intentBefore := readReallocateLSPLeaseFile(t, intentPath)

	if port, err := ReallocateDynamicPoolPort(regPath, intentPath, d); !errors.Is(err, ErrLSPRegistrationBusy) {
		t.Errorf("reallocate while contended: port=%d, err=%v; want ErrLSPRegistrationBusy", port, err)
	}
	checkReallocateLSPLeaseFileUnchanged(t, regPath, regBefore)
	checkReallocateLSPLeaseFileUnchanged(t, intentPath, intentBefore)
}

func TestReallocateLSPHeldRetainsRegistrationLease(t *testing.T) {
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: "go"}
	other := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: "python"}

	port, lease, err := ReallocateDynamicPoolPortHeld(regPath, intentPath, d, func() bool { return true })
	if lease != nil {
		t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
	}
	if err != nil || lease == nil || port <= 0 || port == e.Port {
		t.Fatalf("held reallocation: port=%d, lease present=%t, err=%v; want a new port and lease",
			port, lease != nil, err)
	}

	tryReallocateLSPTestLease(t, regPath, key, false)
	tryReallocateLSPTestLease(t, regPath, other, true)

	releaseReallocateLSPTestLease(t, lease)
	tryReallocateLSPTestLease(t, regPath, key, true)
	releaseReallocateLSPTestLease(t, lease)
	tryReallocateLSPTestLease(t, regPath, key, false)
}

func TestReallocateLSPHeldCompensatesLateStale(t *testing.T) {
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: "go"}
	regBefore := readReallocateLSPLeaseFile(t, regPath)
	intentBefore := readReallocateLSPLeaseFile(t, intentPath)

	current := true
	var regAtMutation []byte
	previous := reallocMutateIntentFn
	t.Cleanup(func() { reallocMutateIntentFn = previous })
	reallocMutateIntentFn = func(path string, mutate func(*SupervisorIntentFile) (bool, error)) error {
		if current {
			regAtMutation = readReallocateLSPLeaseFile(t, regPath)
		}
		current = false
		return previous(path, mutate)
	}

	_, lease, err := ReallocateDynamicPoolPortHeld(regPath, intentPath, d, func() bool { return current })
	if lease != nil {
		t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
		tryReallocateLSPTestLease(t, regPath, key, false)
		releaseReallocateLSPTestLease(t, lease)
	} else {
		t.Error("stale reallocation did not transfer the held lease")
	}
	if !errors.Is(err, ErrLSPReallocationStale) {
		t.Errorf("late stale reallocation: got %v; want ErrLSPReallocationStale", err)
	}
	if current {
		t.Error("reallocation never reached the intent mutation hook")
	} else if bytes.Equal(regAtMutation, regBefore) {
		t.Error("registry had not moved when the intent mutation hook ran")
	}
	checkReallocateLSPLeaseFileUnchanged(t, regPath, regBefore)
	checkReallocateLSPLeaseFileUnchanged(t, intentPath, intentBefore)
	tryReallocateLSPTestLease(t, regPath, key, true)
}
