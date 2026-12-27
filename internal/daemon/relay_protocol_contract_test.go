package daemon

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRelayProtocolVersionHeaders(t *testing.T) {
	const version = "2025-11-25"
	const session = "fixture-session"
	var output bytes.Buffer
	var diagnostics bytes.Buffer
	var methods []string
	r := &HTTPToStdioRelay{
		URL: "http://fixture.invalid/mcp", Stdout: &output, Stderr: &diagnostics,
		HTTPClient: &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
			methods = append(methods, req.Method)
			gotVersion := req.Header.Get("MCP-Protocol-Version")
			gotSID := req.Header.Get(mcpSessionIDHeader)
			if len(methods) == 1 {
				if gotVersion != "" || gotSID != "" {
					t.Errorf("first POST version = %q, session = %q", gotVersion, gotSID)
				}
				h := http.Header{"Content-Type": {"application/json"}}
				h.Set(mcpSessionIDHeader, session)
				return &http.Response{StatusCode: http.StatusOK, Header: h,
					Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`))}, nil
			}
			if gotVersion != version || gotSID != session {
				t.Errorf("%s version = %q, session = %q", req.Method, gotVersion, gotSID)
			}
			status, body := http.StatusAccepted, ""
			switch req.Method {
			case http.MethodGet:
				status = http.StatusMethodNotAllowed
			case http.MethodDelete:
				status, body = http.StatusOK, "deleted"
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}
	r.handlePOST(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	r.handlePOST(t.Context(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if err := r.sseListener(t.Context()); err != nil {
		t.Fatalf("GET listener: %v", err)
	}
	r.terminateSession()
	if got := strings.Join(methods, " "); got != "POST POST GET DELETE" || diagnostics.Len() != 0 {
		t.Fatalf("methods=%q diagnostics=%q", got, diagnostics.String())
	}
}

func TestRelayResponsePOSTRedirectNeverResends(t *testing.T) {
	var output bytes.Buffer
	var paths []string
	client := &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		if len(paths) == 1 {
			return &http.Response{StatusCode: http.StatusTemporaryRedirect,
				Header: http.Header{"Location": {"/next"}}, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{}}`))}, nil
	})}
	r := &HTTPToStdioRelay{URL: "http://fixture.invalid/mcp", Stdout: &output, Stderr: io.Discard, HTTPClient: client}
	r.handlePOST(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
	if len(paths) != 1 || paths[0] != "/mcp" || !strings.Contains(output.String(), "HTTP 307") || client.CheckRedirect != nil {
		t.Fatalf("paths=%v, output=%q, supplied policy retained=%t", paths, output.String(), client.CheckRedirect == nil)
	}
}

func TestRelayResponseBodyLimits(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body string
		status                  int
	}{
		{"finite", "application/json", `{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("a", int(maxHTTPHostBodyBytes)) + `"}`, http.StatusOK},
		{"status error", "", strings.Repeat("a", int(maxHTTPHostBodyBytes)+128), http.StatusBadGateway},
		{"aggregate SSE", "text/event-stream", strings.Repeat("data: "+strings.Repeat("a", maxStdinLineBytes/2)+"\n", 10) + "\n", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := strings.NewReader(tc.body)
			body := &relayGETFixtureBody{read: reader.Read}
			var output bytes.Buffer
			var diagnostics bytes.Buffer
			r := &HTTPToStdioRelay{
				URL: "http://fixture.invalid/mcp", Stdout: &output, Stderr: &diagnostics,
				HTTPClient: &http.Client{Transport: qualificationFakeHTTP(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.contentType}}, Body: body}, nil
				})},
			}
			r.handlePOST(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			if reader.Len() == 0 || body.closes != 1 || !strings.Contains(diagnostics.String(), errBodyTooLarge.Error()) {
				t.Fatalf("unread=%d closes=%d limit diagnosed=%t", reader.Len(), body.closes, strings.Contains(diagnostics.String(), errBodyTooLarge.Error()))
			}
		})
	}
}

type relayProtocolShortWriter struct{ cause error }

func (w relayProtocolShortWriter) Write([]byte) (int, error) { return 0, w.cause }

func TestRelayResponseGETDeliveryFailureStopsBeforeResume(t *testing.T) {
	reads := 0
	frame := "id: undelivered\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n"
	stream := strings.NewReader(frame)
	body := &relayGETFixtureBody{read: stream.Read}
	r := &HTTPToStdioRelay{
		URL: "http://fixture.invalid/mcp", Stdout: relayProtocolShortWriter{io.ErrUnexpectedEOF}, Stderr: io.Discard,
		HTTPClient: &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
			reads++
			if reads > 1 {
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})},
	}
	r.setSessionID("fixture")
	if err := r.sseListener(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) || reads != 1 || body.closes != 1 {
		t.Fatalf("GET outcome = %v, reads=%d, body closes=%d", err, reads, body.closes)
	}

	cursor, _, err := r.readSSEStream(t.Context(), strings.NewReader(frame), "previous")
	if !errors.Is(err, io.ErrUnexpectedEOF) || cursor != "previous" {
		t.Fatalf("failed delivery advanced cursor to %q or lost error %v", cursor, err)
	}
}

func TestRelayResponseGETCommitsPrimingThenDeliversMessages(t *testing.T) {
	const payload = `{"jsonrpc":"2.0","method":"notifications/progress"}`
	input := "id: primed\nevent: priming\ndata: priming data\n\n" +
		"id: invalid\x00value\ndata: " + payload + "\n\n"
	var output bytes.Buffer
	r := &HTTPToStdioRelay{Stdout: &output}
	cursor, _, err := r.readSSEStream(t.Context(), strings.NewReader(input), "start")
	if err != nil || cursor != "primed" || output.String() != payload+"\n" {
		t.Fatalf("GET cursor=%q output=%q error=%v", cursor, output.String(), err)
	}
}
