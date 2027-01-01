package process

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestCreatorTerminalPreAdmissionCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	cancel()
	g := newOriginalMemberCustody()
	_, err := g.beginTerminal(ctx)
	if !CreatorTerminalCanceledBeforeEntry(err) || !errors.Is(err, context.Canceled) || g.sealed || g.terminalBound {
		t.Fatalf("before admission: %v", err)
	}
	if CreatorTerminalCanceledBeforeEntry(errors.Join(err, context.DeadlineExceeded)) {
		t.Fatal("mixed result authorized another attempt")
	}
	_, err = (*ProvisionalProcess)(nil).CompleteCreatorAfterExit(ctx, true)
	if !CreatorTerminalCanceledBeforeEntry(err) {
		t.Fatalf("natural exit: %v", err)
	}
}

func TestCreatorTerminalSealedAttemptCannotRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newOriginalMemberCustody()
		leave, err := g.enterQuery(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer leave()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := g.beginTerminal(ctx); done <- err }()
		synctest.Wait()
		cancel()
		err = <-done
		if !errors.Is(err, ErrOriginalMemberBorrowPending) || CreatorTerminalCanceledBeforeEntry(err) || !g.sealed || !g.terminalBound {
			t.Fatalf("after seal: %v", err)
		}
		leave()
		later, stop := context.WithTimeout(t.Context(), time.Minute)
		defer stop()
		if permit, err := g.beginTerminal(later); permit != nil || err == nil || CreatorTerminalCanceledBeforeEntry(err) {
			t.Fatalf("original deadline renewed: %v", err)
		}
	})
}

// Signal that beginTerminal has observed a live context before it takes the
// custody lock. The test, which already holds that lock, then cancels.
type terminalAdmissionBarrier struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (b *terminalAdmissionBarrier) Deadline() (time.Time, bool) {
	deadline, ok := b.Context.Deadline()
	b.once.Do(func() { close(b.checked) })
	return deadline, ok
}
func TestCreatorTerminalCancelAtCustodyLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := &terminalAdmissionBarrier{Context: ctx, checked: make(chan struct{})}
	g := newOriginalMemberCustody()
	g.mu.Lock()
	done := make(chan error, 1)
	go func() { permit, err := g.beginTerminal(b); permit.finish(); done <- err }()
	select {
	case <-b.checked:
	case <-ctx.Done():
		g.mu.Unlock()
		<-done
		t.Fatal("caller never reached admission")
	}
	cancel()
	g.mu.Unlock()
	err := <-done
	if !CreatorTerminalCanceledBeforeEntry(err) || g.sealed || g.terminalBound {
		t.Fatalf("canceled admission: sealed=%t bound=%t err=%v", g.sealed, g.terminalBound, err)
	}
}
