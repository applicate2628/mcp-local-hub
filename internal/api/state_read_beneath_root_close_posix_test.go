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

// Adapted from #668's Close fixture: perform each native Close once against
// this test's temporary files, then inject its result. Never retry a number.
type stateReadPOSIXCloseFaults struct {
	failures  []error
	seen      map[int]bool
	attempts  int
	duplicate bool
	nativeErr error
}

func (f *stateReadPOSIXCloseFaults) close(fd int) error {
	f.attempts++
	if f.seen[fd] {
		f.duplicate = true
		return errors.New("fixture refused a second close attempt")
	}
	f.seen[fd] = true
	if err := unix.Close(fd); err != nil {
		f.nativeErr = err
		return err
	}
	if f.attempts <= len(f.failures) {
		return f.failures[f.attempts-1]
	}
	return nil
}

func (f *stateReadPOSIXCloseFaults) require(t *testing.T, want int) {
	t.Helper()
	if f.attempts != want || f.duplicate || f.nativeErr != nil {
		t.Errorf("close attempts=%d duplicate=%t native error=%v; want %d, false, nil", f.attempts, f.duplicate, f.nativeErr, want)
	}
}

func TestReadStateBeneathRootPOSIXCloseSettlement(t *testing.T) {
	policy := stateReadBeneathRootPolicy{maxBytes: 64, allowEmptyExpectedSHA256: true}

	t.Run("parent-handoff", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "child"), 0o700); err != nil {
			t.Fatal(err)
		}
		previous := errors.New("injected previous-parent close failure")
		next := errors.New("injected next-parent close failure")
		faults := stateReadPOSIXCloseFaults{seen: make(map[int]bool), failures: []error{previous, next}}
		result, err := readStateFileBeneathRootNoFollowWithClose(context.Background(), root, []string{"child", "missing.json"}, policy, nil, faults.close)
		if result != nil || !errors.Is(err, previous) || !errors.Is(err, next) {
			t.Errorf("handoff result=%v error=%v; want no bytes and both close causes", result, err)
		}
		var original *StateFileReadError
		if !errors.As(err, &original) || original.Category != StateFileReadErrorUnsafeObjectOrIO || original.Operation != "close-parent" {
			t.Errorf("handoff error=%v; want typed close-parent failure", err)
		}
		faults.require(t, 2)
	})

	for _, item := range []struct {
		name      string
		failClose bool
	}{
		{name: "missing-and-close", failClose: true},
		{name: "missing-only"},
	} {
		t.Run(item.name, func(t *testing.T) {
			closeErr := errors.New("injected missing-read parent close failure")
			faults := stateReadPOSIXCloseFaults{seen: make(map[int]bool)}
			if item.failClose {
				faults.failures = []error{closeErr}
			}
			result, err := readStateFileBeneathRootNoFollowWithClose(context.Background(), t.TempDir(), []string{"missing.json"}, policy, nil, faults.close)
			var original *StateFileReadError
			if result != nil || !errors.As(err, &original) || original.Category != StateFileReadErrorUnsafeObjectOrIO ||
				original.Operation != "open-final" || !errors.Is(err, unix.ENOENT) {
				t.Errorf("missing result=%v error=%v; want no bytes and the original typed native cause", result, err)
			}
			if errors.Is(err, closeErr) != item.failClose {
				t.Errorf("returned error=%v; preserve the close diagnostic only when it occurred", err)
			}
			if errors.Is(err, os.ErrNotExist) == item.failClose {
				t.Errorf("returned error=%v; only clean absence should authorize the missing path", err)
			}
			faults.require(t, 1)
		})
	}
}
