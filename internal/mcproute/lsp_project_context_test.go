package mcproute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/projectcontext"
)

type fixtureLSPProjectContext struct {
	row                api.WorkspaceEntry
	directory          string
	trusted            bool
	registered         bool
	currentSelector    string
	registrationChecks int
}

func (f *fixtureLSPProjectContext) ResolveProjectDirectory(_ context.Context, directory string) (string, string, error) {
	if !f.trusted || directory != f.directory {
		return "", "", errors.New("untrusted directory " + directory)
	}
	return f.row.WorkspacePath, f.currentSelector, nil
}

func (f *fixtureLSPProjectContext) ResolveProjectDemand(_ context.Context, selector, language string) (*api.WorkspaceEntry, error) {
	f.registrationChecks++
	if !f.registered || selector != f.row.ProjectSelector || language != f.row.Language {
		return nil, errors.New("unregistered project " + f.directory)
	}
	return &f.row, nil
}

func (*fixtureLSPProjectContext) PrepareProjectEnrollment(context.Context, string, string, string, []byte) (string, error) {
	return "", errors.New("first-use enrollment is not configured in this fixture")
}

func TestLSPProjectContextRequiresExactSessionAndLiveDemand(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	locator, err := projectcontext.Encode(f.alpha.WorkspacePath)
	if err != nil {
		t.Fatal(err)
	}
	otherLocator, err := projectcontext.Encode(f.beta.WorkspacePath)
	if err != nil {
		t.Fatal(err)
	}
	contextFixture := &fixtureLSPProjectContext{
		row: f.alpha, directory: f.alpha.WorkspacePath, trusted: true, currentSelector: f.selector,
	}
	contextFixture.row.LSPRegistrationID = "located-generation"
	f.deps.ProjectContextResolver = contextFixture
	var forwards, consumers, operations, releasedConsumers, releasedOperations int
	f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(r *http.Request) (*http.Response, error) {
		forwards++
		if r.Method != daemon.LSPProjectProxyMethod || r.URL.Port() != "41001" ||
			r.URL.Path != daemon.LSPProjectProxyPathPrefix+"go/"+f.selector ||
			len(r.Header.Values(projectcontext.Header)) != 0 || r.Header.Get("Mcp-Session-Id") != "" {
			t.Error("located request did not forward through the exact scoped proxy without ingress headers")
		}
		if consumers != 2 || operations != 1 || releasedConsumers+releasedOperations != 0 {
			t.Error("located request forwarded without its current project holds")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":3,"result":{}}`))}, nil
	})}
	routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
	routes.SetLSPRouterDeps(f.deps)
	enrolled := false
	routes.SetLSPProjectDemand(func(_ context.Context, row api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
		if row.ProjectSelector != f.selector || row.LSPRegistrationID != contextFixture.row.LSPRegistrationID {
			t.Error("demand did not receive the current located registration")
		}
		if consumer {
			consumers++
			if !enrolled {
				return nil, nil
			}
			return func(context.Context) error { releasedConsumers++; return nil }, nil
		}
		operations++
		return func(context.Context) error { releasedOperations++; return nil }, nil
	})
	t.Cleanup(routes.CloseLSPProjectDemand)
	handler := workspaceTestMux(routes)
	request := func(method, path string, body []byte, sessions, locators []string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		for _, id := range sessions {
			r.Header.Add("Mcp-Session-Id", id)
		}
		for _, value := range locators {
			r.Header.Add(projectcontext.Header, value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const bare = "/lsp/go/mcp"
	explicit := bare + "/project/" + f.selector
	initialize := rpcBody("initialize", "1", "")
	call := rpcBody("tools/call", "3", `{"name":"go_workspace","arguments":{}}`)
	requireStatus := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("HTTP status = %d, want %d", w.Code, want)
		}
		if strings.Contains(w.Body.String(), locator) || strings.Contains(w.Body.String(), f.alpha.WorkspacePath) {
			t.Fatal("response disclosed the project locator")
		}
		var reply daemon.JSONRPCResponse
		if json.Unmarshal(w.Body.Bytes(), &reply) == nil && reply.Error != nil &&
			strings.Contains(reply.Error.Message, f.alpha.WorkspacePath) {
			t.Fatal("RPC error disclosed the project directory")
		}
	}
	requireStatus(request(http.MethodPost, bare, initialize, nil, []string{"malformed"}), http.StatusBadRequest)
	requireStatus(request(http.MethodPost, bare, initialize, nil, []string{locator, locator}), http.StatusBadRequest)
	requireStatus(request(http.MethodPost, bare, call, nil, []string{locator}), http.StatusNotFound)
	requireStatus(request(http.MethodPost, explicit, initialize, nil, []string{locator}), http.StatusBadRequest)

	opened := request(http.MethodPost, bare, initialize, nil, []string{locator})
	requireStatus(opened, http.StatusOK)
	sessionID := opened.Header().Get("Mcp-Session-Id")
	if !lsp_routing.IsProjectSessionID(sessionID) {
		t.Fatal("initialize did not return a project session")
	}
	session := []string{sessionID}
	requireStatus(request(http.MethodPost, bare, call, []string{sessionID, sessionID}, nil), http.StatusNotFound)
	requireStatus(request(http.MethodPost, bare, call, session, []string{otherLocator}), http.StatusBadRequest)
	requireStatus(request(http.MethodPost, explicit, call, session, nil), http.StatusNotFound)
	requireStatus(request(http.MethodPost, "/lsp/python/mcp", call, session, nil), http.StatusNotFound)
	requireStatus(request(http.MethodPost, bare, rpcBody("tools/list", "2", ""), session, nil), http.StatusOK)
	if contextFixture.registrationChecks != 0 || consumers+operations+forwards != 0 {
		t.Fatal("synthetic discovery looked up or acquired a project registration")
	}

	refused := request(http.MethodPost, bare, call, session, nil)
	requireStatus(refused, http.StatusServiceUnavailable)
	if !strings.Contains(refused.Body.String(), "Register this project language") {
		t.Fatal("absent enrollment did not return actionable guidance")
	}
	contextFixture.registered = true
	requireStatus(request(http.MethodPost, bare, call, session, []string{locator}), http.StatusServiceUnavailable)
	if consumers != 1 || operations+forwards != 0 {
		t.Fatal("located session fell back to forwarding to a direct proxy")
	}
	enrolled = true
	contextFixture.currentSelector = f.other
	requireStatus(request(http.MethodPost, bare, call, session, nil), http.StatusServiceUnavailable)
	if consumers != 1 || operations+forwards != 0 {
		t.Fatal("changed directory identity acquired demand")
	}
	contextFixture.currentSelector = f.selector
	requireStatus(request(http.MethodPost, bare, call, session, nil), http.StatusOK)
	if forwards != 1 || releasedOperations != 1 || releasedConsumers != 0 {
		t.Fatal("selected tool did not keep only the session hold")
	}
	contextFixture.trusted = false
	requireStatus(request(http.MethodPost, bare, call, session, nil), http.StatusServiceUnavailable)
	requireStatus(request(http.MethodDelete, explicit, nil, session, nil), http.StatusNotFound)
	requireStatus(request(http.MethodDelete, bare, nil, session, nil), http.StatusNoContent)
	requireStatus(request(http.MethodPost, bare, call, session, nil), http.StatusNotFound)
	if consumers != 2 || operations != 1 || forwards != 1 || releasedConsumers != 1 {
		t.Fatal("revoked trust or stale session reached the proxy or escaped cleanup")
	}
}
