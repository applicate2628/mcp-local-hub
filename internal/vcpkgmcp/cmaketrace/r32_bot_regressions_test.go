package cmaketrace

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"mcp-local-hub/internal/vcpkgmcp/evidence"
)

func TestR32TraceRequiresPresentNonNullArgsArray(t *testing.T) {
	trace := strings.Join([]string{
		`{"version":{"major":1,"minor":0}}`,
		`{"file":"missing.cmake","line":1,"cmd":"include"}`,
		`{"file":"null.cmake","line":2,"cmd":"include","args":null}`,
		`{"file":"empty.cmake","line":3,"cmd":"message","args":[]}`,
	}, "\n") + "\n"
	parsed, err := parseTraceStream(t.Context(), strings.NewReader(trace), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.malformedCount != 2 {
		t.Fatalf("malformed=%d, want missing and null args rejected", parsed.malformedCount)
	}
	if len(parsed.records) != 1 || parsed.records[0].File != "empty.cmake" || parsed.records[0].Args == nil || len(parsed.records[0].Args) != 0 {
		t.Fatalf("records=%+v, want one valid record with a present empty args array", parsed.records)
	}
}

var errR32ReadAfterCancel = errors.New("reader called after cancellation")

type r32CancelAfterChunkReader struct {
	cancel context.CancelFunc
	reads  int
	short  bool
}

func (r *r32CancelAfterChunkReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads > 1 {
		return 0, errR32ReadAfterCancel
	}
	if r.short {
		p = p[:min(len(p), 2)]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.cancel()
	return len(p), nil
}

func TestR32OversizedLineDrainStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := &r32CancelAfterChunkReader{cancel: cancel}
	limits := Limits{MaxTraceBytes: 1 << 20, MaxLineBytes: 1, MaxParsedRecords: 10, MaxRetainedRecordBytes: 1 << 20}

	_, err := parseTraceStream(ctx, reader, limits)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context cancellation while draining oversized line", err)
	}
	if errors.Is(err, errR32ReadAfterCancel) || reader.reads != 1 {
		t.Fatalf("reads=%d err=%v, parser read again after cancellation", reader.reads, err)
	}
}

func TestTraceCancellationBeforeNextSourceRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// A short successful read without a newline lets one ReadSlice refill
	// again before the parser can check the context at the line boundary.
	reader := &r32CancelAfterChunkReader{cancel: cancel, short: true}
	got := Trace(ctx, Args{TracePath: unusedTracePath(t)}, Deps{FS: fsReturning(io.NopCloser(reader))})
	if reader.reads != 1 || got.Status != evidence.StatusUnknown || got.Reason != ReasonCanceled {
		t.Fatalf("source reads=%d status=%v reason=%v, want one read and unknown/canceled", reader.reads, got.Status, got.Reason)
	}
}

var _ io.Reader = (*r32CancelAfterChunkReader)(nil)
