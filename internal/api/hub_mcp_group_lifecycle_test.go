package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHubGroupExpiryDeletesOnlyAbandonedBackendSession(t *testing.T) {
	const (
		group          = "session-cleanup"
		protocol       = "2025-11-25"
		correlation    = "shared-test-correlation"
		idleTimeout    = time.Minute
		requestTimeout = 8 * time.Second
	)

	resetResolverForTest(t)
	backend := newStubDaemon(t, "")
	var backendMu sync.Mutex
	active := make(map[string]bool)
	var deletes []string
	deleteReceived := make(chan struct{}, 1)
	backend.onInit = func(w http.ResponseWriter, r *http.Request) {
		sid := fmt.Sprintf("backend-%d", backend.initCount.Load())
		backendMu.Lock()
		active[sid] = true
		backendMu.Unlock()
		w.Header().Set("Mcp-Session-Id", sid)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"lifecycle-fixture","version":"1"}}}`)
	}
	backend.onCall = func(w http.ResponseWriter, r *http.Request) {
		sid := r.Header.Get("Mcp-Session-Id")
		backendMu.Lock()
		live := active[sid]
		backendMu.Unlock()
		if !live {
			http.Error(w, "unknown backend session", http.StatusNotFound)
			return
		}
		var call struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Name string            `json:"name"`
				Meta map[string]string `json:"_meta"`
			} `json:"params"`
		}
		backend.bodyMu.Lock()
		err := json.Unmarshal(backend.lastCallBody, &call)
		backend.bodyMu.Unlock()
		if err != nil || call.Params.Name != "read" || call.Params.Meta["openai/session"] != correlation {
			t.Errorf("unexpected backend tools/call params %+v, decode error %v", call.Params, err)
			http.Error(w, "unexpected tools/call", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%q}]}}`, call.ID, sid)
	}
	backend.onDelete = func(w http.ResponseWriter, r *http.Request) {
		sid := r.Header.Get("Mcp-Session-Id")
		backendMu.Lock()
		deletes = append(deletes, sid)
		live := active[sid]
		delete(active, sid)
		backendMu.Unlock()
		if !live || r.Header.Get("MCP-Protocol-Version") != protocol {
			t.Errorf("invalid backend DELETE for session %q, live=%t, protocol=%q", sid, live, r.Header.Get("MCP-Protocol-Version"))
			w.WriteHeader(http.StatusBadRequest)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		select {
		case deleteReceived <- struct{}{}:
		default:
		}
	}

	scope := GroupScopeKey(group)
	PublishResolverSnapshot(&ResolverSnapshot{
		Gen:      1,
		Groups:   map[string]bool{scope: true},
		Bindings: map[string][]canonicalDaemonRef{scope: {{Server: "memory", Daemon: "default", Port: backend.port}}},
	})
	publishTokenTable(HubTokenTable{Tokens: map[string]string{scope: realToken}})

	store := NewHubSessionStore(SessionStoreOpts{IdleTimeout: idleTimeout, SweepInterval: time.Hour})
	t.Cleanup(store.Close)
	var elapsed atomic.Int64
	store.now = func() time.Time { return time.Unix(0, elapsed.Load()) }
	handler := NewHubMcpHandler(store)
	hub := httptest.NewServer(handler)
	t.Cleanup(hub.Close)
	handler.SetEndpoint(HubEndpoint{InstanceID: realInstanceID, Port: portFromURL(hub.URL)})

	clientA := &http.Client{Transport: &http.Transport{}, Timeout: requestTimeout}
	clientB := &http.Client{Transport: &http.Transport{}, Timeout: requestTimeout}
	t.Cleanup(clientA.CloseIdleConnections)
	t.Cleanup(clientB.CloseIdleConnections)
	request := func(client *http.Client, method, sid, body string, wantStatus int) (string, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, hub.URL+"/g/"+group+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Mcphub-Hub-Token", realToken)
		req.Header.Set("X-Mcphub-Instance-Id", realInstanceID)
		req.Header.Set("Accept", "application/json, text/event-stream")
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
			req.Header.Set("MCP-Protocol-Version", protocol)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		payload, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != wantStatus {
			t.Fatalf("%s group MCP status = %d, want %d; body = %s; read error = %v", method, resp.StatusCode, wantStatus, payload, err)
		}
		return resp.Header.Get("Mcp-Session-Id"), payload
	}
	initialize := func(client *http.Client) string {
		t.Helper()
		sid, _ := request(client, http.MethodPost, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"loopback-fixture","version":"1"}}}`, http.StatusOK)
		if sid == "" {
			t.Fatal("initialize returned no front session ID")
		}
		request(client, http.MethodPost, sid, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, http.StatusAccepted)
		_, body := request(client, http.MethodPost, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, http.StatusOK)
		names := toolNamesFromListResponse(t, body)
		if len(names) != 2 || !names["memory__read"] || !names["memory__write"] {
			t.Fatalf("group tools = %v, want only the member's tools", names)
		}
		return sid
	}
	call := func(client *http.Client, sid string, requestID int) string {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"memory__read","arguments":{},"_meta":{"openai/session":%q}}}`, requestID, correlation)
		_, payload := request(client, http.MethodPost, sid, body, http.StatusOK)
		var reply struct {
			ID     int `json:"id"`
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(payload, &reply); err != nil || reply.ID != requestID || len(reply.Result.Content) != 1 || reply.Result.Content[0].Text == "" {
			t.Fatalf("invalid tools/call response for request %d: %s; decode error %v", requestID, payload, err)
		}
		return reply.Result.Content[0].Text
	}
	assertDeletes := func(want ...string) {
		t.Helper()
		backendMu.Lock()
		defer backendMu.Unlock()
		if !slices.Equal(deletes, want) {
			t.Fatalf("backend DELETE sequence = %q, want %q", deletes, want)
		}
	}

	frontA := initialize(clientA)
	frontB := initialize(clientB)
	backendA := call(clientA, frontA, 3)
	backendB := call(clientB, frontB, 3)
	if frontA == frontB || backendA != "backend-1" || backendB != "backend-2" {
		t.Fatalf("expected distinct front IDs and backend-1/backend-2, got front collision=%t, backend IDs %q and %q", frontA == frontB, backendA, backendB)
	}
	assertDeletes()

	clientA.CloseIdleConnections()
	elapsed.Store(int64(idleTimeout / 2))
	if got := call(clientB, frontB, 4); got != backendB {
		t.Fatalf("neighbor backend before sweep = %q, want %q", got, backendB)
	}
	elapsed.Store(int64(idleTimeout + idleTimeout/4))
	store.sweepOnce()
	select {
	case <-deleteReceived:
	case <-time.After(requestTimeout):
		t.Fatal("idle sweep did not send a downstream DELETE for the abandoned session")
	}
	assertDeletes(backendA)
	if got := call(clientB, frontB, 5); got != backendB {
		t.Fatalf("neighbor backend after sweep = %q, want %q", got, backendB)
	}

	request(clientB, http.MethodDelete, frontB, "", http.StatusNoContent)
	store.Close()
	assertDeletes(backendA, backendB)
}
