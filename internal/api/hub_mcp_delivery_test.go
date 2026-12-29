package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"
)

func TestAggregateToolsCall_LostReplyAfterEffectDoesNotReplay(t *testing.T) {
	resetResolverForTest(t)
	original := newStubDaemon(t, "original")
	replacement := newStubDaemon(t, "replacement")
	// The stub counts a fully received tools/call before invoking this hook.
	// Commit the effect, then lose the entire reply, including its headers.
	writes := make(chan string, 1)
	original.onCall = func(w http.ResponseWriter, r *http.Request) {
		original.bodyMu.Lock()
		var call struct{ Params struct{ Name string } }
		err := json.Unmarshal(original.lastCallBody, &call)
		original.bodyMu.Unlock()
		if err != nil || call.Params.Name != "write" {
			t.Errorf("expected a write request, got %q (%v)", call.Params.Name, err)
			return
		}
		select {
		case writes <- r.Header.Get("Mcp-Session-Id"):
		default:
			t.Error("effect dispatched again")
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}
	sess := sessionWithParticipants(original)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := AggregateInitialize(ctx, sess, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	if _, err := AggregateToolsList(ctx, sess, json.RawMessage("2"), ""); err != nil {
		t.Fatal(err)
	}

	// Same live replacement as TestAggregateToolsCall_SelfHealsAfterRestart.
	// Unlike dial failure the original has already received the write.
	snap := &ResolverSnapshot{Gen: 1, Bindings: map[string][]canonicalDaemonRef{
		"claude-code": {{Server: "srv1", Daemon: "claude-code", Port: replacement.port}},
	}}
	sess.SnapshotAtInit = snap
	PublishResolverSnapshot(snap)
	body, err := AggregateToolsCall(ctx, sess, json.RawMessage("42"), json.RawMessage(`{"name":"srv1__write","arguments":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if original.callCount.Load() != 1 || replacement.callCount.Load() != 0 || replacement.initCount.Load() != 0 {
		t.Fatalf("original calls=%d, replacement initializes=%d calls=%d; reply=%s", original.callCount.Load(), replacement.initCount.Load(), replacement.callCount.Load(), body)
	}
	select {
	case sid := <-writes:
		if sid != "original" {
			t.Fatalf("effect received with session %q", sid)
		}
	default:
		t.Fatal("effect did not land")
	}
	var rpc struct {
		ID     json.RawMessage
		Result json.RawMessage
	}
	if err := json.Unmarshal(body, &rpc); err != nil {
		t.Fatal(err)
	}
	if code, _ := decodeRPCError(t, body); code != -32000 || string(rpc.ID) != "42" || rpc.Result != nil || sess.InFlightCount() != 0 {
		t.Fatalf("lost reply reported incorrectly or request left in flight: %s", body)
	}
}

func TestHandlerSameIDAcrossSessionsCancellationPreservesPeer(t *testing.T) {
	testSameIDAcrossSessions(t, false)
}

func TestHandlerSameIDAcrossSessionsDisconnectPreservesPeer(t *testing.T) {
	testSameIDAcrossSessions(t, true)
}

func testSameIDAcrossSessions(t *testing.T, disconnect bool) {
	resetResolverForTest(t)
	d := newStubDaemon(t, "shared")
	d.onDelete = func(w http.ResponseWriter, r *http.Request) {
		if sid := r.Header.Get("Mcp-Session-Id"); sid != d.sessionID {
			t.Errorf("DELETE session %q, want %q", sid, d.sessionID)
		}
		w.WriteHeader(http.StatusNoContent)
	}
	h := newTestHandler(t)
	snap := &ResolverSnapshot{Gen: 1, Bindings: map[string][]canonicalDaemonRef{
		"claude-code": {{Server: "srv1", Daemon: "claude-code", Port: d.port}},
	}}
	PublishResolverSnapshot(snap)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	makeSession := func() *hubSession {
		t.Helper()
		s, err := h.sessions.Create("claude-code", "2025-11-25", snap)
		if err != nil {
			t.Fatal(err)
		}
		s.IntendedParticipants = snap.Bindings["claude-code"]
		if _, err := AggregateInitialize(ctx, s, json.RawMessage("1")); err != nil {
			t.Fatal(err)
		}
		if _, err := AggregateToolsList(ctx, s, json.RawMessage("2"), ""); err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := makeSession(), makeSession()
	initialNotifications := d.notifyCount.Load()
	if a.ClientSessionID == b.ClientSessionID {
		t.Fatal("expected distinct sessions")
	}

	// Admit A before B. Both remain in flight until released individually.
	type pendingCall struct {
		id      json.RawMessage
		name    string
		release chan struct{}
	}
	var writes atomic.Int32
	arrived := make(chan pendingCall, 2)
	d.onCall = func(w http.ResponseWriter, r *http.Request) {
		d.bodyMu.Lock()
		var call struct {
			ID     json.RawMessage
			Params struct{ Name string }
		}
		err := json.Unmarshal(d.lastCallBody, &call)
		d.bodyMu.Unlock()
		if err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "shared" {
			t.Error("unexpected backend session")
		}
		if call.Params.Name == "write" {
			writes.Add(1)
		}
		release := make(chan struct{})
		select {
		case arrived <- pendingCall{call.ID, call.Params.Name, release}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%q}]}}`, call.ID, call.Params.Name)
	}
	cancelled := make(chan string, 2)
	d.onNotify = func(w http.ResponseWriter, r *http.Request, body []byte) {
		if peekMethod(body) != "notifications/cancelled" {
			t.Errorf("unexpected notification: %s", body)
			return
		}
		var msg struct {
			Params struct{ RequestID json.RawMessage }
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "shared" {
			t.Error("wrong cancellation session")
		}
		select {
		case cancelled <- string(msg.Params.RequestID):
		case <-ctx.Done():
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
	// Use real loopback HTTP for both clients. A's connection is captured
	// only to cut it after both operations have reached the same backend.
	handledA := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		if r.Header.Get("Mcp-Session-Id") == a.ClientSessionID && ctx.Err() == nil && disconnect {
			handledA <- r.Context().Err()
		}
	}))
	t.Cleanup(server.Close)
	connA := make(chan net.Conn, 1)
	type reply struct {
		status int
		body   []byte
		err    error
	}
	start := func(s *hubSession, body string) <-chan reply {
		t.Helper()
		fixture := authedRequest(t, http.MethodPost, "/clients/claude-code/mcp", []byte(body))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+fixture.URL.Path, fixture.Body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = fixture.Header
		req.Header.Set("Mcp-Session-Id", s.ClientSessionID)
		req.Header.Set("MCP-Protocol-Version", s.ProtocolVersion)
		if disconnect && s == a {
			req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				select {
				case connA <- info.Conn:
				default:
					t.Error("unexpected second connection for A")
				}
			}}))
		}
		done := make(chan reply, 1)
		go func() {
			resp, err := server.Client().Do(req)
			if err != nil {
				done <- reply{err: err}
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			done <- reply{resp.StatusCode, body, err}
		}()
		return done
	}
	finish := func(done <-chan reply, status int) []byte {
		t.Helper()
		select {
		case w := <-done:
			if w.err != nil || w.status != status {
				t.Fatalf("status %d want %d: %s (%v)", w.status, status, w.body, w.err)
			}
			return w.body
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	call := func(s *hubSession, name string) (pendingCall, <-chan reply) {
		t.Helper()
		done := start(s, fmt.Sprintf(`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"srv1__%s","arguments":{}}}`, name))
		select {
		case msg := <-arrived:
			if msg.name != name {
				t.Fatalf("wrong backend tool %s", msg.name)
			}
			return msg, done
		case w := <-done:
			t.Fatalf("returned before dispatch: %d %s (%v)", w.status, w.body, w.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return pendingCall{}, nil
	}
	first, doneA := call(a, "write")
	second, doneB := call(b, "read")
	if string(first.id) == string(second.id) {
		t.Fatal("shared backend received conflicting request IDs")
	}
	if a.InFlightCount() != 1 || b.InFlightCount() != 1 || d.callCount.Load() != 2 {
		t.Fatal("expected two pending requests on separate sessions")
	}
	if disconnect {
		select {
		case c := <-connA:
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case lost := <-doneA:
			if lost.err == nil || ctx.Err() != nil {
				t.Fatalf("expected transport loss before test deadline: %+v", lost)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		// No release or explicit MCP cancel: the handler must settle from
		// the connection loss while the peer's backend call is still held.
		select {
		case err := <-handledA:
			if err != context.Canceled {
				t.Fatalf("server request context: %v", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		close(first.release)
	} else {
		finish(start(a, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":42}}`), http.StatusAccepted)
		close(first.release)
		finish(doneA, http.StatusOK)
	}
	select {
	case id := <-cancelled:
		if id != string(first.id) {
			t.Fatalf("cancelled %s, want %s", id, first.id)
		}
	default:
		if !disconnect {
			t.Fatal("cancel did not reach backend")
		}
	}
	if a.InFlightCount() != 0 || b.InFlightCount() != 1 {
		t.Fatal("peer lost its in-flight request")
	}
	if !h.sessions.Delete(a.ClientSessionID) || d.deleteCount.Load() != 0 {
		t.Fatal("retiring A attempted to delete the backend session still in use by B")
	}
	close(second.release)
	checkPeer := func(body []byte) {
		t.Helper()
		var rpc struct {
			ID     json.RawMessage
			Result struct {
				Content []struct {
					Text string
					Type string
				}
			}
			Error json.RawMessage
		}
		if err := json.Unmarshal(body, &rpc); err != nil {
			t.Fatal(err)
		}
		if string(rpc.ID) != "42" || rpc.Error != nil || len(rpc.Result.Content) != 1 || rpc.Result.Content[0].Text != "read" || rpc.Result.Content[0].Type != "text" || b.InFlightCount() != 0 {
			t.Fatalf("wrong peer result or stale in-flight request: %s", body)
		}
	}
	checkPeer(finish(doneB, http.StatusOK))
	// The surviving client can reuse its external ID after completion.
	next, again := call(b, "read")
	close(next.release)
	checkPeer(finish(again, http.StatusOK))
	if err := h.sessions.CloseContext(ctx); err != nil {
		t.Fatal(err)
	}
	if got := d.deleteCount.Load(); got != 1 {
		t.Fatalf("backend DELETE attempts after store shutdown = %d, want 1", got)
	}
	notices := d.notifyCount.Load() - initialNotifications
	if writes.Load() != 1 || d.callCount.Load() != 3 || notices > 1 || (!disconnect && notices != 1) {
		t.Fatalf("writes=%d calls=%d notifications after setup=%d", writes.Load(), d.callCount.Load(), notices)
	}
}
