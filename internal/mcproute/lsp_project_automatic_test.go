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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/projectcontext"
)

const automaticHTTPWait = 5 * time.Second

var automaticHTTPNotification = []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)

type automaticHTTPResolver struct {
	rows       [2]api.WorkspaceEntry
	normalizer lspProjectResolver
	revokeA    atomic.Bool
	ordinaryA  atomic.Pointer[api.WorkspaceEntry]
	changeBody atomic.Bool
}

func (r *automaticHTTPResolver) ResolveProjectDirectory(_ context.Context, directory string) (string, string, error) {
	for i, row := range r.rows {
		if row.WorkspacePath == directory && (i != 0 || !r.revokeA.Load()) {
			return row.WorkspacePath, row.ProjectSelector, nil
		}
	}
	return "", "", errors.New("fixture project is unavailable")
}

func (r *automaticHTTPResolver) ResolveProjectDemand(_ context.Context, selector, language string) (*api.WorkspaceEntry, error) {
	if row := r.ordinaryA.Load(); row != nil && row.ProjectSelector == selector && row.Language == language {
		return row, nil
	}
	return nil, errors.New("fixture has no ordinary project target")
}

func (*automaticHTTPResolver) PrepareProjectEnrollment(context.Context, string, string, string, []byte) (string, error) {
	return "", errors.New("fixture must use automatic preparation")
}

func (r *automaticHTTPResolver) PrepareAutomaticProjectCall(ctx context.Context, directory, selector, language string, body []byte) (string, []byte, error) {
	root, current, err := r.ResolveProjectDirectory(ctx, directory)
	if err != nil || current != selector || ctx.Err() != nil {
		return "", nil, errors.New("fixture project binding changed")
	}
	for _, row := range r.rows {
		if row.ProjectSelector == selector && row.Language == language {
			normalized, err := r.normalizer.NormalizeProjectToolCall(body, &row)
			if r.changeBody.Load() && err == nil {
				normalized = append(normalized, '\n')
			}
			return root, normalized, err
		}
	}
	return "", nil, errors.New("fixture language binding changed")
}

type automaticHTTPGeneration struct {
	label, selector, registration string
	port                          int
	stale                         atomic.Bool
	opened                        atomic.Bool
	joins, operationsReleased     atomic.Int32
	boundJoins                    atomic.Int32
	calls, notifications          atomic.Int32
	consumersReleased             atomic.Int32
	released                      chan struct{}
	unboundOnly                   bool
	afterBoundJoin                func()
	grants                        sync.Map
}

func (g *automaticHTTPGeneration) open() (lsp_routing.AutomaticProjectTarget, func(context.Context) error, error) {
	g.opened.Store(true)
	join := func(ctx context.Context) (func(context.Context) error, error) {
		g.joins.Add(1)
		if g.stale.Load() || ctx.Err() != nil {
			return nil, errors.New("fixture generation has settled")
		}
		return func(context.Context) error {
			g.operationsReleased.Add(1)
			return nil
		}, nil
	}
	target := lsp_routing.AutomaticProjectTarget{
		RegistrationID: g.registration,
		Port:           g.port,
		JoinOperation:  join,
	}
	if !g.unboundOnly {
		target.JoinBoundOperation = func(ctx context.Context, binding api.ProjectOperationBinding) (api.ProjectOperationGrant, func(context.Context) error, error) {
			ordinal := g.boundJoins.Add(1)
			release, err := join(ctx)
			if err != nil {
				return api.ProjectOperationGrant{}, nil, err
			}
			grant := api.ProjectOperationGrant{Binding: binding, Reference: fmt.Sprintf("%032x", ordinal)}
			g.grants.Store(grant.Reference, binding)
			if g.afterBoundJoin != nil {
				g.afterBoundJoin()
			}
			return grant, func(ctx context.Context) error {
				g.grants.Delete(grant.Reference)
				return release(ctx)
			}, nil
		}
	}
	return target, func(context.Context) error {
		if g.consumersReleased.Add(1) == 1 {
			close(g.released)
		}
		return nil
	}, nil
}

type automaticHTTPUpstream struct {
	server      *httptest.Server
	current     atomic.Pointer[automaticHTTPGeneration]
	notify      func(context.Context)
	lostID      string
	redirectURL string
}

