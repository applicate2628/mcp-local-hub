package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

// Deliver a real loop tick to exercise the opt-out gate, not a wait
// too short for the normal five-minute ticker to fire.
func TestAutoCleanupTicker_OptOutEnvSkipsPOST(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want int32
	}{{"1", 0}, {"", 1}} {
		t.Run("opt-out="+tc.env, func(t *testing.T) {
			t.Setenv("MCPHUB_DISABLE_AUTO_CLEANUP", tc.env)
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte(`{"candidates":0}`))
			}))
			t.Cleanup(srv.Close)
			ticks := make(chan time.Time, 1)
			ticks <- time.Now()
			close(ticks)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			runAutoCleanupTicks(ctx, mustParsePort(t, srv.URL), ticks)
			if got := hits.Load(); got != tc.want {
				t.Fatalf("requests during one tick = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestAutoCleanupOptedOut_RecognizedValues verifies the
// case-insensitive "1"/"true" recognition of MCPHUB_DISABLE_AUTO_CLEANUP.
// Unrecognized values (including empty/unset) leave the ticker enabled.
func TestAutoCleanupOptedOut_RecognizedValues(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"True", true},
		{"  1  ", true}, // TrimSpace
		{"  true  ", true},
		{"", false},
		{"0", false},
		{"false", false},
		{"yes", false},
		{"on", false},
		{"2", false},
	}
	for _, c := range cases {
		t.Run(c.val, func(t *testing.T) {
			t.Setenv("MCPHUB_DISABLE_AUTO_CLEANUP", c.val)
			if got := autoCleanupOptedOut(); got != c.want {
				t.Fatalf("autoCleanupOptedOut(%q) = %v, want %v", c.val, got, c.want)
			}
		})
	}
}

// mustParsePort pulls the integer port out of an httptest.Server's URL.
// httptest binds 127.0.0.1:<random> so we can pass <random> as the
// ticker's port arg and the loopback POST lands on our test handler.
func mustParsePort(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %q: %v", rawURL, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("atoi port %q: %v", u.Port(), err)
	}
	return port
}

func TestAutoCleanupTickOnlyPreviewsUnprovenProcesses(t *testing.T) {
	requests := make(chan [2]*bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/cleanup/orphans" {
			http.Error(w, "unexpected route", http.StatusBadRequest)
			return
		}
		var payload struct {
			Apply       *bool `json:"apply"`
			SummaryOnly *bool `json:"summary_only"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		requests <- [2]*bool{payload.Apply, payload.SummaryOnly}
		_, _ = w.Write([]byte(`{"candidates":1}`))
	}))
	t.Cleanup(srv.Close)
	fireAutoCleanupTick(context.Background(), mustParsePort(t, srv.URL))
	select {
	case flags := <-requests:
		if flags[0] == nil || *flags[0] || flags[1] == nil || !*flags[1] {
			t.Fatal("unattended scan requested process termination without creator/lease proof")
		}
	default:
		t.Fatal("expected one read-only candidate scan")
	}
}

func TestAutoCleanupTickLogsPreviewCandidateCount(t *testing.T) {
	for _, c := range []struct {
		name, body, level string
		want              int
	}{
		{"quiet", `{"candidates":0}`, "debug", 0},
		{"candidates", `{"candidates":512}`, "info", 512},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(api.SetDaemonStateRootForTest(dir))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(c.body))
			}))
			t.Cleanup(srv.Close)
			fireAutoCleanupTick(context.Background(), mustParsePort(t, srv.URL))
			b, err := os.ReadFile(filepath.Join(dir, "hub-mcp.log"))
			if err != nil {
				t.Fatal(err)
			}
			var rec struct {
				Level      string `json:"level"`
				Event      string `json:"event"`
				Preview    bool   `json:"preview_only"`
				Candidates *int   `json:"candidates"`
				Killed     int    `json:"killed"`
				Skipped    int    `json:"skipped"`
			}
			if err := json.Unmarshal(b, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Event != "auto-cleanup-tick" || rec.Level != c.level || !rec.Preview ||
				rec.Candidates == nil || *rec.Candidates != c.want || rec.Killed != 0 || rec.Skipped != 0 {
				t.Fatalf("expected %s preview event with candidates=%d and no apply outcomes; got %s", c.level, c.want, b)
			}
		})
	}
}

func TestAutoCleanupTickRejectsInvalidSummary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"trailing", `{"candidates":1} {"other":1}`, 200},
		{"larger than cap", `{"candidates":1}` + strings.Repeat(" ", 64*1024), 200},
		{"non-OK with a count", `{"candidates":1}`, 201},
		{"negative", `{"candidates":-1}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(api.SetDaemonStateRootForTest(dir))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			fireAutoCleanupTick(t.Context(), mustParsePort(t, srv.URL))
			b, err := os.ReadFile(filepath.Join(dir, "hub-mcp.log"))
			if err != nil {
				t.Fatal(err)
			}
			var rec struct {
				Level, Error string
				Candidates   *int
			}
			if err := json.Unmarshal(b, &rec); err != nil {
				t.Fatal(err)
			}
			wantError := "invalid or oversized preview summary"
			if tc.status != http.StatusOK {
				wantError = "HTTP 201"
			} else if tc.name == "negative" {
				wantError = "invalid preview candidate count"
			}
			if rec.Level != "warn" || rec.Error != wantError || rec.Candidates != nil {
				t.Fatalf("invalid summary was not refused: %s", b)
			}
		})
	}
}
