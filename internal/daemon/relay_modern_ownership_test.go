package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixtureModernPOSTTransport func(*http.Request) (*http.Response, error)

func (f fixtureModernPOSTTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixtureModernShortStdout struct{}

func (fixtureModernShortStdout) Write(v []byte) (int, error) { return max(0, len(v)-1), nil }

func TestModernPOSTOwnsInitializeSessionOnlyAfterDelivery(t *testing.T) {
	const sent = "{\"jsonrpc\":\"2.0\",\"method\":\"initialize\",\"id\":1}"
	const accepted = "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-11-25\"}}"
	for _, c := range []struct {
		name, response, prior, want string
		badOutput, deleteCandidate  bool
	}{
		{"matched", accepted, "", "fixture-sid", false, false},
		{"empty result", "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}", "", "", false, true},
		{"unrelated", "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}", "", "", false, true},
		{"matched error", "{\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32603,\"message\":\"fixture\"}}", "", "", false, true},
		{"short output", accepted, "", "", true, true},
		{"incumbent preserved", "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}", "fixture-sid", "fixture-sid", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var deletes int
			var output bytes.Buffer
			r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &output, Stderr: io.Discard}
			if c.badOutput {
				r.Stdout = fixtureModernShortStdout{}
			}
			if c.prior != "" {
				r.setSessionID(c.prior)
			}
			r.HTTPClient = &http.Client{Transport: fixtureModernPOSTTransport(func(req *http.Request) (*http.Response, error) {
				h := make(http.Header)
				switch req.Method {
				case http.MethodDelete:
					if req.Header.Get(mcpSessionIDHeader) != "fixture-sid" {
						t.Error("wrong provisional session cleanup")
					}
					deletes++
					return &http.Response{StatusCode: http.StatusAccepted, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
				case http.MethodPost:
					h.Set("Content-Type", "application/json")
					h.Set(mcpSessionIDHeader, "fixture-sid")
					return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(c.response))}, nil
				default:
					return nil, fmt.Errorf("unexpected request method %s", req.Method)
				}
			})}
			r.handlePOST(t.Context(), []byte(sent))
			if got := r.getSessionID(); got != c.want || (deletes == 1) != c.deleteCandidate || deletes > 1 {
				t.Fatalf("session=%q deletes=%d, want %q / delete=%t", got, deletes, c.want, c.deleteCandidate)
			}
		})
	}
}

func TestModernPOSTAcknowledgementCannotCompleteAnotherRequest(t *testing.T) {
	for _, c := range []struct {
		name, request, reply string
		status               int
		wantReply            bool
	}{
		{"request cannot be silently acknowledged", "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\"}", "", http.StatusAccepted, true},
		{"notification acknowledgement stays silent", "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}", "", http.StatusAccepted, false},
		{"notification has no reply to forward", "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}", "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}", http.StatusOK, false},
		{"client response has no reply to forward", "{\"jsonrpc\":\"2.0\",\"id\":8,\"result\":{}}", "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}", http.StatusOK, false},
		{"failed client response does not produce a response", "{\"jsonrpc\":\"2.0\",\"id\":8,\"result\":{}}", "", http.StatusNotFound, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard, HTTPClient: &http.Client{Transport: fixtureModernPOSTTransport(func(*http.Request) (*http.Response, error) {
				h := http.Header{"Content-Type": []string{"application/json"}}
				return &http.Response{StatusCode: c.status, Header: h, Body: io.NopCloser(strings.NewReader(c.reply))}, nil
			})}}
			r.handlePOST(t.Context(), []byte(c.request))
			if !c.wantReply {
				if out.Len() != 0 {
					t.Fatalf("unexpected completion: %s", out.String())
				}
				return
			}
			var f struct{ ID, Error json.RawMessage }
			if err := json.Unmarshal(out.Bytes(), &f); err != nil || string(f.ID) != "1" || len(f.Error) == 0 {
				t.Fatalf("expected original-ID error: %s (%v)", out.String(), err)
			}
		})
	}
}

func TestModernOneWayPOSTKeepsStreamControlsOnly(t *testing.T) {
	const notice = "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}"
	const peer = "{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"sampling/createMessage\"}"
	const reply = "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}"
	stream := "data: " + reply + "\n\ndata: " + notice + "\n\ndata: " + peer + "\n\n"
	var out bytes.Buffer
	transport := fixtureModernPOSTTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})
	r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard, HTTPClient: &http.Client{Transport: transport}}
	r.handlePOST(t.Context(), []byte(notice))
	if got := out.String(); got != notice+"\n"+peer+"\n" {
		t.Fatalf("unexpected one-way stream output: %s", got)
	}
}

