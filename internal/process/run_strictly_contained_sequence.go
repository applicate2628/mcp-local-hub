package process

import (
	"context"
	"errors"
	"io"
	"sync"
)

// StrictRunInputSequence supplies compiled protocol state to the contained
// runner. The clients layer keeps the implementation private; this is not a
// profile constructor, user callback, or configurable protocol engine.
//
// Advance is called serially by the sole stdout drain: initially with nil,
// false; then with acquired chunks; and at EOF with nil, true if incomplete.
// It must perform bounded, nonblocking in-memory work, must not retain chunk,
// and must not start work or access the standard-stream endpoints. A returned
// next slice is copied before the next call. complete closes stdin only after
// all queued input has been written; stdout/stderr continue draining to EOF.
// The caller's context and existing stream limits bound the entire exchange.
type StrictRunInputSequence interface {
	Advance(ctx context.Context, chunk []byte, eof bool) (next []byte, complete bool, err error)
}

// A sequence can decode private configuration. Keep its error text fixed while
// preserving the exact cause for errors.Is/errors.As, including a panic value
// which implements error. Neither stream bytes nor panic text are formatted.
type strictRunSequenceError struct {
	owner *strictRunSequenceState
	cause error
}

func (e *strictRunSequenceError) Error() string { return "strict input sequence failed" }
func (e *strictRunSequenceError) Unwrap() error { return e.cause }

type strictRunSequencePanic struct{ value any }

func (e *strictRunSequencePanic) Error() string { return "strict input sequence panicked" }
func (e *strictRunSequencePanic) Unwrap() error {
	err, _ := e.value.(error)
	return err
}

func advanceStrictRunSequence(ctx context.Context, sequence StrictRunInputSequence, chunk []byte, eof bool) (next []byte, complete bool, err error) {
	defer func() {
		if value := recover(); value != nil {
			next, complete, err = nil, false, &strictRunSequencePanic{value: value}
		}
	}()
	return sequence.Advance(ctx, chunk, eof)
}

type strictRunSequenceState struct {
	ctx      context.Context
	cancel   context.CancelCauseFunc
	sequence StrictRunInputSequence
	limit    int
	complete bool // stdout drain owns protocol state and all Advance calls

	// The stdout drain produces pending bytes; the stdin writer takes ownership
	// of each batch. Total admitted bytes, including already-written bytes, never
	// exceed limit. No I/O or Advance call holds mu.
	mu      sync.Mutex
	pending []byte
	total   int
	closed  bool
	stopped bool
	changed chan struct{} // one coalesced wake-up, not an input-frame queue
}

func newStrictRunSequenceState(ctx context.Context, cancel context.CancelCauseFunc, sequence StrictRunInputSequence, limit int) *strictRunSequenceState {
	return &strictRunSequenceState{ctx: ctx, cancel: cancel, sequence: sequence, limit: limit, changed: make(chan struct{}, 1)}
}

func (s *strictRunSequenceState) signal() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *strictRunSequenceState) stop() {
	s.mu.Lock()
	s.stopped, s.closed, s.pending = true, true, nil
	s.mu.Unlock()
	s.signal()
}

func (s *strictRunSequenceState) fail(cause error) {
	if cause == nil {
		return
	}
	// CancelCause retains the first failure, including parent cancellation.
	s.cancel(&strictRunSequenceError{owner: s, cause: cause})
	s.stop()
}

func (s *strictRunSequenceState) advance(chunk []byte, eof bool) {
	if s.complete || s.ctx.Err() != nil {
		return
	}
	next, complete, err := advanceStrictRunSequence(s.ctx, s.sequence, chunk, eof)
	if err != nil {
		s.fail(err)
		return
	}
	if eof && !complete {
		s.fail(io.ErrUnexpectedEOF)
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if len(next) > s.limit-s.total {
		s.mu.Unlock()
		s.fail(errors.New("strict cumulative sequence input exceeds limit"))
		return
	}
	s.total += len(next)
	s.pending = append(s.pending, next...)
	s.closed = complete
	s.mu.Unlock()
	s.complete = complete
	s.signal()
}

func (s *strictRunSequenceState) writeInput(writer io.Writer) error {
	for {
		s.mu.Lock()
		pending, closed, stopped := s.pending, s.closed, s.stopped
		s.pending = nil
		s.mu.Unlock()
		if stopped || s.ctx.Err() != nil {
			return nil
		}
		if len(pending) != 0 {
			n, err := writer.Write(pending)
			if err == nil && n != len(pending) {
				err = io.ErrShortWrite
			}
			if err != nil {
				s.fail(err)
				return err
			}
		}
		if closed {
			return nil
		}
		select {
		case <-s.changed:
		case <-s.ctx.Done():
			return nil
		}
	}
}
