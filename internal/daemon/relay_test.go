package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeMCPServer is a minimal Streamable-HTTP MCP server that the relay
// can talk to in tests. Caller configures behavior via callbacks.
type fakeMCPServer struct {
	t             *testing.T
	mintSessionID string
	onPOST        func(body []byte, sid string) (status int, contentType string, responseBody []byte)
	sseHoldUntil  chan struct{}
	sseEvents     []string // pre-canned events delivered on GET /mcp
	deletedIDs    []string
	deleteStatus  int
	mu            sync.Mutex
	postCount     atomic.Int32
	deleteCount   atomic.Int32
	getCount      atomic.Int32
}

func (f *fakeMCPServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			f.postCount.Add(1)
			body, _ := io.ReadAll(r.Body)
			sid := r.Header.Get("MCP-Session-Id")
			if f.postCount.Load() == 1 && f.mintSessionID != "" {
				w.Header().Set("MCP-Session-Id", f.mintSessionID)
			}
			status, ct, respBody := 202, "", []byte(nil)
			if f.onPOST != nil {
				status, ct, respBody = f.onPOST(body, sid)
			}
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(status)
			if len(respBody) > 0 {
				_, _ = w.Write(respBody)
			}
		case "GET":
			f.getCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			f.mu.Lock()
			events := append([]string(nil), f.sseEvents...)
			hold := f.sseHoldUntil
			f.mu.Unlock()
			for _, e := range events {
				fmt.Fprint(w, e)
				if flusher != nil {
					flusher.Flush()
				}
			}
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
				}
			}
		case "DELETE":
			f.deleteCount.Add(1)
			f.mu.Lock()
			f.deletedIDs = append(f.deletedIDs, r.Header.Get("MCP-Session-Id"))
			f.mu.Unlock()
			status := f.deleteStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func newFakeServer(t *testing.T) *fakeMCPServer {
	return &fakeMCPServer{t: t, mintSessionID: "test-session-123", sseHoldUntil: make(chan struct{})}
}

