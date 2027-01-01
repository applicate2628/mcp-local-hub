package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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
)

func TestLazyProxyStopClosesBoundSocketBeforeServe(t *testing.T) {
	proxy := NewLazyProxy(LazyProxyConfig{Lifecycle: &fakeLifecycle{kind: "gopls-mcp"}})
	if err := proxy.Bind(); err != nil {
		t.Fatal(err)
	}
	listener := proxy.listener
	t.Cleanup(func() { _ = listener.Close() }) // Also settle the socket on the failing baseline.
	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		t.Fatal("Bind did not retain the test's TCP socket")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := proxy.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	// Observe this exact socket without racing another binder on the port.
	// A leaked socket must fail promptly with a deadline, not net.ErrClosed.
	if err := tcp.SetDeadline(time.Now().Add(-time.Second)); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("probe stopped socket: %v", err)
	}
	conn, err := tcp.Accept()
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Stop left the bound pre-Serve socket open: Accept returned %v", err)
	}
}

func TestLazyProxyOrdinaryStopJoinsActiveServe(t *testing.T) {
	backend := &fakeLifecycle{kind: "gopls-mcp"}
	proxy := NewLazyProxy(LazyProxyConfig{BackendKind: backend.Kind(), Lifecycle: backend})
	if err := proxy.Bind(); err != nil {
		t.Fatal(err)
	}
	listener := proxy.listener
	t.Cleanup(func() { _ = listener.Close() })
	stopProxyOnCleanup(t, proxy)
	served := make(chan error, 1)
	go func() { served <- proxy.Serve() }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	address := "http://" + listener.Addr().String() + "/mcp"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	if err := errors.Join(readErr, response.Body.Close()); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("ordinary proxy did not serve initialize: HTTP %d, %v", response.StatusCode, err)
	}
	if err := proxy.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("ordinary Serve returned %v after Stop", err)
		}
	case <-ctx.Done():
		t.Fatal("ordinary Serve did not finish after Stop")
	}
	if backend.stopCount.Load() != 1 || backend.materializeCount.Load() != 0 {
		t.Fatal("ordinary initialize and Stop changed backend ownership")
	}
}