func newAutomaticHTTPUpstream(t *testing.T, lostID string, notify func(context.Context), redirectURL ...string) *automaticHTTPUpstream {
	t.Helper()
	u := &automaticHTTPUpstream{lostID: lostID, notify: notify}
	if len(redirectURL) > 0 {
		u.redirectURL = redirectURL[0]
	}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		generation := u.current.Load()
		if generation == nil {
			t.Error("unassigned loopback listener received a request")
			http.Error(w, "unassigned test listener", http.StatusBadGateway)
			return
		}
		raw, err := io.ReadAll(r.Body)
		var body toolBody
		if err != nil || json.Unmarshal(raw, &body) != nil {
			t.Error("upstream did not receive a JSON-RPC request")
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		if body.Method == "tools/call" {
			generation.calls.Add(1)
		} else if body.Method == "notifications/cancelled" {
			generation.notifications.Add(1)
		} else {
			t.Errorf("unexpected forwarded method %q", body.Method)
		}
		if r.Method != daemon.LSPProjectProxyMethod ||
			r.URL.Path != daemon.LSPProjectProxyPathPrefix+"go/"+generation.selector ||
			r.Header.Get("Mcp-Session-Id") != "" || r.Header.Get(projectcontext.Header) != "" {
			t.Error("request reached the wrong scoped upstream or leaked Route headers")
			http.Error(w, "incorrect fixture target", http.StatusBadRequest)
			return
		}
		ref := r.Header.Get(api.ProjectOperationHeader)
		if body.Method == "tools/call" && generation.opened.Load() {
			stored, _ := generation.grants.LoadAndDelete(ref)
			want, ok := stored.(api.ProjectOperationBinding)
			actual, err := api.NewProjectOperationBinding(r.Method, r.URL.EscapedPath(), raw)
			if err != nil || !ok || actual != want || len(r.Header.Values(api.ProjectOperationHeader)) != 1 ||
				r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "" ||
				r.Header.Get("Mcp-Protocol-Version") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" ||
				r.Header.Get("Idempotency-Key") != "" || r.Header.Get("User-Agent") == "public-client-fixture" {
				t.Error("automatic upstream lacked the exact one-time request grant or inherited client headers")
				http.Error(w, "incorrect bound request", http.StatusBadRequest)
				return
			}
			w.Header().Set(api.ProjectOperationHeader, ref)
		} else if ref != "" {
			t.Error("automatic operation grant reached an unbound upstream request")
		}
		if body.Method == "notifications/cancelled" {
			if u.notify != nil {
				u.notify(r.Context())
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		name, _ := lsp_routing.ToolCallParams(body.Params)
		if name != "go_workspace" {
			t.Error("incorrect forwarded tool")
		}
		if u.lostID != "" && string(body.ID) == u.lostID {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error("fixture could not close the acknowledged upstream request")
				return
			}
			_ = connection.Close()
			return
		}
		if u.redirectURL != "" {
			http.Redirect(w, r, u.redirectURL, http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  string          `json:"result"`
		}{JSONRPC: "2.0", ID: body.ID, Result: generation.label}); err != nil {
			t.Error("fixture could not write the upstream response")
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

type automaticHTTPOpen struct {
	selector string
	expected string
}

type automaticHTTPFixture struct {
	base            projectLSPFixture
	resolver        *automaticHTTPResolver
	routes          *WorkspaceRoutes
	public          *httptest.Server
	client          *http.Client
	mu              sync.Mutex
	targets         map[string]*automaticHTTPGeneration
	opens           []automaticHTTPOpen
	legacyDemand    atomic.Int32
	legacyEnroll    atomic.Int32
	revokeAfterOpen atomic.Bool
}

func newAutomaticHTTPFixture(t *testing.T) *automaticHTTPFixture {
	t.Helper()
	base := newProjectLSPFixture(t, true)
	f := &automaticHTTPFixture{
		base: base,
		resolver: &automaticHTTPResolver{
			rows: [2]api.WorkspaceEntry{base.alpha, base.beta}, normalizer: base.deps.ProjectResolver,
		},
		targets: make(map[string]*automaticHTTPGeneration),
	}
	base.deps.ProjectContextResolver = f.resolver
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	base.deps.HTTPClient = &http.Client{Transport: transport, Timeout: automaticHTTPWait}
	base.deps.UpstreamTimeout = automaticHTTPWait
	routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
	f.routes = routes
	routes.SetLSPRouterDeps(base.deps)
	routes.SetLSPProjectDemand(func(context.Context, api.WorkspaceEntry, bool) (func(context.Context) error, error) {
		f.legacyDemand.Add(1)
		return nil, errors.New("automatic fixture reached ordinary demand")
	})
	routes.SetLSPProjectEnrollment(func(context.Context, api.ProjectDemandEnrollment) (func(context.Context) error, error) {
		f.legacyEnroll.Add(1)
		return nil, errors.New("automatic fixture reached ordinary enrollment")
	})
	routes.SetLSPAutomaticProject(func(ctx context.Context, req api.ProjectDemandEnrollment, expected string) (lsp_routing.AutomaticProjectTarget, func(context.Context) error, error) {
		_, selector, err := f.resolver.ResolveProjectDirectory(ctx, req.Directory)
		if err != nil || selector != req.Selector || req.Language != "go" {
			t.Error("automatic owner received an unexpected project identity")
			return lsp_routing.AutomaticProjectTarget{}, nil, errors.New("incorrect fixture enrollment")
		}
		f.mu.Lock()
		f.opens = append(f.opens, automaticHTTPOpen{selector: req.Selector, expected: expected})
		generation := f.targets[req.Selector]
		f.mu.Unlock()
		if generation == nil {
			return lsp_routing.AutomaticProjectTarget{}, nil, errors.New("fixture has no confirmed generation")
		}
		if f.revokeAfterOpen.Load() {
			f.resolver.revokeA.Store(true)
		}
		return generation.open()
	})
	t.Cleanup(routes.CloseLSPProjectDemand)
	f.public = httptest.NewServer(workspaceTestMux(routes))
	t.Cleanup(f.public.Close)
	f.client = f.public.Client()
	f.client.Timeout = 2 * automaticHTTPWait
	return f
}

func (f *automaticHTTPFixture) assign(t *testing.T, upstream *automaticHTTPUpstream, row api.WorkspaceEntry, registration, label string, configure ...func(*automaticHTTPGeneration)) *automaticHTTPGeneration {
	t.Helper()
	_, rawPort, err := net.SplitHostPort(upstream.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
	}
	gen := &automaticHTTPGeneration{label: label, selector: row.ProjectSelector, registration: registration,
		port: port, released: make(chan struct{})}
	for _, configureGeneration := range configure {
		configureGeneration(gen)
	}
	upstream.current.Store(gen)
	f.mu.Lock()
	f.targets[row.ProjectSelector] = gen
	f.mu.Unlock()
	return gen
}

func (f *automaticHTTPFixture) checkOpens(t *testing.T, want ...automaticHTTPOpen) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.opens) != len(want) {
		t.Fatalf("automatic acquisitions = %d, want %d", len(f.opens), len(want))
	}
	for i, got := range f.opens {
		if got != want[i] {
			t.Errorf("acquisition %d lost its project or expected registration identity", i+1)
		}
	}
	if f.legacyDemand.Load() != 0 || f.legacyEnroll.Load() != 0 {
		t.Error("automatic session used ordinary demand or enrollment")
	}
}

type automaticHTTPReply struct {
	status    int
	session   string
	body      []byte
	operation string
}

func (f *automaticHTTPFixture) request(t *testing.T, method, directory, session string, body []byte, headers ...http.Header) automaticHTTPReply {
	t.Helper()
	req, err := http.NewRequest(method, f.public.URL+"/lsp/go/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if directory != "" {
		encoded, err := projectcontext.Encode(directory)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(projectcontext.Header, encoded)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, header := range headers {
		for key, values := range header {
			req.Header[key] = values
		}
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return automaticHTTPReply{resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), data, resp.Header.Get(api.ProjectOperationHeader)}
}

func (f *automaticHTTPFixture) initialize(t *testing.T, directory string) string {
	t.Helper()
	got := f.request(t, http.MethodPost, directory, "", rpcBody("initialize", "1", ""))
	if got.status != http.StatusOK || !lsp_routing.IsProjectSessionID(got.session) {
		t.Fatalf("located initialize returned HTTP %d and did not create a scoped session", got.status)
	}
	return got.session
}

func (f *automaticHTTPFixture) call(t *testing.T, session, id string) automaticHTTPReply {
	t.Helper()
	return f.request(t, http.MethodPost, "", session,
		rpcBody("tools/call", id, `{"name":"go_workspace","arguments":{}}`))
}

func checkAutomaticHTTPResult(t *testing.T, got automaticHTTPReply, id, want string) {
	t.Helper()
	var body struct {
		ID     json.RawMessage `json:"id"`
		Result string          `json:"result"`
	}
	if got.status != http.StatusOK || json.Unmarshal(got.body, &body) != nil ||
		string(body.ID) != id || body.Result != want || got.session != "" || got.operation != "" {
		t.Fatalf("call %s did not reach its exact scoped generation; HTTP %d", id, got.status)
	}
}

func checkAutomaticHTTPRejected(t *testing.T, got automaticHTTPReply) {
	t.Helper()
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if got.status < 400 && (json.Unmarshal(got.body, &body) != nil || len(body.Error) == 0) {
		t.Fatalf("unsafe call was not rejected; HTTP %d", got.status)
	}
}

func awaitAutomaticHTTP(t *testing.T, done <-chan struct{}, phase string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(automaticHTTPWait):
		t.Fatalf("timed out waiting for %s", phase)
	}
}

func TestLSPProjectAutomaticHTTPReopensOriginalSessionOnMovedPort(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	oldUpstream := newAutomaticHTTPUpstream(t, "", nil)
	newUpstream := newAutomaticHTTPUpstream(t, "7", nil)
	alpha, beta := f.base.alpha, f.base.beta
	const aRegistration = "automatic-registration-a"
	oldA := f.assign(t, oldUpstream, alpha, aRegistration, "a-before-idle")
	sessionA := f.initialize(t, alpha.WorkspacePath)
	sessionB := f.initialize(t, beta.WorkspacePath)
	if sessionA == sessionB {
		t.Fatal("two located projects received the same Route session")
	}
	for _, session := range []string{sessionA, sessionB} {
		listed := f.request(t, http.MethodPost, "", session, rpcBody("tools/list", "2", ""))
		if listed.status != http.StatusOK || !strings.Contains(string(listed.body), `"go_workspace"`) {
			t.Fatal("cold tools/list did not advertise the workspace tool")
		}
		for _, body := range [][]byte{[]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), automaticHTTPNotification} {
			if got := f.request(t, http.MethodPost, "", session, body); got.status != http.StatusAccepted {
				t.Fatalf("cold notification returned HTTP %d", got.status)
			}
		}
	}
	validCall := rpcBody("tools/call", "3", `{"name":"go_workspace","arguments":{}}`)
	checkAutomaticHTTPRejected(t, f.request(t, http.MethodPost, beta.WorkspacePath, sessionA, validCall))
	checkAutomaticHTTPRejected(t, f.request(t, http.MethodPost, alpha.WorkspacePath, sessionA+"-unknown", validCall))
	checkAutomaticHTTPRejected(t, f.request(t, http.MethodPost, "", sessionA,
		rpcBody("tools/call", "4", `{"name":"go_file_context","arguments":{"file":"../beta/main.go"}}`)))
	f.checkOpens(t)
	if oldA.calls.Load() != 0 || oldA.notifications.Load() != 0 {
		t.Fatal("cold discovery or invalid input reached the upstream listener")
	}
	checkAutomaticHTTPResult(t, f.call(t, sessionA, "3"), "3", "a-before-idle")
	if oldA.joins.Load() != 1 || oldA.operationsReleased.Load() != 1 || oldA.calls.Load() != 1 {
		t.Fatal("first call did not hold and forward exactly one operation")
	}
	if got := f.base.sessions.ReleaseIdleProjectConsumers(time.Now().Add(time.Hour), time.Minute); got != 1 ||
		oldA.consumersReleased.Load() != 1 {
		t.Fatal("ordinary idle sweep did not release exactly the first A consumer")
	}
	oldA.stale.Store(true)
	// The same old listener and port now answer for the other registered project.
	b := f.assign(t, oldUpstream, beta, "automatic-registration-b", "b-on-old-a-port")
	newA := f.assign(t, newUpstream, alpha, aRegistration, "a-after-idle")
	if b.port != oldA.port || newA.port == oldA.port {
		t.Fatal("fixture did not reuse the old port for B while moving A")
	}
	if got := f.request(t, http.MethodPost, "", sessionA, automaticHTTPNotification); got.status != http.StatusAccepted {
		t.Fatalf("idle notification returned HTTP %d", got.status)
	}
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector})
	checkAutomaticHTTPResult(t, f.call(t, sessionB, "5"), "5", "b-on-old-a-port")
	checkAutomaticHTTPResult(t, f.call(t, sessionA, "6"), "6", "a-after-idle")
	if got := f.call(t, sessionA, "7"); got.status != http.StatusBadGateway {
		t.Fatalf("lost upstream response returned HTTP %d", got.status)
	}
	if newA.calls.Load() != 2 || newA.joins.Load() != 2 || newA.operationsReleased.Load() != 2 {
		t.Fatal("lost upstream response retried or failed to release its operation")
	}
	// A pinned automatic session must not switch to an ordinary port on stale join.
	ordinary := alpha
	ordinary.LSPRegistrationID, ordinary.Port = aRegistration, b.port
	f.resolver.ordinaryA.Store(&ordinary)
	newA.stale.Store(true)
	checkAutomaticHTTPRejected(t, f.call(t, sessionA, "8"))
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector},
		automaticHTTPOpen{selector: beta.ProjectSelector}, automaticHTTPOpen{selector: alpha.ProjectSelector, expected: aRegistration})
	if newA.joins.Load() != 3 || newA.calls.Load() != 2 || b.calls.Load() != 1 || b.notifications.Load() != 0 ||
		oldA.calls.Load() != 1 || oldA.notifications.Load() != 0 {
		t.Fatal("stale join or idle notification reached an upstream or crossed project boundaries")
	}
}