// runRelayUntilIdle runs the relay in a goroutine, then waits briefly
// for activity to settle before canceling and returning collected
// stdout/stderr.
func runRelayUntilIdle(t *testing.T, srv *httptest.Server, stdin string, idleMs int) (stdout, stderr string) {
	t.Helper()
	stdinR := strings.NewReader(stdin)
	var stdoutW, stderrW bytes.Buffer

	r := &HTTPToStdioRelay{
		URL:    srv.URL,
		Stdin:  stdinR,
		Stdout: &stdoutW,
		Stderr: &stderrW,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// Wait for stdin drain + processing.
	time.Sleep(time.Duration(idleMs) * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit within 3s of cancellation")
	}
	return stdoutW.String(), stderrW.String()
}

// TestRelay_InitializePOSTMintsSession verifies that the relay:
//   - Sends the initialize POST with correct headers (Accept, no session on first).
//   - Captures MCP-Session-Id from the server's response header.
//   - Writes the response body line-by-line to stdout.
func TestRelay_InitializePOSTMintsSession(t *testing.T) {
	fake := newFakeServer(t)
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		// First POST has no session header.
		if sid != "" {
			return 500, "", []byte(`{"error":"first POST should have no session"}`)
		}
		return 200, "application/json",
			[]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"
	stdout, stderr := runRelayUntilIdle(t, srv, stdin, 200)

	if !strings.Contains(stdout, `"result":{"protocolVersion":"2025-11-25"}`) {
		t.Errorf("stdout missing initialize result: %q (stderr: %q)", stdout, stderr)
	}
	if fake.postCount.Load() == 0 {
		t.Error("server received no POST")
	}
}

// TestRelay_NotificationGets202NoReply covers the "no reply expected"
// path: client sends a notification (no id), server returns 202 Accepted
// with empty body, relay writes nothing to stdout.
func TestRelay_NotificationGets202NoReply(t *testing.T) {
	fake := newFakeServer(t)
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		return 202, "", nil
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	stdout, _ := runRelayUntilIdle(t, srv, stdin, 150)

	if stdout != "" {
		t.Errorf("stdout should be empty for 202-response notification, got: %q", stdout)
	}
}

// TestRelay_SessionHeaderEchoedOnSubsequentPOSTs ensures that once the
// server mints MCP-Session-Id on the first response, all subsequent
// POSTs include it.
func TestRelay_SessionHeaderEchoedOnSubsequentPOSTs(t *testing.T) {
	fake := newFakeServer(t)
	var observed []string
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		observed = append(observed, sid)
		if fake.postCount.Load() == 1 {
			return 200, "application/json",
				[]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
		}
		return 202, "", nil
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	runRelayUntilIdle(t, srv, stdin, 300)

	if len(observed) < 2 {
		t.Fatalf("expected 2+ POSTs, got %d", len(observed))
	}
	if observed[0] != "" {
		t.Errorf("first POST should have empty session header, got %q", observed[0])
	}
	if observed[1] != "test-session-123" {
		t.Errorf("second POST should echo minted session ID, got %q", observed[1])
	}
}

// TestRelay_SSEResponseOnPOST covers the Streamable HTTP variant where
// POST /mcp returns an SSE stream (multi-event response) instead of a
// single JSON body. All events' `data:` payloads must end up on stdout
// as separate lines.
func TestRelay_SSEResponseOnPOST(t *testing.T) {
	fake := newFakeServer(t)
	sseBody := "data: " + `{"jsonrpc":"2.0","method":"notifications/progress","params":{"step":1}}` + "\n\n" +
		"data: " + `{"jsonrpc":"2.0","id":1,"result":{"done":true}}` + "\n\n"
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		return 200, "text/event-stream", []byte(sseBody)
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","id":1,"method":"tools/call"}` + "\n"
	stdout, _ := runRelayUntilIdle(t, srv, stdin, 300)

	if !strings.Contains(stdout, `"method":"notifications/progress"`) {
		t.Errorf("stdout missing progress notification from SSE stream: %q", stdout)
	}
	if !strings.Contains(stdout, `"result":{"done":true}`) {
		t.Errorf("stdout missing final result from SSE stream: %q", stdout)
	}
	// Each event must land as its own line (no embedded newline, no merge).
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) != 2 {
		t.Errorf("expected 2 stdout lines, got %d: %q", len(lines), stdout)
	}
}

func TestRelayPOSTSSEDoesNotEmitUnterminatedTail(t *testing.T) {
	const first = `{"jsonrpc":"2.0","id":1,"result":{}}`
	const tail = `{"jsonrpc":"2.0","method":"notifications/progress"}`
	sseBody := "data: " + first + "\n\n" + "data: " + tail + "\n"
	var stdout bytes.Buffer
	relay := &HTTPToStdioRelay{
		URL: "http://fixture.invalid/mcp", Stdout: &stdout, Stderr: io.Discard,
		HTTPClient: &http.Client{Transport: qualificationFakeHTTP(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sseBody)),
			}, nil
		})},
	}
	relay.handlePOST(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
	want := first + "\n"
	if got := stdout.String(); got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestRelaySSECommitsDelimitedFrames(t *testing.T) {
	const first = "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}"
	const second = "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}"
	const complete = "id: delivered\ndata: " + first + "\n\n"
	const pending = "id: pending\ndata: " + second + "\n"
	for _, tc := range []struct {
		name   string
		body   string
		finite bool
		id     string
		out    string
	}{
		{name: "clean-end", body: complete + ": comment\n", id: "delivered", out: first + "\n"},
		{name: "ordinary-incomplete", body: complete + pending, id: "delivered", out: first + "\n"},
		{name: "finite-legacy-end", body: complete + pending, finite: true, id: "pending", out: first + "\n" + second + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			reader := strings.NewReader(tc.body)
			var stdout bytes.Buffer
			var id string
			var err error
			if tc.finite {
				id, err = readRelaySSE(ctx, reader, "start", maxStdinLineBytes, func(payload []byte) (bool, error) {
					stdout.Write(payload)
					stdout.WriteByte('\n')
					return false, nil
				})
			} else {
				relay := &HTTPToStdioRelay{Stdout: &stdout}
				id, _, err = relay.readSSEStream(ctx, reader, "start")
			}
			if id != tc.id || stdout.String() != tc.out || err != nil {
				t.Fatalf("cursor=%q output=%q error=%v; want %q, %q, and no error", id, stdout.String(), err, tc.id, tc.out)
			}
		})
	}
}

