package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"mcp-local-hub/internal/mcpcompat"
)

type relaySSECursor struct {
	ID         string
	ReplaySafe bool
	retryDelay time.Duration
}

// Only the parser's input boundary issues this type. A receiver error that
// happens to wrap EOF is still an output failure and must never resume.
type relaySSEReadError struct {
	cause         error
	trailingFrame bool
}

func (e *relaySSEReadError) Error() string { return e.cause.Error() }
func (e *relaySSEReadError) Unwrap() error { return e.cause }

func relayLegacyResumption(version string) bool {
	// The 2026-07-28 transport removed session and Last-Event-ID resumption.
	// Unknown versions do not acquire legacy behavior by date comparison.
	switch version {
	case "2025-03-26", "2025-06-18", "2025-11-25":
		return true
	default:
		return false
	}
}

// pipePOSTSSE owns the original response and every GET continuation. It keeps
// the POST's identity and deadline through resumption and never repeats POST.
func (r *HTTPToStdioRelay) pipePOSTSSE(ctx context.Context, client *http.Client, original *http.Request, response *http.Response, expected json.RawMessage, forwardReply func([]byte) error) (bool, error) {
	version := original.Header.Get(mcpProtocolVersionHeader)
	session := original.Header.Get(mcpSessionIDHeader)
	cursor := relaySSECursor{retryDelay: time.Second}
	var replay *relaySSECursor
	if len(expected) > 0 {
		replay = &cursor
	}
	completed, continuing := false, false
	forward := func(payload []byte) (bool, error) {
		if !utf8.Valid(payload) || !json.Valid(payload) {
			return false, errors.New("POST SSE payload is not valid UTF-8 JSON")
		}
		kind, id, err := mcpcompat.InspectRPCFrame(payload)
		if err != nil {
			return false, nil
		}
		switch kind {
		case mcpcompat.RPCRequest, mcpcompat.RPCNotification:
			return false, r.writeLine(payload)
		case mcpcompat.RPCReply:
			if !completed && mcpcompat.SameRPCID(expected, id) {
				if err := forwardReply(payload); err != nil {
					return false, err
				}
				completed = true
			}
		}
		return completed && continuing, nil
	}

	for {
		_, _, readErr := readRelaySSEFrames(ctx, response.Body, cursor.ID, int(maxRelayResponseBytes), relaySSEDelimited, forward, replay)
		if closeErr := response.Body.Close(); closeErr != nil {
			return completed, errors.Join(readErr, fmt.Errorf("close request stream: %w", closeErr))
		}
		if completed || len(expected) == 0 {
			// The ordinary initial stream may end with an unfinished trailing
			// frame after a valid reply. Keep its complete delivered frames.
			var readFailure *relaySSEReadError
			if completed && !continuing && errors.As(readErr, &readFailure) && readFailure.trailingFrame {
				readErr = nil
			}
			return completed, readErr
		}
		if ctx.Err() != nil {
			return false, errors.Join(ctx.Err(), readErr)
		}
		var interrupted *relaySSEReadError
		if readErr != nil && !errors.As(readErr, &interrupted) {
			return false, readErr
		}
		if !relayLegacyResumption(version) || cursor.ID == "" || !cursor.ReplaySafe {
			return false, errors.Join(readErr, errors.New("POST response incomplete; no admitted replay-safe continuation"))
		}
		if !sleepOrDone(ctx, cursor.retryDelay) {
			return false, errors.Join(ctx.Err(), readErr)
		}
		resume, err := http.NewRequestWithContext(ctx, http.MethodGet, original.URL.String(), nil)
		if err != nil {
			return false, errors.Join(readErr, fmt.Errorf("build POST stream continuation: %w", err))
		}
		resume.Header.Set("Accept", "text/event-stream")
		resume.Header.Set(lastEventIDHeader, cursor.ID)
		setRelaySessionHeaders(resume, session, version)
		response, err = client.Do(resume)
		if err != nil {
			return false, errors.Join(readErr, fmt.Errorf("GET POST stream continuation: %w", err))
		}
		if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
			failure := fmt.Errorf("POST stream continuation refused: HTTP %d or non-SSE media type", response.StatusCode)
			switch {
			case response.StatusCode == http.StatusNotFound && session != "":
				failure = errors.Join(failure, errRelaySessionLost)
			case response.StatusCode >= 300 && response.StatusCode < 400:
				failure = errors.Join(failure, errRelayRedirectRefused)
			}
			return false, errors.Join(readErr, failure, response.Body.Close())
		}
		continuing = true
	}
}