func TestLSPProjectAutomaticHTTPRejectsReplacedRegistration(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	upstream := newAutomaticHTTPUpstream(t, "", nil)
	alpha := f.base.alpha
	old := f.assign(t, upstream, alpha, "registration-before-idle", "old")
	session := f.initialize(t, alpha.WorkspacePath)
	checkAutomaticHTTPResult(t, f.call(t, session, "2"), "2", "old")
	if got := f.base.sessions.ReleaseIdleProjectConsumers(time.Now().Add(time.Hour), time.Minute); got != 1 {
		t.Fatal("fixture did not release the first consumer")
	}
	replacement := f.assign(t, upstream, alpha, "registration-after-idle", "new")
	checkAutomaticHTTPRejected(t, f.call(t, session, "3"))
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector},
		automaticHTTPOpen{selector: alpha.ProjectSelector, expected: old.registration})
	if replacement.joins.Load() != 0 || replacement.calls.Load() != 0 || replacement.consumersReleased.Load() != 1 {
		t.Fatal("replacement registration forwarded or left its rejected consumer held")
	}
}

func TestLSPProjectAutomaticHTTPRechecksTrustAfterOpen(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	upstream := newAutomaticHTTPUpstream(t, "", nil)
	alpha := f.base.alpha
	generation := f.assign(t, upstream, alpha, "initial-registration", "a")
	session := f.initialize(t, alpha.WorkspacePath)
	f.revokeAfterOpen.Store(true)
	checkAutomaticHTTPRejected(t, f.call(t, session, "2"))
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector})
	if generation.calls.Load() != 0 || generation.consumersReleased.Load() != 1 {
		t.Fatal("request forwarded or kept its consumer after workspace trust was revoked")
	}
}