type relayGETFixtureBody struct {
	read     func([]byte) (int, error)
	closeErr error
	reads    int
	closes   int
}

func (b *relayGETFixtureBody) Read(p []byte) (int, error) {
	b.reads++
	return b.read(p)
}

func (b *relayGETFixtureBody) Close() error {
	b.closes++
	return b.closeErr
}

// Match the shape of a transport timeout that advertises DeadlineExceeded,
// without making its leaf the context sentinel or even a comparable value.
type relayGETFixtureTimeout []byte

func (e relayGETFixtureTimeout) Error() string { return string(e) }
func (e relayGETFixtureTimeout) Timeout() bool { return true }
func (e relayGETFixtureTimeout) Is(err error) bool {
	return err == context.DeadlineExceeded
}

func TestRelayGETSettlesOwnedBody(t *testing.T) {
	idle := fmt.Errorf("body timeout: %w", context.DeadlineExceeded)
	badRead := errors.New("independent read error")
	badClose := errors.New("independent close error")
	const complete = "id: delivered\n\n"
	const pending = "id: pending\n"

	for _, tc := range []struct {
		name     string
		status   int
		stream   string
		readErr  error
		closeErr error
		canceled bool
		wantID   string
		wantErrs []error
	}{
		{name: "clean-resume", status: http.StatusOK, stream: complete, wantID: "delivered"},
		{name: "idle-read", status: http.StatusOK, stream: complete, readErr: idle, wantID: "delivered", wantErrs: []error{idle}},
		{name: "pending-timeout", status: http.StatusOK, stream: complete + pending, readErr: idle, wantID: "delivered", wantErrs: []error{idle}},
		{name: "read-and-close", status: http.StatusOK, readErr: idle, closeErr: badClose, wantID: "start", wantErrs: []error{idle, badClose}},
		{name: "mixed-timeout", status: http.StatusOK, readErr: errors.Join(idle, badRead), wantID: "start", wantErrs: []error{idle, badRead}},
		{name: "method-not-allowed", status: http.StatusMethodNotAllowed, wantID: "start"},
		{name: "other-non-OK", status: http.StatusNotFound, wantID: "start"},
		{name: "cancel-only", status: http.StatusOK, readErr: fmt.Errorf("read: %w", context.Canceled), closeErr: errors.Join(context.Canceled, context.Canceled), canceled: true, wantID: "start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			reader := strings.NewReader(tc.stream)
			body := &relayGETFixtureBody{
				read: func(p []byte) (int, error) {
					n, err := reader.Read(p)
					if err == io.EOF && tc.readErr != nil {
						return n, tc.readErr
					}
					return n, err
				},
				closeErr: tc.closeErr,
			}
			r := &HTTPToStdioRelay{Stdout: io.Discard}
			id, _, _, err := r.settleGETBody(ctx, body, tc.status, "start")
			if body.closes != 1 || (body.reads != 0) != (tc.status == http.StatusOK) || id != tc.wantID {
				t.Fatalf("reads=%d closes=%d cursor=%q; want closes=1 cursor=%q", body.reads, body.closes, id, tc.wantID)
			}
			if len(tc.wantErrs) == 0 && err != nil {
				t.Fatalf("settlement error=%v, want nil", err)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Fatalf("settlement error=%v, missing %v", err, want)
				}
			}
		})
	}

	t.Run("deadline-keeps-independent-timeout", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
		defer cancel()
		independent := relayGETFixtureTimeout("independent body timeout")
		if ctx.Err() != context.DeadlineExceeded || !errors.Is(independent, context.DeadlineExceeded) {
			t.Fatal("fixture requires two distinct errors advertising the same deadline")
		}
		closeDeadline := fmt.Errorf("body close canceled: %w", context.DeadlineExceeded)
		body := &relayGETFixtureBody{
			read: func([]byte) (int, error) {
				return 0, errors.Join(context.DeadlineExceeded, independent)
			},
			closeErr: closeDeadline,
		}
		r := &HTTPToStdioRelay{Stdout: io.Discard}
		id, _, _, err := r.settleGETBody(ctx, body, http.StatusOK, "start")
		var actual relayGETFixtureTimeout
		if body.reads != 1 || body.closes != 1 || id != "start" || !errors.As(err, &actual) || actual.Error() != independent.Error() || errors.Is(err, closeDeadline) {
			t.Fatalf("reads=%d closes=%d cursor=%q error=%v; want independent read timeout only", body.reads, body.closes, id, err)
		}
	})

	t.Run("joined-after-cancel", func(t *testing.T) {
		stdinErr := errors.New("independent input error")
		stdin := &relayGETFixtureBody{read: func([]byte) (int, error) { return 0, stdinErr }}
		body := &relayGETFixtureBody{
			read: func(p []byte) (int, error) {
				return copy(p, pending), errors.Join(context.Canceled, badRead)
			},
			closeErr: errors.Join(context.Canceled, badClose),
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := &HTTPToStdioRelay{Stdin: stdin, Stdout: io.Discard}
		err := r.runRelayIO(ctx, cancel, func(ctx context.Context) error {
			<-ctx.Done()
			_, _, _, err := r.settleGETBody(ctx, body, http.StatusOK, "start")
			return err
		})
		if body.closes != 1 || stdin.closes != 0 {
			t.Fatalf("GET body closes=%d; borrowed stdin closes=%d", body.closes, stdin.closes)
		}
		for _, want := range []error{stdinErr, badRead, badClose} {
			if !errors.Is(err, want) {
				t.Fatalf("joined Run error=%v, missing %v", err, want)
			}
		}
	})
}