func lazyProxyProjectFixture(t *testing.T) (LazyProxyConfig, func()) {
	t.Helper()
	state := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	project := filepath.Join(state, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.test/project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := api.ResolveProjectOriginDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	lock, err := api.AcquireSupervisorLock(filepath.Join(state, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	if err := api.WriteSupervisorIntent(filepath.Join(state, "supervisor-intent.json"), &api.SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(state, "workspaces.yaml")
	registry := api.NewRegistry(registryPath)
	var reserved api.ProjectDemandReservation
	ctx := t.Context()
	if err := registry.WithProjectDemandReservation(ctx, root, selector, "go", "", func(r api.ProjectDemandReservation, fresh bool) error {
		if !fresh {
			return errors.New("fixture did not reserve a fresh attempt")
		}
		reserved = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const creatorID = 1
	owner := lock.Owner()
	var dispatched api.ProjectDemandReservation
	if err := registry.StartProjectDemandReservation(ctx, reserved, func() error {
		var err error
		dispatched, err = registry.DispatchProjectDemandReservation(ctx, reserved, owner, creatorID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := registry.ProjectProxyBootstrap(dispatched, owner, creatorID)
	if err != nil || !bootstrap.Valid() {
		t.Fatalf("fixture bootstrap is invalid: %v", err)
	}
	return LazyProxyConfig{
		WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: selector,
		Language: bootstrap.Language, BackendKind: bootstrap.Backend, LSPRegistrationID: bootstrap.RegistrationID,
		Port: bootstrap.Port, RegistryPath: registryPath, ProjectProxy: &bootstrap,
	}, func() {
		t.Helper()
		// This fixture supplies controlled listener verification to the registry.
		if _, err := registry.ConfirmProjectDemandReservation(ctx, dispatched, owner, creatorID, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLazyProxyProjectServesOnlyConfirmedSyntheticRequests(t *testing.T) {
	cfg, confirm := lazyProxyProjectFixture(t)
	backend := &fakeLifecycle{kind: cfg.BackendKind}
	cfg.Lifecycle = backend
	proxy := NewLazyProxy(cfg)
	stopProxyOnCleanup(t, proxy)
	handler := proxy.Handler()
	path := LSPProjectProxyPathPrefix + cfg.Language + "/" + cfg.ProjectSelector
	request := func(method, path, rpc string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(rpc))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	refusePath := func(label, method, path, rpc string) {
		t.Helper()
		response := request(method, path, rpc)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s returned HTTP %d, want 404", label, response.Code)
		}
	}
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	refusePath("initialize before confirmation", LSPProjectProxyMethod, path, initialize)
	refusePath("tools/list before confirmation", LSPProjectProxyMethod, path, list)
	confirm()
	for _, tc := range []struct {
		rpc       string
		synthetic func(json.RawMessage, string) ([]byte, error)
	}{
		{rpc: initialize, synthetic: api.SyntheticInitializeResponse},
		{rpc: list, synthetic: api.SyntheticToolsListResponse},
	} {
		expected, err := tc.synthetic(json.RawMessage("1"), cfg.BackendKind)
		if err != nil {
			t.Fatal(err)
		}
		response := request(LSPProjectProxyMethod, path, tc.rpc)
		if response.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(response.Body.Bytes()), bytes.TrimSpace(expected)) {
			t.Fatalf("confirmed request did not return the existing synthetic result: HTTP %d", response.Code)
		}
	}
	refusePath("direct initialize", http.MethodPost, "/mcp", initialize)
	refusePath("wrong selector", LSPProjectProxyMethod, path+"-other", initialize)
	refusePath("wrong language", LSPProjectProxyMethod, LSPProjectProxyPathPrefix+"python/"+cfg.ProjectSelector, initialize)
	const methodNotFound = -32601
	for _, rpc := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`,
	} {
		response := request(LSPProjectProxyMethod, path, rpc)
		var reply struct {
			ID    int           `json:"id"`
			Error *JSONRPCError `json:"error"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &reply) != nil ||
			reply.ID != 1 || reply.Error == nil || reply.Error.Code != methodNotFound {
			t.Fatalf("non-synthetic method was not refused before dispatch: HTTP %d", response.Code)
		}
	}
	stopCtx, finish := context.WithTimeout(t.Context(), 2*time.Second)
	defer finish()
	if err := proxy.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	if backend.materializeCount.Load() != 0 || backend.sendCount.Load() != 0 {
		t.Fatal("automatic project requested backend materialization or forwarding")
	}
	if _, err := os.Lstat(cfg.RegistryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("automatic proxy touched the ordinary workspace registry")
	}
}

type guardedProjectFixtureLifecycle struct{ *fakeLifecycle }

func (f guardedProjectFixtureLifecycle) Materialize(ctx context.Context) (MCPEndpoint, error) {
	if err := checkProjectOperationCreate(ctx); err != nil {
		return nil, err
	}
	endpoint, err := f.fakeLifecycle.Materialize(ctx)
	if err != nil {
		return nil, err
	}
	return guardedProjectFixtureEndpoint{endpoint}, nil
}

type guardedProjectFixtureEndpoint struct{ MCPEndpoint }

func (e guardedProjectFixtureEndpoint) SendRequest(ctx context.Context, req *JSONRPCRequest) (*JSONRPCResponse, error) {
	guards := projectOperationGuardsFrom(ctx)
	if guards == nil {
		return nil, errProjectOperationRefused
	}
	if err := guards.admit(ctx); err != nil {
		return nil, err
	}
	return e.MCPEndpoint.SendRequest(ctx, req)
}

func TestLazyProxyProjectCallsRequireExactOneUseOperations(t *testing.T) {
	cfg, confirm := lazyProxyProjectFixture(t)
	confirm()
	path := LSPProjectProxyPathPrefix + cfg.Language + "/" + cfg.ProjectSelector
	const body = " {\"jsonrpc\":\"2.0\",\"id\":17,\"method\":\"tools/call\",\"params\":{\"name\":\"go_workspace\",\"arguments\":{}}} "
	binding, err := api.NewProjectOperationBinding(LSPProjectProxyMethod, path, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeLifecycle{kind: cfg.BackendKind}
	cfg.Lifecycle = guardedProjectFixtureLifecycle{backend}
	redeemed := make(map[string]api.ProjectOperationGrant)
	var redeemCalls, sendChecks int
	var createChecks atomic.Int32
	var liveCreate atomic.Bool
	cfg.RedeemProjectOperation = func(_ context.Context, grant api.ProjectOperationGrant) error {
		redeemCalls++
		if grant.Binding != binding || redeemed[grant.Reference].Reference != "" {
			return errors.New("fixture rejects changed or replayed operation: " + grant.Reference)
		}
		redeemed[grant.Reference] = grant
		return nil
	}
	cfg.CheckProjectOperationCreate = func(context.Context) error {
		createChecks.Add(1)
		if !liveCreate.Load() {
			return errors.New("fixture has no live operation at native acquisition")
		}
		return nil
	}
	cfg.AdmitProjectOperationSend = func(_ context.Context, grant api.ProjectOperationGrant) error {
		sendChecks++
		if redeemed[grant.Reference] != grant || grant.Reference == "reference-refused-send" {
			return errors.New("fixture refuses send: " + grant.Reference)
		}
		return nil
	}
	proxy := NewLazyProxy(cfg)
	stopProxyOnCleanup(t, proxy)
	handler := proxy.Handler()
	request := func(method, target, raw string, references ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1"+target, strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		for _, reference := range references {
			r.Header.Add(api.ProjectOperationHeader, reference)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}
	assertDenied := func(reply *httptest.ResponseRecorder, hidden string) {
		t.Helper()
		var response JSONRPCResponse
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &response) != nil ||
			response.Error == nil || response.Error.Code != rpcErrMethodNotFound ||
			(hidden != "" && strings.Contains(reply.Body.String(), hidden)) {
			t.Fatalf("expected non-retryable, redacted operation refusal: HTTP %d", reply.Code)
		}
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if got := request(LSPProjectProxyMethod, path, list, "reference-discovery"); got.Code != http.StatusOK {
		t.Fatalf("confirmed discovery returned HTTP %d", got.Code)
	}
	if got := request(http.MethodPost, "/mcp", body, "reference-direct"); got.Code != http.StatusNotFound {
		t.Fatalf("unscoped tools/call returned HTTP %d", got.Code)
	}
	if got := request(LSPProjectProxyMethod, path+"-other", body, "reference-wrong-path"); got.Code != http.StatusNotFound {
		t.Fatalf("incorrect scoped path returned HTTP %d", got.Code)
	}
	assertDenied(request(LSPProjectProxyMethod, path, body), "")
	assertDenied(request(LSPProjectProxyMethod, path, body, "reference-duplicate", "reference-duplicate"), "reference-duplicate")
	assertDenied(request(LSPProjectProxyMethod, path+"?extra=1", body, "reference-query"), "reference-query")
	if got := request(LSPProjectProxyMethod, path, body+strings.Repeat(" ", 4<<20), "reference-oversize"); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request returned HTTP %d", got.Code)
	}
	if redeemCalls != 0 || createChecks.Load() != 0 || backend.materializeCount.Load() != 0 {
		t.Fatal("discovery or an unscoped or malformed request reached admission or materialization")
	}
	assertDenied(request(LSPProjectProxyMethod, path, body+"\n", "reference-changed-bytes"), "reference-changed-bytes")
	assertDenied(request(LSPProjectProxyMethod, path, body, "reference-refused-create"), "reference-refused-create")
	if redeemCalls != 2 || createChecks.Load() != 1 || sendChecks != 0 || backend.materializeCount.Load() != 0 {
		t.Fatal("an altered body or inactive operation reached native creation or delivery")
	}
	liveCreate.Store(true)
	assertDelivered := func(reference string) {
		t.Helper()
		got := request(LSPProjectProxyMethod, path, body, reference)
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"result":{"ok":true}`) {
			t.Fatalf("an admitted operation did not reach the existing backend: HTTP %d", got.Code)
		}
	}
	assertDelivered("reference-cold")
	assertDenied(request(LSPProjectProxyMethod, path, body, "reference-cold"), "reference-cold")
	assertDenied(request(LSPProjectProxyMethod, path, body, "reference-refused-send"), "reference-refused-send")
	assertDelivered("reference-warm")
	if createChecks.Load() != 2 || sendChecks != 3 || backend.materializeCount.Load() != 1 ||
		backend.sendCount.Load() != 2 || backend.stopCount.Load() != 0 {
		t.Fatal("warm replay or send refusal caused another delivery, creation, or healthy backend stop")
	}
}
