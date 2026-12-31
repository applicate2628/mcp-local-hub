package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
)

const projectExplicitCall = `{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"cmake_list_presets","arguments":{"working_dir":%s}}}`

const projectInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

type projectTestInput func([]byte) (int, error)

func (w projectTestInput) Write(body []byte) (int, error) { return w(body) }
func (w projectTestInput) Close() error                   { return nil }

type projectTestMessage struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func newProjectTestHost(t *testing.T) (*StdioHost, *api.Registry, []api.WorkspaceEntry, []string, string) {
	t.Helper()
	path := filepath.Join(apitest.HardenedTempDir(t), "workspaces.yaml")
	registry := api.NewRegistry(path)
	var paths []string
	for i := 0; i < 2; i++ {
		root, err := api.CanonicalWorkspacePath(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		selector, err := api.ProjectBindingSelector(root)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, projectMCPPath+selector)
		if err := registry.PutLSP(api.WorkspaceEntry{
			WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: selector,
			Language: "cpp", Backend: "mcp-language-server", Port: 9300 + i,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	h, err := NewStdioHost(HostConfig{
		Command: "unused-test-child", ProjectBindingObserver: api.NewRegistrySnapshotObserver(api.NewRegistry(path), path, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, registry, registry.Workspaces, paths, path
}

func serveProjectRequest(ctx context.Context, h http.Handler, method, path, sid, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body)).WithContext(ctx)
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func assertProjectStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status=%d, want %d, response=%s", w.Code, status, w.Body.String())
	}
}

func initProjectSession(t *testing.T, ctx context.Context, h http.Handler, path string) string {
	t.Helper()
	w := serveProjectRequest(ctx, h, http.MethodPost, path, "", projectInitialize)
	assertProjectStatus(t, w, http.StatusOK)
	sid := w.Header().Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("missing MCP session id")
	}
	return sid
}

func projectTestReply(h *StdioHost, id int64, result json.RawMessage) {
	h.receiveStdioResponse(id, json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, result)))
}

