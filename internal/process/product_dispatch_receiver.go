package process

import (
	"context"
	"errors"
	"os"
)

var errProductDispatchDeadlineRequired = errors.New("Product dispatch receipt requires a context deadline")

// ReceiveProductDispatchFrame takes ownership of the private os.Pipe reader
// and closes it on every return, including preflight refusal. The producer
// owns its writer and must close it after writing one frame. A decoded record
// carries identity data only: this function does not validate who sent it or
// grant readiness or termination authority.
func ReceiveProductDispatchFrame(ctx context.Context, reader *os.File) (ProductDispatchIdentity, error) {
	var identity ProductDispatchIdentity
	err := withProductDispatchFile(ctx, reader, func() error {
		var err error
		identity, err = DecodeProductDispatchFrame(reader)
		return err
	})
	if err != nil {
		return ProductDispatchIdentity{}, err
	}
	return identity, nil
}

func withProductDispatchFile(ctx context.Context, file *os.File, exchange func() error) (retErr error) {
	if file == nil {
		return errInvalidProductDispatchFrame
	}
	var stop func() bool
	var callbackDone chan struct{}
	var closeErr error
	defer func() {
		// Exactly one of this caller or the callback owns Close. A callback
		// that has started must finish before we report the exchange.
		if stop == nil || stop() {
			closeErr = file.Close()
		} else {
			<-callbackDone
		}
		if ctx != nil && ctx.Err() != nil {
			retErr = ctx.Err()
		}
		if closeErr != nil {
			retErr = errors.Join(retErr, closeErr)
		}
	}()
	if ctx == nil {
		return errProductDispatchDeadlineRequired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return errProductDispatchDeadlineRequired
	}
	callbackDone = make(chan struct{})
	stop = context.AfterFunc(ctx, func() {
		closeErr = file.Close()
		close(callbackDone)
	})
	return exchange()
}
