package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// After one effectful POST, only its cursor GET may supply the reply.
// A terminal continuation failure must escape Run and settle the session.
func TestRelayPOSTResumedGETFailure(t *testing.T) {
	const session, version = "bound-session", "2025-11-25"
	const reply = "data: " + relayResumeResult + "\n\n"
	// Each line fits. The aggregate exceeds the event bound but would otherwise
	// be a valid JSON reply with leading whitespace.
	padding := "data: " + strings.Repeat(" ", maxStdinLineBytes/2) + "\n"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"output", http.StatusOK, reply, io.ErrUnexpectedEOF},
		{"oversized_event", http.StatusOK, strings.Repeat(padding, int(maxRelayResponseBytes)/(maxStdinLineBytes/2)) + reply, errBodyTooLarge},
		{"expired_session", http.StatusNotFound, reply, errRelaySessionLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				initial := &relayResumeBody{reader: strings.NewReader("id: cursor\nretry: 0\n\n")}
				resumed := &relayResumeBody{reader: strings.NewReader(tc.body)}
				var output bytes.Buffer
				r := &HTTPToStdioRelay{
					URL: "http://relay.invalid/mcp", Stdin: strings.NewReader(relayResumeRequest + "\n"),
					Stdout: &output, Stderr: io.Discard, sessionID: session, protocolVersion: version,
				}
				if tc.want == io.ErrUnexpectedEOF {
					r.Stdout = io.MultiWriter(&output, relayResumeFailWriter{})
				}
				listening := make(chan struct{})
				var requests []string
				r.HTTPClient = &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
					if req.URL.String() != r.URL || req.Header.Get(mcpSessionIDHeader) != session || req.Header.Get(mcpProtocolVersionHeader) != version {
						t.Error("lost endpoint or session binding")
					}
					cursor := req.Header.Get(lastEventIDHeader)
					// Keep the independent listener pending until Run cancels it.
					if req.Method == http.MethodGet && cursor == "" {
						select {
						case <-listening:
							t.Error("unexpected second listener")
						default:
							close(listening)
						}
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					requests = append(requests, req.Method)
					switch len(requests) {
					case 1:
						if req.Method != http.MethodPost {
							t.Error("missing effectful POST")
						}
						select {
						case <-listening:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
						return relayResumeResponse(req, initial), nil
					case 2:
						if req.Method != http.MethodGet || cursor != "cursor" || initial.closes != 1 {
							t.Errorf("continuation: method=%s cursor=%q initial closes=%d", req.Method, cursor, initial.closes)
						}
						response := relayResumeResponse(req, resumed)
						response.StatusCode = tc.status
						return response, nil
					case 3:
						if req.Method != http.MethodDelete || resumed.closes != 1 {
							t.Errorf("cleanup: method=%s resumed closes=%d", req.Method, resumed.closes)
						}
						return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
					default:
						return nil, errors.New("unexpected request after cleanup")
					}
				})}
				err := r.Run(ctx)
				if !errors.Is(err, tc.want) || ctx.Err() != nil {
					t.Fatalf("Run=%v, want %v before caller cancellation", err, tc.want)
				}
				if strings.Join(requests, ",") != "POST,GET,DELETE" || initial.closes != 1 || resumed.closes != 1 {
					t.Fatalf("requests=%v closes=%d/%d", requests, initial.closes, resumed.closes)
				}
				if sid, v := r.getSession(); sid != "" || v != "" {
					t.Fatal("failed session still bound")
				}
				if tc.want == io.ErrUnexpectedEOF {
					if output.String() != relayResumeResult {
						t.Fatalf("attempted output=%q", output.String())
					}
					return
				}
				var got struct {
					ID     int
					Error  *json.RawMessage
					Result json.RawMessage
				}
				if err := json.Unmarshal(output.Bytes(), &got); err != nil || got.ID != 42 || got.Error == nil || got.Result != nil {
					t.Fatalf("want one error for original call, got %q", output.String())
				}
			})
		})
	}
}
