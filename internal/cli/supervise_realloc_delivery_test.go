package cli

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestLSPReallocDeliveryCanceledBeforeSubmit(t *testing.T) {
	d := newReallocDelivery()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	applied, err := d.postAndWait(ctx, func(context.Context) error {
		t.Error("post called after cancellation")
		return nil
	})
	checkLSPReallocDeliveryResult(t, applied, err, false, context.Canceled)
	checkLSPReallocDeliveryRejected(t, d)
}

func TestLSPReallocDeliveryCanceledAfterPostBeforeClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newReallocDelivery()
		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			cancel()
			// Settle a still-pending delivery if an assertion failed.
			d.consume(func() bool { return false })
		}()

		posted := make(chan struct{})
		result := startLSPReallocDeliveryWait(ctx, d, func(context.Context) error {
			close(posted)
			return nil
		})

		synctest.Wait()
		select {
		case <-posted:
		default:
			t.Fatal("post was not called")
		}
		checkLSPReallocDeliveryWaiting(t, result)

		cancel()
		checkLSPReallocDeliverySettled(t, result, false, context.Canceled)
		checkLSPReallocDeliveryRejected(t, d)
	})
}

func TestLSPReallocDeliveryPostError(t *testing.T) {
	d := newReallocDelivery()
	postErr := errors.New("post failed")

	applied, err := d.postAndWait(t.Context(), func(context.Context) error {
		return postErr
	})
	checkLSPReallocDeliveryResult(t, applied, err, false, postErr)
	checkLSPReallocDeliveryRejected(t, d)
}

func TestLSPReallocDeliveryDuplicateAfterClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newReallocDelivery()
		calls := 0

		applied, err := d.postAndWait(t.Context(), func(context.Context) error {
			if !d.consume(func() bool {
				calls++
				checkLSPReallocDeliveryRejected(t, d)
				return true
			}) {
				t.Error("original delivery was not applied")
			}
			checkLSPReallocDeliveryRejected(t, d)
			return nil
		})

		checkLSPReallocDeliveryResult(t, applied, err, true, nil)
		if calls != 1 {
			t.Errorf("original apply called %d times, want 1", calls)
		}
	})
}

func TestLSPReallocDeliveryCanceledWhileClaimed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newReallocDelivery()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		entered := make(chan struct{})
		release := make(chan struct{})
		consumed := make(chan bool, 1)
		result := startLSPReallocDeliveryWait(ctx, d, func(context.Context) error {
			go func() {
				consumed <- d.consume(func() bool {
					close(entered)
					<-release
					return true
				})
			}()
			return nil
		})

		func() {
			defer close(release)
			synctest.Wait()
			select {
			case <-entered:
			default:
				t.Fatal("apply did not start")
			}
			checkLSPReallocDeliveryWaiting(t, result)

			cancel()
			// Let the waiter handle cancellation while apply is still blocked.
			synctest.Wait()
			checkLSPReallocDeliveryWaiting(t, result)
		}()

		checkLSPReallocDeliverySettled(t, result, true, context.Canceled)
		select {
		case applied := <-consumed:
			if !applied {
				t.Error("consume returned false after apply completed")
			}
		default:
			t.Error("consume did not finish")
		}
		checkLSPReallocDeliveryRejected(t, d)
	})
}

type lspReallocDeliveryTestResult struct {
	applied bool
	err     error
}

func startLSPReallocDeliveryWait(ctx context.Context, d *reallocDelivery, post func(context.Context) error) <-chan lspReallocDeliveryTestResult {
	result := make(chan lspReallocDeliveryTestResult, 1)
	go func() {
		applied, err := d.postAndWait(ctx, post)
		result <- lspReallocDeliveryTestResult{applied: applied, err: err}
	}()
	return result
}

func checkLSPReallocDeliveryWaiting(t *testing.T, result <-chan lspReallocDeliveryTestResult) {
	t.Helper()
	select {
	case got := <-result:
		t.Fatalf("postAndWait returned early: (%t, %v)", got.applied, got.err)
	default:
	}
}

func checkLSPReallocDeliverySettled(t *testing.T, result <-chan lspReallocDeliveryTestResult, wantApplied bool, wantErr error) {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-result:
		checkLSPReallocDeliveryResult(t, got.applied, got.err, wantApplied, wantErr)
	default:
		t.Fatal("postAndWait did not return")
	}
}

func checkLSPReallocDeliveryResult(t *testing.T, applied bool, err error, wantApplied bool, wantErr error) {
	t.Helper()
	if applied != wantApplied || !errors.Is(err, wantErr) {
		t.Errorf("postAndWait = (%t, %v), want (%t, %v)", applied, err, wantApplied, wantErr)
	}
}

func checkLSPReallocDeliveryRejected(t *testing.T, d *reallocDelivery) {
	t.Helper()
	if d.consume(func() bool {
		t.Error("rejected delivery ran apply")
		return true
	}) {
		t.Error("rejected delivery returned true")
	}
}
