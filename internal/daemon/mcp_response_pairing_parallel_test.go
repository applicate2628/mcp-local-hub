package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayConcurrentPOSTsKeepStringAndNumberReplyOwnersSeparate(t *testing.T) {
	var entered atomic.Int32
	posted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var frame struct{ ID json.RawMessage }
		if json.Unmarshal(raw, &frame) != nil {
			w.WriteHeader(400)
			return
		}
		if entered.Add(1) == 2 {
			close(posted)
		}
		select {
		case <-posted:
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if string(frame.ID) == "1" {
			_, _ = io.WriteString(w, "{\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"unpaired\":\"number request\"}}")
		} else {
			_, _ = io.WriteString(w, "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"unpaired\":\"string request\"}}")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	relay := HTTPToStdioRelay{URL: server.URL, HTTPClient: server.Client(), Stdout: &out, Stderr: io.Discard}
	var wg sync.WaitGroup
	for _, frame := range []string{
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\"}",
		"{\"jsonrpc\":\"2.0\",\"id\":\"1\",\"method\":\"tools/call\"}",
	} {
		wg.Add(1)
		go func() { defer wg.Done(); relay.handlePOST(ctx, []byte(frame)) }()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("parallel POSTs did not settle")
	}
	result := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var f struct{ ID, Error, Result json.RawMessage }
		if err := json.Unmarshal([]byte(line), &f); err != nil || len(f.Error) == 0 || len(f.Result) != 0 {
			t.Fatalf("unpaired traffic was emitted: %s, %v", line, err)
		}
		result[string(f.ID)]++
	}
	if entered.Load() != 2 || len(result) != 2 || result["1"] != 1 || result["\"1\""] != 1 {
		t.Fatalf("expected one response per distinct request and no retries: %+v post=%d", result, entered.Load())
	}
}
