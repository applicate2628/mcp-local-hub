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
	"strings"
	"sync"
	"time"
)

// HTTPToStdioRelay forwards JSON-RPC messages between a stdio MCP client
// (reads stdin, writes stdout) and an HTTP MCP endpoint using Streamable
// HTTP transport.
//
// Motivation: Antigravity's Cascade agent (and similar stdio-only MCP
// clients) cannot connect to loopback HTTP daemons directly. Relay runs
// as a lightweight subprocess spawned by the client and translates
// between the two transports so the client transparently benefits from
// a shared HTTP daemon.
//
// Protocol reference: docs/superpowers/plans/2026-04-17-post-phase-1-antigravity-relay.md
// § "Protocol notes".
type HTTPToStdioRelay struct {
	URL    string    // e.g. "http://localhost:9121/mcp"
	Stdin  io.Reader // usually os.Stdin
	Stdout io.Writer // usually os.Stdout
	Stderr io.Writer // usually os.Stderr (logging only; never echoed to client)

	// HTTPClient is optional; a sensible default is used if nil.
	HTTPClient *http.Client

	// sessionID is minted by the server on the first POST response
	// (InitializeResult) and echoed on every subsequent request.
	sessionMu       sync.Mutex
	sessionID       string // "" until minted
	qualificationMu sync.Mutex
	qualification   *mcpHTTPQualificationOwner

	// stdoutMu serializes writes from both stdin-pump and sse-listener
	// goroutines so interleaved JSON lines never corrupt the wire.
	stdoutMu sync.Mutex
}

