package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

// This operation-local scope is armed before host start. Only its original
// wrapper enters Serve and issues the final server observation.
type preparedWrapperServerScope struct {
	adapter                           *preparedConsumerLifecycleAdapter
	server                            *http.Server
	serveDone                         chan error
	serveEntered, serveReceived       bool
	serveError                        error
	shutdownDone                      chan error
	shutdownEntered, shutdownReceived bool
	shutdownError                     error
	deadline                          time.Time
	finalized                         bool
	proof                             *preparedWrapperServerCloseObservation
}

type preparedWrapperServerCloseObservation struct {
	owner            *preparedWrapperServerScope
	deadline         time.Time
	completedInBound bool
	err              error
}

// Shutdown is started before stop so graceful HTTP requests cannot serially
// consume the original child's cleanup window. Both entered workers are then
// received under that exact context. A missing result remains visibly pending.
func receivePreparedWrapperShutdown(ctx context.Context, shutdown func(context.Context) error, closeServer func() error, stop func(context.Context) error, done chan error, serve <-chan error, serveReceived bool, serveErr error) (shutdownErr, stopErr, receivedServeErr error, shutdownReceived, receivedServe bool) {
	go func() {
		defer close(done)
		e := shutdown(ctx)
		if e != nil {
			e = errors.Join(e, closeServer())
		}
		done <- e
	}()
	stopErr = stop(ctx)
	// A result frame alone precedes the worker's final done close. Receive both
	// from the same slot, preserving an already received Serve frame.
	receive := func(ch <-chan error, gotFrame bool, value error) (error, bool) {
		for {
			select {
			case e, open := <-ch:
				if !open {
					if !gotFrame {
						return errors.New("SERENA_WRAPPER_WORKER_RESULT_MISSING"), false
					}
					return value, true
				}
				if gotFrame {
					return errors.Join(value, e, errors.New("SERENA_WRAPPER_WORKER_RESULT_DUPLICATE")), false
				}
				value, gotFrame = e, true
			case <-ctx.Done():
				return errors.Join(value, ctx.Err()), false
			}
		}
	}
	shutdownErr, shutdownReceived = receive(done, false, nil)
	receivedServeErr, receivedServe = receive(serve, serveReceived, serveErr)
	if receivedServeErr == http.ErrServerClosed {
		receivedServeErr = nil
	}
	return
}

func (s *preparedWrapperServerScope) receive(ctx context.Context) *preparedWrapperServerCloseObservation {
	if s.finalized {
		return s.proof
	}
	s.finalized = true
	d, finite := ctx.Deadline()
	// A received Serve error is the operation result, not a failure to close.
	err := s.shutdownError
	if !finite || !d.Equal(s.deadline) || s.adapter == nil || s.adapter.wrapper != s ||
		(s.serveEntered && (!s.serveReceived || !s.shutdownEntered || !s.shutdownReceived)) ||
		(!s.serveEntered && (s.server != nil || s.shutdownEntered)) {
		err = errors.Join(err, errors.New("SERENA_WRAPPER_SERVER_RECEIVING_INCOMPLETE"))
	}
	s.proof = &preparedWrapperServerCloseObservation{owner: s, deadline: d, completedInBound: finite && ctx.Err() == nil && time.Now().Before(d), err: err}
	return s.proof
}

// The caller first receives the original Shutdown, StopObserved and consumer
// closure results. Keep Serve failures visible without letting other phases
// authorize the existing bind-refused exit.
func (s *preparedWrapperServerScope) result(cause, stopErr, receiveErr error) error {
	serveErr := s.serveError
	if s.shutdownError == nil && stopErr == nil && receiveErr == nil {
		// ListenAndServe returns this direct Listen error before entering Serve.
		// Require a direct bind/listen errno, not a socket, Accept, or
		// wrapped error that merely matches the same platform error code.
		if op, ok := serveErr.(*net.OpError); ok && op != nil && op.Op == "listen" {
			if call, ok := op.Err.(*os.SyscallError); ok && call != nil &&
				(call.Syscall == "bind" || call.Syscall == "listen") {
				if _, directErrno := call.Err.(syscall.Errno); directErrno {
					serveErr = bindRefusedExit(serveErr)
				}
			}
		}
	}
	return errors.Join(cause, s.shutdownError, serveErr, stopErr, receiveErr)
}

func (o *preparedWrapperServerCloseObservation) validate(ctx context.Context, p *preparedConsumerLifecycleAdapter) error {
	if o == nil || o.owner == nil || p == nil || p.wrapper != o.owner || o.owner.adapter != p || !o.owner.finalized || o.owner.proof != o || !o.deadline.Equal(o.owner.deadline) || !o.completedInBound || o.err != nil || ctx == nil || ctx.Err() != nil {
		return errors.New("SERENA_WRAPPER_SERVER_CLOSE_UNQUALIFIED")
	}
	return nil
}

// Do not let a later state write make a late or incomplete close timely.
func (s *preparedWrapperServerScope) commitTerminal(stop, settlement context.Context) error {
	proof := s.receive(stop)
	// receive records completion within the original stop deadline.
	// Validate that immutable observation under the publication deadline.
	if !proof.completedInBound || proof.err != nil || settlement.Err() != nil {
		return errors.Join(errors.New("SERENA_WRAPPER_SERVER_CLOSE_UNQUALIFIED"), proof.err, stop.Err(), settlement.Err())
	}
	if s.adapter == nil || s.adapter.terminal == nil {
		return errors.New("SERENA_PREPARED_TERMINAL_SOURCE_UNDEFINED")
	}
	if err := s.adapter.terminal.ValidateOriginalHost(settlement, s.adapter.host); err != nil {
		return err
	}
	return s.adapter.ReceiveWrapperServerClose(settlement, proof)
}