func TestRelayGETResumesAtCommittedID(t *testing.T) {
	const first = "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}"
	const tail = "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}"
	const complete = "id: committed\ndata: " + first + "\n\n"
	const pending = "id: pending\ndata: " + tail + "\n"
	timeout := fmt.Errorf("body timeout: %w", context.DeadlineExceeded)
	readFailure := errors.New("independent read error")
	closeFailure := errors.New("independent close error")

	for _, tc := range []struct {
		name     string
		resetID  bool
		readErr  error
		closeErr error
		cancel   bool
		resume   bool
		wantErrs []error
	}{
		{name: "clean-incomplete-eof", resume: true},
		{name: "clean-unterminated-cr-after-id-reset", resetID: true, resume: true},
		{name: "transient-timeout", readErr: timeout, resume: true},
		{name: "transport-truncation", readErr: io.ErrUnexpectedEOF, resume: true},
		{name: "close-failure", readErr: timeout, closeErr: closeFailure, wantErrs: []error{timeout, closeFailure}},
		{name: "mixed-read-failure", readErr: errors.Join(timeout, readFailure), wantErrs: []error{timeout, readFailure}},
		{name: "cancellation", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				wire := complete + pending
				if tc.resetID {
					wire = complete + "id:\n\n" + pending + "\r"
				}
				input := strings.NewReader(wire)
				firstBody := &relayGETFixtureBody{
					read: func(p []byte) (int, error) {
						n, err := input.Read(p)
						if err != io.EOF {
							return n, err
						}
						if tc.cancel {
							cancel()
							return n, context.Canceled
						}
						if tc.readErr != nil {
							return n, tc.readErr
						}
						return n, err
					},
					closeErr: tc.closeErr,
				}
				rejectBody := &relayGETFixtureBody{read: func([]byte) (int, error) { return 0, io.EOF }}
				type resumeHeader struct {
					id      string
					present bool
				}
				var cursor []resumeHeader
				var closedBeforeResume int
				var stdout bytes.Buffer
				client := &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
					key := http.CanonicalHeaderKey(lastEventIDHeader)
					_, present := req.Header[key]
					cursor = append(cursor, resumeHeader{id: req.Header.Get(key), present: present})
					if len(cursor) == 1 {
						return &http.Response{StatusCode: http.StatusOK, Body: firstBody}, nil
					}
					closedBeforeResume = firstBody.closes
					return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: rejectBody}, nil
				})}
				relay := &HTTPToStdioRelay{URL: "http://fixture.invalid/mcp", Stdout: &stdout, Stderr: io.Discard, HTTPClient: client}
				relay.setSessionID("fixture")
				err := relay.sseListener(ctx)
				if len(tc.wantErrs) == 0 && err != nil {
					t.Fatalf("listener error=%v, want nil", err)
				}
				for _, want := range tc.wantErrs {
					if !errors.Is(err, want) {
						t.Fatalf("listener error=%v, missing %v", err, want)
					}
				}
				wantRequests := 1
				wantResumeClose := 0
				if tc.resume {
					wantRequests = 2
					wantResumeClose = 1
				}
				wantHeader := resumeHeader{id: "committed", present: true}
				if tc.resetID {
					wantHeader = resumeHeader{}
				}
				if len(cursor) != wantRequests || cursor[0] != (resumeHeader{}) || (tc.resume && cursor[1] != wantHeader) {
					t.Fatalf("GET resume headers=%+v, want %d requests with resume header %+v", cursor, wantRequests, wantHeader)
				}
				if firstBody.closes != 1 || closedBeforeResume != wantResumeClose || rejectBody.closes != wantResumeClose || rejectBody.reads != 0 {
					t.Fatalf("body settlement: first closes=%d before resume=%d refusal closes=%d reads=%d", firstBody.closes, closedBeforeResume, rejectBody.closes, rejectBody.reads)
				}
				if got := stdout.String(); got != first+"\n" {
					t.Fatalf("stdout=%q, want only the delimited frame", got)
				}
			})
		})
	}
}

