package daemon

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type matchedPOSTFrameSink chan string

func (s matchedPOSTFrameSink) Write(p []byte) (int, error) {
	if len(p) > 1 {
		s <- string(p)
	}
	return len(p), nil
}

func TestRelayMatchedPOSTSSEOpenStreamStillForwardsLaterControl(t *testing.T) {
	controls := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"right\":true}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-controls:
		case <-req.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
		w.(http.Flusher).Flush()
		<-req.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var diagnostics bytes.Buffer
	sink := matchedPOSTFrameSink(make(chan string, 8))
	relay := HTTPToStdioRelay{URL: server.URL, HTTPClient: server.Client(), Stdout: sink, Stderr: &diagnostics}
	done := make(chan struct{})
	go func() {
		relay.handlePOST(ctx, []byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\"}"))
		close(done)
	}()
	expect := func(sub string) {
		t.Helper()
		select {
		case <-ctx.Done():
			t.Fatal("timed out before receiving", sub)
		case <-done:
			t.Fatal("request stream ended early")
		case s := <-sink:
			if !strings.Contains(s, sub) {
				t.Fatalf("wrong stream content %q, need %q", s, sub)
			}
		}
	}
	expect("right")
	close(controls)
	expect("notifications/progress")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("owned HTTP body did not settle after cancellation")
	}
}
