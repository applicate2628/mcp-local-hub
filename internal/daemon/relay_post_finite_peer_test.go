package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// A finite response belongs to one request. Keep an accepted sibling open
// until the client has actually received the first outcome on stdout.
func TestRelayFiniteReplyKeepsAcceptedPeer(t *testing.T) {
	const session, version = "shared", "2025-11-25"
	const peerRequest = `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`
	const peerReply = `{"jsonrpc":"2.0","id":7,"result":{"tools":[]}}`
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		for _, overflow := range []bool{false, true} {
			t.Run(fmt.Sprintf("http_%d/overflow=%v", status, overflow), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					accepted, release := make(chan struct{}), make(chan struct{})
					var peerCalls, effects, deletes atomic.Int32
					// A full read would deliver a valid result in both cases. Leave bytes
					// beyond the sentinel to distinguish a bounded read from a full drain.
					padding := int(maxRelayResponseBytes) - len(relayResumeResult)
					if overflow {
						padding = int(maxRelayResponseBytes)
					}
					reader := strings.NewReader(strings.Repeat(" ", padding) + relayResumeResult)
					body := &relayResumeBody{reader: reader}
					var output bytes.Buffer
					r := &HTTPToStdioRelay{
						URL: "http://relay.invalid/mcp", sessionID: session, protocolVersion: version,
						Stdin: strings.NewReader(peerRequest + "\n" + relayResumeRequest + "\n"), Stdout: &output, Stderr: io.Discard,
					}
					r.HTTPClient = &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
						if req.Header.Get(mcpSessionIDHeader) != session || req.Header.Get(mcpProtocolVersionHeader) != version {
							t.Error("session binding changed")
						}
						switch req.Method {
						case http.MethodGet:
							return relayExpiryResponse(req, http.StatusMethodNotAllowed, "", "", ""), nil
						case http.MethodDelete:
							deletes.Add(1)
							return relayExpiryResponse(req, http.StatusNoContent, "", "", ""), nil
						case http.MethodPost:
							defer req.Body.Close()
							raw, err := io.ReadAll(req.Body)
							if err != nil {
								return nil, err
							}
							switch string(raw) {
							case peerRequest:
								if peerCalls.Add(1) != 1 {
									return nil, fmt.Errorf("repeated peer")
								}
								close(accepted)
								select {
								case <-release:
								case <-req.Context().Done():
									t.Error("accepted peer cancelled")
									return nil, req.Context().Err()
								}
								if err := req.Context().Err(); err != nil {
									t.Errorf("peer cancelled before reply: %v", err)
								}
								return relayExpiryResponse(req, http.StatusOK, "application/json", "", peerReply), nil
							case relayResumeRequest:
								if effects.Add(1) != 1 {
									return nil, fmt.Errorf("repeated effect")
								}
								select {
								case <-accepted:
								case <-req.Context().Done():
									return nil, req.Context().Err()
								}
								response := relayExpiryResponse(req, status, "application/json", "", "")
								response.Body = body
								return response, nil
							}
						}
						return nil, fmt.Errorf("unexpected relay request: %s", req.Method)
					})}
					done := make(chan error, 1)
					go func() { done <- r.Run(t.Context()) }()
					synctest.Wait()
					first := output.String()
					unread, closes := reader.Len(), body.closes
					pending := r.getSessionID() == session && deletes.Load() == 0
					close(release)
					if err := <-done; err != nil {
						t.Fatalf("Run: %v", err)
					}
					if !pending || peerCalls.Load() != 1 || effects.Load() != 1 || deletes.Load() != 1 || r.getSessionID() != "" {
						t.Fatalf("pending=%t peer=%d effects=%d deletes=%d", pending, peerCalls.Load(), effects.Load(), deletes.Load())
					}
					wantUnread := 0
					if overflow {
						wantUnread = len(relayResumeResult) - 1
					}
					if unread != wantUnread || closes != 1 || body.closes != 1 {
						t.Fatalf("unread=%d want %d closes=%d/%d", unread, wantUnread, closes, body.closes)
					}
					if output.String() != first+peerReply+"\n" {
						t.Fatal("missing or repeated peer response")
					}
					if !overflow && status == http.StatusOK {
						if first != relayResumeResult+"\n" {
							t.Fatal("at-limit result not delivered intact")
						}
						return
					}
					var got struct {
						ID     int
						Result json.RawMessage
						Error  struct {
							Code    int
							Message string
						}
					}
					if err := json.Unmarshal([]byte(first), &got); err != nil || got.ID != 42 || got.Result != nil || got.Error.Code != -32603 {
						t.Fatalf("want a single request-local error: %.200s", first)
					}
					if overflow != strings.Contains(got.Error.Message, errBodyTooLarge.Error()) || (status == http.StatusServiceUnavailable && !strings.Contains(got.Error.Message, "HTTP 503")) {
						t.Errorf("wrong diagnostic: %.200s", got.Error.Message)
					}
				})
			})
		}
	}
}
