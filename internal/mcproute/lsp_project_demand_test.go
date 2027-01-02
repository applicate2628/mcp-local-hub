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
	"testing/synctest"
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

func TestLSPProjectDemandIdleReleaseKeepsSessionReusable(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		const idle = time.Minute
		var consumers, consumerReleases, operations, operationReleases, forwards atomic.Int32
		reader, writer := io.Pipe()
		defer writer.Close()
		f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(*http.Request) (*http.Response, error) {
			var body io.ReadCloser = io.NopCloser(strings.NewReader(`{"result":{}}`))
			if forwards.Add(1) == 2 {
				body = reader
			}
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})}
		routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
		routes.SetLSPRouterDeps(f.deps)
		routes.SetLSPProjectDemand(func(_ context.Context, _ api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
			if consumer {
				consumers.Add(1)
				return func(context.Context) error { consumerReleases.Add(1); return nil }, nil
			}
			operations.Add(1)
			return func(context.Context) error { operationReleases.Add(1); return nil }, nil
		})
		defer routes.CloseLSPProjectDemand()
		h := workspaceTestMux(routes)
		path := "/lsp/go/mcp/project/" + f.selector
		session := initializeScopedLSP(t, h, path)
		call := rpcBody("tools/call", "3", lspToolCallParamsJSON(t, "go_diagnostics", map[string]any{}))
		if got := scopedLSPRequest(h, http.MethodPost, path, call, session); got.Code != http.StatusOK {
			t.Fatalf("first tool call returned HTTP %d", got.Code)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- scopedLSPRequest(h, http.MethodPost, path, call, session) }()
		synctest.Wait()
		if forwards.Load() != 2 || operationReleases.Load() != 1 {
			t.Fatal("second tool call is not held in its forwarded response")
		}
		time.Sleep(2 * idle)
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 0 || consumerReleases.Load() != 0 {
			t.Fatal("idle sweep released a consumer during an in-flight tool response")
		}
		_ = writer.Close()
		if got := <-done; got.Code != http.StatusOK || operationReleases.Load() != 2 {
			t.Fatal("forwarded tool response did not finish and release its operation")
		}
		time.Sleep(idle / 2)
		for _, body := range [][]byte{
			rpcBody("tools/list", "4", ""),
			[]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
		} {
			if got := scopedLSPRequest(h, http.MethodPost, path, body, session); got.Code != http.StatusOK && got.Code != http.StatusAccepted {
				t.Fatalf("project discovery or heartbeat returned HTTP %d", got.Code)
			}
		}
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 0 {
			t.Fatal("idle window did not begin when the in-flight tool finished")
		}
		time.Sleep(idle / 2)
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 1 || consumerReleases.Load() != 1 {
			t.Fatal("discovery or heartbeat kept the idle consumer")
		}
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 0 || consumerReleases.Load() != 1 {
			t.Fatal("repeated sweep released the same consumer again")
		}
		for range 2 {
			if got := scopedLSPRequest(h, http.MethodPost, path, call, session); got.Code != http.StatusOK {
				t.Fatalf("tool call on the existing session returned HTTP %d", got.Code)
			}
		}
		if consumers.Load() != 2 || operations.Load() != 4 || operationReleases.Load() != 4 || forwards.Load() != 4 {
			t.Fatal("tool calls on the existing session did not share the new consumer")
		}
	})
}

func TestLSPProjectDemandIdleReleaseWaitsForDetachedNotification(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		const idle = time.Minute
		const notification = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`
		var consumers, releases, notifications atomic.Int32
		reader, writer := io.Pipe()
		defer writer.Close()
		f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if strings.Contains(string(body), `"method":"notifications/cancelled"`) && notifications.Add(1) == 1 {
				return &http.Response{StatusCode: http.StatusOK, Body: reader}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"result":{}}`))}, nil
		})}
		routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
		routes.SetLSPRouterDeps(f.deps)
		routes.SetLSPProjectDemand(func(_ context.Context, _ api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
			if !consumer {
				return func(context.Context) error { return nil }, nil
			}
			consumers.Add(1)
			return func(context.Context) error { releases.Add(1); return nil }, nil
		})
		defer routes.CloseLSPProjectDemand()
		h := workspaceTestMux(routes)
		path := "/lsp/go/mcp/project/" + f.selector
		session := initializeScopedLSP(t, h, path)
		call := rpcBody("tools/call", "3", lspToolCallParamsJSON(t, "go_diagnostics", map[string]any{}))
		if got := scopedLSPRequest(h, http.MethodPost, path, call, session); got.Code != http.StatusOK {
			t.Fatalf("tool call returned HTTP %d", got.Code)
		}
		sendNotification := func() {
			t.Helper()
			if got := scopedLSPRequest(h, http.MethodPost, path, []byte(notification), session); got.Code != http.StatusAccepted {
				t.Fatalf("notification returned HTTP %d", got.Code)
			}
			synctest.Wait()
		}
		time.Sleep(idle / 2)
		sendNotification()
		if notifications.Load() != 1 {
			t.Fatal("live project did not forward its detached notification")
		}
		time.Sleep(idle / 2)
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 0 || releases.Load() != 0 {
			t.Fatal("idle sweep released the consumer before its detached notification finished")
		}
		sendNotification()
		if notifications.Load() != 1 {
			t.Fatal("notification was admitted after the idle sweep fenced the consumer")
		}
		_ = writer.Close()
		synctest.Wait()
		if n := f.sessions.ReleaseIdleProjectConsumers(time.Now(), idle); n != 1 || releases.Load() != 1 {
			t.Fatal("the detached notification extended the project's idle window")
		}
		sendNotification()
		if notifications.Load() != 1 || consumers.Load() != 1 {
			t.Fatal("an idle project notification forwarded or acquired demand")
		}
	})
}