func TestLSPProjectAutomaticHTTPRejectsUnboundToolCall(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	alpha := f.base.alpha
	gen := f.assign(t, newAutomaticHTTPUpstream(t, "", nil), alpha, "old-registration", "old", func(g *automaticHTTPGeneration) {
		g.unboundOnly = true
	})
	session := f.initialize(t, alpha.WorkspacePath)
	checkAutomaticHTTPRejected(t, f.call(t, session, "2"))
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector})
	if gen.joins.Load() != 0 || gen.calls.Load() != 0 || gen.consumersReleased.Load() != 1 {
		t.Fatal("old target authorized a tool call or retained its rejected consumer")
	}
}

func TestLSPProjectAutomaticHTTPRejectsChangedNormalizationAfterBoundJoin(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	alpha := f.base.alpha
	gen := f.assign(t, newAutomaticHTTPUpstream(t, "", nil), alpha, "initial-registration", "a", func(g *automaticHTTPGeneration) {
		g.afterBoundJoin = func() { f.resolver.changeBody.Store(true) }
	})
	session := f.initialize(t, alpha.WorkspacePath)
	checkAutomaticHTTPRejected(t, f.call(t, session, "2"))
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector})
	if gen.boundJoins.Load() != 1 || gen.joins.Load() != 1 || gen.operationsReleased.Load() != 1 || gen.calls.Load() != 0 {
		t.Fatal("changed request forwarded or failed to release its one bound operation")
	}
}

