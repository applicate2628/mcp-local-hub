//go:build windows

package api

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/clients"
)

// Exercise the production lower visitor on the actual strict temporary parent
// walk. Product admission, Known Folder and state intent are out of scope.
func TestExistingWindowsConfigReadLockScope(t *testing.T) {
	dir := hardenedTempDir(t)
	path := filepath.Join(dir, "fixture.toml")
	lockPath := path + ".lock"
	const data = "label = \"fixture\"\n"
	const limit = int64(len(data))
	entries, err := allowlistExplicitAccess()
	if err != nil {
		t.Fatal(err)
	}
	put := func(t *testing.T, path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		applyProtectedDACLFromEntries(t, path, entries)
	}
	absent := func(t *testing.T, path string) {
		t.Helper()
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected absent fixture %s: %v", filepath.Base(path), err)
		}
	}
	scope := func(t *testing.T, visit func([]byte) error) error {
		t.Helper()
		ctx := t.Context()
		parent := newStateFileReadBuilder(ctx, dir, 0)
		outcome := &configParentDescentOutcome{}
		exists, err := secureParentDirAnywhereModeObservedWithFinalParent(ctx, dir, false, false, parent, outcome,
			existingWindowsLockedConfigVisitor(ctx, path, limit, visit))
		if closeErr := validateExistingWindowsReadClosures(parent); closeErr != nil {
			t.Fatalf("original parent resources: %v", closeErr)
		}
		if outcome.identity == nil || (err == nil && !exists) {
			t.Fatalf("original strict temporary parent not observed: exists=%t, err=%v", exists, err)
		}
		return err
	}
	read := func(t *testing.T) ([]byte, error) {
		t.Helper()
		var image []byte
		err := scope(t, func(raw []byte) error {
			image = append([]byte{}, raw...)
			return nil
		})
		if err != nil {
			zeroStateSecretBytes(image)
			return nil, err
		}
		return image, nil
	}
	hold := func(t *testing.T, shared bool) func() error {
		t.Helper()
		lock := flock.New(lockPath, flock.SetFlag(os.O_RDONLY))
		var ok bool
		var err error
		if shared {
			ok, err = lock.TryRLock()
		} else {
			ok, err = lock.TryLock()
		}
		if !ok || err != nil {
			t.Fatalf("ordinary lock (shared=%t): held=%t, err=%v", shared, ok, err)
		}
		var releaseErr error
		attempted := false
		release := func() error {
			if !attempted {
				attempted = true
				releaseErr = lock.Unlock()
			}
			return releaseErr
		}
		t.Cleanup(func() {
			if err := release(); err != nil {
				t.Errorf("release ordinary lock: %v", err)
			}
		})
		return release
	}
	wantMissing := func(t *testing.T, image []byte, err error, want string) {
		t.Helper()
		var pathErr *os.PathError
		if image != nil || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Path != want ||
			errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
			t.Fatalf("missing %s: bytes=%d, err=%v", filepath.Base(want), len(image), err)
		}
		absent(t, want)
	}

	t.Run("missing_lock_does_not_create_either_leaf", func(t *testing.T) {
		image, err := read(t)
		wantMissing(t, image, err, lockPath)
		absent(t, path)
	})
	put(t, lockPath, "")
	t.Run("missing_config_releases_lock_without_creation", func(t *testing.T) {
		image, err := read(t)
		wantMissing(t, image, err, path)
		hold(t, false)
	})
	t.Run("exclusive_writer_refuses_before_leaf", func(t *testing.T) {
		hold(t, false)
		checkBusy := func() {
			t.Helper()
			image, err := read(t)
			if image != nil || !errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, os.ErrNotExist) ||
				errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
				t.Fatalf("contended lock: bytes=%d, err=%v", len(image), err)
			}
		}
		// First distinguish contention from the earlier absent-leaf control.
		// Then confirm contention cannot return the now-readable image.
		checkBusy()
		absent(t, path)
		put(t, path, data)
		checkBusy()
	})
	t.Run("at_capacity_with_shared_lock_then_exclusive", func(t *testing.T) {
		release := hold(t, true)
		image, err := read(t)
		if string(image) != data || err != nil {
			t.Fatalf("held read: bytes=%d, err=%v", len(image), err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		hold(t, false)
	})

	t.Run("visit_holds_original_lock_and_wipes_on_error", func(t *testing.T) {
		put(t, path, data)
		callbackErr := errors.New("fixture visitor refusal")
		var borrowed []byte
		err := scope(t, func(image []byte) error {
			if string(image) != data {
				return errors.New("visitor did not receive the original image")
			}
			borrowed = image
			probe := flock.New(lockPath, flock.SetFlag(os.O_RDONLY))
			acquired, acquireErr := probe.TryLockObserved(t.Context())
			released, releaseErr := probe.ReleaseObserved()
			if acquireErr != nil || releaseErr != nil || !acquired.Attempted || !acquired.Returned || acquired.Held ||
				acquired.Pending || !errors.Is(acquired.AcquireError, windows.ERROR_LOCK_VIOLATION) ||
				released.Pending || !released.AllocatedFilesClosed || released.FilesClosed != 1 {
				return errors.Join(acquireErr, releaseErr, errors.New("exclusive probe did not observe settled native contention"))
			}
			return callbackErr
		})
		if !errors.Is(err, callbackErr) || errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
			t.Fatalf("visitor refusal did not settle: %v", err)
		}
		if !bytes.Equal(borrowed, make([]byte, len(data))) {
			t.Fatal("borrowed image was not wiped on return")
		}
		hold(t, false)
	})
}
