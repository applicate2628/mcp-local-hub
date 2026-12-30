package cmaketrace

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/vcpkgmcp/evidence"
)

// The reader interrupts after the fixture bytes, either with a source error or
// by stalling until bufio reports no progress. A post-interruption read returns EOF.
type interruptedTraceReader struct {
	content             string
	err                 error
	cancel              context.CancelFunc
	emptyReadsRemaining int
	terminal            bool
	readsAfterTerminal  int
	closeCalls          int
}

func (r *interruptedTraceReader) Read(p []byte) (int, error) {
	if r.terminal {
		r.readsAfterTerminal++
		return 0, io.EOF
	}
	n := copy(p, r.content)
	r.content = r.content[n:]
	if len(r.content) == 0 {
		if r.emptyReadsRemaining > 0 {
			if n == 0 {
				r.emptyReadsRemaining--
				r.terminal = r.emptyReadsRemaining == 0
			}
			return n, nil
		}
		r.terminal = true
		if r.cancel != nil {
			r.cancel()
		}
		return n, r.err
	}
	return n, nil
}

func (r *interruptedTraceReader) Close() error {
	r.closeCalls++
	return nil
}

func TestTraceReadErrorAtLimitIsUnknown(t *testing.T) {
	const prefix = `{"version":{"major":1,"minor":0}}` + "\n" +
		`{"file":"fixture.cmake","line":1,"cmd":"message","args":["valid"]}` + "\n"
	oversized := prefix + strings.Repeat("x", 256)
	for _, tc := range []struct {
		name, content   string
		limits          Limits
		cancelAtFailure bool
		emptyReads      int
	}{
		{name: "oversized_line", content: oversized, limits: Limits{MaxLineBytes: 128}},
		// bufio reports io.ErrNoProgress after 100 consecutive empty reads.
		{name: "oversized_line_no_progress", content: oversized, limits: Limits{MaxLineBytes: 128}, emptyReads: 100},
		{name: "whole_input_limit", content: oversized, limits: Limits{MaxTraceBytes: int64(len(oversized) - 1)}},
		{name: "delimited_at_whole_input_limit", content: prefix, limits: Limits{MaxTraceBytes: int64(len(prefix) - 1)}},
		{name: "delimited_with_cancellation", content: prefix, cancelAtFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := &interruptedTraceReader{content: tc.content, err: errors.New("fixture read failure"), emptyReadsRemaining: tc.emptyReads}
			if tc.cancelAtFailure {
				reader.cancel = cancel
			}
			path := unusedTracePath(t)
			got := Trace(ctx, Args{TracePath: path}, Deps{FS: fsReturning(reader), Limits: tc.limits})
			if tc.cancelAtFailure && ctx.Err() != context.Canceled {
				t.Fatalf("the admitted source read did not cancel the context: %v", ctx.Err())
			}
			want := Result{Status: evidence.StatusUnknown, Reason: ReasonTraceUnreadable, Evidence: evidence.Evidence{Paths: []string{path}}}
			if !reflect.DeepEqual(got, want) || !reader.terminal || reader.readsAfterTerminal != 0 || reader.closeCalls != 1 {
				t.Fatalf("result=%+v, want %+v; terminal=%v, reads after terminal=%d, closes=%d; want true, 0, 1", got, want, reader.terminal, reader.readsAfterTerminal, reader.closeCalls)
			}
		})
	}
}
