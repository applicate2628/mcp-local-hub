package cli

import (
	"context"
	"sync/atomic"
	"time"
)

const (
	reallocDeliveryPending uint32 = iota
	reallocDeliveryClaimed
	reallocDeliveryAbandoned
)

type reallocDelivery struct {
	state   atomic.Uint32
	postCtx atomic.Pointer[context.Context]
	done    chan struct{}
	applied bool
}

func newReallocDelivery() *reallocDelivery {
	return &reallocDelivery{done: make(chan struct{})}
}

func reallocDeliveryContextErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The deadline timer may not have run yet.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (d *reallocDelivery) postContextErr() error {
	if ctx := d.postCtx.Load(); ctx != nil {
		return reallocDeliveryContextErr(*ctx)
	}
	return nil
}

func (d *reallocDelivery) abandon() bool {
	if !d.state.CompareAndSwap(reallocDeliveryPending, reallocDeliveryAbandoned) {
		return false
	}
	close(d.done)
	return true
}

func (d *reallocDelivery) consume(apply func() bool) bool {
	if d.postContextErr() != nil {
		d.abandon()
		return false
	}
	if !d.state.CompareAndSwap(reallocDeliveryPending, reallocDeliveryClaimed) {
		return false
	}
	defer close(d.done)

	// Claim won. Cancellation may no longer veto the controller's settlement.
	d.applied = apply()
	return d.applied
}

func (d *reallocDelivery) postAndWait(ctx context.Context, post func(context.Context) error) (applied bool, err error) {
	postCtx, cancel := context.WithTimeout(ctx, reconcileHandlerTimeout)
	defer cancel()
	d.postCtx.Store(&postCtx)

	err = reallocDeliveryContextErr(postCtx)
	if err == nil {
		err = post(postCtx)
	}
	if err == nil {
		select {
		case <-d.done:
			return d.applied, reallocDeliveryContextErr(postCtx)
		case <-postCtx.Done():
			err = postCtx.Err()
		}
	}

	if d.abandon() {
		return false, err
	}

	// Both abandonment and claim settlement signal done.
	<-d.done
	return d.applied, err
}
