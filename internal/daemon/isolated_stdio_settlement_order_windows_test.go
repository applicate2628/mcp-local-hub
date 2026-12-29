//go:build windows

package daemon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type settlementDiagnosticGate func([]byte) (int, error)

func (f settlementDiagnosticGate) Write(data []byte) (int, error) {
	return f(data)
}

func TestOwnedIsolatedStdioBlockedSettlementDiagnostic(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var writes atomic.Int32
	unblock := sync.OnceFunc(func() { close(release) })
	diagnostics := &isolatedStdioDiagnostics{writer: settlementDiagnosticGate(func(data []byte) (int, error) {
		if strings.HasPrefix(string(data), "stdio mode=private stage=settlement ") && writes.Add(1) == 1 {
			close(entered)
			<-release
		}
		return len(data), nil
	})}
	p, _, workers := nativeIsolatedStdio(t, "cooperative", 1, diagnostics)
	other, _, otherWorkers := nativeIsolatedStdio(t, "cooperative", 1, diagnostics)
	defer unblock()

	sid := ownedIsolatedInit(t, p, "hub")
	first := p.Retirement(sid)
	if first == nil {
		t.Fatal("missing original receipt holder")
	}
	original, _, known := first.s.host.NativeExit()
	if !known || !original.Known || original.PID <= 0 || original.NativeBirthFILETIME == 0 {
		t.Fatalf("missing original process generation: %+v", original)
	}
	if w := ownedIsolatedRequest(p, http.MethodPost, "hub", "", privateInitFixture); w.Code != http.StatusTooManyRequests {
		t.Fatalf("occupied capacity admitted a second process: status=%d", w.Code)
	}
	if w := ownedIsolatedRequest(p, http.MethodDelete, "hub", sid, ""); w.Code != http.StatusNoContent {
		t.Fatalf("failed to retire original session: status=%d", w.Code)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("settlement diagnostic did not reach the blocked writer")
	}
	select {
	case <-first.s.receiptDone:
	default:
		t.Fatal("blocked settlement diagnostic delayed the original receipt")
	}
	got, err := first.Await(t.Context())
	if err != nil || !got.Complete() || got.OriginalIdentity != original {
		t.Fatalf("settlement lost the original process generation: receipt=%+v / %v, want %+v", got, err, original)
	}
	if p.Retirement(sid) != nil {
		t.Fatal("blocked diagnostic retained the original session")
	}

	replacement := ownedIsolatedInit(t, p, "hub")
	replacementHolder := p.Retirement(replacement)
	replacementReceipt := ownedIsolatedRetire(t, p, "hub", replacement)
	workers.join(t, replacementHolder)
	if replacementReceipt.OriginalIdentity == original {
		t.Fatal("replacement reused the original process generation")
	}
	external := ownedIsolatedInit(t, other, "hub")
	externalHolder := other.Retirement(external)
	ownedIsolatedRetire(t, other, "hub", external)
	otherWorkers.join(t, externalHolder)
	if got := writes.Load(); got != 1 {
		t.Fatalf("started %d writes while the first diagnostic writer was held", got)
	}
	closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.Close(closeCtx); err != nil {
		t.Fatalf("blocked diagnostic affected close: %v", err)
	}
	if got, err := first.Await(t.Context()); err != nil || !got.Complete() || got.OriginalIdentity != original {
		t.Fatalf("replacement changed the original receipt: %+v / %v", got, err)
	}

	unblock()
	workers.join(t, first)
}

func TestIsolatedStdioSettlementDiagnosticBoundsBlockedWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var writes atomic.Int32
	diagnostics := &isolatedStdioDiagnostics{writer: settlementDiagnosticGate(func(data []byte) (int, error) {
		if !strings.HasPrefix(string(data), "stdio mode=private stage=settlement ") {
			return len(data), nil
		}
		if writes.Add(1) == 1 {
			close(entered)
		}
		<-release
		return 0, io.ErrClosedPipe
	})}
	var workers []<-chan struct{}
	defer func() {
		unblock()
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, worker := range workers {
			if err := originalJoin(cleanup, worker); err != nil {
				t.Errorf("settlement worker did not join after releasing the writer: %v", err)
				return
			}
		}
	}()

	newOwner := func(diagnostics *isolatedStdioDiagnostics) *IsolatedStdioSessions {
		return &IsolatedStdioSessions{
			limits:                IsolatedStdioLimits{TreeCost: 2, Teardown: time.Second, EOFGrace: time.Millisecond},
			sessions:              make(map[string]*isolatedStdioSession),
			changed:               make(chan struct{}),
			settlementDiagnostics: diagnostics,
		}
	}
	retire := func(owner *IsolatedStdioSessions) (*IsolatedStdioRetirement, <-chan struct{}) {
		t.Helper()
		start, cancelStart := context.WithCancel(ctx)
		s := &isolatedStdioSession{
			owner: owner, host: &StdioHost{}, sid: "no-native-attempt",
			startCtx: start, cancelStart: cancelStart, launchDone: make(chan struct{}),
			revoked: make(chan struct{}), receiptDone: make(chan struct{}),
		}
		owner.mu.Lock()
		if owner.reserved != 0 || len(owner.sessions) != 0 {
			owner.mu.Unlock()
			cancelStart()
			t.Fatal("prior retirement kept capacity")
		}
		owner.sessions[s.sid] = s
		owner.reserved += owner.limits.TreeCost
		owner.mu.Unlock()
		receipt := owner.Retirement(s.sid)
		s.retire()
		close(s.launchDone)
		done := make(chan struct{})
		workers = append(workers, done)
		go func() {
			defer close(done)
			s.run()
		}()
		return receipt, done
	}
	checkReceipt := func(receipt *IsolatedStdioRetirement) {
		t.Helper()
		got, err := receipt.Await(ctx)
		if err != nil || !got.Complete() || !got.NoNativeAttempt {
			t.Fatalf("missing completed no-attempt receipt: %+v / %v", got, err)
		}
	}
	checkWorker := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("a settled session worker waited on another diagnostic write")
		}
	}

	firstOwner, secondOwner := newOwner(diagnostics), newOwner(diagnostics)
	first, firstDone := retire(firstOwner)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first settlement diagnostic did not reach the writer")
	}
	checkReceipt(first)
	for _, owner := range []*IsolatedStdioSessions{firstOwner, secondOwner, firstOwner} {
		receipt, done := retire(owner)
		checkReceipt(receipt)
		checkWorker(done)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("started %d writes while the first writer was held", got)
	}

	var independentWrites atomic.Int32
	independent := &isolatedStdioDiagnostics{writer: settlementDiagnosticGate(func(data []byte) (int, error) {
		independentWrites.Add(1)
		return len(data), nil
	})}
	receipt, done := retire(newOwner(independent))
	checkReceipt(receipt)
	checkWorker(done)
	if got := independentWrites.Load(); got != 1 {
		t.Fatalf("a blocked fixture suppressed another fixture's diagnostic: %d writes", got)
	}

	unblock()
	checkWorker(firstDone)
	checkReceipt(first)

	later, done := retire(secondOwner)
	checkReceipt(later)
	checkWorker(done)
	if got := writes.Load(); got != 2 {
		t.Fatalf("diagnostics did not resume after the writer returned an error: %d writes", got)
	}
}
