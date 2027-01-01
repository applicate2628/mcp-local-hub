package api

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestHoldLSPReallocationSnapshotHeld(t *testing.T) {
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: e.Language}

	f, lease, err := HoldLSPReallocationSnapshot(regPath, intentPath, d)
	if lease != nil {
		t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
	}
	if err != nil || lease == nil || f == nil || len(f.Daemons) != 1 ||
		!SameLSPReallocationDescriptor(f.Daemons[0], d) {
		t.Fatalf("hold snapshot: lease present=%t, err=%v; want the original descriptor and lease", lease != nil, err)
	}

	tryReallocateLSPTestLease(t, regPath, key, false)
	tryReallocateLSPTestLease(t, regPath, LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: "python"}, true)

	unlock, locked, err := NewRegistry(regPath).TryLock()
	if err != nil || !locked {
		t.Fatalf("try registry lock while lease is held: locked=%t, err=%v", locked, err)
	}
	if err := unlock(); err != nil {
		t.Fatalf("release registry lock: %v", err)
	}

	releaseReallocateLSPTestLease(t, lease)
	tryReallocateLSPTestLease(t, regPath, key, true)
}

func TestHoldLSPReallocationSnapshotBusy(t *testing.T) {
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: e.Language}
	tryReallocateLSPTestLease(t, regPath, key, true)

	f, lease, err := HoldLSPReallocationSnapshot(regPath, intentPath, d)
	if lease != nil {
		t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
	}
	if f != nil || lease != nil || !errors.Is(err, ErrLSPRegistrationBusy) {
		t.Fatalf("hold contended snapshot: snapshot present=%t, lease present=%t, err=%v; want busy without snapshot or lease",
			f != nil, lease != nil, err)
	}
}

func TestHoldLSPReallocationSnapshotRemovedTuple(t *testing.T) {
	testHoldLSPReallocationSnapshotWithoutRow(t, true)
}

func TestHoldLSPReallocationSnapshotMissingRow(t *testing.T) {
	testHoldLSPReallocationSnapshotWithoutRow(t, false)
}

func testHoldLSPReallocationSnapshotWithoutRow(t *testing.T, removeIntent bool) {
	t.Helper()
	regPath, intentPath, e, d := newReallocateLSPLeaseFixture(t)
	key := LSPRegistrationKey{WorkspaceKey: e.WorkspaceKey, Language: e.Language}

	r := NewRegistry(regPath)
	if err := r.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	r.Workspaces = nil
	if err := r.Save(); err != nil {
		t.Fatalf("save registry without row: %v", err)
	}

	var other SupervisorDaemon
	if removeIntent {
		e.Language = "python"
		e.TaskName = LSPTaskNameForWorkspaceLanguage(e.WorkspaceKey, e.Language)
		e.Port++
		e.LSPRegistrationID = "other"
		other = BuildSupervisorDaemonForLSP(e, filepath.Join(e.WorkspacePath, "hub-test"))
		if err := reallocMutateIntentFn(intentPath, func(f *SupervisorIntentFile) (bool, error) {
			f.Daemons = []SupervisorDaemon{other}
			return true, nil
		}); err != nil {
			t.Fatalf("remove target from intent: %v", err)
		}
	}

	f, lease, err := HoldLSPReallocationSnapshot(regPath, intentPath, d)
	if lease == nil {
		t.Fatalf("hold snapshot without row: no lease, err=%v", err)
	}
	t.Cleanup(func() { releaseReallocateLSPTestLease(t, lease) })
	tryReallocateLSPTestLease(t, regPath, key, false)

	if removeIntent {
		if err != nil || f == nil || len(f.Daemons) != 1 || !SameLSPReallocationDescriptor(f.Daemons[0], other) {
			t.Fatalf("hold removed tuple: snapshot present=%t, err=%v; want the unrelated descriptor only", f != nil, err)
		}
	} else if f != nil || !errors.Is(err, ErrLSPReallocationStale) {
		t.Fatalf("hold missing row: snapshot present=%t, err=%v; want stale without a snapshot", f != nil, err)
	}
}
