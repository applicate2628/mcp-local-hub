package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
)

type reportedProbeStep struct {
	method, requestSession, responseSession, protocol, body string
	status                                                  int
}

func useReportedProbeSteps(t *testing.T, steps ...reportedProbeStep) {
	t.Helper()
	previous := healthProbeHTTPClient
	next := 0
	t.Cleanup(func() {
		healthProbeHTTPClient = previous
		if next != len(steps) {
			t.Errorf("probe used %d exchanges, want %d", next, len(steps))
		}
	})
	healthProbeHTTPClient = func() *http.Client {
		return &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
			if next == len(steps) {
				t.Fatal("unexpected extra probe exchange")
			}
			step := steps[next]
			next++
			method := req.Method
			if req.Method == http.MethodPost {
				var message struct {
					Version json.RawMessage `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
					Method  string          `json:"method"`
				}
				if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
					t.Fatal(err)
				}
				method = message.Method
				switch method {
				case "initialize":
					if !mcpProbeReplyMatches(message.Version, message.ID, 1) {
						t.Fatal("initialize did not send the expected request ID")
					}
				case "notifications/initialized":
					if string(message.Version) != `"2.0"` || message.ID != nil {
						t.Fatal("initialized was not a JSON-RPC notification without ID")
					}
				case "tools/list":
					if !mcpProbeReplyMatches(message.Version, message.ID, 2) {
						t.Fatal("tools/list did not send the expected request ID")
					}
				}
			}
			if method != step.method || req.Header.Get("Mcp-Session-Id") != step.requestSession ||
				req.Header.Get("MCP-Protocol-Version") != step.protocol || req.URL.Hostname() != "127.0.0.1" {
				t.Fatalf("unexpected method, endpoint or session envelope at exchange %d", next)
			}
			if _, bounded := req.Context().Deadline(); !bounded {
				t.Fatalf("probe exchange %d has no deadline", next)
			}
			response := healthProbeResponse(step.status, io.NopCloser(strings.NewReader(step.body)))
			if step.responseSession != "" {
				response.Header.Set("Mcp-Session-Id", step.responseSession)
			}
			if strings.HasPrefix(step.body, "event:") {
				response.Header.Set("Content-Type", "text/event-stream")
			}
			return response, nil
		})}
	}
}

const reportedInitFixture = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"fixture","version":"v-next+build.1"}}}`
const reportedListFixture = `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"fixture-tool"}]}}`
const reportedProtocolFixture = "2024-11-05"
const reportedSessionFixture = "fixture-session"

func TestProbeMCPReportedVersionUsesOneReadinessExchange(t *testing.T) {
	for _, tc := range []struct {
		name, session, body string
	}{
		{name: "session JSON", session: reportedSessionFixture, body: reportedInitFixture},
		{name: "session SSE", session: reportedSessionFixture, body: "event: message\ndata: " + reportedInitFixture + "\n\n"},
		{name: "stateless", body: reportedInitFixture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []reportedProbeStep{
				{method: "initialize", responseSession: tc.session, body: tc.body, status: http.StatusOK},
				{method: "notifications/initialized", requestSession: tc.session, protocol: reportedProtocolFixture, status: http.StatusAccepted},
				{method: "tools/list", requestSession: tc.session, protocol: reportedProtocolFixture, body: reportedListFixture, status: http.StatusOK},
			}
			if tc.session != "" {
				steps = append(steps, reportedProbeStep{method: http.MethodDelete, requestSession: tc.session, protocol: reportedProtocolFixture, status: http.StatusNoContent})
			}
			useReportedProbeSteps(t, steps...)
			got, err := ProbeMCPReportedVersionContext(t.Context(), 1)
			if err != nil || got != (MCPReportedVersion{Name: "fixture", Version: "v-next+build.1"}) {
				t.Fatalf("one readiness exchange did not return the confirmed version: %v", err)
			}
		})
	}
}

func TestProbeMCPReportedVersionRefusesUnverifiedResults(t *testing.T) {
	init := reportedProbeStep{method: "initialize", responseSession: reportedSessionFixture, body: reportedInitFixture, status: http.StatusOK}
	initialized := reportedProbeStep{method: "notifications/initialized", requestSession: reportedSessionFixture, protocol: reportedProtocolFixture, status: http.StatusAccepted}
	refused := initialized
	refused.status = http.StatusConflict
	list := reportedProbeStep{method: "tools/list", requestSession: reportedSessionFixture, protocol: reportedProtocolFixture, body: reportedListFixture, status: http.StatusOK}
	cleanup := reportedProbeStep{method: http.MethodDelete, requestSession: reportedSessionFixture, protocol: reportedProtocolFixture, status: http.StatusNoContent}
	pendingCleanup := cleanup
	pendingCleanup.status = http.StatusAccepted
	for _, tc := range []struct {
		name, phase, secondary string
		steps                  []reportedProbeStep
	}{
		{name: "missing version", phase: MCPReadinessStageInitialize, steps: []reportedProbeStep{
			{method: "initialize", responseSession: reportedSessionFixture, status: http.StatusOK,
				body: `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"fixture"}}}`},
			cleanup,
		}},
		{name: "wrong initialize ID", phase: MCPReadinessStageInitialize, steps: []reportedProbeStep{
			{method: "initialize", responseSession: reportedSessionFixture, status: http.StatusOK,
				body: strings.Replace(reportedInitFixture, `"id":1`, `"id":5`, 1)},
			{method: http.MethodDelete, requestSession: reportedSessionFixture, status: http.StatusNoContent},
		}},
		{name: "non-string version", phase: MCPReadinessStageInitialize, steps: []reportedProbeStep{
			{method: "initialize", responseSession: reportedSessionFixture, status: http.StatusOK,
				body: strings.Replace(reportedInitFixture, `"version":"v-next+build.1"`, `"version":35`, 1)},
			cleanup,
		}},
		{name: "initialized refused", phase: MCPReadinessStageInitialized, steps: []reportedProbeStep{init, refused, cleanup}},
		{name: "initialized refused and cleanup pending", phase: MCPReadinessStageInitialized,
			secondary: MCPReadinessFailureSessionCleanup, steps: []reportedProbeStep{init, refused, pendingCleanup}},
		{name: "uncorrelated tools response", phase: MCPReadinessStageToolsList, steps: []reportedProbeStep{
			init, initialized,
			{method: "tools/list", requestSession: reportedSessionFixture, protocol: reportedProtocolFixture, status: http.StatusOK,
				body: strings.Replace(reportedListFixture, `"id":2`, `"id":5`, 1)},
			cleanup,
		}},
		{name: "termination unsupported", phase: MCPReadinessStageSessionCleanup, steps: []reportedProbeStep{
			init, initialized, list, {method: http.MethodDelete, requestSession: reportedSessionFixture, protocol: reportedProtocolFixture, status: http.StatusMethodNotAllowed},
		}},
		{name: "termination pending", phase: MCPReadinessStageSessionCleanup, steps: []reportedProbeStep{init, initialized, list, pendingCleanup}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useReportedProbeSteps(t, tc.steps...)
			got, err := ProbeMCPReportedVersionContext(t.Context(), 1)
			var failure *MCPReadinessError
			if got != (MCPReportedVersion{}) || !errors.As(err, &failure) || failure.Result.Stage != tc.phase ||
				failure.Result.SecondaryFailureID != tc.secondary {
				t.Fatalf("unverified exchange did not fail at %s: %v", tc.phase, err)
			}
		})
	}
}

func TestMCPReadinessVersionReadbackRemainsOptIn(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			useReportedProbeSteps(t,
				reportedProbeStep{method: "initialize", responseSession: reportedSessionFixture, status: http.StatusOK, body: `{"jsonrpc":"2.0","result":{}}`},
				reportedProbeStep{method: "tools/list", requestSession: reportedSessionFixture, status: http.StatusOK, body: `{"jsonrpc":"2.0","result":{"tools":[]}}`},
				reportedProbeStep{method: http.MethodDelete, requestSession: reportedSessionFixture, status: status},
			)
			if got := ProbeMCPReadinessContext(t.Context(), 1); got.State != MCPReadinessReady {
				t.Fatalf("legacy readiness became dependent on optional version or cleanup criteria: %+v", got)
			}
		})
	}
}

func TestProbeMCPReportedVersionLive(t *testing.T) {
	portText, enabled := os.LookupEnv("MCPHUB_TEST_REPORTED_PORT")
	if !enabled {
		t.Skip("requires an explicitly selected live loopback port")
	}
	port, err := strconv.Atoi(portText)
	want := MCPReportedVersion{Name: os.Getenv("MCPHUB_TEST_REPORTED_NAME"), Version: os.Getenv("MCPHUB_TEST_REPORTED_VERSION")}
	if err != nil || port < 1 || port > 65535 || strings.TrimSpace(want.Name) == "" || strings.TrimSpace(want.Version) == "" {
		t.Fatal("set a valid preverified loopback port and its expected name and version")
	}
	got, err := ProbeMCPReportedVersionContext(t.Context(), port)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("live MCP endpoint did not report the expected name and version")
	}
}