func TestStdioHostProjectSessionAdmission(t *testing.T) {
	h, registry, rows, paths, registryPath := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var writes []projectTestMessage
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		writes = append(writes, msg)
		result := msg.Params
		if msg.Method == "initialize" {
			result = json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`)
		}
		projectTestReply(h, msg.ID, result)
		return len(body), nil
	})
	handler := h.HTTPHandler()

	unknown := projectMCPPath + strings.Repeat("0", 64)
	for _, path := range []string{unknown, projectMCPPath + "invalid"} {
		w := serveProjectRequest(ctx, handler, http.MethodPost, path, "", projectInitialize)
		assertProjectStatus(t, w, http.StatusNotFound)
		if sid := w.Header().Get("Mcp-Session-Id"); sid != "" {
			t.Fatalf("refused initialize minted session %q", sid)
		}
	}
	if len(writes) != 0 {
		t.Fatalf("unrecognized project reached child: %v", writes)
	}

	req := httptest.NewRequest(http.MethodPost, "http://localhost"+paths[0], strings.NewReader(projectInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://foreign.invalid")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	assertProjectStatus(t, w, http.StatusForbidden)

	a := initProjectSession(t, ctx, handler, paths[0])
	b := initProjectSession(t, ctx, handler, paths[1])
	legacy := initProjectSession(t, ctx, handler, "/mcp")
	if len(writes) != 1 || a == b || a == legacy || b == legacy {
		t.Fatalf("initialize writes=%v sessions=(%q, %q, %q)", writes, a, b, legacy)
	}

	const call = `{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"cmake_list_presets"}}`
	for _, attempt := range []struct{ path, sid string }{{paths[1], a}, {"/mcp", a}, {paths[0], legacy}, {paths[0], b}} {
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, attempt.path, attempt.sid, call), http.StatusNotFound)
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, attempt.path, attempt.sid, ""), http.StatusNotFound)
	}
	for _, params := range []string{
		`{"name":"cmake_list_presets","arguments":{"working_dir":` + strconv.Quote(rows[1].WorkspacePath) + `}}`,
		`{"name":"cmake_list_presets","arguments":{"working_dir":"relative"}}`,
		`{"name":"cmake_list_presets","arguments":{"WORKING_DIR":"foreign"}}`,
		`{"name":"cmake_list_presets","arguments":{"working_dir":null}}`,
		`{"name":"cmake_list_presets","arguments":null}`,
		`{"name":"cmake_list_presets","arguments":{"working_dir":"a","working\u005fdir":"b"}}`,
		`{"name":"cmake_list_presets","arguments":{"defines":{"A":"1","A":"2"}}}`,
		`{"name":"cmake_list_presets","arguments":{},"ARGUMENTS":{}}`,
	} {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + "}"
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, body), http.StatusBadRequest)
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":"call","METHOD":"tools/call","params":{"name":"cmake_list_presets"}}`,
		`{"jsonrpc":"2.0","id":"call","method":"tools/list","method":"tools/call","params":{"name":"cmake_list_presets"}}`,
		`{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{},"params":{"name":"cmake_list_presets"}}`,
	} {
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, body), http.StatusBadRequest)
	}
	if len(writes) != 1 {
		t.Fatalf("refused request reached child: %v", writes)
	}

	for i, sid := range []string{a, b, legacy} {
		path := "/mcp"
		if i < len(paths) {
			path = paths[i]
		}
		body := call
		if i == 1 {
			body = fmt.Sprintf(projectExplicitCall, strconv.Quote(rows[i].WorkspacePath+string(filepath.Separator)+"."))
		}
		w := serveProjectRequest(ctx, handler, http.MethodPost, path, sid, body)
		assertProjectStatus(t, w, http.StatusOK)
		var response struct {
			ID     string `json:"id"`
			Result struct {
				Args map[string]string `json:"arguments"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.ID != "call" {
			t.Fatalf("invalid restored response: %s (%v)", w.Body.String(), err)
		}
		if i < len(rows) && response.Result.Args["working_dir"] != rows[i].WorkspacePath {
			t.Fatalf("injected working_dir=%q, want %q", response.Result.Args["working_dir"], rows[i].WorkspacePath)
		}
		if i >= len(rows) && len(response.Result.Args) != 0 {
			t.Fatalf("unexpected injection on legacy route: %v", response.Result.Args)
		}
	}

	const reportCall = `{"jsonrpc":"2.0","id":"report","method":"tools/call","params":{"name":"cmake_test","arguments":%s}}`
	for _, args := range []string{
		`{"output_junit":` + strconv.Quote(filepath.Join(rows[1].WorkspacePath, "report.xml")) + `}`,
		`{"output_junit":` + strconv.Quote(filepath.Join("..", "report.xml")) + `}`,
		`{"output_junit":"."}`,
		`{"OUTPUT_JUNIT":"report.xml"}`,
		`{"output_junit":null}`,
	} {
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, fmt.Sprintf(reportCall, args)), http.StatusBadRequest)
	}
	if runtime.GOOS == "windows" {
		for _, output := range []string{`NUL`, `report.xml:data`, `\output.xml`, `.. \out.xml`} {
			args := `{"output_junit":` + strconv.Quote(output) + `}`
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, fmt.Sprintf(reportCall, args)), http.StatusBadRequest)
		}
	}
	t.Run("external report link", func(t *testing.T) {
		link := filepath.Join(rows[0].WorkspacePath, "outside")
		if err := os.Symlink(rows[1].WorkspacePath, link); err != nil {
			t.Skipf("cannot create symbolic-link fixture: %v", err)
		}
		args := `{"output_junit":` + strconv.Quote(filepath.Join("outside", "report.xml")) + `}`
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, fmt.Sprintf(reportCall, args)), http.StatusBadRequest)
	})
	if len(writes) != 4 {
		t.Fatalf("refused report reached child: %v", writes)
	}
	for _, output := range []string{"report.xml", filepath.Join(rows[0].WorkspacePath, "test-reports", "report.xml")} {
		args := `{"output_junit":` + strconv.Quote(output) + `}`
		w := serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, fmt.Sprintf(reportCall, args))
		assertProjectStatus(t, w, http.StatusOK)
		var decoded struct {
			Result struct {
				Args map[string]string `json:"arguments"`
			} `json:"result"`
		}
		expected := output
		if !filepath.IsAbs(output) {
			expected = filepath.Join(rows[0].WorkspacePath, output)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil || decoded.Result.Args["output_junit"] != expected {
			t.Fatalf("expected child report path %q: %s (%v)", expected, w.Body.String(), err)
		}
	}

	registry.Workspaces = rows[1:]
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], "", projectInitialize), http.StatusNotFound)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a, call), http.StatusNotFound)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], a, ""), http.StatusNoContent)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], a, ""), http.StatusNotFound)
	if err := os.Remove(registryPath); err != nil {
		t.Fatal(err)
	}
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[1], b, ""), http.StatusNoContent)
	if len(writes) != 6 {
		t.Fatalf("disappeared registration reached child: %v", writes)
	}

	ordinary, err := NewStdioHost(HostConfig{Command: "unused-test-child"})
	if err != nil {
		t.Fatal(err)
	}
	assertProjectStatus(t, serveProjectRequest(ctx, ordinary.HTTPHandler(), http.MethodPost, paths[1], "", projectInitialize), http.StatusNotFound)
}

func TestStdioHostProjectCancellationOwnership(t *testing.T) {
	h, _, _, paths, _ := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := make(chan projectTestMessage, 8)
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		if msg.Method == "initialize" {
			projectTestReply(h, msg.ID, json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`))
		} else {
			child <- msg
		}
		return len(body), nil
	})
	handler := h.HTTPHandler()
	first := initProjectSession(t, ctx, handler, paths[0])
	second := initProjectSession(t, ctx, handler, paths[0])
	legacy := initProjectSession(t, ctx, handler, "/mcp")

	next := func() projectTestMessage {
		t.Helper()
		select {
		case msg := <-child:
			return msg
		case <-ctx.Done():
			t.Fatal("expected write to child")
			return projectTestMessage{}
		}
	}
	start := func(id string) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			body := `{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"cmake_list_presets"}}`
			done <- serveProjectRequest(ctx, handler, http.MethodPost, paths[0], first, body)
		}()
		return done
	}
	request := func(path, sid, id string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":` + id + "}}"
		return serveProjectRequest(ctx, handler, http.MethodPost, path, sid, body)
	}
	firstDone := start(`"31"`)
	firstMsg := next()
	if firstMsg.Method != "tools/call" || firstMsg.ID >= 0 {
		t.Fatalf("expected scoped tool call, got %+v", firstMsg)
	}
	assertProjectStatus(t, request(paths[0], second, `"31"`), http.StatusNotFound)
	assertProjectStatus(t, request(paths[1], first, `"31"`), http.StatusNotFound)
	assertProjectStatus(t, request(paths[0], first, "31"), http.StatusNotFound)
	assertProjectStatus(t, request("/mcp", legacy, strconv.FormatInt(firstMsg.ID, 10)), http.StatusAccepted)

	secondDone := start("31")
	secondMsg := next()
	if secondMsg.Method != "tools/call" || secondMsg.ID == firstMsg.ID {
		t.Fatalf("numeric id was conflated with string: %+v", secondMsg)
	}
	for _, tc := range []struct {
		id  string
		msg projectTestMessage
	}{{`"\u00331"`, firstMsg}, {"31", secondMsg}} {
		assertProjectStatus(t, request(paths[0], first, tc.id), http.StatusAccepted)
		msg := next()
		if msg.Method != "notifications/cancelled" || string(msg.Params) != fmt.Sprintf(`{"requestId":%d}`, tc.msg.ID) {
			t.Fatalf("cancel child's actual id %d: got %+v", tc.msg.ID, msg)
		}
		projectTestReply(h, tc.msg.ID, json.RawMessage(`{}`))
	}
	assertProjectStatus(t, <-firstDone, http.StatusOK)
	assertProjectStatus(t, <-secondDone, http.StatusOK)
	assertProjectStatus(t, request(paths[0], first, `"31"`), http.StatusNotFound)
	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	if len(h.requestOwners) != 0 || len(h.pending) != 0 {
		t.Fatalf("request bookkeeping retained after reply: %v %v", h.requestOwners, h.pending)
	}
}

