package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestCreatorTerminalAttemptCanRetryOnlyProvenNotEntered(t *testing.T) {
	t.Run("actual owner canceled before entering", func(t *testing.T) {
		r := &daemonCreatorRecords{}
		op := &daemonCreatorOperation{}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var owner *process.ProvisionalProcess
		if got, err := r.completeTerminal(ctx, op, owner.TerminateCreatorAndWait); got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("first result=%v err=%v", got, err)
		}
		calls := 0
		second := errors.New("inert new attempt reached")
		if _, err := r.completeTerminal(t.Context(), op, func(context.Context) (*process.CreatorTerminalResult, error) { calls++; return nil, second }); calls != 1 || !errors.Is(err, second) {
			t.Fatalf("original retained attempt did not allow proven no-effect retry; calls=%d err=%v", calls, err)
		}
	})
	t.Run("ambiguous cancellation remains single shot", func(t *testing.T) {
		r := &daemonCreatorRecords{}
		op := &daemonCreatorOperation{}
		first := fmt.Errorf("unknown entered state: %w", context.Canceled)
		calls := 0
		finish := func(context.Context) (*process.CreatorTerminalResult, error) { calls++; return nil, first }
		if _, err := r.completeTerminal(t.Context(), op, finish); err != first {
			t.Fatal(err)
		}
		if _, err := r.completeTerminal(t.Context(), op, finish); err != first || calls != 1 {
			t.Fatalf("unknown terminal replay: calls=%d err=%v", calls, err)
		}
	})
}

func TestCreatorObservedRootOwnsTheRepeat(t *testing.T) {
	for _, valid := range []bool{true, false} {
		owner := &process.ProvisionalProcess{}
		start := time.Unix(1000, 123).UTC()
		op := &daemonCreatorOperation{owner: owner, pid: 73, generation: 4, startedAt: start}
		r := &daemonCreatorRecords{operations: []*daemonCreatorOperation{op}}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		dead, stop := context.WithCancel(ctx)
		stop()
		root := process.CreatorRootExitSnapshot{Known: true, OriginalPID: 73, OriginalStartedAt: start.Format(time.RFC3339Nano)}
		if !valid {
			root.OriginalPID++
		}
		var first *daemonCreatorTerminalAttempt
		var calls int
		second := errors.New("inert observed-root retry")
		_, err := r.completeObservedCreatorTerminal(ctx, op, owner, root, func(context.Context) (*process.CreatorTerminalResult, error) {
			calls++
			if calls == 1 {
				r.mu.Lock()
				first = op.terminalAttempt
				r.mu.Unlock()
				return owner.TerminateCreatorAndWait(dead)
			}
			return nil, second
		})
		if valid && (calls != 2 || err != second) || !valid && (calls != 1 || !process.CreatorTerminalCanceledBeforeEntry(err)) {
			t.Fatalf("valid=%t calls=%d err=%v", valid, calls, err)
		}
		if _, err := first.wait(ctx); !process.CreatorTerminalCanceledBeforeEntry(err) {
			t.Fatalf("old waiter did not retain old error: %v", err)
		}
		cancel()
	}
}
