package api

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/clients"
)

// ErrLockReleaseUnconfirmed classifies an API lock release whose native unlock
// or descriptor close could not be confirmed. Later acquires of the same leaf
// fail fast rather than treating that uncertainty as ordinary contention.
var ErrLockReleaseUnconfirmed = errors.New("lock release could not be confirmed; this process will not reuse the lock leaf")

// ErrAppliedLockReleaseUnconfirmed is the public, path-free disposition for a
// mutation that reached durable storage before its lock release became
// unconfirmed. Composition roots may project the committed result while still
// warning that this process must not touch the poisoned leaf again.
var ErrAppliedLockReleaseUnconfirmed = errors.New("durable mutation applied before lock release became unconfirmed")

// appliedLockReleaseUnconfirmedError distinguishes a poisoned lock leaf after
// its owning mutation reached durable storage.  Callers use this distinction to
// commit the truthful durable prefix instead of attempting compensations that
// would re-acquire the same leaf in this process.
type appliedLockReleaseUnconfirmedError struct {
	cause error
}

func (e *appliedLockReleaseUnconfirmedError) Error() string {
	return fmt.Sprintf("durable mutation applied before lock release became unconfirmed: %v", e.cause)
}

func (e *appliedLockReleaseUnconfirmedError) Unwrap() []error {
	return []error{ErrAppliedLockReleaseUnconfirmed, e.cause}
}

func markAppliedLockReleaseUnconfirmed(err error) error {
	if err == nil || !errors.Is(err, ErrLockReleaseUnconfirmed) {
		return err
	}
	return &appliedLockReleaseUnconfirmedError{cause: err}
}

func isAppliedLockReleaseUnconfirmed(err error) bool {
	return errors.Is(err, ErrAppliedLockReleaseUnconfirmed)
}

// IsAppliedLockReleaseUnconfirmed is the composition-root projection of the
// ledger's durable-write disposition.  Callers use it to keep a committed
// prefix instead of compensating through the same poisoned lock leaf.
func IsAppliedLockReleaseUnconfirmed(err error) bool {
	return isAppliedLockReleaseUnconfirmed(err)
}

// flockUnlockFn is the shared release fault-injection seam for ledgered API
// flocks.
var flockUnlockFn = func(fl *flock.Flock) error { return fl.Unlock() }

var (
	unconfirmedLockReleasesMu sync.Mutex
	unconfirmedLockReleases   = map[string]error{}
	ledgeredLeafGates         sync.Map // map[string]*sync.Mutex
)

func ledgeredLeafGate(lockPath string) *sync.Mutex {
	gate, _ := ledgeredLeafGates.LoadOrStore(lockPath, &sync.Mutex{})
	return gate.(*sync.Mutex)
}

// A later owner may fail while an independent contender is settling its
// pins. Preserve all custody but continue to report only the original cause.
type lockReleaseCustody interface {
	error
	retainLockCustody()
}

type retainedLockReleases struct {
	error
	later []lockReleaseCustody
}

func (r *retainedLockReleases) Unwrap() error { return r.error }

func recordUnconfirmedLockRelease(lockPath string, cause error) error {
	unconfirmedLockReleasesMu.Lock()
	if first, exists := unconfirmedLockReleases[lockPath]; !exists {
		unconfirmedLockReleases[lockPath] = cause
	} else if custody, ok := cause.(lockReleaseCustody); ok {
		r, ok := first.(*retainedLockReleases)
		if !ok {
			r = &retainedLockReleases{error: first}
			unconfirmedLockReleases[lockPath] = r
		}
		r.later = append(r.later, custody)
	}
	unconfirmedLockReleasesMu.Unlock()
	return fmt.Errorf("%w: %s: %w", ErrLockReleaseUnconfirmed, lockPath, cause)
}

func unconfirmedLockRelease(lockPath string) error {
	unconfirmedLockReleasesMu.Lock()
	cause, exists := unconfirmedLockReleases[lockPath]
	unconfirmedLockReleasesMu.Unlock()
	if !exists {
		return nil
	}
	return fmt.Errorf("%w: %s: %w", ErrLockReleaseUnconfirmed, lockPath, cause)
}

// ReleaseAndJoin attempts release and joins a failure without substituting for
// the caller's primary result.
func ReleaseAndJoin(err *error, release func() error, what string) {
	if release == nil {
		return
	}
	if releaseErr := release(); releaseErr != nil {
		*err = errors.Join(*err, fmt.Errorf("%s: %w", what, releaseErr))
	}
}

