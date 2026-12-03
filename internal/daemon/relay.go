package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mcp-local-hub/internal/mcpcompat"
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
	sessionID       string // "" until accepted
	initializing    bool   // exactly one unbound initialize owns a candidate
	qualificationMu sync.Mutex
	qualification   *mcpHTTPQualificationOwner

	// stdoutMu serializes writes from both stdin-pump and sse-listener
	// goroutines so interleaved JSON lines never corrupt the wire.
	stdoutMu  sync.Mutex
	stdoutErr error // first failed frame poisons this run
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

// Run starts the relay. It returns when stdin reaches EOF (client detached)
// or ctx is canceled, whichever comes first, after issuing a best-effort
// DELETE /mcp to the server for graceful session termination.
//
// Errors from either goroutine propagate; the first error wins. Context
// cancellation is not an error — clean client detach returns nil.
//
// Lifecycle rules:
//   - stdin pump reads lines and dispatches POSTs in parallel goroutines
//     tracked by postWG.
//   - When stdin returns (EOF or read error), Run first waits for all
//     in-flight POSTs to drain so the last response reaches stdout before
//     the SSE listener is canceled and DELETE /mcp is sent.
//   - If external ctx cancels, SSE listener exits immediately and POST
//     goroutines either complete (if their HTTP response was already
//     in flight) or abort with ctx.Canceled. In-flight responses from
//     concurrent POSTs race with cancel but we prefer clean shutdown
//     over forcing completion.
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
	r.stdoutMu.Lock()
	r.stdoutErr = nil
	r.stdoutMu.Unlock()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var postWG sync.WaitGroup
	sseErrCh := make(chan error, 1)

	go func() {
		sseErrCh <- r.sseListener(runCtx)
	}()

	stdinErr := r.stdinPump(runCtx, &postWG)

	// Drain in-flight POSTs before canceling SSE — we don't want to
	// drop the last responses the client is waiting for.
	postWG.Wait()

	// Shut down SSE listener by canceling runCtx, then wait for it.
	cancel()
	<-sseErrCh

	// Best-effort session termination — don't block caller on failure.
	r.terminateSession()

	if stdinErr != nil && !errors.Is(stdinErr, io.EOF) && !errors.Is(stdinErr, context.Canceled) {
		return stdinErr
	}
	r.stdoutMu.Lock()
	defer r.stdoutMu.Unlock()
	return r.stdoutErr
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
	kind, expected, frameErr := mcpcompat.ClassifyRPCFrame(body)
	wantsReply := frameErr == nil && kind == mcpcompat.RPCRequest
	if !wantsReply {
		expected = ""
	}
	initializes := wantsReply && metaErr == nil && meta.Method == "initialize"
	if initializes {
		if !r.beginInitialize() {
			r.sendSyntheticError(meta, metaErr, errors.New("a relay session is already admitted or initializing"))
			return
		}
		defer r.endInitialize()
	}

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

	do := r.HTTPClient.Do
	if initializes {
		do = r.doSessionRequest
	}
	resp, err := do(req)
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down; do not synthesize a response
		}
		r.logErr("POST %s: %v", r.URL, err)
		r.sendSyntheticError(meta, metaErr, err)
		return
	}
	candidate := ""
	if initializes && resp.StatusCode == http.StatusOK {
		candidate = resp.Header.Get(mcpSessionIDHeader)
	}
	defer func() {
		_ = resp.Body.Close()
		if candidate != "" && candidate != r.getSessionID() {
			r.deleteSession(candidate)
		}
	}()
	var outputErr error
	forward := func(payload []byte, matched bool) error {
		if outputErr = r.writeLine(payload); outputErr != nil {
			return outputErr
		}
		if matched && initializes && candidate != "" && hasRelayInitializeVersion(payload) {
			r.setSessionID(candidate)
			if r.getSessionID() == candidate {
				candidate = ""
			}
		}
		return nil
	}

	switch resp.StatusCode {
	case http.StatusAccepted: // Only one-way requests can be acknowledged without a reply.
		if wantsReply {
			r.sendSyntheticError(meta, metaErr, errors.New("POST returned HTTP 202 without a JSON-RPC response"))
		}
		return
	case http.StatusOK:
		contentType := resp.Header.Get("Content-Type")
		if strings.HasPrefix(contentType, "text/event-stream") {
			received, err := r.pipeMatchedPOSTSSE(ctx, resp.Body, expected, forward)
			if err != nil {
				r.logErr("POST SSE pipe: %v", err)
			}
			if wantsReply && !received && outputErr == nil && ctx.Err() == nil {
				r.sendSyntheticError(meta, metaErr, mcpcompat.ErrRPCResponseUnpaired)
			}
			return
		}
		if !wantsReply {
			return
		}

		// application/json (or anything else) — single message body.
		msg, err := io.ReadAll(resp.Body)
		if err != nil {
			r.logErr("read POST response body: %v", err)
			r.sendSyntheticError(meta, metaErr, err)
			return
		}
		if !mcpcompat.MatchesRPCReply(msg, expected) {
			r.sendSyntheticError(meta, metaErr, mcpcompat.ErrRPCResponseUnpaired)
			return
		}
		if err := forward(msg, true); err != nil {
			r.logErr("POST reply output: %v", err)
		}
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
// event's JSON payload to stdout. Reconnects once after a 1 s pause on
// stream drop.
func (r *HTTPToStdioRelay) sseListener(ctx context.Context) error {
	var lastEventID string
	attempts := 0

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
			if attempts >= 3 {
				return err
			}
			if !sleepOrDone(ctx, time.Second) {
				return nil
			}
			continue
		}

		if resp.StatusCode == http.StatusMethodNotAllowed {
			// Server doesn't support server-initiated SSE (spec §allows).
			resp.Body.Close()
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			r.logErr("GET SSE non-2xx: status=%d", resp.StatusCode)
			if !sleepOrDone(ctx, time.Second) {
				return nil
			}
			continue
		}

		lastEventID = r.readSSEStream(ctx, resp.Body, lastEventID)
		resp.Body.Close()

		// Stream ended cleanly (server closed). Reconnect after brief pause.
		if !sleepOrDone(ctx, time.Second) {
			return nil
		}
		attempts = 0 // reset on clean close
	}
}