func TestStdioHostProjectCancelAfterDisconnect(t *testing.T) {
	h, registry, rows, paths, _ := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := make(chan projectTestMessage, 4)
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		if msg.Method == "initialize" {
			projectTestReply(h, msg.ID, json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`))
		} else {
			child <- msg
		}
		return len(body), nil
	})
	next := func() projectTestMessage {
		t.Helper()
		select {
		case msg := <-child:
			return msg
		case <-ctx.Done():
			t.Fatal("expected write to child")
			return projectTestMessage{}
		}
	}
	handler := h.HTTPHandler()
	session := initProjectSession(t, ctx, handler, paths[0])
	other := initProjectSession(t, ctx, handler, paths[0])
	const callBody = `{"jsonrpc":"2.0","id":"same","method":"tools/call","params":{"name":"cmake_build","arguments":{"preset":"dev"}}}`
	detach := func(sid string) projectTestMessage {
		t.Helper()
		postCtx, disconnect := context.WithCancel(ctx)
		defer disconnect()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			done <- serveProjectRequest(postCtx, handler, http.MethodPost, paths[0], sid, callBody)
		}()
		tool := next()
		disconnect()
		assertProjectStatus(t, <-done, http.StatusRequestTimeout)
		return tool
	}
	tool := detach(session)

	registry.Workspaces = rows[1:]
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"ping", "tools/list"} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":%q}`, method)
		assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], session, body), http.StatusNotFound)
	}
	const cancelBody = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"same"}}`
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], other, cancelBody), http.StatusNotFound)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], session, cancelBody), http.StatusAccepted)
	if msg := next(); msg.Method != "notifications/cancelled" || string(msg.Params) != fmt.Sprintf(`{"requestId":%d}`, tool.ID) {
		t.Fatalf("cancel child's actual id %d: got %+v", tool.ID, msg)
	}
	projectTestReply(h, tool.ID, json.RawMessage(`{}`))
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], session, cancelBody), http.StatusNotFound)

	registry.Workspaces = rows
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], session, callBody), http.StatusNotFound)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], session, ""), http.StatusNoContent)

	fresh := initProjectSession(t, ctx, handler, paths[0])
	second := detach(fresh)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], fresh, callBody), http.StatusConflict)
	h.pendingMu.Lock()
	// Fill the same budget with unrelated request slots. The disconnected
	// call still consumes one slot despite having no HTTP response waiter.
	for id := int64(1); id < maxPendingRequests; id++ {
		h.pending[id] = make(chan json.RawMessage, 1)
	}
	h.pendingMu.Unlock()
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], other, callBody), http.StatusTooManyRequests)
	h.pendingMu.Lock()
	for id := int64(1); id < maxPendingRequests; id++ {
		delete(h.pending, id)
	}
	h.pendingMu.Unlock()

	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], fresh, ""), http.StatusNoContent)
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], fresh, cancelBody), http.StatusNotFound)
	h.pendingMu.Lock()
	owner, tracked := h.requestOwners[second.ID]
	_, reserved := h.pending[second.ID]
	h.pendingMu.Unlock()
	if !tracked || owner != (stdioRequestOwner{}) || !reserved {
		t.Fatalf("closed session retained identity or released running-child capacity: owner=%+v, tracked=%t, reserved=%t", owner, tracked, reserved)
	}
	projectTestReply(h, second.ID, json.RawMessage(`{}`))

	detach(other)
	h.started = true
	close(h.childExited)
	if err := h.Stop(); err != nil {
		t.Fatal(err)
	}
	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	if len(h.requestOwners) != 0 || len(h.pending) != 0 {
		t.Fatalf("request bookkeeping retained after stop: %v %v", h.requestOwners, h.pending)
	}
}

func TestStdioHostSharedCancellationOwnership(t *testing.T) {
	h, _, _, _, _ := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	child := make(chan projectTestMessage, 8)
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		if msg.Method == "initialize" {
			projectTestReply(h, msg.ID, json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`))
		} else {
			child <- msg
		}
		return len(body), nil
	})
	handler := h.HTTPHandler()
	first := initProjectSession(t, ctx, handler, "/mcp")
	second := initProjectSession(t, ctx, handler, "/mcp")
	request := func(sid, body string) *httptest.ResponseRecorder {
		return serveProjectRequest(ctx, handler, http.MethodPost, "/mcp", sid, body)
	}
	start := func(sid, id string) (<-chan *httptest.ResponseRecorder, projectTestMessage) {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			done <- request(sid, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"synthetic"}}`)
		}()
		select {
		case msg := <-child:
			return done, msg
		case <-ctx.Done():
			t.Fatal("request did not reach child")
			return nil, projectTestMessage{}
		}
	}
	firstDone, firstMsg := start(first, `"31"`)
	secondDone, secondMsg := start(second, `"31"`)
	cancelID := func(sid, id string, status int) {
		t.Helper()
		assertProjectStatus(t, request(sid, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":`+id+`}}`), status)
	}
	wantCancel := func(id int64) {
		t.Helper()
		select {
		case got := <-child:
			if got.Method != "notifications/cancelled" || string(got.Params) != fmt.Sprintf(`{"requestId":%d}`, id) {
				t.Fatalf("child cancellation = %+v, want requestId %d", got, id)
			}
		case <-ctx.Done():
			t.Fatal("cancellation did not reach child")
		}
	}
	wantNoWrite := func() {
		t.Helper()
		select {
		case msg := <-child:
			t.Fatalf("unexpected child write: %+v", msg)
		default:
		}
	}
	cancelID(first, `"31"`, http.StatusAccepted)
	wantCancel(firstMsg.ID)
	cancelID(first, `"\u00331"`, http.StatusAccepted)
	wantCancel(firstMsg.ID)
	cancelID(first, "31", http.StatusAccepted)
	wantNoWrite()
	projectTestReply(h, firstMsg.ID, json.RawMessage(`{}`))
	assertProjectStatus(t, <-firstDone, http.StatusOK)
	cancelID(first, `"31"`, http.StatusAccepted)
	wantNoWrite()
	cancelID(second, `"31"`, http.StatusAccepted)
	wantCancel(secondMsg.ID)
	cancelID("missing", `"31"`, http.StatusNotFound)
	wantNoWrite()
	projectTestReply(h, secondMsg.ID, json.RawMessage(`{}`))
	assertProjectStatus(t, <-secondDone, http.StatusOK)
}

