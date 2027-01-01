package api

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

func TestBoundUpgradeFencePreservesOccupiedMarkerContents(t *testing.T) {
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, UpgradeTransactionLockFileLeaf)
	if err := os.WriteFile(path, []byte("not an empty marker"), 0600); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireBoundUpgradeFence(t.Context(), dir)
	if lease != nil {
		if closeErr := lease.Release(); closeErr != nil {
			t.Fatal(closeErr)
		}
		t.Fatal("admitted a nonempty upgrade marker for Product state")
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected marker refusal", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "not an empty marker" {
		t.Fatal("marker changed", err)
	}
}

// Each contender runs in another Windows process, so an in-process ledger
// alone cannot satisfy these checks. The parent holds the fence throughout
// the child's complete busy attempt.
func TestBoundUpgradeFenceCrossProcess(t *testing.T) {
	const role = "MCPHUB_TEST_FENCE_CONTENDER"
	const root = "MCPHUB_TEST_UPGRADE_FENCE_STATE_DIR"
	if mode := os.Getenv(role); mode != "" {
		dir := os.Getenv(root)
		if !filepath.IsAbs(dir) {
			t.Fatal("test state required")
		}
		switch mode {
		case "legacy busy", "legacy free":
			got, ok, err := TryAcquireUpgradeFence(t.Context(), dir)
			if got != nil {
				defer func() {
					if e := got.Release(); e != nil {
						t.Error(e)
					}
				}()
			}
			if err != nil || ok != (mode == "legacy free") || ok != (got != nil) {
				t.Fatalf("legacy acquired=%v err=%v", ok, err)
			}
		case "bound busy":
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &productUpgradeState{path: filepath.Join(dir, UpgradeTransactionLockFileLeaf)}
			defer func() {
				if err := s.close(); err != nil {
					t.Error(err)
				}
			}()
			if err := s.pin(ctx, dir); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			got, err := acquireUpgradeFenceWith(ctx, dir, func(ctx context.Context, dir string) (*UpgradeFenceLease, bool, error) {
				attempts++
				l, ok, e := s.try(ctx, dir)
				if e != nil || ok || l != nil {
					t.Errorf("bound acquired=%v err=%v", ok, e)
				}
				cancel()
				return l, ok, e
			})
			if got != nil || !errors.Is(err, context.Canceled) || attempts != 1 {
				t.Fatalf("busy cancellation: %v, attempts=%d", err, attempts)
			}
		case "bound free":
			lease, err := AcquireBoundUpgradeFence(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("unknown fixture role")
		}
		return
	}
	dir := hardenedTempDir(t)
	check := func(mode string) {
		t.Helper()
		tmp, err := newAPITestChildTempParent()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBoundUpgradeFenceCrossProcess$")
		process.NoConsole(cmd)
		cmd.Env = append(os.Environ(), role+"="+mode, root+"="+dir, apiTestChildTempParentEnv+"="+tmp)
		out, err := cmd.CombinedOutput()
		if cmd.Process != nil && cmd.ProcessState == nil {
			t.Fatal("contender exit unconfirmed", err)
		}
		if cleanErr := apitest.RemoveTestMainRoot(tmp); cleanErr != nil {
			t.Error(cleanErr)
		}
		if err != nil {
			t.Fatalf("%s: %v: %s", mode, err, out)
		}
	}
	for _, bound := range []bool{false, true} {
		acquire, other := AcquireUpgradeFence, "bound"
		if bound {
			acquire, other = AcquireBoundUpgradeFence, "legacy"
		}
		holder, err := acquire(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if err := holder.Release(); err != nil {
					t.Error(err)
				}
			}()
			check(other + " busy")
		}()
		if err := holder.Release(); err != nil {
			t.Fatal(err)
		}
		check(other + " free")
	}
}

func TestBoundUpgradeFenceRetainsOriginalAcrossContention(t *testing.T) {
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, UpgradeTransactionLockFileLeaf)
	legacy, err := AcquireUpgradeFence(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Release()
	// Capture the native identifier before the name changes. Windows
	// os.Stat may defer that lookup until SameFile uses the old path.
	handle, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := handle.Stat()
	err = errors.Join(err, handle.Close())
	if err != nil {
		t.Fatal(err)
	}
	s := &productUpgradeState{path: path}
	defer func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	}()
	if err := s.pin(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if lease, ok, err := s.try(t.Context(), dir); err != nil || ok || lease != nil {
		t.Fatal("expected local contention", err)
	}
	if err := legacy.Release(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dir, "moved-marker")
	if err := os.Rename(path, moved); err == nil {
		t.Fatal("marker was replaceable between attempts")
	}
	lease, err := acquireUpgradeFenceWith(t.Context(), dir, s.try)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, moved); err != nil {
		t.Fatal("marker still held after release", err)
	}
	after, err := os.Stat(moved)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("marker changed", err)
	}
}

