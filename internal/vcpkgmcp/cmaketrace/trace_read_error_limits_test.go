package cmaketrace

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"mcp-local-hub/internal/vcpkgmcp/evidence"
)

// A Reader may return bytes and a non-EOF error together. The error happens
// once; the next read returns EOF, so accidentally continuing loses the cause.
type terminalErrorTraceReader struct {
	content  string
	err      error
	cancel   context.CancelFunc
	terminal bool
	closed   bool
}

func (r *terminalErrorTraceReader) Read(p []byte) (int, error) {
	if r.terminal {
		return 0, io.EOF
	}
	n := copy(p, r.content)
	r.content = r.content[n:]
	if len(r.content) == 0 {
		r.terminal = true
		if r.cancel != nil {
			r.cancel()
		}
		return n, r.err
	}
	return n, nil
}

func (r *terminalErrorTraceReader) Close() error {
	r.closed = true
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
	}{
		{name: "oversized_line", content: oversized, limits: Limits{MaxLineBytes: 128}},
		{name: "whole_input_limit", content: oversized, limits: Limits{MaxTraceBytes: int64(len(oversized) - 1)}},
		{name: "delimited_at_whole_input_limit", content: prefix, limits: Limits{MaxTraceBytes: int64(len(prefix) - 1)}},
		{name: "delimited_with_cancellation", content: prefix, cancelAtFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := &terminalErrorTraceReader{content: tc.content, err: errors.New("fixture read failure")}
			if tc.cancelAtFailure {
				reader.cancel = cancel
			}
			got := Trace(ctx, Args{TracePath: unusedTracePath(t)}, Deps{FS: fsReturning(reader), Limits: tc.limits})
			if tc.cancelAtFailure && ctx.Err() != context.Canceled {
				t.Fatalf("the admitted source read did not cancel the context: %v", ctx.Err())
			}
			if !reader.terminal || !reader.closed {
				t.Fatalf("terminal=%v closed=%v, want observed failure and released reader", reader.terminal, reader.closed)
			}
			if got.Status != evidence.StatusUnknown || got.Reason != ReasonTraceUnreadable {
				t.Fatalf("status=%v reason=%v, want unknown/trace_unreadable", got.Status, got.Reason)
			}
			if len(got.Records) != 0 || len(got.ExecutedLines) != 0 || len(got.IncludeChain) != 0 {
				t.Fatalf("read failure published partial evidence: %+v", got)
			}
		})
	}
}
