//go:build !windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSecureParentDirAnywhereModeVisit(t *testing.T) {
	// The system temp root may have an alias; the fixture itself is a real,
	// owner-only directory and the visitor only admits a real path.
	dir, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	var want unix.Stat_t
	if err := unix.Stat(dir, &want); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "callback_error", err: errors.New("visit failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, borrowed := 0, -1
			ok, err := secureParentDirAnywhereModeVisit(context.Background(), dir, false, false, func(fd int) error {
				calls++
				borrowed = fd
				var got unix.Stat_t
				if err := unix.Fstat(fd, &got); err != nil {
					t.Errorf("stat held parent: %v", err)
				} else if got.Mode&unix.S_IFMT != unix.S_IFDIR || got.Dev != want.Dev || got.Ino != want.Ino {
					t.Errorf("visitor got directory (%v, %v), want (%v, %v)", got.Dev, got.Ino, want.Dev, want.Ino)
				}
				return tc.err
			})
			if calls != 1 || !errors.Is(err, tc.err) || ok != (tc.err == nil) {
				t.Fatalf("visit = (%t, %v), callback count = %d; want error %v and one callback", ok, err, calls, tc.err)
			}
			// A recycled descriptor for a different object is not a leaked
			// reference to this fixture.
			var after unix.Stat_t
			if err := unix.Fstat(borrowed, &after); err == nil {
				if after.Dev == want.Dev && after.Ino == want.Ino {
					t.Error("final parent descriptor survived the visitor")
				}
			} else if !errors.Is(err, unix.EBADF) {
				t.Errorf("check returned parent descriptor: %v", err)
			}
		})
	}

	t.Run("ordinary_leaf", func(t *testing.T) {
		const payload = "{}"
		path := filepath.Join(dir, "oneapi-runs-v1.json")
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		limit := int64(len(payload))
		b := newStateFileReadBuilder(ctx, path, limit)
		var got []byte
		ok, err := secureParentDirAnywhereModeVisit(ctx, dir, false, false, func(fd int) error {
			var readErr error
			got, readErr = readStateFileLeafFromAdmittedParentPOSIX(fd, path, func() bool { return true }, limit, false, false, nil, ctx, b)
			// Observe the original closer before any builder finalizer can supply a missing close.
			leaf := b.resource("leaf").view
			if !leaf.Acquired || !leaf.CloseAttempted || !leaf.CloseResultDefined || !leaf.Closed {
				t.Errorf("leaf not settled at read return: %+v", leaf)
			}
			var held unix.Stat_t
			if err := unix.Fstat(fd, &held); err != nil || held.Dev != want.Dev || held.Ino != want.Ino {
				t.Errorf("admitted parent not held through leaf close: (%v, %v), err %v", held.Dev, held.Ino, err)
			}
			return readErr
		})
		if err != nil || !ok || string(got) != payload {
			t.Fatalf("bounded ordinary read = (%t, %q, %v), want exact payload", ok, got, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("non-consuming read did not preserve fixture: %v", err)
		}
	})

	t.Run("missing", func(t *testing.T) {
		missing := filepath.Join(dir, "missing-parent")
		ok, err := secureParentDirAnywhereModeVisit(context.Background(), missing, false, false, func(int) error {
			t.Error("visitor ran without an admitted parent")
			return nil
		})
		if ok || err != nil {
			t.Fatalf("visit missing parent = (%t, %v), want (false, nil)", ok, err)
		}
		if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("check missing parent after visit: %v; want not-exist", err)
		}
	})
}