func TestBoundUpgradeFenceCancellationAndReuse(t *testing.T) {
	dir := hardenedTempDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if l, err := AcquireBoundUpgradeFence(ctx, dir); l != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	path := filepath.Join(dir, UpgradeTransactionLockFileLeaf)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled acquisition created marker", err)
	}
	first, err := AcquireBoundUpgradeFence(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	ctx, cancel = context.WithTimeout(t.Context(), 3*upgradeFenceRetryInterval)
	defer cancel()
	if l, err := AcquireBoundUpgradeFence(ctx, dir); l != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("contender did not cancel", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	l, ok, err := TryAcquireUpgradeFence(t.Context(), dir)
	if err != nil || !ok || l == nil {
		t.Fatal("legacy cannot reuse", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, "after-cancel")); err != nil {
		t.Fatal("marker held after cancellation", err)
	}
}

func TestBoundUpgradeFenceUnconfirmedOriginalClose(t *testing.T) {
	// An already closed private descriptor produces real Windows acquisition
	// and close failures without leaving native I/O outstanding.
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, UpgradeTransactionLockFileLeaf)
	key := upgradeFenceLedgerKey(path)
	s := &productUpgradeState{path: path}
	t.Cleanup(func() {
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, key)
		unconfirmedLockReleasesMu.Unlock()
		// Test-only retirement: no native attempt could use the closed file.
		s.retained = false
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	if err := s.pin(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	file, err := s.openAttempt(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	gate := ledgeredLeafGate(key)
	gate.Lock()
	first := errors.New("another owner could not settle its pin")
	// A contender can fail during pin cleanup while this owner has the gate.
	const raw = windows.InvalidHandle
	calls := 0
	failed := s.closeRaw(raw, func(h windows.Handle) error {
		calls++
		if h != raw {
			t.Fatal("unexpected raw pin")
		}
		return first
	})
	if calls != 1 || !errors.Is(failed, first) || !errors.Is(failed, ErrLockReleaseUnconfirmed) {
		t.Fatal("lost raw close", failed)
	}
	lease, ok, err := s.take(t.Context(), file, gate)
	var pending *pendingProductFence
	if lease != nil || ok || !errors.Is(err, ErrLockReleaseUnconfirmed) || !errors.As(err, &pending) || pending.scope != s || !s.retained {
		t.Fatal("unconfirmed original was lost", err)
	}
	if !gate.TryLock() {
		t.Fatal("ledger gate stranded")
	}
	gate.Unlock()
	report := unconfirmedLockRelease(key)
	var retained *retainedLockReleases
	var pin *pendingFenceHandle
	var second *pendingProductFence
	if !errors.Is(report, first) || !errors.As(report, &pin) || pin.handle != raw || errors.As(report, &second) ||
		!errors.As(report, &retained) || len(retained.later) != 1 || retained.later[0] != pending {
		t.Fatal("ledger lost concurrent custody or replaced first cause", report)
	}
	view, again := pending.owner.CloseObserved()
	r := view.Snapshot()
	if !errors.Is(again, ErrLockReleaseUnconfirmed) || !r.Pending || r.Complete || r.FileCloseAttempts != 1 || r.FilesClosed != 0 {
		t.Fatalf("second close did not return original failure: %+v %v", r, again)
	}
	for _, alias := range []string{dir, strings.ToUpper(dir), filepath.ToSlash(dir)} {
		if l, acquired, err := TryAcquireUpgradeFence(t.Context(), alias); l != nil || acquired || !errors.Is(err, ErrLockReleaseUnconfirmed) {
			t.Fatal("legacy reacquired a poisoned marker", err)
		}
		if l, err := AcquireBoundUpgradeFence(t.Context(), alias); l != nil || !errors.Is(err, ErrLockReleaseUnconfirmed) {
			t.Fatal("bound reacquired a poisoned marker", err)
		}
	}
}

func TestBoundUpgradeFenceLateCancellationReleasesOnce(t *testing.T) {
	dir := hardenedTempDir(t)
	s := &productUpgradeState{path: filepath.Join(dir, UpgradeTransactionLockFileLeaf)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	}()
	if err := s.pin(ctx, dir); err != nil {
		t.Fatal(err)
	}
	lease, err := acquireUpgradeFenceWith(ctx, dir, func(ctx context.Context, dir string) (*UpgradeFenceLease, bool, error) {
		l, ok, err := s.try(ctx, dir)
		if l == nil || !ok || err != nil {
			t.Fatal("late cancellation fixture did not acquire", err)
		}
		cancel()
		return l, ok, err
	})
	if lease != nil || !errors.Is(err, context.Canceled) || s.marker != 0 || len(s.guards) != 0 {
		t.Fatal("late cancellation retained resources", err)
	}
	if err := os.Rename(s.path, filepath.Join(dir, "released")); err != nil {
		t.Fatal(err)
	}
}

func TestBoundUpgradeFenceWindowsLedgerIdentity(t *testing.T) {
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, "Σ", UpgradeTransactionLockFileLeaf)
	for _, alias := range []string{"σ", "ς"} {
		if upgradeFenceLedgerKey(path) != upgradeFenceLedgerKey(filepath.Join(dir, alias, UpgradeTransactionLockFileLeaf)) {
			t.Fatal("equivalent Windows spellings split the fence ledger")
		}
	}
}

func TestBoundUpgradeFenceForeignPoisonReleasesPins(t *testing.T) {
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, UpgradeTransactionLockFileLeaf)
	s := &productUpgradeState{path: path}
	key := upgradeFenceLedgerKey(path)
	t.Cleanup(func() {
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, key)
		unconfirmedLockReleasesMu.Unlock()
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	if err := s.pin(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	recordUnconfirmedLockRelease(key, errors.New("another owner failed to close"))
	if l, held, err := s.try(t.Context(), dir); l != nil || held || !errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatal("foreign release was not refused", err)
	}
	if s.retained {
		t.Fatal("retained a foreign attempt")
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, "idle")); err != nil {
		t.Fatal("foreign poison stranded the pin", err)
	}
}
