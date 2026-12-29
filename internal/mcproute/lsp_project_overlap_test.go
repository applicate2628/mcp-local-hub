package mcproute

import (
	"bytes"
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
	for _, reopenBeforeReply := range []bool{false, true} {
		name := "reply-before-reopen"
		if reopenBeforeReply {
			name = "reply-after-reopen"
		}
		t.Run(name, func(t *testing.T) {
			testLSPProjectOverlap(t, reopenBeforeReply)
		})
	}
}

func testLSPProjectOverlap(t *testing.T, reopenBeforeReply bool) {
	const timeout = 10 * time.Second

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
		selector string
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
			},
			selector: selector, filePath: filePath, contents: contents,
		}
	}
	publish := func(p project, symbol string, gate *projectReplyGate) (*atomic.Int32, func()) {
		t.Helper()
		calls := &atomic.Int32{}
		path := daemon.LSPProjectProxyPathPrefix + p.row.Language + "/" + p.selector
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
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": call.ID,
				"result": projectOverlapResult{p.filePath, symbol},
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
	request := func(method string, p project, session string, body []byte) projectOverlapReply {
		req, err := http.NewRequest(method, router.URL+"/lsp/"+p.row.Language+"/mcp/project/"+p.selector, bytes.NewReader(body))
		if err != nil {
			return projectOverlapReply{err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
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
	opened := make(map[string]bool)
	open := func(p project) string {
		t.Helper()
		reply := request(http.MethodPost, p, "", rpcBody("initialize", "1", ""))
		wantStatus(reply, http.StatusOK)
		if !lsp_routing.IsProjectSessionID(reply.session) || opened[reply.session] {
			t.Fatalf("initialize did not produce a fresh scoped session: %q", reply.session)
		}
		opened[reply.session] = true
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
			Result projectOverlapResult
		}
		want := projectOverlapResult{p.filePath, symbol}
		if err := json.Unmarshal(reply.body, &parsed); err != nil || parsed.ID != id ||
			parsed.Result != want || reply.session != "" {
			t.Fatalf("call %d: result=%s, want %+v, session=%q, err=%v", id, reply.body, want, reply.session, err)
		}
	}
	wantSessions := func(n int) {
		t.Helper()
		if got := sessions.Len(); got != n {
			t.Fatalf("live scoped sessions = %d, want %d", got, n)
		}
	}

	a1, a2, b1 := open(a), open(a), open(b)
	wantSessions(3)
	wantResult(call(a, a1, 2), 2, a, "a_symbol")
	activeA2 := callAsync(a, a2, 3)
	await(aGate.entered, "A2 did not reach its proxy")
	activeB1 := callAsync(b, b1, 4)
	await(bGate.entered, "B1 did not reach its proxy")
	deleteSession(a, a1)
	wantSessions(2)
	wantStatus(call(a, a1, 13), http.StatusNotFound)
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
	wantResult(call(b, b1, 12), 12, b, "b_symbol")

	deleteSession(c, c2)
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
		{"C new", newCalls, 2}, {"unused", quietCalls, 0},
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