// readSSEStream reads an SSE response body until EOF or ctx cancel,
// forwarding each `data:` event's JSON payload to stdout. Returns the
// last observed event ID so the caller may resume.
func (r *HTTPToStdioRelay) readSSEStream(ctx context.Context, body io.Reader, startID string) string {
	lastID, _ := readRelaySSE(ctx, body, startID, 0, func(payload []byte) (bool, error) {
		r.writeLine(payload)
		return false, nil
	})
	return lastID
}

// The legacy relay and finite observed exchange share the same SSE framing.
// A matched response can stop an observed POST without claiming body EOF.
func readRelaySSE(ctx context.Context, body io.Reader, startID string, maxEventBytes int, receive func([]byte) (bool, error)) (string, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxStdinLineBytes)

	var dataBuf strings.Builder
	lastID := startID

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
		if ctx.Err() != nil {
			return lastID, ctx.Err()
		}
		line := scanner.Text()
		switch {
		case line == "":
			if stop, err := flush(); stop || err != nil {
				return lastID, err
			}
		case strings.HasPrefix(line, "data:"):
			// Per SSE spec the value is everything after the first colon,
			// optionally with one leading space stripped.
			val := strings.TrimPrefix(line, "data:")
			val = strings.TrimPrefix(val, " ")
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(val)
			if maxEventBytes > 0 && dataBuf.Len() > maxEventBytes {
				return lastID, errStdinLineTooLong
			}
		case strings.HasPrefix(line, "id:"):
			lastID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		default:
			// Other SSE field lines (event:, retry:, comment lines starting
			// with ':', or unrecognized fields) are ignored — the relay is
			// transport-level and forwards only the data: payload.
		}
	}
	if err := scanner.Err(); err != nil {
		return lastID, err
	}
	_, err := flush()
	return lastID, err
}

