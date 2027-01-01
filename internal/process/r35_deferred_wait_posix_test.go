//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package process

import (
	"errors"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

func TestR35ContainedLeaderReapRequiresPostSignalStart(t *testing.T) {
	child := &posixContainedChild{pid: 42}
	initializePlatformContainedWait(child)
	observed := atomic.Bool{}
	waitResult := observeContainedLeaderExit(child, func(pid int) error {
		if pid != 42 {
			t.Fatalf("observed pid=%d, want 42", pid)
		}
		observed.Store(true)
		return nil
	})
	if waitResult.err != nil || !observed.Load() {
		t.Fatalf("observation result=%+v observed=%v", waitResult, observed.Load())
	}

	reapCalls := atomic.Int32{}
	select {
	case <-child.reapDone:
		t.Fatal("leader was reaped before the post-signal start")
	default:
	}
	startContainedLeaderReap(child, func() containedWaitResult {
		reapCalls.Add(1)
		return containedWaitResult{exitCode: 7, exited: true}
	})
	select {
	case <-child.reapDone:
	case <-time.After(time.Second):
		t.Fatal("post-signal reap did not complete")
	}
	if reapCalls.Load() != 1 || child.reapResult.exitCode != 7 {
		t.Fatalf("reap calls/result=%d/%+v, want exact-one exit 7", reapCalls.Load(), child.reapResult)
	}
}

type r35ProvisionalDeferredChild struct {
	*creatorClosureUnitChild
	deferred *posixContainedChild
	result   containedWaitResult
}

func (c *r35ProvisionalDeferredChild) terminate(timeout uint32) error {
	if err := c.creatorClosureUnitChild.terminate(timeout); err != nil {
		return err
	}
	// Inject the command wait after the synthetic group signal. The
	// production deferred reap must consume this retained result.
	startContainedLeaderReap(c.deferred, func() containedWaitResult { return c.result })
	return nil
}

func (c *r35ProvisionalDeferredChild) reapBy(deadline time.Time) (containedWaitResult, bool) {
	return c.deferred.reapBy(deadline)
}

func TestTerminateAndWaitObservedDeferredReapRetainsObservationFailure(t *testing.T) {
	exitErr := &exec.ExitError{} // A direct nonzero status; no child is started.
	for _, tc := range []struct {
		name       string
		observeErr error
	}{
		{name: "direct-exit"},
		{name: "joined-observation-failure", observeErr: errors.New("synthetic exit observation failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, owner := creatorClosureUnitFixture(creatorExitObservation{known: true, code: 17})
			deferred := &posixContainedChild{pid: 42}
			initializePlatformContainedWait(deferred)
			owner.waitFn = func() containedWaitResult {
				return observeContainedLeaderExit(deferred, func(int) error { return tc.observeErr })
			}
			p.owner = &r35ProvisionalDeferredChild{
				creatorClosureUnitChild: owner,
				deferred:                deferred,
				result:                  containedWaitResult{exitCode: 17, exited: true, err: exitErr},
			}

			observed, err := p.terminateAndWaitObserved(time.Second)
			select {
			case <-deferred.reapDone:
			case <-time.After(time.Second):
				t.Fatal("deferred producer did not publish its wait result")
			}

			var wantErr error
			var wantCloses int32 = 1
			if tc.observeErr != nil {
				wantErr = deferred.reapResult.err
				wantCloses = 0
				joined, ok := wantErr.(interface{ Unwrap() []error })
				if !ok {
					t.Fatalf("expected the producer's joined wait error, got %T", wantErr)
				}
				causes := joined.Unwrap()
				if len(causes) != 2 || causes[0] == nil || causes[0] == exitErr || causes[1] != exitErr {
					t.Fatal("the producer did not preserve both observation and command-exit outcomes")
				}
			}
			wantClosed := wantCloses != 0
			if observed != wantClosed || err != wantErr || p.closeAttempted != wantClosed || owner.closes.Load() != wantCloses {
				t.Fatalf("observed=%t exact deferred error=%t close attempted=%t closes=%d",
					observed, err == wantErr, p.closeAttempted, owner.closes.Load())
			}
		})
	}
}
