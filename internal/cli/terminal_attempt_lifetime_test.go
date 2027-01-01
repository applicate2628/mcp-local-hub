package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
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
	for _, scenario := range []string{"before-entry", "wrong-pid", "after-entry", "waiter-canceled", "owner-retired", "wrapped-before-entry"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner := &process.ProvisionalProcess{}
				start := time.Unix(1000, 123).UTC()
				op := &daemonCreatorOperation{owner: owner, pid: 73, generation: 4, startedAt: start}
				r := &daemonCreatorRecords{operations: []*daemonCreatorOperation{op}}
				root := process.CreatorRootExitSnapshot{Known: true, OriginalPID: op.pid, OriginalStartedAt: start.Format(time.RFC3339Nano)}
				if scenario == "wrong-pid" {
					root.OriginalPID++
				}
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				firstCtx, stop := context.WithCancel(ctx)
				defer stop()
				forceDone := make(chan error, 1)
				admitted := 0
				go func() {
					_, err := r.completeTerminal(firstCtx, op, func(ctx context.Context) (*process.CreatorTerminalResult, error) {
						if scenario == "after-entry" {
							admitted++
						}
						<-ctx.Done()
						if scenario == "after-entry" {
							return nil, ctx.Err()
						}
						result, err := owner.TerminateCreatorAndWait(ctx)
						if scenario == "wrapped-before-entry" {
							return nil, fmt.Errorf("indirect: %w", err)
						}
						return result, err
					})
					forceDone <- err
				}()
				synctest.Wait()
				first := op.terminalAttempt
				alsoJoined := make(chan error, 1)
				go func() {
					_, err := r.completeTerminal(ctx, op, func(context.Context) (*process.CreatorTerminalResult, error) {
						t.Error("unexpected concurrent action")
						return nil, errors.New("competing entry")
					})
					alsoJoined <- err
				}()
				synctest.Wait()
				if first == nil {
					t.Fatal("no original attempt")
				}
				waitCtx, endWait := context.WithCancel(ctx)
				defer endWait()
				waitDone := make(chan error, 1)
				settled := &process.CreatorTerminalResult{}
				calls := 0
				go func() {
					_, err := r.completeObservedCreatorTerminal(waitCtx, op, owner, root, func(context.Context) (*process.CreatorTerminalResult, error) {
						calls++
						return settled, nil
					})
					waitDone <- err
				}()
				synctest.Wait()
				if scenario == "owner-retired" {
					r.mu.Lock()
					r.operations = nil
					r.mu.Unlock()
				}
				if scenario == "waiter-canceled" {
					endWait()
					synctest.Wait()
				}
				stop()
				if err := <-forceDone; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				waitErr := <-waitDone
				if err := <-alsoJoined; !errors.Is(err, context.Canceled) {
					t.Fatal("concurrent waiter received a later attempt")
				}
				if scenario == "after-entry" && admitted != 1 {
					t.Fatalf("admitted %d times", admitted)
				}
				if _, err := first.wait(ctx); !errors.Is(err, context.Canceled) {
					t.Fatal("original waiter lost its receipt")
				}
				if scenario == "before-entry" {
					if calls != 1 || waitErr != nil || op.terminal != settled {
						t.Fatalf("settlement calls=%d err=%v", calls, waitErr)
					}
				} else if calls != 0 || !errors.Is(waitErr, context.Canceled) {
					t.Fatalf("unexpected handoff calls=%d err=%v", calls, waitErr)
				}
				if scenario == "after-entry" || scenario == "wrapped-before-entry" || scenario == "before-entry" {
					result, err := r.completeTerminal(ctx, op, func(context.Context) (*process.CreatorTerminalResult, error) {
						t.Fatal("replayed terminal call")
						return nil, nil
					})
					if result != op.terminal || err != op.terminalErr {
						t.Fatal("receipt changed")
					}
				}
			})
		})
	}
}

func TestCreatorLateObserverChecksOriginalClaim(t *testing.T) {
	for _, scenario := range []string{"stale-start", "no-generation", "different-owner", "retired", "known-original"} {
		t.Run(scenario, func(t *testing.T) {
			owner := &process.ProvisionalProcess{}
			op := &daemonCreatorOperation{owner: owner, pid: 79, generation: 3, startedAt: time.Unix(99, 2).UTC()}
			r := &daemonCreatorRecords{operations: []*daemonCreatorOperation{op}}
			root := process.CreatorRootExitSnapshot{Known: true, OriginalPID: op.pid, OriginalStartedAt: op.startedAt.Format(time.RFC3339Nano)}
			dead, cancel := context.WithCancel(t.Context())
			cancel()
			_, first := r.completeTerminal(dead, op, owner.TerminateCreatorAndWait)
			if !process.CreatorTerminalCanceledBeforeEntry(first) {
				t.Fatalf("first attempt: %v", first)
			}
			switch scenario {
			case "stale-start":
				root.OriginalStartedAt = op.startedAt.Add(time.Second).Format(time.RFC3339Nano)
			case "no-generation":
				op.generation = 0
			case "different-owner":
				owner = &process.ProvisionalProcess{}
			case "retired":
				r.operations = nil
			}
			calls := 0
			receipt := &process.CreatorTerminalResult{}
			got, err := r.completeObservedCreatorTerminal(t.Context(), op, owner, root, func(context.Context) (*process.CreatorTerminalResult, error) {
				calls++
				return receipt, nil
			})
			if scenario != "known-original" {
				if calls != 0 || got != nil || err != first {
					t.Fatalf("lost original receipt: calls=%d err=%v", calls, err)
				}
				return
			}
			if got != receipt || err != nil || calls != 1 {
				t.Fatal("original did not settle")
			}
			got, err = r.completeTerminal(dead, op, func(context.Context) (*process.CreatorTerminalResult, error) { t.Fatal("replayed"); return nil, nil })
			if got != receipt || err != nil {
				t.Fatal("published outcome lost to concurrent cancellation")
			}
		})
	}
}
