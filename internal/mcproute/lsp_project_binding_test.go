package mcproute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/daemon"
)

type forbiddenProjectLSPBackend struct{ materializations atomic.Int32 }

func (*forbiddenProjectLSPBackend) Kind() string { return "gopls-mcp" }
func (f *forbiddenProjectLSPBackend) Materialize(context.Context) (daemon.MCPEndpoint, error) {
	f.materializations.Add(1)
	return nil, errors.New("test backend refuses materialization")
}
func (*forbiddenProjectLSPBackend) Stop() error { return nil }

func TestLSPRouter_ProjectBindingPortReuseCannotReachOtherWorkspace(t *testing.T) {
	for _, version := range []string{"bound", "legacy"} {
		t.Run(version, func(t *testing.T) { testProjectLSPPortReuse(t, version == "legacy") })
	}
}

func testProjectLSPPortReuse(t *testing.T, oldWrapper bool) {
	t.Helper()
	f := newProjectLSPFixture(t, true)
	wrongBackend := &forbiddenProjectLSPBackend{}
	wrongProxy := daemon.NewLazyProxy(daemon.LazyProxyConfig{
		WorkspaceKey: f.beta.WorkspaceKey, WorkspacePath: f.beta.WorkspacePath,
		Language: "go", BackendKind: "gopls-mcp", Port: f.alpha.Port,
		RegistryPath: filepath.Join(filepath.Dir(f.alpha.WorkspacePath), "workspaces.yaml"),
		Lifecycle:    wrongBackend, ColdStartConcurrency: -1,
	})
	receiver := wrongProxy.Handler()
	status := http.StatusNotFound
	if oldWrapper {
		status = http.StatusMethodNotAllowed
		// The previous wrapper's slash catch-all accepted every POST.
		// Recreate that dispatch through the same ordinary MCP handler.
		receiver = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			r = r.Clone(r.Context())
			r.URL.Path = "/mcp"
			wrongProxy.Handler().ServeHTTP(w, r)
		})
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := wrongProxy.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	entered := make(chan struct{})
	reassigned := make(chan http.Handler, 1)
	f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(r *http.Request) (*http.Response, error) {
		close(entered)
		select {
		case receiver := <-reassigned:
			w := httptest.NewRecorder()
			receiver.ServeHTTP(w, r)
			return w.Result(), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})}
	path := "/lsp/go/mcp/project/" + f.selector
	id := initializeScopedLSP(t, f.handler, path)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body := rpcBody("tools/call", "2", `{"name":"go_workspace","arguments":{}}`)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Mcp-Session-Id", id)
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		f.handler.ServeHTTP(w, r)
	}()
	select {
	case <-entered:
		reassigned <- receiver
	case <-ctx.Done():
		t.Fatal("scoped forwarding did not reach the paused transport")
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("scoped forwarding did not settle")
	}
	if got := wrongBackend.materializations.Load(); w.Code != status || got != 0 {
		t.Fatalf("reassigned port: status=%d, foreign backend materializations=%d, body=%s", w.Code, got, w.Body)
	}
}

type projectLSPRoundTrip func(*http.Request) (*http.Response, error)