func TestLSPProjectAutomaticHTTPBoundCallDoesNotFollowRedirectOrReuseHeaders(t *testing.T) {
	var redirects atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirects.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(trap.Close)
	f := newAutomaticHTTPFixture(t)
	alpha := f.base.alpha
	gen := f.assign(t, newAutomaticHTTPUpstream(t, "", nil, trap.URL), alpha, "initial-registration", "a")
	session := f.initialize(t, alpha.WorkspacePath)
	request := rpcBody("tools/call", "2", `{"name":"go_workspace","arguments":{}}`)
	got := f.request(t, http.MethodPost, "", session, request, http.Header{
		api.ProjectOperationHeader: {"public-client-reference"},
		"Content-Type":             {"application/json; charset=utf-8"},
		"Accept":                   {"text/plain"},
		"Mcp-Protocol-Version":     {"public-client-version"},
		"Authorization":            {"public-client-fixture"},
		"Cookie":                   {"public-client-fixture=1"},
		"Idempotency-Key":          {"public-client-fixture"},
		"User-Agent":               {"public-client-fixture"},
	})
	if got.status != http.StatusBadGateway || got.operation != "" || redirects.Load() != 0 {
		t.Fatalf("redirected bound call returned HTTP %d or left its original request", got.status)
	}
	if gen.boundJoins.Load() != 1 || gen.joins.Load() != 1 || gen.calls.Load() != 1 || gen.operationsReleased.Load() != 1 {
		t.Fatal("bound call did not submit and release exactly one operation")
	}
}