func TestProjectLateCancellationPreservesRelaySession(t *testing.T) {
	h, _, _, paths, _ := newProjectTestHost(t)
	target := paths[0]
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	child := make(chan projectTestMessage, 1)
	var tools, childCancels atomic.Int32
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		switch msg.Method {
		case "initialize":
			projectTestReply(h, msg.ID, json.RawMessage(`{"protocolVersion":"2025-03-26","capabilities":{}}`))
		case "tools/call":
			if tools.Add(1) == 1 {
				projectTestReply(h, msg.ID, json.RawMessage(`{}`))
			} else {
				child <- msg
			}
		case "notifications/cancelled":
			childCancels.Add(1)
		}
		return len(body), nil
	})
	var out, diagnostic bytes.Buffer
	var cancelPosts atomic.Int32
	handler := h.HTTPHandler()
	client := &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if bytes.Contains(raw, []byte(`"notifications/cancelled"`)) {
			cancelPosts.Add(1)
			if rec.Code != http.StatusNotFound {
				t.Errorf("cancellation HTTP status = %d, want 404", rec.Code)
			}
		}
		return rec.Result(), nil
	})}
	r := &HTTPToStdioRelay{URL: "http://localhost" + target, Stdout: &out, Stderr: &diagnostic, HTTPClient: client, postCancel: cancel}
	r.handlePOST(ctx, []byte(projectInitialize))
	sid := r.getSessionID()
	if sid == "" {
		t.Fatalf("relay did not admit session: %s", diagnostic.String())
	}
	call := func(id string) []byte {
		return []byte(`{"jsonrpc":"2.0","id":"` + id + `","method":"tools/call","params":{"name":"cmake_list_presets"}}`)
	}
	r.handlePOST(ctx, call("settled"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.handlePOST(ctx, call("pending"))
	}()
	defer func() {
		cancel()
		<-done
	}()
	var pending projectTestMessage
	select {
	case pending = <-child:
	case <-deadline.Done():
		t.Fatal("neighboring call never reached child")
	}
	cancelSettled := []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"settled"}}`)
	r.handlePOST(ctx, cancelSettled)
	if ctx.Err() != nil {
		t.Fatal("late cancellation terminated a confirmed relay session while another call was active")
	}
	projectTestReply(h, pending.ID, json.RawMessage(`{"done":true}`))
	select {
	case <-done:
	case <-deadline.Done():
		t.Fatal("neighboring call did not settle")
	}
	if !strings.Contains(out.String(), `"id":"pending","jsonrpc":"2.0","result":{"done":true}`) ||
		!strings.Contains(diagnostic.String(), "unknown pending request") {
		t.Fatalf("missing neighbor reply or cancellation diagnostic: stdout=%q stderr=%q", out.String(), diagnostic.String())
	}
	assertProjectStatus(t, serveProjectRequest(deadline, handler, http.MethodDelete, target, sid, ""), http.StatusNoContent)
	r.handlePOST(ctx, cancelSettled)
	if ctx.Err() == nil || !errors.Is(r.postErr, errRelaySessionLost) {
		t.Fatalf("expired session was not terminal: ctx=%v error=%v", ctx.Err(), r.postErr)
	}
	if tools.Load() != 2 || childCancels.Load() != 0 || cancelPosts.Load() != 2 {
		t.Fatalf("unexpected retries or child effects: calls=%d cancels=%d cancellation POSTs=%d", tools.Load(), childCancels.Load(), cancelPosts.Load())
	}
}

func newProjectSessionTraffic(t *testing.T, h *StdioHost, ctx context.Context) (http.Handler, func() projectTestMessage) {
	t.Helper()
	h.bridge.CacheInitialize(json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
	child := make(chan projectTestMessage, 8)
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		var msg projectTestMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			return 0, err
		}
		child <- msg
		return len(body), nil
	})
	return h.HTTPHandler(), func() projectTestMessage {
		t.Helper()
		select {
		case msg := <-child:
			return msg
		case <-ctx.Done():
			t.Fatal("expected write to child")
			return projectTestMessage{}
		}
	}
}

func TestStdioHostProjectCapPreservesPendingOwner(t *testing.T) {
	h, _, _, paths, _ := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	handler, next := newProjectSessionTraffic(t, h, ctx)
	first := initProjectSession(t, ctx, handler, paths[0])
	direct := initProjectSession(t, ctx, handler, "/mcp")
	oldestIdle := initProjectSession(t, ctx, handler, "/mcp")
	for i := 3; i < maxStdioHTTPSessions; i++ {
		initProjectSession(t, ctx, handler, paths[1])
	}

	type pendingCall struct {
		sid   string
		path  string
		child projectTestMessage
		done  chan *httptest.ResponseRecorder
	}
	calls := []pendingCall{{sid: first, path: paths[0]}, {sid: direct, path: "/mcp"}}
	for i := range calls {
		call := &calls[i]
		call.done = make(chan *httptest.ResponseRecorder, 1)
		go func() {
			const body = `{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"cmake_list_presets"}}`
			call.done <- serveProjectRequest(ctx, handler, http.MethodPost, call.path, call.sid, body)
		}()
		call.child = next()
		if call.child.Method != "tools/call" {
			t.Fatalf("expected parked tools/call, got %+v", call.child)
		}
	}
	initProjectSession(t, ctx, handler, paths[1])
	if _, ok := h.lookupSession(oldestIdle); ok {
		t.Error("oldest eligible direct session survived cap replacement")
	}
	h.sessionMu.Lock()
	count := len(h.sessions)
	h.sessionMu.Unlock()
	if count != maxStdioHTTPSessions {
		t.Errorf("session count = %d, want %d", count, maxStdioHTTPSessions)
	}
	for _, call := range calls {
		if _, ok := h.lookupSession(call.sid); !ok {
			t.Errorf("%s session disappeared while its admitted request awaited the child", call.path)
		}
		const cancelBody = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"call"}}`
		w := serveProjectRequest(ctx, handler, http.MethodPost, call.path, call.sid, cancelBody)
		if w.Code != http.StatusAccepted {
			t.Errorf("%s owner lost cancellation: HTTP %d, %s", call.path, w.Code, w.Body.String())
		} else if got := next(); got.Method != "notifications/cancelled" || string(got.Params) != fmt.Sprintf(`{"requestId":%d}`, call.child.ID) {
			t.Errorf("wrong child cancellation: %+v, want ID %d", got, call.child.ID)
		}
		projectTestReply(h, call.child.ID, json.RawMessage(`{}`))
		assertProjectStatus(t, <-call.done, http.StatusOK)
	}
}

