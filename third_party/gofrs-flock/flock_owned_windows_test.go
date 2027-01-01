package flock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOwnedExclusiveOriginalLifecycle(t *testing.T) {
	for _, mode := range []string{"held", "busy", "cancelled", "unlock failure", "close failure", "cancel after acquisition", "pending"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "original.lock")
			legacy := New(path)
			if mode == "busy" {
				if err := legacy.Lock(); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := legacy.Unlock(); err != nil {
						t.Error(err)
					}
				}()
			}
			file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			var owner *Flock
			var a AcquisitionObservation
			if mode == "cancel after acquisition" || mode == "pending" {
				owner = new(Flock)
				a, err = owner.acquireOwnedFileObserved(ctx, file, func(f *Flock) (bool, error) {
					if mode == "pending" {
						return f.receiveOwnedAttempt(&f.l, new(windows.Overlapped), windows.ERROR_IO_PENDING)
					}
					ok, e := f.tryOwnedDescriptorLocked(&f.l, windows.LOCKFILE_EXCLUSIVE_LOCK)
					cancel()
					return ok, e
				})
			} else {
				owner, a, err = TryLockOwnedFileObserved(ctx, file)
			}
			if owner == nil {
				t.Fatal("file was not adopted")
			}
			defer owner.ReleaseObserved()
			wantHeld := mode != "cancelled" && mode != "busy" && mode != "pending"
			if !a.Attempted || !a.Returned || a.Held != wantHeld || a.FilesOpened != 1 || a.Generation == 0 {
				t.Fatalf("acquisition %+v", a)
			}
			switch mode {
			case "cancelled", "cancel after acquisition":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "busy":
				if err != nil || a.AcquireError != ErrorLockViolation || !a.AllocatedFilesClosed {
					t.Fatal("busy", a, err)
				}
			case "pending":
				if !errors.Is(err, windows.ERROR_IO_PENDING) || !a.Pending {
					t.Fatal("pending lost", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if held, e := legacy.TryLock(); e != nil || held {
					if held {
						_ = legacy.Unlock()
					}
					t.Fatal("old and new lock overlap", e)
				}
			}
			induced := errors.New("induced release failure")
			if mode == "unlock failure" {
				owner.observedUnlock = func() error { return induced }
			}
			if mode == "close failure" {
				owner.observedCloseFile = func(f *os.File) error { return errors.Join(f.Close(), induced) }
			}
			r, closeErr := owner.ReleaseObserved()
			again, againErr := owner.ReleaseObserved()
			if r.Generation != a.Generation || r.FileCloseAttempts != 1 || r.UnlockAttempted != wantHeld || r != again || (againErr != nil) != (closeErr != nil) {
				t.Fatalf("release not stable: %+v %+v", r, again)
			}
			if mode == "unlock failure" || mode == "close failure" || mode == "pending" {
				if r.Complete || !r.Pending || closeErr == nil || mode != "pending" && !errors.Is(closeErr, induced) {
					t.Fatal("false confirmed release", r)
				}
			} else if closeErr != nil || !r.AllocatedFilesClosed || r.Complete != wantHeld {
				t.Fatal("release", r, closeErr)
			}
			if file.Fd() != uintptr(windows.InvalidHandle) {
				t.Fatal("original file still open")
			}
		})
	}
}