func TestLSPProjectAutomaticHTTPKeepsLocatedOrdinaryAdmission(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	alpha := f.base.alpha
	first := f.assign(t, newAutomaticHTTPUpstream(t, "", nil), alpha, "ordinary-registration", "ordinary")
	ordinary := alpha
	ordinary.LSPRegistrationID, ordinary.Port = first.registration, first.port
	f.resolver.ordinaryA.Store(&ordinary)
	var consumers, operations, consumerReleases, operationReleases atomic.Int32
	f.routes.SetLSPProjectDemand(func(_ context.Context, row api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
		if row.LSPRegistrationID != ordinary.LSPRegistrationID || row.Port != ordinary.Port || row.ProjectSelector != ordinary.ProjectSelector {
			t.Error("ordinary demand attempted to switch its registration or port")
			return nil, errors.New("unexpected ordinary target")
		}
		if consumer {
			consumers.Add(1)
			return func(context.Context) error {
				consumerReleases.Add(1)
				return nil
			}, nil
		}
		operations.Add(1)
		return func(context.Context) error {
			operationReleases.Add(1)
			return nil
		}, nil
	})
	session := f.initialize(t, alpha.WorkspacePath)
	checkAutomaticHTTPResult(t, f.call(t, session, "2"), "2", "ordinary")
	if consumers.Load() != 1 || operations.Load() != 1 || consumerReleases.Load() != 0 || operationReleases.Load() != 1 {
		t.Fatal("located ordinary call did not retain one fixed consumer and release its operation")
	}

	f.resolver.ordinaryA.Store(nil)
	if got := f.request(t, http.MethodPost, "", session, automaticHTTPNotification); got.status != http.StatusServiceUnavailable {
		t.Errorf("ordinary notification after registration loss returned HTTP %d, want 503", got.status)
	}
	f.resolver.ordinaryA.Store(&ordinary)
	f.resolver.revokeA.Store(true)
	if got := f.request(t, http.MethodPost, "", session, automaticHTTPNotification); got.status != http.StatusServiceUnavailable {
		t.Errorf("ordinary notification after trust loss returned HTTP %d, want 503", got.status)
	}
	f.resolver.revokeA.Store(false)

	moved := f.assign(t, newAutomaticHTTPUpstream(t, "", nil), alpha, ordinary.LSPRegistrationID, "moved")
	if moved.port == ordinary.Port {
		t.Fatal("fixture did not allocate a distinct ordinary port")
	}
	changed := ordinary
	changed.Port = moved.port
	f.resolver.ordinaryA.Store(&changed)
	if got := f.call(t, session, "3"); got.status != http.StatusServiceUnavailable {
		t.Errorf("ordinary port change returned HTTP %d, want 503", got.status)
	}
	f.checkOpens(t)
	if first.calls.Load() != 1 || first.notifications.Load() != 0 || moved.calls.Load() != 0 || moved.notifications.Load() != 0 ||
		consumers.Load() != 1 || operations.Load() != 1 || consumerReleases.Load() != 1 || operationReleases.Load() != 1 {
		t.Fatal("ordinary rejections forwarded, acquired a new hold, or retained the invalidated consumer")
	}
}