func TestStdioHostProjectIdleReclaimsOnlyAbandonedSessions(t *testing.T) {
	for _, trigger := range []string{"initialize", "project admission"} {
		t.Run(trigger, func(t *testing.T) {
			h, _, _, paths, _ := newProjectTestHost(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			handler, next := newProjectSessionTraffic(t, h, ctx)
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			var elapsed atomic.Int64
			h.sessionClock = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }

			a1 := initProjectSession(t, ctx, handler, paths[0])
			a2 := initProjectSession(t, ctx, handler, paths[0])
			b1 := initProjectSession(t, ctx, handler, paths[1])
			refreshed := initProjectSession(t, ctx, handler, paths[1])
			direct := initProjectSession(t, ctx, handler, "/mcp")
			const callBody = `{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"cmake_list_presets"}}`
			startCall := func(path, sid string) (projectTestMessage, <-chan *httptest.ResponseRecorder) {
				t.Helper()
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					done <- serveProjectRequest(ctx, handler, http.MethodPost, path, sid, callBody)
				}()
				msg := next()
				if msg.Method != "tools/call" {
					t.Fatalf("expected parked tools/call, got %+v", msg)
				}
				return msg, done
			}
			a2Call, a2Done := startCall(paths[0], a2)
			b1Call, b1Done := startCall(paths[1], b1)

			elapsed.Store(int64(lsp_routing.DefaultSessionTTL - time.Second))
			const notification = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
			notify := func(path, sid string) {
				t.Helper()
				assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, path, sid, notification), http.StatusAccepted)
				if got := next(); got.Method != "notifications/initialized" {
					t.Fatalf("expected initialized notification, got %+v", got)
				}
			}
			notify(paths[1], refreshed)
			if trigger == "project admission" {
				notify(paths[0], a2)
			}
			const unknownCancel = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"absent"}}`
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a1, unknownCancel), http.StatusNotFound)
			if _, ok := h.lookupSession(a1); !ok {
				t.Fatal("A1 expired before the inactivity deadline")
			}

			elapsed.Store(int64(lsp_routing.DefaultSessionTTL))
			if trigger == "initialize" {
				initProjectSession(t, ctx, handler, "/mcp")
			} else {
				notify(paths[1], b1)
			}
			if _, ok := h.lookupSession(a1); ok {
				t.Error("A1 without DELETE remained in the registry at the inactivity deadline")
			}
			for name, sid := range map[string]string{"A2": a2, "B1": b1, "recent activity": refreshed, "direct": direct} {
				if _, ok := h.lookupSession(sid); !ok {
					t.Errorf("%s session was retired", name)
				}
			}
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], a1, ""), http.StatusNotFound)
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[0], a1, callBody), http.StatusNotFound)

			const cancelBody = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"call"}}`
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[1], b1, cancelBody), http.StatusAccepted)
			if got := next(); got.Method != "notifications/cancelled" || string(got.Params) != fmt.Sprintf(`{"requestId":%d}`, b1Call.ID) {
				t.Fatalf("wrong B1 child cancellation: %+v", got)
			}
			projectTestReply(h, a2Call.ID, json.RawMessage(`{}`))
			projectTestReply(h, b1Call.ID, json.RawMessage(`{}`))
			assertProjectStatus(t, <-a2Done, http.StatusOK)
			assertProjectStatus(t, <-b1Done, http.StatusOK)

			if _, ok := h.lookupSession(a2); !ok {
				t.Fatal("child settlement retired A2 outside session maintenance")
			}
			initProjectSession(t, ctx, handler, "/mcp")
			_, a2Retained := h.lookupSession(a2)
			if want := trigger == "project admission"; a2Retained != want {
				t.Errorf("A2 retained at maintenance = %t, want %t", a2Retained, want)
			}
			if a2Retained {
				notify(paths[0], a2)
				assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[0], a2, ""), http.StatusNoContent)
			}
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, paths[1], b1, ""), http.StatusNoContent)
			assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodDelete, "/mcp", direct, ""), http.StatusNoContent)
		})
	}
}

type blockedStdioErrorWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
}

func (w blockedStdioErrorWriter) Write(body []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.ResponseRecorder.Write(body)
}

func TestStdioHostProjectWriteErrorDoesNotBlockPeer(t *testing.T) {
	h, _, _, paths, _ := newProjectTestHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h.bridge.CacheInitialize(json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
	handler := h.HTTPHandler()
	first := initProjectSession(t, ctx, handler, paths[0])
	second := initProjectSession(t, ctx, handler, paths[1])
	childFailure := errors.New("fixture child write failure")
	peerWrite := make(chan struct{})
	var writes int
	h.stdin = projectTestInput(func(body []byte) (int, error) {
		writes++
		if writes == 1 {
			return 0, childFailure
		}
		close(peerWrite)
		return len(body), nil
	})
	const notification = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+paths[0], strings.NewReader(notification)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Session-Id", first)
	blocked := blockedStdioErrorWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(blocked, req)
	}()
	release := sync.OnceFunc(func() { close(blocked.release) })
	defer func() {
		release()
		<-done
	}()
	select {
	case <-blocked.entered:
	case <-ctx.Done():
		t.Fatal("child write error did not reach HTTP response")
	}

	if !h.stdinMu.TryLock() {
		t.Fatal("HTTP error body write retained the child writer lock")
	}
	h.stdinMu.Unlock()
	assertProjectStatus(t, serveProjectRequest(ctx, handler, http.MethodPost, paths[1], second, notification), http.StatusAccepted)
	select {
	case <-peerWrite:
	default:
		t.Fatal("peer response did not reflect a write to the child")
	}
	release()
	<-done
	assertProjectStatus(t, blocked.ResponseRecorder, http.StatusInternalServerError)
	if got := blocked.Body.String(); got != "write stdin: "+childFailure.Error()+"\n" {
		t.Fatalf("HTTP error body = %q", got)
	}
}