// pipeMatchedPOSTSSE forwards valid controls, and at most one matching
// reply. An empty expected ID admits controls only (a one-way POST).
func (r *HTTPToStdioRelay) pipeMatchedPOSTSSE(ctx context.Context, body io.Reader, expected mcpcompat.RequestIDKey, forward func([]byte, bool) error) (bool, error) {
	received := false
	_, err := readRelaySSE(ctx, body, "", 0, func(payload []byte) (bool, error) {
		kind, id, err := mcpcompat.ClassifyRPCFrame(payload)
		if err != nil {
			return false, nil
		}
		switch kind {
		case mcpcompat.RPCRequest, mcpcompat.RPCNotification:
			return false, forward(payload, false)
		case mcpcompat.RPCReply:
			if expected != "" && !received && id == expected {
				if err := forward(payload, true); err != nil {
					return false, err
				}
				received = true
			}
		}
		return false, nil
	})
	return received, err
}

// Require a version-bearing result before accepting a session; full MCP
// capability and version negotiation remain the client's responsibility.
func hasRelayInitializeVersion(payload []byte) bool {
	var reply struct {
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	return json.Unmarshal(payload, &reply) == nil && reply.Result != nil && reply.Result.ProtocolVersion != ""
}

// terminateSession issues a best-effort DELETE /mcp with the session
// header. Failures are logged and ignored — relay is shutting down
// regardless.
func (r *HTTPToStdioRelay) terminateSession() {
	if sid := r.takeSessionID(); sid != "" {
		r.deleteSession(sid)
	}
}

// Session acquisition and cleanup must address the same configured endpoint.
func (r *HTTPToStdioRelay) doSessionRequest(req *http.Request) (*http.Response, error) {
	client := *r.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}

func (r *HTTPToStdioRelay) deleteSession(sid string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "DELETE", r.URL, nil)
	if err != nil {
		return
	}
	req.Header.Set(mcpSessionIDHeader, sid)
	resp, err := r.doSessionRequest(req)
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
	if metaErr != nil || meta == nil || meta.Method == "" || len(meta.ID) == 0 || string(meta.ID) == "null" {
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
// the stdout mutex. Multiline HTTP payloads must fit one MCP stdio frame.
func (r *HTTPToStdioRelay) writeLine(msg []byte) error {
	msg = bytes.TrimRight(msg, "\r\n")
	if bytes.IndexAny(msg, "\r\n") >= 0 {
		var frame bytes.Buffer
		if err := json.Compact(&frame, msg); err != nil {
			return fmt.Errorf("frame MCP stdout message: %w", err)
		}
		msg = frame.Bytes()
	}
	r.stdoutMu.Lock()
	defer r.stdoutMu.Unlock()
	if r.stdoutErr != nil {
		return r.stdoutErr
	}
	for _, part := range [][]byte{msg, []byte("\n")} {
		n, err := r.Stdout.Write(part)
		if err == nil && n != len(part) {
			err = io.ErrShortWrite
		}
		if err != nil {
			r.stdoutErr = err
			break
		}
	}
	return r.stdoutErr
}

func (r *HTTPToStdioRelay) logErr(format string, args ...any) {
	fmt.Fprintf(r.Stderr, "[relay] "+format+"\n", args...)
}

func (r *HTTPToStdioRelay) getSessionID() string {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	return r.sessionID
}

func (r *HTTPToStdioRelay) beginInitialize() bool {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	if r.initializing || r.sessionID != "" {
		return false
	}
	r.initializing = true
	return true
}

func (r *HTTPToStdioRelay) endInitialize() {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	r.initializing = false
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
