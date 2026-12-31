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
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mcp-local-hub/internal/mcpcompat"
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

	// InterruptStdin is an optional capability granted by the input owner.
	// Run joins it and never infers ownership from a borrowed reader.
	InterruptStdin func() error

	// An initialize POST owns its candidate until its valid reply is delivered.
	// Only an accepted session ID is echoed on subsequent requests.
	sessionMu       sync.Mutex
	sessionID       string
	protocolVersion string
	initializing    bool
	qualificationMu sync.Mutex
	qualification   *mcpHTTPQualificationOwner

	// stdoutMu serializes output frames and owns the first failure and its
	// signal to the current Run.
	stdoutMu     sync.Mutex
	stdoutErr    error
	stdoutCancel context.CancelFunc

	postMu     sync.Mutex
	postErr    error
	postCancel context.CancelFunc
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
	mcpSessionIDHeader       = "MCP-Session-Id"
	lastEventIDHeader        = "Last-Event-ID"
	mcpProtocolVersionHeader = "MCP-Protocol-Version"

	// A project stdio cancellation can miss while the MCP session stays live.
	mcpCancelOutcomeHeader  = "MCPHub-Cancellation-Outcome"
	mcpCancelUnknownRequest = "unknown-request"

	// Default HTTP timeout matches what Claude Code uses against our
	// Serena daemon (60 s total). Individual SSE streams are read
	// without a body-read deadline — only the overall connection
	// inherits the HTTPClient's timeout when set to 0 here.
	defaultHTTPTimeoutSec = 60

	// Max line the relay accepts from stdin. MCP messages are typically
	// KB-sized; 1 MiB is a generous ceiling that catches runaway inputs
	// without rejecting any real MCP payload.
	maxStdinLineBytes = 1 << 20 // 1 MiB

	// Bound ordinary POST workers; the input owner sends controls independently.
	maxConcurrentPOSTs = 64

	// Finite responses and each pending SSE event share the HTTP host body envelope.
	maxRelayResponseBytes = maxHTTPHostBodyBytes
)

var errStdinLineTooLong = errors.New("stdin line exceeds maxStdinLineBytes")
var errRelaySessionLost = errors.New("HTTP session expired; restart the transport and initialize a new session; earlier calls may have executed and were not replayed")
var errRelayRedirectRefused = errors.New("relay HTTP redirect refused")

// Run keeps borrowed stdin on the calling goroutine. After input settles it
// drains accepted POSTs, cancels and joins ordinary GET, then sends best-effort
// DELETE /mcp. A failed stdout frame cancels the lifetime; Run returns material
// errors after joining its workers. Only an explicit InterruptStdin grant can
// wake an otherwise blocked reader.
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
	r.stdoutMu.Lock()
	r.stdoutErr = nil
	r.stdoutCancel = cancel
	r.stdoutMu.Unlock()
	r.postMu.Lock()
	r.postErr = nil
	r.postCancel = cancel
	r.postMu.Unlock()

	err := r.runRelayIO(runCtx, cancel, r.sseListener)
	r.terminateSession()
	r.postMu.Lock()
	postErr := r.postErr
	r.postCancel = nil
	r.postMu.Unlock()
	r.stdoutMu.Lock()
	stdoutErr := r.stdoutErr
	r.stdoutCancel = nil
	r.stdoutMu.Unlock()
	if stdoutErr != nil && !errors.Is(err, stdoutErr) && !errors.Is(postErr, stdoutErr) {
		err = errors.Join(err, stdoutErr)
	}
	return errors.Join(err, postErr)
}

func (r *HTTPToStdioRelay) runRelayIO(runCtx context.Context, cancel context.CancelFunc, listen func(context.Context) error) error {
	var postWG sync.WaitGroup
	sseErrCh := make(chan error, 1)
	go func() {
		err := listen(runCtx)
		if errors.Is(err, errRelaySessionLost) || errors.Is(err, errRelayRedirectRefused) {
			cancel()
		}
		sseErrCh <- err
	}()

	stdinErr, interruptErr := r.pumpInput(runCtx, &postWG)

	// Drain in-flight POSTs before canceling SSE — we don't want to
	// drop the last responses the client is waiting for.
	postWG.Wait()

	// Cancellation stops context-aware GET; the result arrives after its owned
	// response body is settled. Failed output can cancel this lifetime earlier.
	cancel()
	sseErr := <-sseErrCh
	if relayGETOnly(stdinErr, func(cause error) bool { return cause == io.EOF || cause == context.Canceled }) {
		stdinErr = nil
	}
	return errors.Join(stdinErr, sseErr, interruptErr)
}

