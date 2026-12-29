package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/cbuild"
)

func TestStdioHostCBuildDeadlineKeepsOriginalCall(t *testing.T) {
	const childTerminalAfter = 40*time.Minute + 8*time.Second
	for _, tc := range []struct {
		name        string
		project     bool
		application bool
		cancel      bool
		tool        string
		wantStatus  int
		wantWait    time.Duration
	}{
		{"ordinary", false, true, false, "cmake_workflow", http.StatusOK, childTerminalAfter},
		{"project", true, true, false, "cmake_workflow", http.StatusOK, childTerminalAfter},
		{"unconfigured", false, false, false, "cmake_workflow", http.StatusGatewayTimeout, stdioToolResponseTimeout},
		{"unrelated tool", false, true, false, "custom_workflow", http.StatusGatewayTimeout, stdioToolResponseTimeout},
		{"manual cancel", true, true, true, "cmake_workflow", http.StatusRequestTimeout, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, _, _, paths, _ := newProjectTestHost(t)
				path := "/mcp"
				if tc.project {
					path = paths[0]
				}
				if tc.application {
					h.cfg.ToolCallCompletionBudget = cbuild.ToolCallCompletionBudget
				}
				executions := 0
				results := make(chan bool, 1)
				h.stdin = projectTestInput(func(body []byte) (int, error) {
					var msg projectTestMessage
					if err := json.Unmarshal(body, &msg); err != nil {
						return 0, err
					}
					if msg.Method == "initialize" {
						projectTestReply(h, msg.ID, json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`))
						return len(body), nil
					}
					executions++
					go func() {
						time.Sleep(childTerminalAfter)
						response := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"timed_out":true}}`, msg.ID)
						results <- h.receiveStdioResponse(msg.ID, json.RawMessage(response))
					}()
					return len(body), nil
				})

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				handler := h.HTTPHandler()
				sid := initProjectSession(t, ctx, handler, path)
				if tc.cancel {
					go func() {
						time.Sleep(time.Minute)
						cancel()
					}()
				}
				start := time.Now()
				request := fmt.Sprintf(`{"jsonrpc":"2.0","id":"build","method":"tools/call","params":{"name":%q,"arguments":{"preset":"test"}}}`, tc.tool)
				w := serveProjectRequest(ctx, handler, http.MethodPost, path, sid, request)
				wait := time.Since(start)
				if executions != 1 {
					t.Errorf("execution count=%d, want one", executions)
				}
				acceptedByHost := false
				for range executions {
					acceptedByHost = <-results || acceptedByHost
				}
				if w.Code != tc.wantStatus || wait != tc.wantWait {
					t.Fatalf("request settled after %s with HTTP %d, body %s", wait, w.Code, w.Body.String())
				}
				if tc.wantStatus != http.StatusOK {
					return
				}
				if !acceptedByHost {
					t.Fatal("bridge failed to receive the child response")
				}
				var response struct {
					ID     string `json:"id"`
					Result struct {
						TimedOut bool `json:"timed_out"`
					} `json:"result"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.ID != "build" || !response.Result.TimedOut {
					t.Fatalf("wrong terminal JSON-RPC response: %s (%v)", w.Body.String(), err)
				}
			})
		})
	}
}
