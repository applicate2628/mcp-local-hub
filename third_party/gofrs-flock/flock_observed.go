// Copyright 2026 mcp-local-hub contributors.
// Same pinned gofrs/flock owner extension; original BSD license applies.
package flock

import (
	"context"
	"errors"
	"os"
	"runtime"
	"time"
)

type AcquisitionObservation struct {
	Generation           uint64
	Attempted            bool
	Returned             bool
	Held                 bool
	FilesOpened          uint64
	FileCloseAttempts    uint64
	FilesClosed          uint64
	AllocatedFilesClosed bool
	AcquireError         error
	Pending              bool
	Error                error
}

type ReleaseObservation struct {
	Generation             uint64
	AcquisitionAttempted   bool
	AcquisitionReturned    bool
	HeldAtRelease          bool
	LegacyReleaseAttempted bool
	UnlockAttempted        bool
	UnlockReturned         bool
	UnlockError            error
	FileCloseAttempted     bool
	FileCloseReturned      bool
	FileCloseError         error
	FilesOpened            uint64
	FileCloseAttempts      uint64
	FilesClosed            uint64
	AllocatedFilesClosed   bool
	Complete               bool
	Pending                bool
	Error                  error
}

type observedAcquisition struct {
	generation                              uint64
	attempted, returned                     bool
	singleAttempt                           bool
	nativeAcquireErr                        error
	held                                    bool
	filesOpened, closeAttempts, filesClosed uint64
	closeErr                                error
	failedCloseOwner                        *os.File
	release                                 *ReleaseObservation
	legacyReleaseAttempted                  bool
	legacyReleaseReturned                   bool
	legacyReleaseErr                        error
}

// TryLockContextObserved uses the same platform TryLock implementation. Every
// allocated descriptor is counted by setFh/resetFh, including busy/error and
// POSIX reopen branches. Legacy returns keep their original error semantics.
func (f *Flock) TryLockContextObserved(ctx context.Context, retryDelay time.Duration) (AcquisitionObservation, error) {
	return f.acquireObserved(ctx, false, func() (bool, error) {
		return tryCtx(ctx, f.tryLockObserved, retryDelay)
	})
}

// TryLockObserved performs exactly one nonblocking original Windows attempt.
// Cancellation after the attempt retains the actual held or partial owner.
func (f *Flock) TryLockObserved(ctx context.Context) (AcquisitionObservation, error) {
	if runtime.GOOS != "windows" {
		return AcquisitionObservation{}, errors.ErrUnsupported
	}
	return f.acquireObserved(ctx, true, func() (bool, error) {
		return f.tryLockObserved()
	})
}

// Record the original Windows status before the platform maps busy to false.
func (f *Flock) recordSingleNativeAcquire(original bool, cause error) {
	if original && f.observed != nil && f.observed.singleAttempt && !f.observed.returned {
		f.observed.nativeAcquireErr = cause
	}
}

func (f *Flock) acquireObserved(ctx context.Context, single bool, attempt func() (bool, error)) (AcquisitionObservation, error) {
	if f == nil || ctx == nil {
		return AcquisitionObservation{}, errors.New("observed flock/context required")
	}
	if err := ctx.Err(); err != nil {
		return AcquisitionObservation{}, err
	}
	return f.acquireObservedAttempt(ctx, single, attempt)
}

// acquireObservedAttempt also admits an owned-file attempt whose cancellation
// check must follow adoption so the original close can be observed.
func (f *Flock) acquireObservedAttempt(ctx context.Context, single bool, attempt func() (bool, error)) (AcquisitionObservation, error) {
	f.m.Lock()
	if f.observed != nil && (!f.observed.returned || f.observed.release == nil && (single || f.observed.singleAttempt)) {
		f.m.Unlock()
		return AcquisitionObservation{}, errors.New("observed acquisition already entered")
	}
	if f.observedPending != nil {
		err := f.observedPending
		f.m.Unlock()
		return AcquisitionObservation{}, err
	}
	if f.fh != nil || f.l || f.r {
		f.m.Unlock()
		return AcquisitionObservation{}, errors.New("preexisting or unresolved flock ownership cannot become observed acquisition")
	}
	f.observedGeneration++
	f.observed = &observedAcquisition{generation: f.observedGeneration, attempted: true, singleAttempt: single}
	f.m.Unlock()
	held, acquireErr := attempt()
	f.m.Lock()
	defer f.m.Unlock()
	state := f.observed
	state.returned = true
	state.held = held
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	err := errors.Join(acquireErr, state.closeErr, ctxErr)
	view := AcquisitionObservation{Generation: state.generation, Attempted: true, Returned: true, Held: held, FilesOpened: state.filesOpened, FileCloseAttempts: state.closeAttempts, FilesClosed: state.filesClosed, AllocatedFilesClosed: !held && state.filesOpened == state.filesClosed && state.closeErr == nil, Error: err}
	if !held && (f.fh != nil || state.closeErr != nil) {
		f.observedPending = errors.Join(f.observedPending, errors.New("observed acquisition resource closure incomplete"))
		err = errors.Join(err, f.observedPending)
		view.Error = err
	}
	if single {
		view.AcquireError = state.nativeAcquireErr
		if view.AcquireError == nil {
			view.AcquireError = acquireErr
		}
		view.Pending = f.observedPending != nil
	}
	return view, err
}