func TestStdioHostProjectNotificationProtectedDuringWrite(t *testing.T) {
	for _, trigger := range []string{"capacity", "expiry"} {
		t.Run(trigger, func(t *testing.T) {
			h, _, _, paths, _ := newProjectTestHost(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			handler, _ := newProjectSessionTraffic(t, h, ctx)
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			var elapsed atomic.Int64
			h.sessionClock = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
			first := initProjectSession(t, ctx, handler, paths[0])
			direct := initProjectSession(t, ctx, handler, "/mcp")
			if trigger == "capacity" {
				for i := 2; i < maxStdioHTTPSessions; i++ {
					initProjectSession(t, ctx, handler, "/mcp")
				}
			}
			entered := make(chan struct{})
			unblock := make(chan struct{})
			h.stdin = projectTestInput(func(body []byte) (int, error) {
				close(entered)
				<-unblock
				return len(body), nil
			})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				const body = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
				done <- serveProjectRequest(ctx, handler, http.MethodPost, paths[0], first, body)
				close(done)
			}()
			release := sync.OnceFunc(func() { close(unblock) })
			defer func() {
				release()
				<-done
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("notification did not reach the child writer")
			}
			if trigger == "expiry" {
				elapsed.Store(int64(lsp_routing.DefaultSessionTTL))
			}
			initProjectSession(t, ctx, handler, "/mcp")
			if _, ok := h.lookupSession(first); !ok {
				t.Error("admitted project notification lost its session while the child write was still in progress")
			}
			if _, ok := h.lookupSession(direct); ok != (trigger == "expiry") {
				t.Errorf("direct session retained = %t at %s", ok, trigger)
			}

			release()
			assertProjectStatus(t, <-done, http.StatusAccepted)
			initProjectSession(t, ctx, handler, "/mcp")
			if _, ok := h.lookupSession(first); ok {
				t.Fatal("project notification retained a retirement hold after its child write settled")
			}
		})
	}
}