func TestLSPProjectAutomaticHTTPDeleteWaitsForDetachedNotification(t *testing.T) {
	f := newAutomaticHTTPFixture(t)
	entered := make(chan struct{})
	finish := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(finish) })
	markEntered := sync.OnceFunc(func() { close(entered) })
	upstream := newAutomaticHTTPUpstream(t, "", func(ctx context.Context) {
		markEntered()
		select {
		case <-finish:
		case <-ctx.Done():
			t.Error("detached notification was cancelled before releasing its response")
		}
	})
	t.Cleanup(unblock)
	alpha := f.base.alpha
	generation := f.assign(t, upstream, alpha, "registration-with-notification", "a")
	session := f.initialize(t, alpha.WorkspacePath)
	checkAutomaticHTTPResult(t, f.call(t, session, "2"), "2", "a")
	checkOperations := func(phase string, joins, releases int32) {
		t.Helper()
		if gotJoins, gotReleases := generation.joins.Load(), generation.operationsReleased.Load(); gotJoins != joins || gotReleases != releases {
			t.Errorf("%s: operation joins=%d releases=%d, want %d/%d", phase, gotJoins, gotReleases, joins, releases)
		}
	}
	checkOperations("before notification", 1, 1)
	if got := f.request(t, http.MethodPost, "", session, automaticHTTPNotification); got.status != http.StatusAccepted {
		t.Fatalf("notification returned HTTP %d", got.status)
	}
	awaitAutomaticHTTP(t, entered, "the detached upstream notification")
	checkOperations("notification blocked at upstream", 2, 1)
	if got := f.request(t, http.MethodDelete, "", session, nil); got.status != http.StatusNoContent {
		t.Fatalf("deletion returned HTTP %d", got.status)
	}
	if generation.consumersReleased.Load() != 0 {
		t.Fatal("DELETE released the consumer while the detached notification was still forwarding")
	}
	checkOperations("after DELETE with the notification still blocked", 2, 1)
	checkAutomaticHTTPRejected(t, f.call(t, session, "4"))
	unblock()
	awaitAutomaticHTTP(t, generation.released, "consumer release after the notification")
	checkOperations("after notification settlement", 2, 2)
	f.checkOpens(t, automaticHTTPOpen{selector: alpha.ProjectSelector})
	if generation.consumersReleased.Load() != 1 || generation.calls.Load() != 1 || generation.notifications.Load() != 1 {
		t.Fatal("notification settlement repeated a forward, tool call, or consumer release")
	}
}