func (f projectLSPRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type projectLSPFixture struct {
	registry *api.Registry
	sessions *lsp_routing.SessionRouter
	deps     *lspRouterDeps
	handler  http.Handler
	alpha    api.WorkspaceEntry
	beta     api.WorkspaceEntry
	selector string
	other    string
}

func newProjectLSPFixture(t *testing.T, readOnly bool) projectLSPFixture {
	t.Helper()
	parent := apitest.HardenedTempDir(t)
	registryPath := filepath.Join(parent, "workspaces.yaml")
	registry := api.NewRegistry(registryPath)
	scope := func(path, language, backend string, port int, bound bool) api.WorkspaceEntry {
		t.Helper()
		path = filepath.Join(parent, path)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		canonical, err := api.CanonicalWorkspacePath(path)
		if err != nil {
			t.Fatal(err)
		}
		row := api.WorkspaceEntry{
			WorkspacePath: canonical, WorkspaceKey: api.WorkspaceKey(canonical),
			Language: language, Backend: backend, Port: port,
		}
		if bound {
			row.ProjectSelector, err = api.ProjectBindingSelector(canonical)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := registry.PutLSP(row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	alpha := scope("alpha", "go", "gopls-mcp", 41001, true)
	beta := scope("beta", "go", "gopls-mcp", 41002, true)
	scope("alpha", "python", "mcp-language-server", 41003, false)
	scope(filepath.Join("alpha", "registered-child"), "go", "gopls-mcp", 41004, false)
	for _, dir := range []string{alpha.WorkspacePath, filepath.Join(alpha.WorkspacePath, "marked-child"), beta.WorkspacePath} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/project\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	languages := []config.LanguageSpec{
		{Name: "go", Backend: "gopls-mcp", ProjectMarkers: []string{"go.mod"}},
		{Name: "python", Backend: "mcp-language-server"},
	}
	routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
	sessions := lsp_routing.NewSessionRouter()
	if readOnly {
		routes.SetLSPRouterReadOnly(lsp_routing.NewReadOnlyWorkspaceResolver(registry, registryPath, languages), sessions, languages)
	} else {
		routes.SetLSPRouterProduction(lsp_routing.NewWorkspaceResolver(registry, registryPath, languages), sessions, languages)
	}
	return projectLSPFixture{registry, sessions, routes.lspRouterDepsProd(), workspaceTestMux(routes), alpha, beta, alpha.ProjectSelector, beta.ProjectSelector}
}

func scopedLSPRequest(handler http.Handler, method, path string, body []byte, sessionIDs ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	for _, id := range sessionIDs {
		r.Header.Add("Mcp-Session-Id", id)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func initializeScopedLSP(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	w := scopedLSPRequest(h, http.MethodPost, path, rpcBody("initialize", "1", ""))
	id := w.Header().Get("Mcp-Session-Id")
	if w.Code != http.StatusOK || !lsp_routing.IsProjectSessionID(id) {
		t.Fatalf("initialize returned status=%d, session=%q, body=%s", w.Code, id, w.Body.String())
	}
	return id
}

func TestLSPRouter_ProjectBindingNormalizesEveryPathAndRejectsForeignInputs(t *testing.T) {
	for _, mode := range []string{"production", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			f := newProjectLSPFixture(t, mode == "read-only")
			if f.deps.AutoRegisterFn != nil {
				f.deps.AutoRegisterFn = func(context.Context, string, string, string) (*api.WorkspaceEntry, error) {
					t.Fatal("scoped routing attempted to auto-register")
					return nil, nil
				}
			}
			var forwarded []map[string]json.RawMessage
			f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Port() != "41001" || r.URL.Path != daemon.LSPProjectProxyPathPrefix+"go/"+f.selector ||
					r.Method != daemon.LSPProjectProxyMethod || r.Header.Get("Mcp-Session-Id") != "" {
					t.Fatalf("wrong upstream target or leaked session: %s %v", r.URL, r.Header)
				}
				var body toolBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				_, arguments := lsp_routing.ToolCallParams(body.Params)
				var args map[string]json.RawMessage
				if err := json.Unmarshal(arguments, &args); err != nil {
					t.Fatal(err)
				}
				forwarded = append(forwarded, args)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"result":{}}`))}, nil
			})}
			path := "/lsp/go/mcp/project/" + f.selector
			id := initializeScopedLSP(t, f.handler, path)
			call := func(args map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := rpcBody("tools/call", "2", lspToolCallParamsJSON(t, "go_diagnostics", args))
				return scopedLSPRequest(f.handler, http.MethodPost, path, body, id)
			}
			if w := call(map[string]any{}); w.Code != http.StatusOK || len(forwarded) != 1 {
				t.Fatalf("first pathless call = %d %s, forwarded=%d", w.Code, w.Body, len(forwarded))
			}
			absolute := filepath.Join(f.alpha.WorkspacePath, "absolute.go")
			good := map[string]any{
				"file": "single.go", "files": []string{"batch.go", absolute}, "filePath": "path.go", "dir": ".", "other": "unchanged",
			}
			if w := call(good); w.Code != http.StatusOK || len(forwarded) != 2 {
				t.Fatalf("path call = %d %s, forwarded=%d", w.Code, w.Body, len(forwarded))
			}
			for key, want := range map[string]any{
				"file": filepath.Join(f.alpha.WorkspacePath, "single.go"), "files": []string{filepath.Join(f.alpha.WorkspacePath, "batch.go"), absolute},
				"filePath": filepath.Join(f.alpha.WorkspacePath, "path.go"), "dir": f.alpha.WorkspacePath, "other": "unchanged",
			} {
				wantJSON, err := json.Marshal(want)
				if err != nil || !bytes.Equal(forwarded[1][key], wantJSON) {
					t.Errorf("forwarded %s=%s, want %s", key, forwarded[1][key], wantJSON)
				}
			}
			foreign := filepath.Join(f.beta.WorkspacePath, "foreign.go")
			for name, args := range map[string]map[string]any{
				"cross-field":        {"file": "valid.go", "dir": f.beta.WorkspacePath},
				"cross-batch":        {"files": []string{"valid.go", foreign}},
				"relative escape":    {"filePath": filepath.Join("..", "beta", "foreign.go")},
				"marked child":       {"file": filepath.Join("marked-child", "main.go")},
				"registered child":   {"file": filepath.Join("registered-child", "main.go")},
				"malformed argument": {"files": []any{"first.go", nil}},
				"case alias":         {"file": "valid.go", "File": foreign},
			} {
				t.Run(name, func(t *testing.T) {
					if w := call(args); !strings.Contains(w.Body.String(), `"code":-32602`) || len(forwarded) != 2 {
						t.Fatalf("invalid path call = %d %s, forwarded=%d", w.Code, w.Body, len(forwarded))
					}
				})
			}
			t.Run("symlink escape", func(t *testing.T) {
				if err := os.Symlink(f.beta.WorkspacePath, filepath.Join(f.alpha.WorkspacePath, "outside")); err != nil {
					t.Skipf("fixture symlink is unavailable: %v", err)
				}
				if w := call(map[string]any{"file": filepath.Join("outside", "new.go")}); !strings.Contains(w.Body.String(), `"code":-32602`) || len(forwarded) != 2 {
					t.Fatalf("symlink escape = %d %s, forwarded=%d", w.Code, w.Body, len(forwarded))
				}
			})
		})
	}
}

func TestLSPRouter_ProjectBindingSessionIsolationAndRegistryRecheck(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	path := "/lsp/go/mcp/project/" + f.selector
	id := initializeScopedLSP(t, f.handler, path)
	list := rpcBody("tools/list", "2", "")
	init := rpcBody("initialize", "1", "")
	unbound := "/lsp/python/mcp/project/" + f.selector
	if w := scopedLSPRequest(f.handler, http.MethodPost, unbound, init); w.Code != http.StatusNotFound || w.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("unbound language initialized = %d %s", w.Code, w.Body)
	}
	for _, endpoint := range []string{
		"/lsp/go/mcp",
		"/lsp/go/mcp/project/" + f.other,
		unbound,
	} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			if w := scopedLSPRequest(f.handler, method, endpoint, list, id); w.Code != http.StatusNotFound {
				t.Fatalf("cross-scope %s %s = %d %s", method, endpoint, w.Code, w.Body)
			}
		}
	}
	for _, header := range [][]string{nil, {"invented"}, {id, "duplicate"}} {
		if w := scopedLSPRequest(f.handler, http.MethodPost, path, list, header...); w.Code != http.StatusNotFound {
			t.Fatalf("bad session header = %d %s", w.Code, w.Body)
		}
	}
	if w := scopedLSPRequest(f.handler, http.MethodPost, path, list, id); w.Code != http.StatusOK {
		t.Fatalf("valid session after cross-scope DELETE = %d %s", w.Code, w.Body)
	}
	f.registry.Remove(f.alpha.WorkspaceKey, f.alpha.Language)
	if err := f.registry.Save(); err != nil {
		t.Fatal(err)
	}
	if w := scopedLSPRequest(f.handler, http.MethodPost, path, list, id); w.Code != http.StatusNotFound {
		t.Fatalf("registry removal = %d %s", w.Code, w.Body)
	}
	if err := f.registry.PutLSP(f.alpha); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Save(); err != nil {
		t.Fatal(err)
	}
	if w := scopedLSPRequest(f.handler, http.MethodPost, path, list, id); w.Code != http.StatusNotFound {
		t.Fatalf("stale session after re-register = %d %s", w.Code, w.Body)
	}
	id = initializeScopedLSP(t, f.handler, path)
	if w := scopedLSPRequest(f.handler, http.MethodDelete, path, nil, id); w.Code != http.StatusNoContent {
		t.Fatalf("valid scoped DELETE = %d %s", w.Code, w.Body)
	}
	if w := scopedLSPRequest(f.handler, http.MethodPost, "/lsp/go/mcp", list, id); w.Code != http.StatusNotFound {
		t.Fatalf("legacy route used a deleted project ID = %d %s", w.Code, w.Body)
	}
	f.registry.Workspaces = append(f.registry.Workspaces, f.alpha)
	if err := f.registry.Save(); err != nil {
		t.Fatal(err)
	}
	if w := scopedLSPRequest(f.handler, http.MethodPost, path, init); w.Code != http.StatusNotFound || w.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("ambiguous binding initialized = %d %s", w.Code, w.Body)
	}
	if f.sessions.Len() != 0 {
		t.Fatalf("stale/invalid requests left %d sessions", f.sessions.Len())
	}
}

func TestLSPRouter_ProjectBindingRejectsAmbiguousEnvelopeBeforeDispatch(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	path := "/lsp/go/mcp/project/" + f.selector
	for _, body := range []string{
		`{"jsonrpc":"2.0","JSONRPC":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"id":2,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"ID":2,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"METHOD":"ping","method":"initialize"}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","PARAMS":{}}`,
	} {
		w := scopedLSPRequest(f.handler, http.MethodPost, path, []byte(body))
		if w.Code != http.StatusBadRequest || w.Header().Get("Mcp-Session-Id") != "" || f.sessions.Len() != 0 {
			t.Fatalf("ambiguous envelope initialized: status=%d, body=%s", w.Code, w.Body)
		}
	}
}