func TestRelayGETExhaustsFailedBodyRetries(t *testing.T) {
	truncated := fmt.Errorf("truncated fixture body: %w", io.ErrUnexpectedEOF)
	idle := fmt.Errorf("idle fixture body: %w", context.DeadlineExceeded)
	failed := relayGETFixtureRead{err: truncated}
	assertRelayGETReadBudget(t, []relayGETFixtureRead{
		// A completed comment at an idle boundary and clean EOF both reset earlier failures.
		failed, failed, {wire: ": heartbeat\r\n", err: idle},
		failed, failed, {err: io.EOF},
		// The third consecutive read failure is terminal.
		failed, failed, failed,
	}, truncated)
}

func TestRelayGETExhaustsUnterminatedWireLineTimeouts(t *testing.T) {
	timeout := fmt.Errorf("timeout during incomplete fixture line: %w", context.DeadlineExceeded)
	first := relayGETFixtureRead{wire: "id: committed\n\ndat", err: timeout}
	failed := relayGETFixtureRead{wire: "dat", err: timeout, wantID: "committed"}
	assertRelayGETReadBudget(t, []relayGETFixtureRead{first, failed, failed}, timeout)
}

type relayGETFixtureRead struct {
	wire   string
	err    error
	wantID string
}

func assertRelayGETReadBudget(t *testing.T, outcomes []relayGETFixtureRead, wantErr error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		refusal := &relayGETFixtureBody{read: func([]byte) (int, error) { return 0, io.EOF }}
		var bodies []*relayGETFixtureBody
		client := &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
			if len(bodies) >= len(outcomes) {
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: refusal}, nil
			}
			outcome := outcomes[len(bodies)]
			if id := req.Header.Get(lastEventIDHeader); id != outcome.wantID {
				t.Errorf("GET %d resume ID=%q, want %q", len(bodies)+1, id, outcome.wantID)
			}
			body := &relayGETFixtureBody{read: func(p []byte) (int, error) {
				return copy(p, outcome.wire), outcome.err
			}}
			bodies = append(bodies, body)
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})}
		relay := &HTTPToStdioRelay{URL: "http://fixture.invalid/mcp", Stdout: io.Discard, Stderr: io.Discard, HTTPClient: client}
		relay.setSessionID("fixture")
		err := relay.sseListener(ctx)
		if !errors.Is(err, wantErr) || len(bodies) != len(outcomes) || refusal.closes != 0 {
			t.Fatalf("GET requests=%d extra=%d error=%v; want %d requests and original read failure", len(bodies), refusal.closes, err, len(outcomes))
		}
		for i, body := range bodies {
			if body.reads != 1 || body.closes != 1 {
				t.Errorf("body %d reads=%d closes=%d, want one each", i, body.reads, body.closes)
			}
		}
	})
}

