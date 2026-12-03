package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOwnedLegacyPOSTPairsRepliesWithoutDroppingControls(t *testing.T) {
	const req = `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`
	const wanted = `{"jsonrpc":"2.0","id":1,"result":{"fixture":"wanted"}}`
	const other = `{"jsonrpc":"2.0","id":2,"result":{"fixture":"other"}}`
	const peer = `{"jsonrpc":"2.0","id":1,"method":"sampling/createMessage"}`
	const notification = `{"jsonrpc":"2.0","method":"notifications/progress"}`
	for _, c := range []struct {
		name, contentType, payload string
		want                       int
		error                      bool
	}{
		{"finite-matched", "application/json", wanted, 1, false},
		{"finite-unpaired", "application/json", other, 1, true},
		{"event-stream", "text/event-stream", "data: " + other + "\n\ndata: " + peer + "\n\ndata: " + notification + "\n\ndata: " + wanted + "\n\n", 3, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			posts := 0
			body := &relayResponseBody{Reader: strings.NewReader(c.payload)}
			transport := relayOutputRoundTrip(func(h *http.Request) (*http.Response, error) {
				if h.Method != http.MethodPost {
					return nil, fmt.Errorf("unexpected fixture method %s", h.Method)
				}
				posts++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{c.contentType}}, Body: body}, nil
			})
			var out bytes.Buffer
			r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard, HTTPClient: &http.Client{Transport: transport}}
			r.handlePOST(t.Context(), []byte(req))
			if posts != 1 || body.closed != 1 {
				t.Fatalf("POSTs=%d body closes=%d", posts, body.closed)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != c.want || strings.Contains(out.String(), "\"fixture\":\"other\"") {
				t.Fatalf("unexpected owned POST output: %s", out.String())
			}
			var f struct{ ID, Error, Result json.RawMessage }
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &f); err != nil || string(f.ID) != "1" || (len(f.Error) != 0) != c.error {
				t.Fatalf("completion did not belong to this request: %s, %v", lines[len(lines)-1], err)
			}
			if c.want == 3 && (lines[0] != peer || lines[1] != notification) {
				t.Fatalf("valid controls not delivered in order: %+v", lines)
			}
		})
	}
}

func TestLegacyPOSTRejectsUnsolicitedCompletion(t *testing.T) {
	cases := []struct {
		name, request, reply string
		status               int
		expect               bool
	}{
		{"one-way acknowledged", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", http.StatusAccepted, false},
		{"one-way cannot complete another request", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","id":1,"result":{}}`, http.StatusOK, false},
		{"required reply cannot be acknowledged silently", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, "", http.StatusAccepted, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			body := &relayResponseBody{Reader: strings.NewReader(c.reply)}
			h := http.Header{"Content-Type": []string{"application/json"}}
			r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdout: &out, Stderr: io.Discard, HTTPClient: &http.Client{Transport: relayOutputRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: c.status, Header: h, Body: body}, nil
			})}}
			r.handlePOST(t.Context(), []byte(c.request))
			if body.closed != 1 {
				t.Fatalf("body closed %d times", body.closed)
			}
			if !c.expect {
				if out.Len() != 0 {
					t.Fatalf("unsolicited completion %s", out.String())
				}
				return
			}
			var f struct{ ID, Error json.RawMessage }
			if e := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &f); e != nil || string(f.ID) != "1" || len(f.Error) == 0 {
				t.Fatalf("missing original-id error: %s (%v)", out.String(), e)
			}
		})
	}
}
