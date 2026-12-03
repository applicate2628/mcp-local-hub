package daemon

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsolatedStdioDiagnosticDoesNotRetainLaterWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var observations atomic.Int32
	newOwner := func() *IsolatedStdioSessions {
		return &IsolatedStdioSessions{
			limits:   IsolatedStdioLimits{TreeCost: 8, Teardown: time.Second, EOFGrace: time.Millisecond},
			sessions: make(map[string]*isolatedStdioSession), changed: make(chan struct{}),
			observe: func(IsolatedStdioSettlementDiagnostic) {
				if observations.Add(1) == 1 {
					close(entered)
				}
				<-release
			},
		}
	}
	p, other := newOwner(), newOwner()
	retire := func(p *IsolatedStdioSessions, i uint64) (*IsolatedStdioRetirement, <-chan struct{}) {
		start, cancelStart := context.WithCancel(ctx)
		s := &isolatedStdioSession{
			owner: p, host: &StdioHost{}, sid: fmt.Sprint(i), sequence: i, startCtx: start, cancelStart: cancelStart,
			stopSession: func() bool { return true }, revoked: make(chan struct{}), launchDone: make(chan struct{}), receiptDone: make(chan struct{}),
		}
		p.mu.Lock()
		p.sessions[s.sid] = s
		p.reserved += p.limits.TreeCost
		p.mu.Unlock()
		receipt := p.Retirement(s.sid)
		s.retire()
		close(s.launchDone)
		done := make(chan struct{})
		go func() { defer close(done); s.run() }()
		return receipt, done
	}
	checkReceipt := func(r *IsolatedStdioRetirement) {
		t.Helper()
		got, err := r.Await(ctx)
		if err != nil || !got.Complete() || !got.NoNativeAttempt {
			t.Fatalf("owned settlement changed: %v", err)
		}
	}
	first, firstDone := retire(p, 1)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first diagnostic sink was not reached")
	}
	checkReceipt(first)
	for n := uint64(2); n <= 4; n++ {
		owner := p
		if n%2 != 0 {
			owner = other
		}
		r, done := retire(owner, n)
		checkReceipt(r)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("a settled session worker waited on another diagnostic record")
		}
	}
	for _, owner := range []*IsolatedStdioSessions{p, other} {
		owner.mu.Lock()
		leftover := owner.reserved != 0 || len(owner.sessions) != 0
		owner.mu.Unlock()
		if leftover {
			t.Fatal("diagnostics retained session capacity")
		}
	}
	if observations.Load() != 1 {
		t.Fatal("new writes started while the sink was held")
	}
	unblock()
	select {
	case <-firstDone:
	case <-ctx.Done():
		t.Fatal("first worker did not finish after sink release")
	}
	r, done := retire(other, 5)
	checkReceipt(r)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("subsequent healthy diagnostic did not finish")
	}
	if observations.Load() != 2 {
		t.Fatal("diagnostic sender did not recover after sink release")
	}
}