// TestRelay_HTTPErrorSynthesizesJSONRPCError ensures the relay does not
// hang the client when POST fails: a JSON-RPC error response with the
// original request's id is emitted to stdout.
func TestRelay_HTTPErrorSynthesizesJSONRPCError(t *testing.T) {
	fake := newFakeServer(t)
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		return 500, "application/json", []byte(`{"error":"boom"}`)
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","id":42,"method":"tools/call"}` + "\n"
	stdout, _ := runRelayUntilIdle(t, srv, stdin, 200)

	var parsed map[string]any
	line := strings.TrimSpace(strings.Split(stdout, "\n")[0])
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		t.Fatalf("stdout first line not JSON: %q (err: %v)", line, err)
	}
	if parsed["jsonrpc"] != "2.0" {
		t.Errorf("synthetic response must have jsonrpc=2.0, got %v", parsed["jsonrpc"])
	}
	if fmt.Sprintf("%v", parsed["id"]) != "42" {
		t.Errorf("synthetic error must preserve original id=42, got %v", parsed["id"])
	}
	errObj, ok := parsed["error"].(map[string]any)
	if !ok {
		t.Fatalf("synthetic response missing error object: %v", parsed)
	}
	if errObj["code"].(float64) != -32603 {
		t.Errorf("synthetic error code = %v, want -32603", errObj["code"])
	}
}

