//go:build windows || linux || darwin

package flock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// No file is opened and no native lock is invoked. Fake first-close/unlock
// operations exercise the actual owner bookkeeping and cached failure paths.
func TestObservedReleaseSourceOneShot(t *testing.T) {
	for _, name := range []string{"complete", "unlock-failed", "close-failed", "both-failed"} {
		t.Run(name, func(t *testing.T) {
			var unlockFailure, closeFailure error
			if name == "unlock-failed" || name == "both-failed" {
				unlockFailure = errors.New("synthetic unlock failure")
			}
			if name == "close-failed" || name == "both-failed" {
				closeFailure = errors.New("synthetic close failure")
			}
			unlockCalls, closeCalls := 0, 0
			state := &observedAcquisition{generation: 1, attempted: true, returned: true, held: true, filesOpened: 1}
			f := &Flock{fh: &os.File{}, l: true, observed: state, observedGeneration: 1}
			f.observedUnlock = func() error {
				unlockCalls++
				return unlockFailure
			}
			f.observedCloseFile = func(*os.File) error {
				closeCalls++
				return closeFailure
			}
			view, err := f.ReleaseObserved()
			again, againErr := f.ReleaseObserved()
			if unlockCalls != 1 || closeCalls != 1 || view.Complete != (name == "complete") || again.Complete != view.Complete || (err == nil) != (againErr == nil) {
				t.Fatalf("one-shot release differs: %+v %+v %v %v", view, again, err, againErr)
			}
			if !errors.Is(view.UnlockError, unlockFailure) || !errors.Is(view.FileCloseError, closeFailure) ||
				(closeFailure != nil && errors.Is(view.UnlockError, closeFailure)) ||
				(unlockFailure != nil && errors.Is(view.FileCloseError, unlockFailure)) {
				t.Fatalf("release mixed unlock and close outcomes: %+v", view)
			}
			if name != "complete" {
				if !view.Pending || err == nil {
					t.Fatal("uncertain release was accepted")
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if _, err := f.TryLockContextObserved(ctx, time.Millisecond); err == nil {
					t.Fatal("pending original owner reacquired")
				}
			}
		})
	}
	t.Run("ordinary legacy", func(t *testing.T) {
		unlockFailure := errors.New("synthetic unlock failure")
		closeFailure := errors.New("synthetic close failure")
		for _, tc := range []struct {
			name                string
			shared              bool
			unlockErr, closeErr error
		}{
			{name: "released"},
			{name: "close-failed", shared: true, closeErr: closeFailure},
			{name: "unlock-failed", unlockErr: unlockFailure},
		} {
			t.Run(tc.name, func(t *testing.T) {
				original := new(os.File) // Identity only; the injected operations do no I/O.
				f := &Flock{fh: original, l: !tc.shared, r: tc.shared}
				unlockCalls, closeCalls := 0, 0
				f.observedUnlock = func() error {
					unlockCalls++
					return tc.unlockErr
				}
				f.observedCloseFile = func(file *os.File) error {
					if file != original || unlockCalls != 1 || tc.unlockErr != nil {
						t.Fatal("close must follow the original successful unlock")
					}
					closeCalls++
					return tc.closeErr
				}
				want := tc.unlockErr
				if want == nil {
					want = tc.closeErr
				}
				if err := f.Unlock(); !errors.Is(err, want) || unlockCalls != 1 {
					t.Fatalf("legacy unlock = %v, want %v; native calls = %d", err, want, unlockCalls)
				}
				if tc.unlockErr != nil {
					if f.fh != original || f.l != !tc.shared || f.r != tc.shared || closeCalls != 0 {
						t.Fatal("failed native unlock lost the original lock owner")
					}
					return
				}
				if f.fh != nil || f.l || f.r || closeCalls != 1 {
					t.Fatal("successful native unlock must attempt the original close once and clear local state")
				}
				if err := f.Unlock(); err != nil || unlockCalls != 1 || closeCalls != 1 {
					t.Fatal("an ordinary no-op unlock must not retry the original unlock or close")
				}
			})
		}
	})
}

func TestObservedReleaseSourceFailedAcquireAndLegacy(t *testing.T) {
	f := &Flock{observed: &observedAcquisition{generation: 1, attempted: true, returned: true, filesOpened: 2, closeAttempts: 2, filesClosed: 2}}
	view, err := f.ReleaseObserved()
	if err != nil || !view.AllocatedFilesClosed || view.Complete || view.UnlockAttempted {
		t.Fatal("failed acquisition fabricated held release")
	}
	legacy := &Flock{fh: &os.File{}, l: true}
	if _, err := legacy.ReleaseObserved(); err == nil {
		t.Fatal("legacy ownership minted observed release")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := legacy.TryLockContextObserved(ctx, time.Millisecond); err == nil {
		t.Fatal("legacy ownership became observed acquisition")
	}
	// A legacy release of an observed acquisition cannot cause another native
	// unlock or retroactively mint observed closure, even if its close succeeds.
	unlockCalls, closeCalls := 0, 0
	mixed := &Flock{fh: &os.File{}, l: true, observed: &observedAcquisition{generation: 7, attempted: true, returned: true, held: true, filesOpened: 1}}
	mixed.observedUnlock = func() error { unlockCalls++; return nil }
	mixed.observedCloseFile = func(*os.File) error { closeCalls++; return nil }
	if err := mixed.RLock(); err == nil {
		t.Fatal("legacy conversion entered an observed exclusive acquisition")
	}
	if err := mixed.Unlock(); err != nil {
		t.Fatal(err)
	}
	view, err = mixed.ReleaseObserved()
	if err == nil || view.Complete || !view.LegacyReleaseAttempted || unlockCalls != 1 || closeCalls != 1 {
		t.Fatal("legacy release reused native action or certified observed closure")
	}
	// Opening a nonexistent child under the owned test temp root fails before
	// descriptor allocation. That new attempt must still invalidate old credit.
	prior := ReleaseObservation{Generation: 9, Complete: true}
	stale := &Flock{path: filepath.Join(t.TempDir(), "missing", "lock"), observedGeneration: 9, observed: &observedAcquisition{generation: 9, attempted: true, returned: true, held: true, release: &prior}}
	if err := stale.setFh(os.O_RDONLY); err == nil {
		t.Fatal("synthetic nonexistent allocation succeeded")
	}
	if _, err := stale.ReleaseObserved(); err == nil {
		t.Fatal("later legacy allocation attempt reused stale release credit")
	}
}