type fixtureModernNotifyStdout struct {
	wait func()
}

func (w fixtureModernNotifyStdout) Write(p []byte) (int, error) {
	if string(p) == "\n" {
		w.wait()
	}
	return len(p), nil
}

func TestModernInitializeHoldsOwnershipUntilCompleteLine(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	r := &HTTPToStdioRelay{
		URL:    "http://relay.fixture/mcp",
		Stdout: fixtureModernNotifyStdout{wait: func() { close(entered); <-release }},
		Stderr: io.Discard,
		HTTPClient: &http.Client{Transport: fixtureModernPOSTTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}, http.CanonicalHeaderKey(mcpSessionIDHeader): {"fixture-sid"}},
				Body:       io.NopCloser(strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-11-25\"}}")),
			}, nil
		})},
	}
	go func() {
		defer close(done)
		r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"method\":\"initialize\",\"id\":1}"))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initialize did not start writing stdout delimiter")
	}
	if got := r.getSessionID(); got != "" {
		t.Errorf("session published before full stdout line: %q", got)
	}
	unblock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("initialize did not settle")
	}
	if got := r.getSessionID(); got != "fixture-sid" {
		t.Fatalf("session after full delivery: %q", got)
	}
}

func TestModernInitializeFramesFormattedJSON(t *testing.T) {
	const first = "{"
	const second = "\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-11-25\"}}"
	const expected = first + second + "\n"
	for _, c := range []struct{ contentType, response string }{
		{"application/json", first + "\n  " + second},
		{"text/event-stream", "data: " + first + "\ndata: " + second + "\n\n"},
	} {
		t.Run(c.contentType, func(t *testing.T) {
			var out bytes.Buffer
			r := &HTTPToStdioRelay{
				URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard,
				HTTPClient: &http.Client{Transport: fixtureModernPOSTTransport(func(*http.Request) (*http.Response, error) {
					h := make(http.Header)
					h.Set("Content-Type", c.contentType)
					h.Set(mcpSessionIDHeader, "fixture-sid")
					return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(c.response))}, nil
				})},
			}
			r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"method\":\"initialize\",\"id\":1}"))
			if got := out.String(); got != expected {
				t.Fatalf("stdout did not receive one complete frame: %q", got)
			}
			if got := r.getSessionID(); got != "fixture-sid" {
				t.Fatalf("session after valid framed delivery: %q", got)
			}
		})
	}
}

func TestModernInitializeWithoutSessionPreservesStatelessPOST(t *testing.T) {
	var out bytes.Buffer
	var posted int
	r := &HTTPToStdioRelay{
		URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard,
		HTTPClient: &http.Client{Transport: fixtureModernPOSTTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.Header.Get(mcpSessionIDHeader) != "" {
				t.Fatalf("unexpected request in stateless mode: method=%s, session=%q", req.Method, req.Header.Get(mcpSessionIDHeader))
			}
			posted++
			if posted == 1 {
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-11-25\"}}")),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusAccepted, Header: make(http.Header), Body: http.NoBody}, nil
		})},
	}
	r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"method\":\"initialize\",\"id\":1}"))
	r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}"))
	r.terminateSession()
	if r.getSessionID() != "" || posted != 2 || bytes.Count(out.Bytes(), []byte("\n")) != 1 {
		t.Fatalf("stateless exchange: session=%q posts=%d, output=%q", r.getSessionID(), posted, out.String())
	}
}

func TestModernInitializeDoesNotChangeSessionRoute(t *testing.T) {
	var out bytes.Buffer
	var requests int
	client := &http.Client{Transport: fixtureModernPOSTTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Method != http.MethodPost || req.URL.Path != "/mcp" {
			t.Errorf("unexpected follow-up: %s %s", req.Method, req.URL.Path)
			return nil, fmt.Errorf("unexpected follow-up")
		}
		h := make(http.Header)
		h.Set("Location", "/mcp-canonical")
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: h, Body: http.NoBody}, nil
	})}
	r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard, HTTPClient: client}
	r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"method\":\"initialize\",\"id\":1}"))
	var f struct{ ID, Error json.RawMessage }
	if err := json.Unmarshal(out.Bytes(), &f); err != nil || string(f.ID) != "1" || len(f.Error) == 0 {
		t.Fatalf("expected original-ID error: %s (%v)", out.String(), err)
	}
	if requests != 1 || r.getSessionID() != "" || client.CheckRedirect != nil {
		t.Fatalf("initialize route changed: requests=%d session=%q caller-policy-unchanged=%t", requests, r.getSessionID(), client.CheckRedirect == nil)
	}
}