// pumpInput attaches only the interruption capability explicitly granted by
// the input owner. Reading stays on the Run goroutine; no reader is abandoned.
// Disarm before draining accepted POSTs so normal EOF does not later interrupt
// settled input when Run cancels its HTTP context. If interruption already
// started, join it and retain its outcome independently of the read outcome.
func (r *HTTPToStdioRelay) pumpInput(ctx context.Context, wg *sync.WaitGroup) (error, error) {
	if err := ctx.Err(); err != nil {
		return err, nil
	}
	interrupt := r.InterruptStdin
	if interrupt == nil {
		return r.stdinPump(ctx, wg), nil
	}
	done := make(chan struct{})
	var interruptErr error
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		interruptErr = interrupt()
	})
	stdinErr := r.stdinPump(ctx, wg)
	if !stop() {
		<-done
		if interruptErr != nil {
			interruptErr = fmt.Errorf("relay stdin interruption: %w", interruptErr)
		}
	}
	// Interruption may end the read with EOF, Canceled or an independent
	// native error. None of those replaces an expired operation deadline.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		stdinErr = errors.Join(ctx.Err(), stdinErr)
	}
	return stdinErr, interruptErr
}

// stdinPump keeps initialization synchronous. Afterwards bounded workers
// own requests; an ordinary request with no available slot is refused locally.
// Valid notifications and client replies use the input owner's synchronous
// POST outside those slots. Other frames keep their existing route.
func (r *HTTPToStdioRelay) stdinPump(ctx context.Context, wg *sync.WaitGroup) error {
	reader := bufio.NewReaderSize(r.Stdin, maxStdinLineBytes)
	postSem := make(chan struct{}, maxConcurrentPOSTs)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readJSONRPCLine(reader)
		if err != nil {
			return fmt.Errorf("stdin read: %w", err)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		frame, _ := mcpcompat.InspectRPCAdmissionFrame(line)
		sid, version := r.getSession()
		if sid == "" && version == "" {
			r.handlePOSTFrame(ctx, line, frame)
			continue
		}

		direct := frame.Kind == mcpcompat.RPCReply || frame.Kind == mcpcompat.RPCNotification
		if direct || (sid == "" && frame.Kind != mcpcompat.RPCRequest) {
			r.handlePOSTFrame(ctx, line, frame)
			continue
		}

		select {
		case postSem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		default:
			if frame.Kind == mcpcompat.RPCRequest {
				r.sendCapacityRefusal(ctx, frame.ID)
				continue
			}
			select {
			case postSem <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-postSem }()
			r.handlePOSTFrame(ctx, line, frame)
		}()
	}
}

// handlePOST sends one JSON-RPC message over HTTP POST and forwards the
// server's response(s) back to stdout. On HTTP failure with a request
// (has id), synthesizes a JSON-RPC error response so the client does
// not hang awaiting a reply.
func (r *HTTPToStdioRelay) handlePOST(ctx context.Context, body []byte) {
	frame, _ := mcpcompat.InspectRPCAdmissionFrame(body)
	r.handlePOSTFrame(ctx, body, frame)
}

