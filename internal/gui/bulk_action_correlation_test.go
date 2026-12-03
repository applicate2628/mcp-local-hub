package gui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestBulkActionCorrelationSurvivesEachOutcome(t *testing.T) {
	const origin = "5289d31a-d39c-4653-9adb-e274c2941058"
	b := NewBroadcaster()
	b.DisableGUIEventLog = true
	t.Cleanup(b.Close)
	ch := b.Subscribe(t.Context())
	seen := map[string]bool{}
	for _, tc := range []struct {
		name       string
		status     int
		requests   []string
		wantOrigin string
		results    []api.RestartResult
		runErr     error
	}{
		{"success", http.StatusOK, []string{origin}, origin, nil, nil},
		{"partial", http.StatusMultiStatus, []string{origin}, origin, []api.RestartResult{{TaskName: "fixture", Err: "unready"}}, nil},
		{"orchestration error", http.StatusInternalServerError, []string{origin}, origin, nil, errors.New("fixture unavailable")},
		{"legacy", http.StatusOK, nil, "", nil, nil},
		{"oversize", http.StatusOK, []string{strings.Repeat("x", 200)}, "", nil, nil},
		{"not a UUID", http.StatusOK, []string{strings.Repeat("x", 36)}, "", nil, nil},
		{"duplicate", http.StatusOK, []string{origin, origin}, "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/restart-all", nil)
			for _, origin := range tc.requests {
				req.Header.Add("X-MCPHub-Bulk-Request", origin)
			}
			resp := httptest.NewRecorder()
			writeBulkActionResult(resp, req, b, "restart", func() ([]api.RestartResult, error) {
				return tc.results, tc.runErr
			}, "restart_results", "RESTART_ALL")
			if resp.Code != tc.status {
				t.Fatalf("HTTP status %d, want %d", resp.Code, tc.status)
			}
			var httpReply map[string]any
			if err := json.Unmarshal(resp.Body.Bytes(), &httpReply); err != nil {
				t.Fatal(err)
			}
			op, _ := httpReply["operation_id"].(string)
			if op == "" || seen[op] {
				t.Fatalf("missing or reused server ID: %q", op)
			}
			seen[op] = true
			if got, _ := httpReply["request_id"].(string); got != tc.wantOrigin {
				t.Fatalf("unexpected HTTP correlation: %q", got)
			}
			final := "completed"
			if tc.status != http.StatusOK {
				final = "error"
			}
			for _, stage := range []string{"started", final} {
				select {
				case event := <-ch:
					got, _ := event.Body["request_id"].(string)
					if event.Type != "bulk-action" || event.Body["operation_id"] != op ||
						event.Body["phase"] != stage || event.Body["action"] != "restart" || got != tc.wantOrigin {
						t.Fatalf("unexpected %s correlation: %#v", stage, event)
					}
				default:
					t.Fatalf("missing %s event", stage)
				}
			}
		})
	}
}
