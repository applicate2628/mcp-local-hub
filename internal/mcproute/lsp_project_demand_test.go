package mcproute

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

func TestLSPProjectDemandSessionAndOperationLifetimes(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	var consumers, consumerReleases, operations, operationReleases, forwards atomic.Int32
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	firstDelivered := make(chan struct{})
	f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Port() != "41001" {
			t.Errorf("unexpected forwarded project port %s", r.URL.Port())
		}
		body := io.NopCloser(strings.NewReader(`{"result":{}}`))
		if forwards.Add(1) == 1 {
			body = reader
			close(firstDelivered)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	})}
	routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
	routes.SetLSPRouterDeps(f.deps)
	routes.SetLSPProjectDemand(func(_ context.Context, ws api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
		if ws.ProjectSelector != f.selector || ws.Port != f.alpha.Port {
			t.Errorf("unexpected acquired project %s at port %d", ws.ProjectSelector, ws.Port)
		}
		if consumer {
			consumers.Add(1)
			return func(context.Context) error { consumerReleases.Add(1); return nil }, nil
		}
		operations.Add(1)
		return func(context.Context) error { operationReleases.Add(1); return nil }, nil
	})
	h := workspaceTestMux(routes)
	path := "/lsp/go/mcp/project/" + f.selector
	other := "/lsp/go/mcp/project/" + f.other
	a := initializeScopedLSP(t, h, path)
	b := initializeScopedLSP(t, h, path)
	unused := initializeScopedLSP(t, h, other)
	if w := scopedLSPRequest(h, http.MethodPost, other, rpcBody("tools/list", "2", ""), unused); w.Code != http.StatusOK {
		t.Fatalf("other tools/list = %d %s", w.Code, w.Body)
	}
	if consumers.Load() != 0 || operations.Load() != 0 || forwards.Load() != 0 {
		t.Fatal("initialize or list acquired demand or forwarded")
	}
	call := rpcBody("tools/call", "4", lspToolCallParamsJSON(t, "go_diagnostics", map[string]any{}))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- scopedLSPRequest(h, http.MethodPost, path, call, a) }()
	select {
	case <-firstDelivered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request failed to reach upstream")
	}
	for _, id := range []string{b, a} {
		if w := scopedLSPRequest(h, http.MethodPost, path, call, id); w.Code != http.StatusOK {
			t.Fatalf("overlapping call = %d %s", w.Code, w.Body)
		}
	}
	if consumers.Load() != 2 || operations.Load() != 3 || operationReleases.Load() != 2 || forwards.Load() != 3 {
		t.Fatalf("overlap: consumers=%d operations=%d releases=%d forwards=%d", consumers.Load(), operations.Load(), operationReleases.Load(), forwards.Load())
	}
	if w := scopedLSPRequest(h, http.MethodDelete, path, nil, a); w.Code != http.StatusNoContent || consumerReleases.Load() != 1 {
		t.Fatalf("DELETE = %d %s consumer releases=%d", w.Code, w.Body, consumerReleases.Load())
	}
	if expired := f.sessions.Cleanup(time.Now().Add(lsp_routing.DefaultSessionTTL)); expired != 2 || consumerReleases.Load() != 2 || operationReleases.Load() != 2 {
		t.Fatalf("expiry removed=%d, consumer releases=%d, operation releases=%d", expired, consumerReleases.Load(), operationReleases.Load())
	}
	_ = writer.Close()
	select {
	case w := <-done:
		if w.Code != http.StatusOK || operationReleases.Load() != 3 {
			t.Fatalf("body completion = %d, operation releases=%d", w.Code, operationReleases.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forward did not finish after closing the response body")
	}
	a = initializeScopedLSP(t, h, path)
	if w := scopedLSPRequest(h, http.MethodPost, path, call, a); w.Code != http.StatusOK {
		t.Fatalf("call before shutdown = %d %s", w.Code, w.Body)
	}
	routes.CloseLSPProjectDemand()
	routes.CloseLSPProjectDemand()
	if consumerReleases.Load() != 3 || operationReleases.Load() != 4 || forwards.Load() != 4 {
		t.Fatalf("shutdown consumer releases=%d operation releases=%d forwards=%d", consumerReleases.Load(), operationReleases.Load(), forwards.Load())
	}
}

func TestLSPProjectDemandLegacyFallbackIsNotCached(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	var consumers, operations, forwards int
	f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(*http.Request) (*http.Response, error) {
		forwards++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"result":{}}`))}, nil
	})}
	routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
	routes.SetLSPRouterDeps(f.deps)
	routes.SetLSPProjectDemand(func(_ context.Context, _ api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
		if !consumer {
			operations++
			return nil, errors.New("internal operation diagnostic")
		}
		consumers++
		if consumers == 1 {
			return nil, nil
		}
		return func(context.Context) error { return nil }, nil
	})
	t.Cleanup(routes.CloseLSPProjectDemand)
	h := workspaceTestMux(routes)
	path := "/lsp/go/mcp/project/" + f.selector
	id := initializeScopedLSP(t, h, path)
	call := rpcBody("tools/call", "3", lspToolCallParamsJSON(t, "go_diagnostics", map[string]any{}))
	if w := scopedLSPRequest(h, http.MethodPost, path, call, id); w.Code != http.StatusOK || forwards != 1 || operations != 0 {
		t.Fatalf("legacy call = %d %s; forwards=%d operations=%d", w.Code, w.Body, forwards, operations)
	}
	if w := scopedLSPRequest(h, http.MethodPost, path, call, id); w.Code != http.StatusServiceUnavailable || forwards != 1 || operations != 1 || strings.Contains(w.Body.String(), "diagnostic") {
		t.Fatalf("refused call = %d %s; forwards=%d operations=%d", w.Code, w.Body, forwards, operations)
	}
}