func (r *HTTPToStdioRelay) handlePOSTFrame(ctx context.Context, body []byte, frame mcpcompat.RPCAdmissionFrame) {
	if ctx.Err() != nil {
		return
	}
	cancelNotification := frame.Kind == mcpcompat.RPCNotification && frame.Method == "notifications/cancelled"
	var meta *jsonrpcMeta
	var expected json.RawMessage
	if frame.Method != "" && mcpcompat.HasRPCIDType(frame.ID) {
		meta = &jsonrpcMeta{Method: frame.Method, ID: frame.ID}
		expected = frame.ID
	}
	initializes := meta != nil && meta.Method == "initialize"
	if initializes {
		if !r.beginInitialize() {
			r.sendSyntheticError(meta, errors.New("a relay session is already admitted or initializing"))
			return
		}
		defer r.endInitialize()
	}

	// One deadline owns POST and any continuation. Preserve a caller's
	// unlimited client policy and respect an earlier Run deadline.
	client := r.directSessionClient()
	requestCtx := ctx
	if client.Timeout > 0 {
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithTimeout(ctx, client.Timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		r.logErr("build POST request: %v", err)
		r.sendSyntheticError(meta, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	sid, version := r.getSession()
	setRelaySessionHeaders(req, sid, version)

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		r.logErr("POST %s: %v", r.URL, err)
		r.sendSyntheticError(meta, err)
		return
	}
	candidate, cleanupVersion := "", ""
	closeResponse := true
	if initializes && resp.StatusCode == http.StatusOK {
		candidate = resp.Header.Get(mcpSessionIDHeader)
	}
	defer func() {
		if closeResponse {
			if err := resp.Body.Close(); err != nil {
				r.logErr("close POST response: %v", err)
			}
		}
		if candidate != "" && candidate != r.getSessionID() {
			r.deleteSession(candidate, cleanupVersion)
		}
	}()
	forwardReply := func(payload []byte) error {
		if initializes {
			cleanupVersion = relayInitializeVersion(payload)
		}
		if err := r.writeLine(payload); err != nil {
			return err
		}
		if cleanupVersion != "" && r.setSession(candidate, cleanupVersion) {
			candidate = ""
		}
		return nil
	}

	switch resp.StatusCode {
	case http.StatusAccepted:
		r.sendSyntheticError(meta, errors.New("POST returned HTTP 202 without a JSON-RPC response"))
	case http.StatusOK:
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			closeResponse = false
			received, err := r.pipePOSTSSE(requestCtx, &client, req, resp, expected, forwardReply)
			shuttingDown := ctx.Err() != nil
			if err != nil {
				r.recordPOSTFailure(ctx, fmt.Errorf("POST SSE pipe: %w", err))
				if !shuttingDown {
					r.logErr("POST SSE pipe: %v", err)
				}
			}
			if !received && !shuttingDown {
				r.sendSyntheticError(meta, errors.Join(mcpcompat.ErrRPCResponseUnpaired, err))
			}
			return
		}
		if meta == nil {
			return
		}
		msg, err := readAllWithLimit(resp.Body, maxRelayResponseBytes)
		if err != nil {
			r.logErr("read POST response body: %v", err)
			r.sendSyntheticError(meta, err)
			return
		}
		if err := mcpcompat.CheckRPCReply(msg, expected); err != nil {
			r.sendSyntheticError(meta, err)
			return
		}
		if err := forwardReply(msg); err != nil {
			r.logErr("POST reply output: %v", err)
		}
	case http.StatusNotFound:
		if cancelNotification && sid != "" {
			outcomes := resp.Header.Values(mcpCancelOutcomeHeader)
			sessionIDs := resp.Header.Values(mcpSessionIDHeader)
			if len(outcomes) == 1 && outcomes[0] == mcpCancelUnknownRequest &&
				len(sessionIDs) == 1 && sessionIDs[0] == sid {
				r.logErr("POST cancellation: unknown pending request (HTTP 404)")
				return
			}
		}
		failure := errRelaySessionLost
		if sid == "" {
			failure = errors.New("POST endpoint returned HTTP 404")
		}
		r.recordPOSTFailure(ctx, failure)
		r.logErr("POST: %v", failure)
		r.sendSyntheticError(meta, failure)
	default:
		msg, readErr := readAllWithLimit(resp.Body, maxRelayResponseBytes)
		statusErr := fmt.Errorf("HTTP %d", resp.StatusCode)
		if readErr != nil {
			r.logErr("POST non-2xx: status=%d body read: %v", resp.StatusCode, readErr)
		} else {
			r.logErr("POST non-2xx: status=%d body=%q", resp.StatusCode, msg)
		}
		r.sendSyntheticError(meta, errors.Join(statusErr, readErr))
	}
}

// recordPOSTFailure ends the affected relay lifetime. Run joins workers and
// keeps independent failures acquired before cancellation.
func (r *HTTPToStdioRelay) recordPOSTFailure(ctx context.Context, err error) {
	if err == nil || (ctx.Err() == context.Canceled && relayGETDetached(err, ctx.Err())) {
		return
	}
	r.postMu.Lock()
	r.postErr = errors.Join(r.postErr, err)
	cancel := r.postCancel
	r.postMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *HTTPToStdioRelay) directSessionClient() http.Client {
	client := *r.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

// sseListener opens a long-lived GET /mcp SSE stream and forwards each
// event's JSON payload to stdout. A settled response can be resumed; a
// material response-body failure ends this listener.
func (r *HTTPToStdioRelay) sseListener(ctx context.Context) error {
	const maxAttempts = 3
	client := r.directSessionClient()
	var lastEventID string
	attempts, failedBodies := 0, 0

	for {
		if ctx.Err() != nil {
			return nil
		}

		// Wait for session before first SSE request; server requires
		// MCP-Session-Id on GET.
		sid, version := r.getSession()
		if sid == "" {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}

		attempts++
		req, err := http.NewRequestWithContext(ctx, "GET", r.URL, nil)
		if err != nil {
			return fmt.Errorf("build GET request: %w", err)
		}
		req.Header.Set("Accept", "text/event-stream")
		setRelaySessionHeaders(req, sid, version)
		if lastEventID != "" {
			req.Header.Set(lastEventIDHeader, lastEventID)
		}

		resp, err := client.Do(req)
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
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return errors.Join(errRelaySessionLost, err)
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			return errors.Join(fmt.Errorf("%w: GET HTTP %d", errRelayRedirectRefused, resp.StatusCode), err)
		}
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
	if _, ok := err.(*relayStdoutError); ok {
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
// and the read or delivery outcome. The cursor advances after successful delivery.
func (r *HTTPToStdioRelay) readSSEStream(ctx context.Context, body io.Reader, startID string) (string, bool, error) {
	return readRelaySSEFrames(ctx, body, startID, int(maxRelayResponseBytes), relaySSEDelimited, func(payload []byte) (bool, error) {
		return false, r.writeLine(payload)
	}, nil)
}

type relaySSEFramePolicy uint8

const (
	relaySSELegacyEOF relaySSEFramePolicy = iota
	relaySSEDelimited
)

// readRelaySSE retains the finite observed exchange's existing EOF behavior.
// A matched reply can stop that exchange without claiming body EOF.
func readRelaySSE(ctx context.Context, body io.Reader, startID string, maxEventBytes int, receive func([]byte) (bool, error)) (string, error) {
	lastID, _, err := readRelaySSEFrames(ctx, body, startID, maxEventBytes, relaySSELegacyEOF, receive, nil)
	return lastID, err
}

func readRelaySSEFrames(ctx context.Context, body io.Reader, startID string, maxEventBytes int, policy relaySSEFramePolicy, receive func([]byte) (bool, error), replay *relaySSECursor) (string, bool, error) {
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
	var hasData bool
	var eventName string
	lastID := startID
	pendingID := startID
	framePending := false
	explicitID, delivered := false, false

	flush := func() (bool, error) {
		payload := dataBuf.String()
		messageEvent := eventName == "" || eventName == "message"
		dataBuf.Reset()
		eventName = ""
		hasData = false
		if payload == "" || !messageEvent {
			return false, nil
		}
		delivered = true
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
				if replay != nil {
					if explicitID {
						replay.ReplaySafe = pendingID != "" && (pendingID != replay.ID || (replay.ReplaySafe && !delivered))
					} else if delivered {
						replay.ReplaySafe = false
					}
					replay.ID = pendingID
				}
				explicitID, delivered = false, false
			}
			if stop || err != nil {
				if policy == relaySSEDelimited {
					err = errors.Join(err, scanner.Err())
				}
				return lastID, framePending, err
			}
		case strings.HasPrefix(line, "data:"):
			framePending = true
			// Per SSE spec the value is everything after the first colon,
			// optionally with one leading space stripped.
			val := strings.TrimPrefix(line, "data:")
			val = strings.TrimPrefix(val, " ")
			additional := len(val)
			if hasData {
				additional++
			}
			if maxEventBytes > 0 && additional > maxEventBytes-dataBuf.Len() {
				if policy == relaySSELegacyEOF {
					return lastID, framePending, errStdinLineTooLong
				}
				return lastID, framePending, errors.Join(errBodyTooLarge, scanner.Err())
			}
			if hasData {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(val)
			hasData = dataBuf.Len() > 0 || policy == relaySSEDelimited
		case policy == relaySSEDelimited && (line == "event" || strings.HasPrefix(line, "event:")):
			_, val, _ := strings.Cut(line, ":")
			eventName = strings.TrimPrefix(val, " ")
			framePending = true
		case strings.HasPrefix(line, "id:") || (policy == relaySSEDelimited && line == "id"):
			_, val, _ := strings.Cut(line, ":")
			if policy == relaySSEDelimited {
				if !strings.ContainsRune(val, '\x00') {
					pendingID = strings.TrimPrefix(val, " ")
					explicitID = true
					framePending = true
				}
			} else {
				lastID = strings.TrimSpace(val)
			}
		case replay != nil && strings.HasPrefix(line, "retry:"):
			val := strings.TrimPrefix(strings.TrimPrefix(line, "retry:"), " ")
			if val != "" && strings.IndexFunc(val, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
				const maxMillis = uint64((1<<63 - 1) / time.Millisecond)
				millis, err := strconv.ParseUint(val, 10, 64)
				if err != nil || millis > maxMillis {
					return lastID, framePending, errors.Join(errors.New("SSE retry exceeds supported duration"), scanner.Err())
				}
				replay.retryDelay = time.Duration(millis) * time.Millisecond
			}
		default:
			// Comments and unknown fields do not contribute to a frame.
		}
	}
	if err := scanner.Err(); err != nil {
		if replay != nil && !errors.Is(err, bufio.ErrTooLong) && !errors.Is(err, bufio.ErrNegativeAdvance) &&
			!errors.Is(err, bufio.ErrAdvanceTooFar) && !errors.Is(err, bufio.ErrBadReadCount) {
			err = &relaySSEReadError{cause: err}
		}
		return lastID, framePending || incompleteLine, err
	}
	if replay != nil && (hasData || incompleteLine) && ctx.Err() == nil {
		return lastID, true, &relaySSEReadError{cause: io.ErrUnexpectedEOF, trailingFrame: true}
	}
	if policy == relaySSEDelimited {
		// A clean EOF discards an unfinished frame and keeps the last
		// committed ID. Only an actual read failure can be a transport error.
		return lastID, framePending || incompleteLine, ctx.Err()
	}
	_, err := flush()
	return lastID, false, err
}

// The caller has already paired and delivered this reply. A successful
// initialize result must carry a version before a session can be accepted.
func relayInitializeVersion(payload []byte) string {
	var reply struct {
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(payload, &reply) != nil || reply.Result == nil {
		return ""
	}
	version := reply.Result.ProtocolVersion
	if _, err := time.Parse(time.DateOnly, version); err != nil {
		return ""
	}
	return version
}

// terminateSession releases the accepted session at relay shutdown.
func (r *HTTPToStdioRelay) terminateSession() {
	if sid, version := r.takeSession(); sid != "" {
		r.deleteSession(sid, version)
	}
}

// deleteSession makes one bounded cleanup request to the issuing endpoint.
func (r *HTTPToStdioRelay) deleteSession(sid, version string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, r.URL, nil)
	if err != nil {
		r.logErr("build DELETE /mcp: %v", err)
		return
	}
	setRelaySessionHeaders(req, sid, version)
	client := r.directSessionClient()
	resp, err := client.Do(req)
	if err == nil {
		err = mcpcompat.ConsumeSessionDeleteReply(resp)
	}
	if err != nil {
		r.logErr("DELETE /mcp: %v", err)
	}
}

// sendCapacityRefusal uses the validated ID token exactly as it appeared in
// a bounded stdin request; the fixed envelope fits within the response limit.
func (r *HTTPToStdioRelay) sendCapacityRefusal(ctx context.Context, id json.RawMessage) {
	const prefix = `{"error":{"code":-32603,"message":"mcp-local-hub relay: request capacity exhausted; message was not forwarded"},"id":`
	const suffix = `,"jsonrpc":"2.0"}`
	reply := make([]byte, 0, len(prefix)+len(id)+len(suffix))
	reply = append(reply, prefix...)
	reply = append(reply, id...)
	reply = append(reply, suffix...)
	if err := r.writeLineWithContext(ctx, reply); err != nil && err != ctx.Err() {
		r.logErr("synthetic reply output: %v", err)
	}
}

// sendSyntheticError emits a JSON-RPC error response to stdout so a
// client awaiting a response does not hang indefinitely. Only an original
// request can receive a synthetic response.
func (r *HTTPToStdioRelay) sendSyntheticError(meta *jsonrpcMeta, cause error) {
	if meta == nil {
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
	if err := r.writeLine(raw); err != nil {
		r.logErr("synthetic reply output: %v", err)
	}
}

// relayStdoutError keeps a delivery failure distinct from a retryable stream read.
type relayStdoutError struct{ cause error }

func (e *relayStdoutError) Error() string { return "relay stdout: " + e.cause.Error() }
func (e *relayStdoutError) Unwrap() error { return e.cause }

// writeLine accepts one bounded UTF-8 JSON frame. A failed frame poisons
// stdout so a second producer cannot append a successful-looking reply.
func (r *HTTPToStdioRelay) writeLine(msg []byte) error {
	return r.writeLineWithContext(context.Background(), msg)
}

func (r *HTTPToStdioRelay) writeLineWithContext(ctx context.Context, msg []byte) error {
	r.stdoutMu.Lock()
	defer r.stdoutMu.Unlock()
	if r.stdoutErr != nil {
		return r.stdoutErr
	}
	var frame bytes.Buffer
	var err error
	switch {
	case int64(len(msg)) > maxRelayResponseBytes:
		err = errBodyTooLarge
	case !utf8.Valid(msg):
		err = errors.New("JSON message is not valid UTF-8")
	default:
		err = json.Compact(&frame, msg)
	}
	// A cancelled refusal never starts writing its frame or marks stdout failed.
	if cancelErr := ctx.Err(); cancelErr != nil {
		return cancelErr
	}
	if err == nil {
		for _, part := range [][]byte{frame.Bytes(), []byte("\n")} {
			var n int
			n, err = r.Stdout.Write(part)
			if err == nil && n != len(part) {
				err = io.ErrShortWrite
			}
			if err != nil {
				break
			}
		}
	}
	if err != nil {
		r.stdoutErr = &relayStdoutError{cause: err}
		if r.stdoutCancel != nil {
			r.stdoutCancel()
		}
	}
	return r.stdoutErr
}

func (r *HTTPToStdioRelay) logErr(format string, args ...any) {
	fmt.Fprintf(r.Stderr, "[relay] "+format+"\n", args...)
}

func setRelaySessionHeaders(req *http.Request, sid, version string) {
	if sid != "" {
		req.Header.Set(mcpSessionIDHeader, sid)
	}
	if version != "" {
		req.Header.Set(mcpProtocolVersionHeader, version)
	}
}

func (r *HTTPToStdioRelay) getSessionID() string {
	sid, _ := r.getSession()
	return sid
}

func (r *HTTPToStdioRelay) getSession() (sid, version string) {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	return r.sessionID, r.protocolVersion
}

func (r *HTTPToStdioRelay) beginInitialize() bool {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	if r.initializing || r.sessionID != "" || r.protocolVersion != "" {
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
	r.setSession(sid, "")
}

func (r *HTTPToStdioRelay) setSession(sid, version string) bool {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	if r.sessionID != "" || r.protocolVersion != "" {
		return false
	}
	r.sessionID, r.protocolVersion = sid, version
	return true
}

func (r *HTTPToStdioRelay) takeSessionID() string {
	sid, _ := r.takeSession()
	return sid
}

func (r *HTTPToStdioRelay) takeSession() (sid, version string) {
	r.sessionMu.Lock()
	defer r.sessionMu.Unlock()
	sid, version = r.sessionID, r.protocolVersion
	r.sessionID, r.protocolVersion = "", ""
	return sid, version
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
