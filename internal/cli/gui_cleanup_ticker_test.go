package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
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
				_, _ = w.Write([]byte(`{"orphans":[],"killed":0,"skipped":0}`))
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
	requests := make(chan bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/cleanup/orphans" {
			http.Error(w, "unexpected route", http.StatusBadRequest)
			return
		}
		var payload struct {
			Apply bool `json:"apply"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		requests <- payload.Apply
		_, _ = w.Write([]byte(`{"orphans":[{"pid":9}],"killed":0,"skipped":0}`))
	}))
	t.Cleanup(srv.Close)
	fireAutoCleanupTick(context.Background(), mustParsePort(t, srv.URL))
	select {
	case apply := <-requests:
		if apply {
			t.Fatal("unattended scan requested process termination without creator/lease proof")
		}
	default:
		t.Fatal("expected one read-only candidate scan")
	}
}
