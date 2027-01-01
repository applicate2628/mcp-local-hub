// Copyright 2015 Tim Heckman. All rights reserved.
// Copyright 2018-2025 The Gofrs. All rights reserved.
// Use of this source code is governed by the BSD 3-Clause
// license that can be found in the LICENSE file.

//go:build windows

package flock

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// Use of 0x00000000 for the shared lock is a guess based on some the MS Windows `LockFileEX` docs,
// which document the `LOCKFILE_EXCLUSIVE_LOCK` flag as:
//
// > The function requests an exclusive lock. Otherwise, it requests a shared lock.
//
// https://msdn.microsoft.com/en-us/library/windows/desktop/aa365203(v=vs.85).aspx
const winLockfileSharedLock = 0x00000000

// ErrorLockViolation is the error code returned from the Windows syscall when a lock would block,
// and you ask to fail immediately.
//
//nolint:errname // It should be renamed to `ErrLockViolation`.
const ErrorLockViolation windows.Errno = 0x21 // 33

// Lock is a blocking call to try and take an exclusive file lock.
// It will wait until it is able to obtain the exclusive file lock.
// It's recommended that TryLock() be used over this function.
// This function may block the ability to query the current Locked() or RLocked() status due to a RW-mutex lock.
//
// If we are already locked, this function short-circuits and
// returns immediately assuming it can take the mutex lock.
func (f *Flock) Lock() error {
	return f.lock(&f.l, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

// RLock is a blocking call to try and take a shared file lock.
// It will wait until it is able to obtain the shared file lock.
// It's recommended that TryRLock() be used over this function.
// This function may block the ability to query the current Locked() or RLocked() status due to a RW-mutex lock.
//
// If we are already locked, this function short-circuits and
// returns immediately assuming it can take the mutex lock.
func (f *Flock) RLock() error {
	return f.lock(&f.r, winLockfileSharedLock)
}

func (f *Flock) lock(locked *bool, flag uint32) error {
	f.m.Lock()
	defer f.m.Unlock()
	if err := f.observedAcquireGuard(false); err != nil {
		return err
	}

	if *locked {
		return nil
	}

	if f.fh == nil {
		if err := f.setFh(f.flag); err != nil {
			return err
		}

		defer f.ensureFhState()
	}

	err := windows.LockFileEx(windows.Handle(f.fh.Fd()), flag, 0, 1, 0, &windows.Overlapped{})
	if err != nil && !errors.Is(err, windows.Errno(0)) {
		return err
	}

	*locked = true

	return nil
}

// Unlock is a function to unlock the file.
// This file takes a RW-mutex lock,
// so while it is running the Locked() and RLocked() functions will be blocked.
//
// This function short-circuits if we are unlocked already.
// If not, it calls UnlockFileEx() on the file and closes the file descriptor.
// It does not remove the file from disk.
// It's up to your application to do.
func (f *Flock) Unlock() error {
	f.m.Lock()
	defer f.m.Unlock()
	return f.unlockLegacyLocked()
}

func (f *Flock) unlockLocked() (unlockErr, closeErr error) {

	// if we aren't locked or if the lockfile instance is nil
	// just return a nil error because we are unlocked
	if (!f.l && !f.r) || f.fh == nil {
		return nil, nil
	}

	// mark the file as unlocked
	var err error
	if f.observedUnlock != nil {
		err = f.observedUnlock()
	} else {
		err = windows.UnlockFileEx(windows.Handle(f.fh.Fd()), 0, 1, 0, &windows.Overlapped{})
	}
	if err != nil && !errors.Is(err, windows.Errno(0)) {
		return err, nil
	}

	return nil, f.reset()
}

// TryLock is the preferred function for taking an exclusive file lock.
// This function does take a RW-mutex lock before it tries to lock the file,
// so there is the possibility that this function may block for a short time
// if another goroutine is trying to take any action.
//
// The actual file lock is non-blocking.
// If we are unable to get the exclusive file lock,
// the function will return false instead of waiting for the lock.
// If we get the lock, we also set the *Flock instance as being exclusive-locked.
func (f *Flock) TryLock() (bool, error) {
	return f.try(&f.l, windows.LOCKFILE_EXCLUSIVE_LOCK, false)
}

func (f *Flock) tryLockObserved() (bool, error) {
	return f.try(&f.l, windows.LOCKFILE_EXCLUSIVE_LOCK, true)
}

// TryRLock is the preferred function for taking a shared file lock.
// This function does take a RW-mutex lock before it tries to lock the file,
// so there is the possibility that this function may block for a short time if another goroutine is trying to take any action.
//
// The actual file lock is non-blocking.
// If we are unable to get the shared file lock,
// the function will return false instead of waiting for the lock.
// If we get the lock, we also set the *Flock instance as being shared-locked.
func (f *Flock) TryRLock() (bool, error) {
	return f.try(&f.r, winLockfileSharedLock, false)
}

// WithOwnedTryRLockObserved takes sole ownership of file even on error. Transfer
// only an already-admitted, freshly opened synchronous regular lock file with
// no outstanding I/O, never a borrowed handle. The body runs under the original
// shared lock; a pending native operation is not evidence of ordinary contention.
func WithOwnedTryRLockObserved(ctx context.Context, file *os.File, body func() error) (ReleaseObservation, error) {
	return withOwnedTryRLockObserved(ctx, file, body, func(f *Flock) (bool, error) {
		return f.tryOwnedDescriptorLocked(&f.r, winLockfileSharedLock)
	}, errors.New("owned Windows read flock refused without native status"))
}

// TryLockOwnedFileObserved consumes a fresh synchronous regular file with
// no outstanding I/O. It takes one nonblocking exclusive lock on the same
// byte as TryLock. The caller must call ReleaseObserved on a non-nil owner
// even after cancellation, contention or error. Never pass a borrowed file.
func TryLockOwnedFileObserved(ctx context.Context, file *os.File) (*Flock, AcquisitionObservation, error) {
	if file == nil {
		return nil, AcquisitionObservation{}, errors.New("owned Windows lock file required")
	}
	f := new(Flock)
	acquisition, err := f.acquireOwnedFileObserved(ctx, file, func(owner *Flock) (bool, error) {
		return owner.tryOwnedDescriptorLocked(&owner.l, windows.LOCKFILE_EXCLUSIVE_LOCK)
	})
	return f, acquisition, err
}

// Keep the original request reachable with an unresolved observed owner.
// Synchronous descriptors are mandatory; an unexpected pending result
// cannot be treated as ordinary contention or as proof of completion.
type pendingOwnedLock struct{ request *windows.Overlapped }

func (*pendingOwnedLock) Error() string { return "owned file lock I/O is pending" }
func (*pendingOwnedLock) Unwrap() error { return windows.ERROR_IO_PENDING }

func (f *Flock) tryOwnedDescriptorLocked(locked *bool, flag uint32) (bool, error) {
	request := new(windows.Overlapped)
	return f.receiveOwnedAttempt(locked, request, f.lockByte(flag, request))
}

func (f *Flock) receiveOwnedAttempt(locked *bool, request *windows.Overlapped, err error) (bool, error) {
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		f.observedPending = &pendingOwnedLock{request: request}
	}
	return f.receiveByteLock(locked, true, err)
}

func (f *Flock) try(locked *bool, flag uint32, original bool) (bool, error) {
	f.m.Lock()
	defer f.m.Unlock()
	if err := f.observedAcquireGuard(original); err != nil {
		return false, err
	}

	if *locked {
		return true, nil
	}

	if f.fh == nil {
		if err := f.setFh(f.flag); err != nil {
			return false, err
		}

		defer f.ensureFhState()
	}

	return f.tryOpenedDescriptorLocked(locked, flag, original)
}

// tryOpenedDescriptorLocked makes the original nonblocking attempt on f.fh
// with f.m held. It cannot open, replace, or close the descriptor.
func (f *Flock) tryOpenedDescriptorLocked(locked *bool, flag uint32, original bool) (bool, error) {
	return f.receiveByteLock(locked, original, f.lockByte(flag, &windows.Overlapped{}))
}

func (f *Flock) lockByte(flag uint32, request *windows.Overlapped) error {
	return windows.LockFileEx(windows.Handle(f.fh.Fd()), flag|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, request)
}

func (f *Flock) receiveByteLock(locked *bool, original bool, err error) (bool, error) {
	f.recordSingleNativeAcquire(original, err)
	if err != nil && !errors.Is(err, windows.Errno(0)) {
		if errors.Is(err, ErrorLockViolation) || errors.Is(err, windows.ERROR_IO_PENDING) {
			return false, nil
		}

		return false, err
	}

	*locked = true

	return true, nil
}