// releaseAndJoinApplied is the single mutation-owner spelling for a ledgered
// release.  A caller supplies applied only after its final durable forward
// state stands; the ledger continues to own one-shot release and poisoning.
func releaseAndJoinApplied(err *error, release func() error, what string, applied bool) {
	if release == nil {
		return
	}
	if releaseErr := release(); releaseErr != nil {
		*err = errors.Join(*err, fmt.Errorf("%s: %w", what, releaseErr))
		if applied && errors.Is(releaseErr, ErrLockReleaseUnconfirmed) {
			*err = markAppliedLockReleaseUnconfirmed(*err)
		}
	}
}

var errExistingLedgeredStateReadBusy = errors.New("existing state read owner is busy")

// withExistingLedgeredStateRead borrows the same leaf as the writer through
// the existing non-creating native reader. Only that owner's unconfirmed
// release poisons its ledger entry, never a nested visitor failure.
func withExistingLedgeredStateRead(ctx context.Context, path string, maxBytes int64, visit func([]byte) error) error {
	return withExistingLedgeredStateReadUsing(ctx, path, maxBytes, visit, withExistingLockedConfig)
}

type existingLockedStateRead func(context.Context, string, int64, func([]byte) error) error

func withExistingLedgeredStateReadUsing(ctx context.Context, path string, maxBytes int64, visit func([]byte) error, read existingLockedStateRead) error {
	if ctx == nil || visit == nil || read == nil {
		return errors.New("existing state read requires a context and visitor")
	}
	lockPath := supervisorIntentLockPath(path)
	gate := ledgeredLeafGate(lockPath)
	if !gate.TryLock() {
		return errExistingLedgeredStateReadBusy
	}
	defer gate.Unlock()
	if err := unconfirmedLockRelease(lockPath); err != nil {
		return err
	}
	var bodyErr error
	readErr := read(ctx, path, maxBytes, func(raw []byte) error {
		bodyErr = visit(raw)
		return nil
	})
	if errors.Is(readErr, clients.ErrConfigLockReleaseUnconfirmed) {
		readErr = recordUnconfirmedLockRelease(lockPath, readErr)
	}
	return errors.Join(readErr, bodyErr, ctx.Err())
}

func lockLeafLedgered(lockPath string) (func() error, error) {
	return lockLeafLedgeredWithUnlock(lockPath, flockUnlockFn)
}

func lockLeafLedgeredWithUnlock(lockPath string, unlockFn func(*flock.Flock) error) (func() error, error) {
	gate := ledgeredLeafGate(lockPath)
	gate.Lock()
	if ghost := unconfirmedLockRelease(lockPath); ghost != nil {
		gate.Unlock()
		return nil, ghost
	}
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		gate.Unlock()
		return nil, err
	}
	return newLedgeredFlockReleaseWithUnlock(fl, lockPath, gate.Unlock, unlockFn), nil
}

func tryLockLeafLedgered(lockPath string) (func() error, bool, error) {
	return tryLockLeafLedgeredWithUnlock(lockPath, flockUnlockFn)
}

func tryLockLeafLedgeredWithUnlock(lockPath string, unlockFn func(*flock.Flock) error) (func() error, bool, error) {
	return tryLockLeafLedgeredAs(lockPath, lockPath, unlockFn)
}

// A normalized ledger key never replaces the actual path passed to the OS.
func tryLockLeafLedgeredAs(lockPath, key string, unlockFn func(*flock.Flock) error) (func() error, bool, error) {
	gate := ledgeredLeafGate(key)
	if !gate.TryLock() {
		return nil, false, nil
	}
	if ghost := unconfirmedLockRelease(key); ghost != nil {
		gate.Unlock()
		return nil, false, ghost
	}
	fl := flock.New(lockPath)
	locked, err := fl.TryLock()
	if err != nil {
		gate.Unlock()
		return nil, false, err
	}
	if !locked {
		gate.Unlock()
		return nil, false, nil
	}
	return newLedgeredFlockReleaseWithUnlock(fl, key, gate.Unlock, unlockFn), true, nil
}

func newLedgeredFlockRelease(fl *flock.Flock, lockPath string, releaseGate func()) func() error {
	return newLedgeredFlockReleaseWithUnlock(fl, lockPath, releaseGate, flockUnlockFn)
}

func newLedgeredFlockReleaseWithUnlock(fl *flock.Flock, lockPath string, releaseGate func(), unlockFn func(*flock.Flock) error) func() error {
	var once sync.Once
	var outcome error
	return func() error {
		once.Do(func() {
			defer releaseGate()
			if err := unlockFn(fl); err != nil {
				outcome = recordUnconfirmedLockRelease(lockPath, err)
			}
		})
		return outcome
	}
}