// withOwnedTryRLockObserved owns the one transferred file. The platform attempt
// runs with f.m held and must never open, replace, or close f.fh.
func withOwnedTryRLockObserved(ctx context.Context, file *os.File, body func() error, attempt func(*Flock) (bool, error), notHeld error) (release ReleaseObservation, err error) {
	if file == nil {
		return release, errors.New("owned read flock file required")
	}
	f := new(Flock) // Fresh, pathless, and never exposed to the caller.
	var acquisition AcquisitionObservation
	defer func() {
		var releaseErr error
		release, releaseErr = f.ReleaseObserved()
		err = errors.Join(err, releaseErr)
		if err == nil && ctx != nil {
			err = ctx.Err()
		}
		if err == nil && !acquisition.Held {
			err = acquisition.AcquireError
			if err == nil {
				err = notHeld
			}
		}
	}()
	acquisition, err = f.acquireOwnedFileObserved(ctx, file, func(owner *Flock) (bool, error) {
		if body == nil {
			return false, errors.New("owned read flock body required")
		}
		return attempt(owner)
	})
	if err == nil && acquisition.Held {
		if err = ctx.Err(); err == nil {
			err = body()
		}
	}
	return
}

// acquireOwnedFileObserved takes custody before checking cancellation. Only
// fresh pathless owners use it; no attempt reopens a file by name.
func (f *Flock) acquireOwnedFileObserved(ctx context.Context, file *os.File, attempt func(*Flock) (bool, error)) (AcquisitionObservation, error) {
	return f.acquireObservedAttempt(ctx, true, func() (bool, error) {
		f.m.Lock()
		defer f.m.Unlock()
		f.fh = file
		f.observed.filesOpened++ // Count the one descriptor transferred in.
		defer f.ensureFhState()

		if ctx == nil {
			return false, errors.New("owned flock context required")
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		held, err := attempt(f)
		return held, errors.Join(err, f.observedPending)
	})
}

// ReleaseObserved captures one native unlock and one actual close per allocated
// file, then caches the result for this acquisition. An uncertain descriptor is
// never retried or used for another acquisition.
func (f *Flock) ReleaseObserved() (ReleaseObservation, error) {
	if f == nil {
		return ReleaseObservation{}, errors.New("observed flock owner required")
	}
	f.m.Lock()
	defer f.m.Unlock()
	state := f.observed
	if state == nil || !state.attempted || !state.returned {
		return ReleaseObservation{}, errors.New("original observed acquisition required")
	}
	if state.release != nil {
		if f.fh != nil || f.l || f.r {
			return ReleaseObservation{}, errors.New("substituted legacy flock ownership cannot reuse observed release")
		}
		return *state.release, state.release.Error
	}
	view := ReleaseObservation{Generation: state.generation, AcquisitionAttempted: true, AcquisitionReturned: true, HeldAtRelease: state.held}
	if state.legacyReleaseAttempted {
		view.LegacyReleaseAttempted = true
		view.UnlockAttempted, view.UnlockReturned, view.UnlockError = true, state.legacyReleaseReturned, state.legacyReleaseErr
		f.observedPending = errors.Join(f.observedPending, state.legacyReleaseErr, errors.New("legacy release cannot mint an observed acquisition closure"))
		if f.fh != nil {
			f.resetFh()
			f.l = false
			f.r = false
		}
	} else if state.held && f.fh != nil && (f.l || f.r) {
		view.UnlockAttempted = true
		// resetFh records the close outcome separately on state.
		view.UnlockError, _ = f.unlockLocked()
		view.UnlockReturned = true
		if view.UnlockError != nil {
			f.observedPending = errors.Join(f.observedPending, view.UnlockError)
			f.resetFh()
			f.l = false
			f.r = false
		}
	} else if f.fh != nil {
		f.resetFh()
	}
	view.FilesOpened, view.FileCloseAttempts, view.FilesClosed = state.filesOpened, state.closeAttempts, state.filesClosed
	view.FileCloseAttempted = state.closeAttempts > 0
	view.FileCloseReturned = state.closeAttempts > 0
	view.FileCloseError = state.closeErr
	view.AllocatedFilesClosed = state.filesOpened == state.filesClosed && state.closeErr == nil && f.fh == nil
	view.Complete = !state.legacyReleaseAttempted && state.held && view.UnlockAttempted && view.UnlockReturned && view.UnlockError == nil && state.filesOpened > 0 && view.AllocatedFilesClosed
	view.Error = errors.Join(view.UnlockError, view.FileCloseError, f.observedPending)
	if state.held && !view.Complete && view.Error == nil {
		view.Error = errors.New("original observed release incomplete")
		f.observedPending = view.Error
	}
	view.Pending = view.Error != nil
	state.release = &view
	return view, view.Error
}

func (f *Flock) observedAcquireGuard(original bool) error {
	if f.observedPending != nil {
		return f.observedPending
	}
	if !original && f.observed != nil && f.observed.release == nil {
		return errors.New("original observed acquisition must settle before legacy acquisition")
	}
	if original && (f.observed == nil || f.observed.returned) {
		return errors.New("original observed acquisition is not entered")
	}
	return nil
}

func (f *Flock) unlockLegacyLocked() error {
	state := f.observed
	if state != nil && state.release == nil {
		state.legacyReleaseAttempted = true
	}
	unlockErr, closeErr := f.unlockLocked()
	if state != nil && state.release == nil {
		state.legacyReleaseReturned = true
		state.legacyReleaseErr = errors.Join(state.legacyReleaseErr, unlockErr)
	}
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
