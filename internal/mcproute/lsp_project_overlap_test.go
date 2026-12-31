package mcproute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/daemon"
)

type projectReplyGate struct {
	requestID int
	entered   chan struct{}
	release   chan struct{}
}

type projectOverlapReply struct {
	status  int
	session string
	body    []byte
	err     error
}

type projectOverlapResult struct {
	FilePath string `json:"filePath"`
	Symbol   string `json:"symbol"`
}

func TestLSPRouter_ProjectBindingOverlapAndLateReply(t *testing.T) {
	runLSPProjectOverlapModes(t, false)
}

func TestLSPRouter_ProjectBindingMixedConsumerCloseWithPeer(t *testing.T) {
	runLSPProjectOverlapModes(t, true)
}

func runLSPProjectOverlapModes(t *testing.T, mixedConsumers bool) {
	t.Helper()
	for _, reopenBeforeReply := range []bool{false, true} {
		name := "reply-before-reopen"
		if reopenBeforeReply {
			name = "reply-after-reopen"
		}
		t.Run(name, func(t *testing.T) {
			testLSPProjectOverlap(t, reopenBeforeReply, mixedConsumers)
		})
	}
}

func testLSPProjectOverlap(t *testing.T, reopenBeforeReply, mixedConsumers bool) {
	const timeout = 10 * time.Second
	const wireProtocol = "2024-11-05"

	parent := apitest.ShortHardenedTempDir(t)
	registryPath := filepath.Join(parent, "workspaces.yaml")
	registry := api.NewRegistry(registryPath)
	languages := []config.LanguageSpec{{Name: "clangd", Backend: "mcp-language-server"}}
	client := &http.Client{
		Transport: &http.Transport{},
		Timeout:   timeout,
	}
	t.Cleanup(client.CloseIdleConnections)
	var pendingCalls sync.WaitGroup
	t.Cleanup(pendingCalls.Wait)

	await := func(ch <-chan struct{}, failure string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(timeout):
			t.Fatal(failure)
		}
	}
	newGate := func(id int) (*projectReplyGate, func()) {
		gate := &projectReplyGate{id, make(chan struct{}), make(chan struct{})}
		release := sync.OnceFunc(func() { close(gate.release) })
		return gate, release
	}

	// Each fixture proxy owns a distinct listener. The router uses the persisted
	// port and selector rather than a test override of its upstream resolver.
	type project struct {
		row      api.WorkspaceEntry
		filePath string
		contents []byte
	}
	relativeFile := filepath.Join("src", "same.cpp")
	newProject := func(label string) project {
		t.Helper()
		path := filepath.Join(parent, label, "project")
		if err := os.MkdirAll(filepath.Join(path, "src"), 0700); err != nil {
			t.Fatal(err)
		}
		root, err := api.CanonicalWorkspacePath(path)
		if err != nil {
			t.Fatal(err)
		}
		selector, err := api.ProjectBindingSelector(root)
		if err != nil {
			t.Fatal(err)
		}
		filePath := filepath.Join(root, relativeFile)
		contents := []byte("int " + label + "_symbol();\n")
		if err := os.WriteFile(filePath, contents, 0600); err != nil {
			t.Fatal(err)
		}
		return project{
			row: api.WorkspaceEntry{
				WorkspacePath: root, WorkspaceKey: api.WorkspaceKey(root),
				Language: languages[0].Name, Backend: languages[0].Backend,
				ProjectSelector: selector,
			},
			filePath: filePath, contents: contents,
		}
	}
	publish := func(p project, symbol string, gate *projectReplyGate) (*atomic.Int32, func()) {
		t.Helper()
		calls := &atomic.Int32{}
		path := daemon.LSPProjectProxyPathPrefix + p.row.Language + "/" + p.row.ProjectSelector
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var call struct {
				ID     int
				Method string
				Params struct {
					Name      string
					Arguments struct{ FilePath string }
				}
			}
			err := json.NewDecoder(r.Body).Decode(&call)
			if err != nil || r.Method != daemon.LSPProjectProxyMethod || r.URL.Path != path ||
				len(r.Header.Values("Mcp-Session-Id")) != 0 || call.Method != "tools/call" ||
				call.Params.Name != "hover" || call.Params.Arguments.FilePath != p.filePath {
				http.Error(w, fmt.Sprintf("wrong call at %s: %s %s %+v %v", symbol, r.Method, r.URL.Path, call, err), http.StatusBadRequest)
				return
			}
			if gate != nil && call.ID == gate.requestID {
				select {
				case gate.entered <- struct{}{}:
				case <-r.Context().Done():
					return
				}
				select {
				case <-gate.release:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			var result any = projectOverlapResult{p.filePath, symbol}
			if mixedConsumers {
				result = &mcp.CallToolResult{Content: []mcp.Content{}, StructuredContent: result}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": call.ID, "result": result,
			})
		}))
		closeProxy := closeProjectOverlapListener(t, server)
		p.row.Port = server.Listener.Addr().(*net.TCPAddr).Port
		if err := registry.PutLSP(p.row); err != nil {
			t.Fatal(err)
		}
		if err := registry.Save(); err != nil {
			t.Fatal(err)
		}
		return calls, closeProxy
	}
	a, b, c, quiet := newProject("a"), newProject("b"), newProject("temporary"), newProject("quiet")
	aGate, releaseA := newGate(3)
	bGate, releaseB := newGate(4)
	cGate, releaseC := newGate(7)
	aCalls, _ := publish(a, "a_symbol", aGate)
	bCalls, _ := publish(b, "b_symbol", bGate)
	oldCalls, closeOldProxy := publish(c, "temporary_old_symbol", cGate)
	quietCalls, _ := publish(quiet, "quiet_symbol", nil)
	readFile := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	initialRegistry := readFile(registryPath)
	defer releaseA()
	defer releaseB()
	defer releaseC()

	newRouter := func() (*httptest.Server, *lsp_routing.SessionRouter, func()) {
		server := httptest.NewUnstartedServer(nil)
		port := server.Listener.Addr().(*net.TCPAddr).Port
		routes := newTestWorkspaceRoutes(port)
		resolver := lsp_routing.NewReadOnlyWorkspaceResolver(api.NewRegistry(registryPath), registryPath, languages)
		sessions := lsp_routing.NewSessionRouter()
		routes.SetLSPRouterReadOnly(resolver, sessions, languages)
		routes.lspRouterDepsProd().HTTPClient = client
		server.Config.Handler = routes.RouteHandler()
		server.Start()
		return server, sessions, closeProjectOverlapListener(t, server)
	}
	router, sessions, closeRouter := newRouter()
	endpoint := func(p project) string {
		return router.URL + "/lsp/" + p.row.Language + "/mcp/project/" + p.row.ProjectSelector
	}
	request := func(method string, p project, session string, body []byte) projectOverlapReply {
		req, err := http.NewRequest(method, endpoint(p), bytes.NewReader(body))
		if err != nil {
			return projectOverlapReply{err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
			if mixedConsumers {
				req.Header.Set("MCP-Protocol-Version", wireProtocol)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return projectOverlapReply{err: err}
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		return projectOverlapReply{resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), data, err}
	}
	wantStatus := func(reply projectOverlapReply, status int) {
		t.Helper()
		if reply.err != nil || reply.status != status {
			t.Fatalf("status=%d, want %d, body=%s, err=%v", reply.status, status, reply.body, reply.err)
		}
	}
	initialize := func(p project) projectOverlapReply {
		var params string
		if mixedConsumers {
			params = fmt.Sprintf("{\"protocolVersion\":%q,\"capabilities\":{},\"clientInfo\":{\"name\":\"wire-project-consumer\",\"version\":\"1\"}}", wireProtocol)
		}
		return request(http.MethodPost, p, "", rpcBody("initialize", "1", params))
	}
	opened := make(map[string]bool)
	open := func(p project) string {
		t.Helper()
		reply := initialize(p)
		wantStatus(reply, http.StatusOK)
		if !lsp_routing.IsProjectSessionID(reply.session) || opened[reply.session] {
			t.Fatalf("initialize did not produce a fresh scoped session: %q", reply.session)
		}
		opened[reply.session] = true
		if mixedConsumers {
			var initialized struct {
				ID     int
				Result struct {
					ProtocolVersion string
				}
			}
			if err := json.Unmarshal(reply.body, &initialized); err != nil ||
				initialized.ID != 1 || initialized.Result.ProtocolVersion != wireProtocol {
				t.Fatal("wire client did not negotiate the expected MCP protocol version")
			}
			notification := []byte("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}")
			wantStatus(request(http.MethodPost, p, reply.session, notification), http.StatusAccepted)
		}
		return reply.session
	}
	deleteSession := func(p project, session string) {
		t.Helper()
		wantStatus(request(http.MethodDelete, p, session, nil), http.StatusNoContent)
	}
	body := func(id int) []byte {
		return rpcBody("tools/call", fmt.Sprint(id), lspToolCallParamsJSON(t, "hover", map[string]any{"filePath": relativeFile}))
	}
	call := func(p project, session string, id int) projectOverlapReply {
		return request(http.MethodPost, p, session, body(id))
	}
	callAsync := func(p project, session string, id int) <-chan projectOverlapReply {
		payload := body(id)
		finished := make(chan projectOverlapReply, 1)
		pendingCalls.Go(func() {
			finished <- request(http.MethodPost, p, session, payload)
		})
		return finished
	}
	receive := func(pending <-chan projectOverlapReply) projectOverlapReply {
		t.Helper()
		select {
		case reply := <-pending:
			return reply
		case <-time.After(timeout):
			t.Fatal("held request did not complete")
			return projectOverlapReply{}
		}
	}
	wantResult := func(reply projectOverlapReply, id int, p project, symbol string) {
		t.Helper()
		wantStatus(reply, http.StatusOK)
		var parsed struct {
			ID     int
			Result json.RawMessage
		}
		if err := json.Unmarshal(reply.body, &parsed); err != nil {
			t.Fatalf("call %d envelope: %v", id, err)
		}
		result := parsed.Result
		if mixedConsumers {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(result, &fields); err != nil {
				t.Fatalf("call %d tool result: %v", id, err)
			}
			result = fields["structuredContent"]
		}
		var observed projectOverlapResult
		want := projectOverlapResult{p.filePath, symbol}
		if err := json.Unmarshal(result, &observed); err != nil || parsed.ID != id ||
			observed != want || reply.session != "" {
			t.Fatalf("call %d: result=%s, want %+v, session=%q, err=%v", id, reply.body, want, reply.session, err)
		}
	}
	wantSessions := func(n int) {
		t.Helper()
		if got := sessions.Len(); got != n {
			t.Fatalf("live scoped sessions = %d, want %d", got, n)
		}
	}

	var a1 string
	var warmA1, closeA1 func()
	if mixedConsumers {
		// Use the same endpoint as the independent HTTP consumer below. This
		// client owns its own connection pool, handshake, tools call and DELETE.
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		t.Cleanup(cancel)
		target := endpoint(a)
		transport := &http.Transport{}
		t.Cleanup(transport.CloseIdleConnections)
		type closeReceipt struct {
			session string
			status  int
		}
		var receiptMu sync.Mutex
		var receipts []closeReceipt
		sdkHTTP := &http.Client{
			Timeout: timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: projectLSPRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != target {
					return nil, errors.New("SDK request left its fixture endpoint")
				}
				resp, err := transport.RoundTrip(req)
				if err != nil || req.Method != http.MethodDelete {
					return resp, err
				}
				receiptMu.Lock()
				receipts = append(receipts, closeReceipt{req.Header.Get("Mcp-Session-Id"), resp.StatusCode})
				receiptMu.Unlock()
				// The SDK owns the DELETE. The instrumentation closes its
				// finite response body after recording the actual HTTP status.
				if err := resp.Body.Close(); err != nil {
					return nil, err
				}
				resp.Body = http.NoBody
				return resp, nil
			}),
		}
		sdk := mcp.NewClient(&mcp.Implementation{Name: "go-sdk-project-consumer", Version: "1"}, nil)
		session, err := sdk.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: target, HTTPClient: sdkHTTP, MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("SDK initialize: %v", err)
		}
		t.Cleanup(func() {
			if err := session.Close(); err != nil {
				t.Errorf("SDK cleanup: %v", err)
			}
		})
		a1 = session.ID()
		if !lsp_routing.IsProjectSessionID(a1) || session.InitializeResult() == nil ||
			session.InitializeResult().ProtocolVersion != wireProtocol {
			t.Fatal("SDK did not receive a scoped session with the expected MCP protocol version")
		}
		opened[a1] = true
		warmA1 = func() {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name: "hover", Arguments: map[string]any{"filePath": relativeFile},
			})
			if err != nil || result == nil || result.IsError {
				t.Fatalf("SDK scoped tool call failed: %v", err)
			}
			raw, err := json.Marshal(result.StructuredContent)
			var observed projectOverlapResult
			if err != nil || json.Unmarshal(raw, &observed) != nil ||
				observed != (projectOverlapResult{a.filePath, "a_symbol"}) {
				t.Fatal("SDK call did not receive the registered project result")
			}
		}
		closeA1 = func() {
			if err := session.Close(); err != nil {
				t.Fatalf("SDK close: %v", err)
			}
			receiptMu.Lock()
			defer receiptMu.Unlock()
			if len(receipts) != 1 || receipts[0] != (closeReceipt{a1, http.StatusNoContent}) {
				t.Fatal("SDK close did not produce exactly one DELETE 204 for its scoped session")
			}
			t.Log("SDK close returned; one DELETE 204 matched its original scoped session")
		}
	} else {
		a1 = open(a)
		warmA1 = func() { wantResult(call(a, a1, 2), 2, a, "a_symbol") }
		closeA1 = func() { deleteSession(a, a1) }
	}
	a2, b1 := open(a), open(b)
	wantSessions(3)
	warmA1()
	activeA2 := callAsync(a, a2, 3)
	await(aGate.entered, "A2 did not reach its proxy")
	activeB1 := callAsync(b, b1, 4)
	await(bGate.entered, "B1 did not reach its proxy")
	closeA1()
	wantSessions(2)
	wantStatus(call(a, a1, 13), http.StatusNotFound)
	if mixedConsumers {
		t.Log("closed SDK session is stale; same-root and other-root requests remain admitted")
	}
	releaseB()
	wantResult(receive(activeB1), 4, b, "b_symbol")
	releaseA()
	wantResult(receive(activeA2), 3, a, "a_symbol")
	wantResult(call(a, a2, 5), 5, a, "a_symbol")

	c1 := open(c)
	late := callAsync(c, c1, 7)
	await(cGate.entered, "temporary project did not reach its old proxy")
	deleteSession(c, c1)
	wantSessions(2)
	wantResult(call(b, b1, 8), 8, b, "b_symbol")

	var c2 string
	var newCalls *atomic.Int32
	var reopenedRegistry []byte
	reopen := func() {
		t.Helper()
		if !bytes.Equal(readFile(registryPath), initialRegistry) {
			t.Fatal("routing changed the registry before the fixture replaced the temporary proxy")
		}
		newCalls, _ = publish(c, "temporary_new_symbol", nil)
		reopenedRegistry = readFile(registryPath)
		c2 = open(c)
		wantResult(call(c, c2, 9), 9, c, "temporary_new_symbol")
	}
	if reopenBeforeReply {
		reopen()
	}
	releaseC()
	wantResult(receive(late), 7, c, "temporary_old_symbol")
	closeOldProxy()
	wantStatus(call(c, c1, 10), http.StatusNotFound)
	if !reopenBeforeReply {
		wantSessions(2)
		reopen()
	}
	wantSessions(3)
	wantResult(call(c, c2, 11), 11, c, "temporary_new_symbol")
	// Leave the registered port and selector unchanged while a different
	// directory takes the same pathname.
	root := c.row.WorkspacePath
	original := root + "-original"
	if err := os.Rename(root, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	replacement := c
	replacementSelector, err := api.ProjectBindingSelector(root)
	if err != nil || replacementSelector == c.row.ProjectSelector {
		t.Fatalf("replacement did not get a different selector: %q, err=%v", replacementSelector, err)
	}
	replacement.row.ProjectSelector = replacementSelector
	wantStatus(call(c, c2, 18), http.StatusNotFound)
	for _, candidate := range []project{c, replacement} {
		reply := initialize(candidate)
		wantStatus(reply, http.StatusNotFound)
		if reply.session != "" {
			t.Fatalf("rejected selector initialized a session %q", reply.session)
		}
	}
	if n := newCalls.Load(); n != 2 {
		t.Fatalf("replacement check forwarded a call: C new got %d calls, want 2", n)
	}
	wantSessions(2)
	wantResult(call(b, b1, 12), 12, b, "b_symbol")

	if err := os.Rename(root, root+"-replacement"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, root); err != nil {
		t.Fatal(err)
	}
	wantStatus(call(c, c2, 19), http.StatusNotFound)
	restored := open(c)
	wantResult(call(c, restored, 20), 20, c, "temporary_new_symbol")
	deleteSession(c, restored)
	deleteSession(a, a2)
	deleteSession(b, b1)
	wantSessions(0)
	expire := func() {
		t.Helper()
		abandoned := open(quiet)
		if n := sessions.Cleanup(time.Now().Add(lsp_routing.DefaultSessionTTL)); n != 1 {
			t.Fatalf("removed %d idle sessions, want one", n)
		}
		wantStatus(call(quiet, abandoned, 15), http.StatusNotFound)
		wantSessions(0)
	}
	expire()
	closeRouter()

	router, sessions, _ = newRouter()
	wantStatus(call(b, b1, 16), http.StatusNotFound)
	freshB := open(b)
	wantResult(call(b, freshB, 17), 17, b, "b_symbol")
	deleteSession(b, freshB)
	expire()
	if !bytes.Equal(readFile(registryPath), reopenedRegistry) {
		t.Fatal("routing or session cleanup changed the registry after proxy replacement")
	}
	for _, p := range []project{a, b, c, quiet} {
		if !bytes.Equal(readFile(p.filePath), p.contents) {
			t.Errorf("routing changed fixture source %s", p.filePath)
		}
	}

	for _, peer := range []struct {
		name  string
		calls *atomic.Int32
		want  int32
	}{
		{"A", aCalls, 3}, {"B", bCalls, 4}, {"C old", oldCalls, 1},
		{"C new", newCalls, 3}, {"unused", quietCalls, 0},
	} {
		if n := peer.calls.Load(); n != peer.want {
			t.Errorf("%s received %d calls, want %d", peer.name, n, peer.want)
		}
	}
}

func closeProjectOverlapListener(t *testing.T, server *httptest.Server) func() {
	t.Helper()
	closeAndCheck := sync.OnceFunc(func() {
		server.Close()
		if err := server.Listener.Close(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("listener %s did not report closure: %v", server.Listener.Addr(), err)
		}
	})
	t.Cleanup(closeAndCheck)
	return closeAndCheck
}
