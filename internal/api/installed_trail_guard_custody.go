package api

import (
	"context"
	"errors"
	"sync"
)

type connectedTrailInitSettlement interface {
	settleOriginal(context.Context) (exited bool, receiptErr, closeErr error)
}

type connectedTrailInitOperation struct {
	cancel        context.CancelFunc
	original      connectedTrailInitSettlement
	closeInputs   func() error
	closeOnce     sync.Once
	closeInputErr error
}

func (op *connectedTrailInitOperation) settleOriginal(ctx context.Context) (bool, error, error) {
	if op.original == nil || op.closeInputs == nil {
		return false, nil, errors.New("connected Trail init original or input custody unavailable")
	}
	exited, receiptErr, closeErr := op.original.settleOriginal(ctx)
	if !exited {
		return false, receiptErr, closeErr
	}
	op.closeOnce.Do(func() { op.closeInputErr = op.closeInputs() })
	closeErr = errors.Join(closeErr, op.closeInputErr)
	return closeErr == nil, receiptErr, closeErr
}

type connectedTrailInitUnsettledError struct {
	cause error
	owner *API
}

func (err *connectedTrailInitUnsettledError) Error() string {
	return "connected Trail init original process custody incomplete"
}

func (err *connectedTrailInitUnsettledError) Unwrap() error { return err.cause }
