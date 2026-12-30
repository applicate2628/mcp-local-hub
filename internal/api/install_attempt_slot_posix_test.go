//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package api

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPOSIXInstallAttemptSlotRetainsOriginalLock(t *testing.T) {
	ctx := t.Context()
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(temp, "state")
	path := filepath.Join(root, "attempt.json")
	previous := daemonStateRootOverride
	daemonStateRootOverride = root
	t.Cleanup(func() { daemonStateRootOverride = previous })
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	open := func() installAttemptBoundSlot {
		t.Helper()
		slot, err := openInstallAttemptBoundSlot(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := slot.close(); err != nil {
				t.Error(err)
			}
		})
		return slot
	}
	original := open()
	if _, err := original.readRecord(ctx, 128); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected pristine record absence: %v", err)
	}
	if exists, err := original.lockExists(ctx); exists || err != nil {
		t.Fatalf("expected pristine lock absence: %v, %v", exists, err)
	}
	if err := original.replaceRecord(ctx, []byte("initial")); err != nil {
		t.Fatal(err)
	}
	if _, acquired, err := original.tryLock(ctx, false); acquired || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing existing-only lock was re-created: %v, %v", acquired, err)
	}
	if raw, err := original.readRecord(ctx, 128); string(raw) != "initial" || err != nil {
		t.Fatalf("read pristine initial record: %q, %v", raw, err)
	}
	id, acquired, err := original.tryLock(ctx, true)
	if len(id) != 64 || !acquired || err != nil {
		t.Fatalf("acquire fresh state lock: %q, %v, %v", id, acquired, err)
	}
	contender := open()
	if exists, err := contender.lockExists(ctx); !exists || err != nil {
		t.Fatalf("inspect held lock: %v, %v", exists, err)
	}
	if _, acquired, err := contender.tryLock(ctx, false); acquired || err != nil {
		t.Fatalf("held lock must report busy: %v, %v", acquired, err)
	}
	if raw, err := original.readRecord(ctx, 128); string(raw) != "initial" || err != nil {
		t.Fatalf("read acquired state: %q, %v", raw, err)
	}
	if err := original.replaceRecord(ctx, []byte("updated")); err != nil {
		t.Fatal(err)
	}
	if raw, err := original.readRecord(ctx, 128); string(raw) != "updated" || err != nil {
		t.Fatalf("read updated state: %q, %v", raw, err)
	}
	lockPath := path + ".lock"
	if err := os.Rename(lockPath, lockPath+".detached"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := original.replaceRecord(ctx, []byte("overwrite")); err == nil {
		t.Fatal("write accepted a rebound lock")
	}
	if raw, err := os.ReadFile(path); string(raw) != "updated" || err != nil {
		t.Fatalf("rebound lock changed state: %q, %v", raw, err)
	}
	if err := original.close(); err == nil || errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatalf("expected binding error and confirmed release of original lock: %v", err)
	}
	detached, err := os.OpenFile(lockPath+".detached", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	lockErr := unix.Flock(int(detached.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err := errors.Join(lockErr, detached.Close()); err != nil {
		t.Fatalf("detached original still locked: %v", err)
	}
	if next, acquired, err := contender.tryLock(ctx, false); next == id || !acquired || err != nil {
		t.Fatalf("replacement lock identity: %q, %v, %v", next, acquired, err)
	}
	if err := os.Rename(root, root+".detached"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := contender.readRecord(ctx, 128); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rebound parent must refuse a read without claiming absence: %v", err)
	}
	if err := contender.close(); err == nil || errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatalf("expected binding error and confirmed release after parent rebound: %v", err)
	}
}