// jsonrpcMeta captures the three fields relay needs to route/synthesize
// without decoding the full MCP payload. Everything else flows through
// as raw bytes.
type jsonrpcMeta struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`     // may be number, string, or null
	Method  string          `json:"method,omitempty"` // empty for responses
}

const (
	mcpSessionIDHeader = "MCP-Session-Id"
	lastEventIDHeader  = "Last-Event-ID"

	// Default HTTP timeout matches what Claude Code uses against our
	// Serena daemon (60 s total). Individual SSE streams are read
	// without a body-read deadline — only the overall connection
	// inherits the HTTPClient's timeout when set to 0 here.
	defaultHTTPTimeoutSec = 60

	// Max line the relay accepts from stdin. MCP messages are typically
	// KB-sized; 1 MiB is a generous ceiling that catches runaway inputs
	// without rejecting any real MCP payload.
	maxStdinLineBytes = 1 << 20 // 1 MiB

	// Upper bound on concurrent POST workers spawned from stdinPump after
	// session establishment. Provides backpressure against untrusted or
	// buggy stdio clients that can otherwise enqueue unbounded work.
	maxConcurrentPOSTs = 64
)

var errStdinLineTooLong = errors.New("stdin line exceeds maxStdinLineBytes")

// Run keeps borrowed stdin on the calling goroutine. After input settles it
// drains accepted POSTs, cancels and joins ordinary GET, then sends best-effort
// DELETE /mcp. It returns material input and GET failures after that join.
// Context cancellation cannot interrupt an arbitrary borrowed reader or writer.
func (r *HTTPToStdioRelay) Run(ctx context.Context) error {
	if r.URL == "" {
		return errors.New("relay: URL is required")
	}
	if r.Stdin == nil || r.Stdout == nil {
		return errors.New("relay: Stdin and Stdout are required")
	}
	if r.Stderr == nil {
		r.Stderr = io.Discard
	}
	if r.HTTPClient == nil {
		r.HTTPClient = &http.Client{
			Timeout: time.Duration(defaultHTTPTimeoutSec) * time.Second,
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	err := r.runRelayIO(runCtx, cancel, r.sseListener)
	r.terminateSession()
	return err
}

func (r *HTTPToStdioRelay) runRelayIO(runCtx context.Context, cancel context.CancelFunc, listen func(context.Context) error) error {
	var postWG sync.WaitGroup
	sseErrCh := make(chan error, 1)
	go func() {
		sseErrCh <- listen(runCtx)
	}()

	stdinErr := r.stdinPump(runCtx, &postWG)

	// Drain in-flight POSTs before canceling SSE — we don't want to
	// drop the last responses the client is waiting for.
	postWG.Wait()

	// Cancellation stops context-aware GET; the result arrives after its owned
	// response body is settled. A GET error never closes or interrupts stdin.
	cancel()
	sseErr := <-sseErrCh
	if stdinErr == nil || errors.Is(stdinErr, io.EOF) || errors.Is(stdinErr, context.Canceled) {
		return sseErr
	}
	if sseErr == nil {
		return stdinErr
	}
	return errors.Join(stdinErr, sseErr)
}

// stdinPump reads JSON-RPC lines from stdin and POSTs each to /mcp.
//
// Messages sent before the session is established (before the server
// responds to `initialize` with a `MCP-Session-Id` header) are
// processed SYNCHRONOUSLY — one at a time, in stdin order. This
// prevents the race where a goroutine carrying `notifications/initialized`
// wins the CAS slot and arrives at the server before `initialize`.
//
// After the session is established, messages are dispatched in parallel
// goroutines tracked by wg so Run can wait for them to drain.
func (r *HTTPToStdioRelay) stdinPump(ctx context.Context, wg *sync.WaitGroup) error {
	reader := bufio.NewReaderSize(r.Stdin, maxStdinLineBytes)
	postSem := make(chan struct{}, maxConcurrentPOSTs)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readJSONRPCLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.EOF
			}
			return fmt.Errorf("stdin read: %w", err)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		// Synchronous path until session established — guarantees
		// message ordering (initialize first) and session-id capture
		// before any parallel dispatch.
		if r.getSessionID() == "" {
			r.handlePOST(ctx, line)
			continue
		}

		// Session known — safe to parallelize.
		select {
		case postSem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}

		wg.Add(1)
		go func(body []byte) {
			defer wg.Done()
			defer func() { <-postSem }()
			r.handlePOST(ctx, body)
		}(line)
	}
}

// handlePOST sends one JSON-RPC message over HTTP POST and forwards the
// server's response(s) back to stdout. On HTTP failure with a request
// (has id), synthesizes a JSON-RPC error response so the client does
// not hang awaiting a reply.
func (r *HTTPToStdioRelay) handlePOST(ctx context.Context, body []byte) {
	meta, metaErr := decodeJSONRPCMeta(body)

	req, err := http.NewRequestWithContext(ctx, "POST", r.URL, bytes.NewReader(body))
	if err != nil {
		r.logErr("build POST request: %v", err)
		r.sendSyntheticError(meta, metaErr, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sid := r.getSessionID(); sid != "" {
		req.Header.Set(mcpSessionIDHeader, sid)
	}

	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down; do not synthesize a response
		}
		r.logErr("POST %s: %v", r.URL, err)
		r.sendSyntheticError(meta, metaErr, err)
		return
	}
	defer resp.Body.Close()

	// Capture session ID minted by the server on first initialize.
	if sid := resp.Header.Get(mcpSessionIDHeader); sid != "" {
		r.setSessionID(sid)
	}

	switch resp.StatusCode {
	case http.StatusAccepted: // 202 — no body for notifications/responses
		return
	case http.StatusOK:
		contentType := resp.Header.Get("Content-Type")
		if strings.HasPrefix(contentType, "text/event-stream") {
			if err := r.pipeSSE(ctx, resp.Body); err != nil {
				r.logErr("POST SSE pipe: %v", err)
			}
			return
		}
		// application/json (or anything else) — single message body.
		msg, err := io.ReadAll(resp.Body)
		if err != nil {
			r.logErr("read POST response body: %v", err)
			r.sendSyntheticError(meta, metaErr, err)
			return
		}
		r.writeLine(msg)
	case http.StatusNotFound:
		// Session dropped by server; relay could re-initialize automatically,
		// but for v1 we surface the error to the client. Antigravity will
		// spawn a fresh relay if it retries.
		r.logErr("session lost (server returned 404)")
		r.sendSyntheticError(meta, metaErr, fmt.Errorf("session lost"))
	default:
		msg, _ := io.ReadAll(resp.Body)
		r.logErr("POST non-2xx: status=%d body=%q", resp.StatusCode, msg)
		r.sendSyntheticError(meta, metaErr, fmt.Errorf("HTTP %d", resp.StatusCode))
	}
}

// sseListener opens a long-lived GET /mcp SSE stream and forwards each
// event's JSON payload to stdout. A settled response can be resumed; a
// material response-body failure ends this listener.
func (r *HTTPToStdioRelay) sseListener(ctx context.Context) error {
	const maxAttempts = 3
	var lastEventID string
	attempts, failedBodies := 0, 0

	for {
		if ctx.Err() != nil {
			return nil
		}
		attempts++

		// Wait for session before first SSE request; server requires
		// MCP-Session-Id on GET.
		if r.getSessionID() == "" {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}

		req, err := http.NewRequestWithContext(ctx, "GET", r.URL, nil)
		if err != nil {
			return fmt.Errorf("build GET request: %w", err)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set(mcpSessionIDHeader, r.getSessionID())
		if lastEventID != "" {
			req.Header.Set(lastEventIDHeader, lastEventID)
		}

		resp, err := r.HTTPClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.logErr("GET SSE: %v", err)
			if attempts >= maxAttempts {
				return err
			}
			if !sleepOrDone(ctx, time.Second) {
				return nil
			}
			continue
		}

		nextID, framePending, closedLive, err := r.settleGETBody(ctx, resp.Body, resp.StatusCode, lastEventID)
		healthy := err == nil
		if err != nil {
			if !closedLive || !relayGETOnly(err, relayGETTransientRead) {
				return err
			}
			// A timeout at a frame boundary can be normal idle, unlike a
			// truncated body or a timeout while assembling a frame.
			healthy = !framePending && relayGETOnly(err, relayGETReadTimeout)
			if !healthy {
				failedBodies++
				if failedBodies >= maxAttempts {
					return fmt.Errorf("GET SSE body retry budget exhausted: %w", err)
				}
			}
		}
		if resp.StatusCode == http.StatusMethodNotAllowed {
			// Server doesn't support server-initiated SSE (spec §allows).
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			r.logErr("GET SSE non-2xx: status=%d", resp.StatusCode)
			if !sleepOrDone(ctx, time.Second) {
				return nil
			}
			continue
		}

		lastEventID = nextID
		// Resume after a clean EOF or a verified transient read and Close.
		if !sleepOrDone(ctx, time.Second) {
			return nil
		}
		if healthy {
			attempts, failedBodies = 0, 0
		}
	}
}

// settleGETBody closes the response acquired by the ordinary GET listener.
// It reports the last delimited ID, whether a frame was pending, whether
// Close succeeded while both phases were live, and any independent error.
func (r *HTTPToStdioRelay) settleGETBody(ctx context.Context, body io.ReadCloser, status int, startID string) (string, bool, bool, error) {
	lastID := startID
	var framePending bool
	var readErr, readCtxErr error
	if status == http.StatusOK {
		lastID, framePending, readErr = r.readSSEStream(ctx, body, startID)
		readCtxErr = ctx.Err()
	}
	closeErr := body.Close()
	closeCtxErr := ctx.Err()
	closedLive := closeErr == nil && readCtxErr == nil && closeCtxErr == nil

	if relayGETDetached(readErr, readCtxErr) {
		readErr = nil
	}
	if relayGETDetached(closeErr, closeCtxErr) {
		closeErr = nil
	}
	if readErr != nil {
		readErr = fmt.Errorf("GET SSE read: %w", readErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("GET SSE close: %w", closeErr)
	}
	return lastID, framePending, closedLive, errors.Join(readErr, closeErr)
}

func relayGETTransientRead(err error) bool {
	return err == io.ErrUnexpectedEOF || relayGETReadTimeout(err)
}

func relayGETReadTimeout(err error) bool {
	timeout, ok := err.(interface{ Timeout() bool })
	return ok && timeout.Timeout()
}

// relayGETDetached accepts the exact context sentinel observed at the end of
// this operation, not a distinct timeout that happens to implement Is for it.
func relayGETDetached(err, phaseErr error) bool {
	switch phaseErr {
	case context.Canceled:
		return relayGETOnly(err, func(leaf error) bool { return leaf == context.Canceled })
	case context.DeadlineExceeded:
		return relayGETOnly(err, func(leaf error) bool { return leaf == context.DeadlineExceeded })
	default:
		return false
	}
}

// relayGETOnly checks every cause before treating an outcome as expected.
// A joined cancellation or timeout must not hide an independent failure.
func relayGETOnly(err error, match func(error) bool) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !relayGETOnly(cause, match) {
				return false
			}
		}
		return len(causes) != 0
	}
	if cause := errors.Unwrap(err); cause != nil {
		return relayGETOnly(cause, match)
	}
	return match(err)
}

// readSSEStream reports the last delimited ID, whether a frame was pending,
// and the read outcome. It does not attest stdout writes or Close.
func (r *HTTPToStdioRelay) readSSEStream(ctx context.Context, body io.Reader, startID string) (string, bool, error) {
	return readRelaySSEFrames(ctx, body, startID, 0, relaySSEDelimited, func(payload []byte) (bool, error) {
		r.writeLine(payload)
		return false, nil
	})
}

type relaySSEFramePolicy uint8

const (
	relaySSELegacyEOF relaySSEFramePolicy = iota
	relaySSEDelimited
)

// readRelaySSE retains the finite observed exchange's existing EOF behavior.
// A matched reply can stop that exchange without claiming body EOF.
func readRelaySSE(ctx context.Context, body io.Reader, startID string, maxEventBytes int, receive func([]byte) (bool, error)) (string, error) {
	lastID, _, err := readRelaySSEFrames(ctx, body, startID, maxEventBytes, relaySSELegacyEOF, receive)
	return lastID, err
}

func readRelaySSEFrames(ctx context.Context, body io.Reader, startID string, maxEventBytes int, policy relaySSEFramePolicy, receive func([]byte) (bool, error)) (string, bool, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxStdinLineBytes)
	var incompleteLine bool
	if policy == relaySSEDelimited {
		scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
			advance, token, err := bufio.ScanLines(data, atEOF)
			if atEOF && advance > 0 && data[advance-1] != '\n' {
				// ScanLines also emits trailing fragments, trimming a bare
				// CR to an empty token. Neither is a complete SSE line.
				incompleteLine = true
				token = nil
			}
			return advance, token, err
		})
	}

	var dataBuf strings.Builder
	lastID := startID
	pendingID := startID
	framePending := false

	flush := func() (bool, error) {
		if dataBuf.Len() == 0 {
			return false, nil
		}
		payload := dataBuf.String()
		dataBuf.Reset()
		// SSE `data:` payloads may span multiple lines (joined with \n per spec).
		// For our use case MCP messages are single JSON objects and never contain
		// raw newlines, so the joined form equals the JSON bytes.
		return receive([]byte(payload))
	}

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			if readErr := scanner.Err(); policy == relaySSEDelimited && readErr != nil {
				// A read can report both a token and a failure. Don't replace
				// an already observed ordinary failure with cancellation.
				return lastID, framePending, readErr
			}
			return lastID, framePending, err
		}
		line := scanner.Text()
		switch {
		case line == "":
			stop, err := flush()
			if policy == relaySSEDelimited && err == nil {
				lastID = pendingID
				framePending = false
			}
			if stop || err != nil {
				return lastID, framePending, err
			}
		case strings.HasPrefix(line, "data:"):
			framePending = true
			// Per SSE spec the value is everything after the first colon,
			// optionally with one leading space stripped.
			val := strings.TrimPrefix(line, "data:")
			val = strings.TrimPrefix(val, " ")
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(val)
			if maxEventBytes > 0 && dataBuf.Len() > maxEventBytes {
				return lastID, framePending, errStdinLineTooLong
			}
		case strings.HasPrefix(line, "id:"):
			id := strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			if policy == relaySSEDelimited {
				pendingID = id
				framePending = true
			} else {
				lastID = id
			}
		default:
			// Other SSE field lines (event:, retry:, comment lines starting
			// with ':', or unrecognized fields) are ignored — the relay is
			// transport-level and forwards only the data: payload.
		}
	}
	if err := scanner.Err(); err != nil {
		return lastID, framePending || incompleteLine, err
	}
	if policy == relaySSEDelimited {
		// A clean EOF discards an unfinished frame and keeps the last
		// committed ID. Only an actual read failure can be a transport error.
		return lastID, framePending || incompleteLine, ctx.Err()
	}
	_, err := flush()
	return lastID, false, err
}

// pipeSSE handles the rare case where POST /mcp returns an SSE stream
// (long-running request). The payload framing is identical to the GET
// case, but a separate code path keeps the POST handler focused on
// request-scoped responses.
func (r *HTTPToStdioRelay) pipeSSE(ctx context.Context, body io.Reader) error {
	_, _, _ = r.readSSEStream(ctx, body, "")
	return nil
}

// terminateSession issues a best-effort DELETE /mcp with the session
// header. Failures are logged and ignored — relay is shutting down
// regardless.
func (r *HTTPToStdioRelay) terminateSession() {
	sid := r.takeSessionID()
	if sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "DELETE", r.URL, nil)
	if err != nil {
		return
	}
	req.Header.Set(mcpSessionIDHeader, sid)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		r.logErr("DELETE /mcp: %v", err)
		return
	}
	resp.Body.Close()
}

// sendSyntheticError emits a JSON-RPC error response to stdout so a
// client awaiting a response does not hang indefinitely. Called when
// the underlying HTTP POST fails. If the original request had no id
// (notification), no synthetic response is emitted (none is expected).
func (r *HTTPToStdioRelay) sendSyntheticError(meta *jsonrpcMeta, metaErr error, cause error) {
	if metaErr != nil || meta == nil || len(meta.ID) == 0 || string(meta.ID) == "null" {
		return
	}
	// Error code -32603 = JSON-RPC "Internal error" per spec.
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(meta.ID),
		"error": map[string]any{
			"code":    -32603,
			"message": fmt.Sprintf("mcp-local-hub relay: %v", cause),
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		r.logErr("marshal synthetic error: %v", err)
		return
	}
	r.writeLine(raw)
}

// writeLine writes a single JSON-RPC message plus trailing newline under
// the stdout mutex. The message must be a single-line JSON payload —
// line-delimited framing per MCP stdio transport spec.
func (r *HTTPToStdioRelay) writeLine(msg []byte) {
	msg = bytes.TrimRight(msg, "\r\n")
	r.stdoutMu.Lock()
	defer r.stdoutMu.Unlock()
	_, _ = r.Stdout.Write(msg)
	_, _ = r.Stdout.Write([]byte("\n"))
}

func (r *HTTPToStdioRelay) logErr(format string, args ...any) {
	fmt.Fprintf(r.Stderr, "[relay] "+format+"\n", args...)
}

func (r *HTTPToStdioRelay) getSessionID() string {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	return r.sessionID
}

func (r *HTTPToStdioRelay) setSessionID(sid string) {
	// Only store the first session id; rotation would happen via
	// explicit re-initialize which is out of v1 scope.
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	if r.sessionID == "" {
		r.sessionID = sid
	}
}

func (r *HTTPToStdioRelay) takeSessionID() string {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	sid := r.sessionID
	r.sessionID = ""
	return sid
}

// readJSONRPCLine reads up to the next newline from r and returns the
// raw bytes (without the terminator). Errors include io.EOF (clean
// detach) and any bufio.Reader error.
func readJSONRPCLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) > maxStdinLineBytes {
			return nil, errStdinLineTooLong
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(line) == 0 && err != nil {
			return nil, err
		}
		return bytes.TrimRight(line, "\r\n"), err
	}
}

// decodeJSONRPCMeta extracts the jsonrpc/id/method triple without
// copying the full message. Returns (nil, err) on malformed input,
// in which case callers should skip synthesizing an error reply
// (we have no id to address it to).
func decodeJSONRPCMeta(body []byte) (*jsonrpcMeta, error) {
	var m jsonrpcMeta
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if m.JSONRPC != "2.0" {
		return nil, fmt.Errorf("unexpected jsonrpc version %q", m.JSONRPC)
	}
	return &m, nil
}

// sleepOrDone waits for either the timeout or ctx cancellation. Returns
// true if the timeout fired (caller should continue), false if canceled.
func sleepOrDone(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
