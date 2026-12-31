package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRelayControlsReachSaturatedBackend(t *testing.T) {
	for _, sid := range []string{"fixture-session", ""} {
		name := "stateful"
		if sid == "" {
			name = "stateless"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testRelayControlsReachSaturatedBackend(t, sid) })
		})
	}
}

func testRelayControlsReachSaturatedBackend(t *testing.T, sid string) {
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	stdin, input := io.Pipe()
	started := make(chan string, maxConcurrentPOSTs+1)
	targetCancelled := make(chan struct{})
	targetResponseSettled := make(chan struct{})
	serverReply := make(chan struct{})
	releaseNeighbors := make(chan struct{})
	var work, cancellations, replies, deletes atomic.Int32
	var initialized atomic.Bool

	const version = "2025-03-26"
	const initialize = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
	const initializedNotice = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	const reply = `{"jsonrpc":"2.0","id":"server-request","result":{"answer":true}}`
	const cancelTarget = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"1"}}`

	success := func(id, result string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
	}
	response := func(status int, body string) *http.Response {
		h := &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody}
		if body != "" {
			h.Header.Set("Content-Type", "application/json")
			h.Body = io.NopCloser(strings.NewReader(body))
		}
		return h
	}
	client := &http.Client{Timeout: 6 * time.Second, Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			return response(http.StatusMethodNotAllowed, ""), nil
		case http.MethodDelete:
			deletes.Add(1)
			return response(http.StatusNoContent, ""), nil
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		if string(body) == initialize {
			h := response(http.StatusOK, success(`"init"`, `{"protocolVersion":"2025-03-26"}`))
			if sid != "" {
				h.Header.Set(mcpSessionIDHeader, sid)
			}
			return h, nil
		}
		if req.Header.Get(mcpSessionIDHeader) != sid || req.Header.Get(mcpProtocolVersionHeader) != version {
			t.Error("missing negotiated POST headers")
		}
		switch string(body) {
		case initializedNotice:
			initialized.Store(true)
			return response(http.StatusAccepted, ""), nil
		case reply:
			if replies.Add(1) == 1 {
				close(serverReply)
			}
			return response(http.StatusAccepted, ""), nil
		case cancelTarget:
			if cancellations.Add(1) == 1 {
				close(targetCancelled)
			}
			return response(http.StatusAccepted, ""), nil
		}
		var request jsonrpcMeta
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		if request.Method != "tools/call" || !initialized.Load() {
			t.Errorf("unexpected request or initialization order: %s", body)
		}
		if active := work.Add(1); active > maxConcurrentPOSTs {
			t.Errorf("%d ordinary POSTs active, limit %d", active, maxConcurrentPOSTs)
		}
		defer work.Add(-1)
		id := string(request.ID)
		started <- id
		switch id {
		case `"1"`:
			select {
			case <-targetCancelled:
				result := response(http.StatusOK, `{"jsonrpc":"2.0","id":"1","error":{"code":-32800,"message":"cancelled"}}`)
				result.Body = relayAdmissionAckBody{ReadCloser: result.Body, settled: targetResponseSettled}
				return result, nil
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		case `"after"`:
		default:
			select {
			case <-releaseNeighbors:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		return response(http.StatusOK, success(id, `{"ok":true}`)), nil
	})}
	var output bytes.Buffer
	runDone := make(chan struct{})
	var runErr error
	r := &HTTPToStdioRelay{URL: "http://localhost/mcp", Stdin: stdin, Stdout: &output, HTTPClient: client,
		InterruptStdin: func() error { return stdin.CloseWithError(context.Canceled) }}
	go func() {
		defer close(runDone)
		runErr = r.Run(ctx)
	}()
	defer func() {
		cancel()
		_ = input.Close()
		<-runDone
	}()
	wait := func(signal <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal(message)
		}
	}
	var burst strings.Builder
	burst.WriteString(initialize + "\n" + initializedNotice + "\n")
	for id := 1; id <= maxConcurrentPOSTs; id++ {
		fmt.Fprintf(&burst, `{"jsonrpc":"2.0","id":"%d","method":"tools/call"}`+"\n", id)
	}
	if _, err := io.WriteString(input, burst.String()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxConcurrentPOSTs; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatalf("only %d ordinary requests reached the backend before controls", i)
		}
	}

	if _, err := io.WriteString(input, reply+"\n"+cancelTarget+"\n"); err != nil {
		t.Fatal(err)
	}
	wait(serverReply, "caller reply blocked behind saturated ordinary POSTs")
	wait(targetCancelled, "cancellation blocked behind saturated ordinary POSTs")
	wait(targetResponseSettled, "cancelled request failed to settle its response")
	synctest.Wait() // The returned worker has released its permit.
	if _, err := io.WriteString(input, `{"jsonrpc":"2.0","id":"after","method":"tools/call"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-started:
		if got != `"after"` {
			t.Fatalf("unexpected additional request %s", got)
		}
	case <-time.After(time.Second):
		t.Fatal("requested cancellation did not free the target's worker")
	}

	close(releaseNeighbors)
	_ = input.Close()
	wait(runDone, "relay did not settle after controls, replies and EOF")
	if runErr != nil {
		t.Fatal(runErr)
	}
	for _, want := range []string{`"id":"1","error":{"code":-32800`, `"id":"2","result":{"ok":true}`, `"id":"after","result":{"ok":true}`} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing correlated response %s", want)
		}
	}
	if lines := strings.Count(output.String(), "\n"); lines != maxConcurrentPOSTs+2 {
		t.Fatalf("response count = %d, want %d", lines, maxConcurrentPOSTs+2)
	}
	wantDeletes := int32(1)
	if sid == "" {
		wantDeletes = 0
	}
	if cancellations.Load() != 1 || replies.Load() != 1 || deletes.Load() != wantDeletes {
		t.Fatalf("unexpected counts: cancellation=%d reply=%d delete=%d", cancellations.Load(), replies.Load(), deletes.Load())
	}
}

func TestRelayCapacityRefusalLeavesCancelledOutputUntouched(t *testing.T) {
	var output, diagnostic bytes.Buffer
	r := &HTTPToStdioRelay{Stdout: &output, Stderr: &diagnostic}
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan struct{}), make(chan struct{})
	r.stdoutMu.Lock()
	go func() {
		defer close(done)
		close(ready)
		r.sendCapacityRefusal(ctx, json.RawMessage(`65`))
	}()
	<-ready
	cancel()
	r.stdoutMu.Unlock()
	<-done
	if output.Len() != 0 || diagnostic.Len() != 0 || r.stdoutErr != nil {
		t.Fatalf("cancelled refusal wrote %d bytes and latched %v; diagnostic=%q", output.Len(), r.stdoutErr, diagnostic.String())
	}
	if err := r.writeLine([]byte(`{"jsonrpc":"2.0","id":66,"result":{}}`)); err != nil {
		t.Fatalf("cancelled refusal poisoned later writes: %v", err)
	}
}