// TestRelay_GracefulShutdownSendsDELETE verifies that when the relay
// exits cleanly (stdin EOF), it issues DELETE /mcp with the session
// header so the server can free resources.
func TestRelay_GracefulShutdownSendsDELETE(t *testing.T) {
	fake := newFakeServer(t)
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		if fake.postCount.Load() == 1 {
			return 200, "application/json",
				[]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
		}
		return 202, "", nil
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	stdin := `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"
	runRelayUntilIdle(t, srv, stdin, 300)

	if fake.deleteCount.Load() == 0 {
		t.Error("expected DELETE /mcp on shutdown, got 0")
	}
}

func TestRelay_ShutdownReleasesOwnedSessionReference(t *testing.T) {
	for _, test := range []struct {
		name         string
		deleteStatus int
	}{
		{name: "delete accepted", deleteStatus: http.StatusOK},
		{name: "delete HTTP failure", deleteStatus: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeServer(t)
			fake.deleteStatus = test.deleteStatus
			fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
				return http.StatusOK, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","tools":[{"name":"relay-control"}]}}`)
			}
			server := httptest.NewServer(fake.handler())
			defer server.Close()

			var stdout, stderr bytes.Buffer
			relay := &HTTPToStdioRelay{
				URL:        server.URL,
				Stdin:      strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"),
				Stdout:     &stdout,
				Stderr:     &stderr,
				HTTPClient: &http.Client{Timeout: 2 * time.Second},
			}
			if err := relay.Run(context.Background()); err != nil {
				t.Fatalf("relay Run: %v stderr=%s", err, stderr.String())
			}
			if got, want := strings.Contains(stderr.String(), "DELETE /mcp:"), test.deleteStatus != http.StatusOK; got != want {
				t.Fatalf("DELETE status %d diagnostics = %q", test.deleteStatus, stderr.String())
			}

			controlRequest, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
			if err != nil {
				t.Fatal(err)
			}
			controlRequest.Header.Set("Content-Type", "application/json")
			controlRequest.Header.Set("MCP-Session-Id", "direct-control-session")
			controlResponse, err := server.Client().Do(controlRequest)
			if err != nil {
				t.Fatalf("backing control after relay shutdown: %v", err)
			}
			defer controlResponse.Body.Close()
			if controlResponse.StatusCode != http.StatusOK {
				t.Fatalf("backing control status=%d, want 200", controlResponse.StatusCode)
			}
			if fake.deleteCount.Load() != 1 {
				t.Fatalf("relay owned DELETE count=%d, want exactly 1", fake.deleteCount.Load())
			}
			fake.mu.Lock()
			deletedIDs := append([]string(nil), fake.deletedIDs...)
			fake.mu.Unlock()
			if len(deletedIDs) != 1 || deletedIDs[0] != "test-session-123" {
				t.Fatalf("relay DELETE session IDs=%v, want only test-session-123", deletedIDs)
			}
			if got := relay.getSessionID(); got != "" {
				t.Fatalf("relay session reference HTTPToStdioRelay.sessionID=%q after Run settled", got)
			}
		})
	}
}

func TestReadJSONRPCLine_TooLong(t *testing.T) {
	input := append(bytes.Repeat([]byte("a"), maxStdinLineBytes+1), '\n')
	br := bufio.NewReaderSize(bytes.NewReader(input), maxStdinLineBytes)

	_, err := readJSONRPCLine(br)
	if !errors.Is(err, errStdinLineTooLong) {
		t.Fatalf("expected errStdinLineTooLong, got %v", err)
	}
}

func TestReadJSONRPCLine_MaxLengthAccepted(t *testing.T) {
	input := append(bytes.Repeat([]byte("a"), maxStdinLineBytes-1), '\n')
	br := bufio.NewReaderSize(bytes.NewReader(input), maxStdinLineBytes)

	line, err := readJSONRPCLine(br)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(line) != maxStdinLineBytes-1 {
		t.Fatalf("line length = %d, want %d", len(line), maxStdinLineBytes-1)
	}
}

func TestRelay_StdinPumpCapsConcurrentPOSTs(t *testing.T) {
	fake := newFakeServer(t)
	blockPOST := make(chan struct{})
	fake.onPOST = func(body []byte, sid string) (int, string, []byte) {
		<-blockPOST
		return 202, "", nil
	}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var stdin bytes.Buffer
	for i := 0; i < maxConcurrentPOSTs*3; i++ {
		fmt.Fprintf(&stdin, `{"jsonrpc":"2.0","method":"notifications/ping","params":{"n":%d}}`+"\n", i)
	}

	r := &HTTPToStdioRelay{
		URL:        srv.URL,
		Stdin:      &stdin,
		Stdout:     io.Discard,
		Stderr:     io.Discard,
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
	}
	r.setSessionID("already-initialized")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	done := make(chan error, 1)
	go func() {
		done <- r.stdinPump(ctx, &wg)
	}()

	time.Sleep(200 * time.Millisecond)
	inFlight := int(fake.postCount.Load())
	if inFlight > maxConcurrentPOSTs {
		t.Fatalf("concurrent POSTs exceeded cap: got %d, cap %d", inFlight, maxConcurrentPOSTs)
	}

	close(blockPOST)
	err := <-done
	if !errors.Is(err, io.EOF) {
		t.Fatalf("stdinPump returned %v, want io.EOF", err)
	}
	wg.Wait()
}
