package mcproute

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/projectcontext"
)

type fixtureLSPEnrollmentResolver struct {
	row        api.WorkspaceEntry
	registered atomic.Bool
	normalizer lspProjectResolver
}

func (f *fixtureLSPEnrollmentResolver) ResolveProjectDirectory(_ context.Context, directory string) (string, string, error) {
	if directory != f.row.WorkspacePath {
		return "", "", errors.New("fixture directory changed")
	}
	return directory, f.row.ProjectSelector, nil
}

func (f *fixtureLSPEnrollmentResolver) ResolveProjectDemand(_ context.Context, selector, language string) (*api.WorkspaceEntry, error) {
	if !f.registered.Load() || selector != f.row.ProjectSelector || language != f.row.Language {
		return nil, errors.New("fixture registration unavailable")
	}
	return &f.row, nil
}

func (f *fixtureLSPEnrollmentResolver) PrepareProjectEnrollment(ctx context.Context, directory, selector, language string, body []byte) (string, error) {
	root, current, err := f.ResolveProjectDirectory(ctx, directory)
	if err != nil || current != selector || language != f.row.Language || f.registered.Load() {
		return "", errors.New("fixture cannot prove first-use enrollment")
	}
	if _, err := f.normalizer.NormalizeProjectToolCall(body, &f.row); err != nil {
		return "", err
	}
	return root, nil
}

func TestLSPProjectEnrollmentRequiresValidFirstUseAndSharesProvisioning(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		resolver := &fixtureLSPEnrollmentResolver{row: f.alpha, normalizer: f.deps.ProjectResolver}
		resolver.row.LSPRegistrationID = "first-use-generation"
		f.deps.ProjectContextResolver = resolver
		var enrollments, provisioningReleases, consumers, operations, forwards atomic.Int32
		f.deps.HTTPClient = &http.Client{Transport: projectLSPRoundTrip(func(*http.Request) (*http.Response, error) {
			forwards.Add(1)
			if provisioningReleases.Load() != 1 {
				t.Error("forward reached transport before provisioning hold handoff")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"result":{}}`))}, nil
		})}
		routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
		routes.SetLSPRouterDeps(f.deps)
		routes.SetLSPProjectDemand(func(_ context.Context, ws api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
			if ws.LSPRegistrationID != resolver.row.LSPRegistrationID {
				t.Error("normal demand received an unexpected registration")
			}
			if consumer {
				consumers.Add(1)
			} else {
				operations.Add(1)
			}
			return func(context.Context) error { return nil }, nil
		})
		allowEnrollment := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(allowEnrollment) })
		defer unblock()
		routes.SetLSPProjectEnrollment(func(ctx context.Context, req api.ProjectDemandEnrollment) (func(context.Context) error, error) {
			enrollments.Add(1)
			if req.Directory != resolver.row.WorkspacePath || req.Selector != f.selector || req.Language != "go" {
				t.Error("enrollment did not receive the exact located project")
			}
			select {
			case <-allowEnrollment:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			resolver.registered.Store(true)
			return func(context.Context) error {
				if consumers.Load() != 1 || operations.Load() == 0 {
					t.Error("provisioning hold released before normal demand")
				}
				provisioningReleases.Add(1)
				return nil
			}, nil
		})
		defer routes.CloseLSPProjectDemand()
		request := locatedEnrollmentFixtureRequests(t, workspaceTestMux(routes), resolver.row.WorkspacePath)
		initialize, session := request(http.MethodPost, "", rpcBody("initialize", "1", ""))
		if initialize.Code != http.StatusOK || session == "" {
			t.Fatal("located initialize did not create a session")
		}
		for _, body := range [][]byte{
			rpcBody("tools/list", "2", ""),
			[]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
			[]byte(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`),
			rpcBody("tools/call", "3", `{"name":"unknown_tool","arguments":{}}`),
			rpcBody("tools/call", "4", `{"name":"go_file_context","arguments":{}}`),
			rpcBody("tools/call", "5", `{"name":"go_file_context","arguments":{"file":"../outside.go"}}`),
			[]byte(`{"jsonrpc":"2.0","id":6,"id":7,"method":"tools/call","params":{"name":"go_workspace"}}`),
		} {
			request(http.MethodPost, session, body)
		}
		if enrollments.Load()+consumers.Load()+operations.Load()+forwards.Load() != 0 {
			t.Fatal("discovery or an invalid first call reached enrollment, demand, or forwarding")
		}

		call := rpcBody("tools/call", "8", `{"name":"go_workspace","arguments":{}}`)
		done := make(chan int, 2)
		send := func() {
			reply, _ := request(http.MethodPost, session, call)
			done <- reply.Code
		}
		go send()
		synctest.Wait()
		if enrollments.Load() != 1 {
			t.Fatal("first valid call did not reach enrollment")
		}
		go send()
		synctest.Wait()
		if enrollments.Load() != 1 || len(done) != 0 {
			t.Fatal("concurrent first call escaped enrollment serialization")
		}
		unblock()
		for range 2 {
			if status := <-done; status != http.StatusOK {
				t.Fatalf("located tool call returned HTTP %d", status)
			}
		}
		if enrollments.Load() != 1 || provisioningReleases.Load() != 1 || consumers.Load() != 1 ||
			operations.Load() != 2 || forwards.Load() != 2 {
			t.Fatal("concurrent calls did not share enrollment and one normal consumer")
		}
		resolver.registered.Store(false)
		reply, _ := request(http.MethodPost, session, call)
		if reply.Code != http.StatusServiceUnavailable || enrollments.Load() != 1 || forwards.Load() != 2 {
			t.Fatal("a previously pinned session attempted a replacement enrollment")
		}
	})
}

func TestLSPProjectEnrollmentDeleteCancelsActiveAndQueuedCalls(t *testing.T) {
	f := newProjectLSPFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		resolver := &fixtureLSPEnrollmentResolver{row: f.alpha, normalizer: f.deps.ProjectResolver}
		f.deps.ProjectContextResolver = resolver
		routes := NewWorkspaceRoutes(func() int { return 8787 }, time.Now())
		routes.SetLSPRouterDeps(f.deps)
		routes.SetLSPProjectDemand(func(context.Context, api.WorkspaceEntry, bool) (func(context.Context) error, error) {
			t.Error("cancelled enrollment reached normal demand")
			return nil, errors.New("unexpected demand")
		})
		var enrollments, releases atomic.Int32
		routes.SetLSPProjectEnrollment(func(ctx context.Context, _ api.ProjectDemandEnrollment) (func(context.Context) error, error) {
			enrollments.Add(1)
			<-ctx.Done()
			// A cancelled request can still receive a hold from its owner.
			// Preserve the receipt and release it even on the failure path.
			return func(releaseCtx context.Context) error {
				if releaseCtx.Err() != nil {
					t.Error("provisioning cleanup inherited the cancelled request")
				}
				releases.Add(1)
				return nil
			}, ctx.Err()
		})
		defer routes.CloseLSPProjectDemand()

		request := locatedEnrollmentFixtureRequests(t, workspaceTestMux(routes), resolver.row.WorkspacePath)
		initialize, session := request(http.MethodPost, "", rpcBody("initialize", "1", ""))
		if initialize.Code != http.StatusOK || session == "" {
			t.Fatal("located initialize did not create a session")
		}
		done := make(chan int, 2)
		call := rpcBody("tools/call", "3", `{"name":"go_workspace","arguments":{}}`)
		send := func() {
			reply, _ := request(http.MethodPost, session, call)
			done <- reply.Code
		}
		go send()
		synctest.Wait()
		go send()
		synctest.Wait()
		if enrollments.Load() != 1 || len(done) != 0 {
			t.Fatal("second request was not waiting on the active first-use enrollment")
		}
		deleted, _ := request(http.MethodDelete, session, nil)
		if deleted.Code != http.StatusNoContent {
			t.Fatalf("delete returned HTTP %d", deleted.Code)
		}
		for range 2 {
			if status := <-done; status == http.StatusOK {
				t.Fatal("deleted session returned a successful tool call")
			}
		}
		if enrollments.Load() != 1 || releases.Load() != 1 {
			t.Fatal("deleted session submitted queued enrollment or left provisioning unsettled")
		}
	})
}

func locatedEnrollmentFixtureRequests(t *testing.T, handler http.Handler, directory string) func(string, string, []byte) (*httptest.ResponseRecorder, string) {
	t.Helper()
	locator, err := projectcontext.Encode(directory)
	if err != nil {
		t.Fatal(err)
	}
	return func(method, session string, body []byte) (*httptest.ResponseRecorder, string) {
		r := httptest.NewRequest(method, "/lsp/go/mcp", bytes.NewReader(body))
		if session == "" {
			r.Header.Set(projectcontext.Header, locator)
		} else {
			r.Header.Set("Mcp-Session-Id", session)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w, w.Header().Get("Mcp-Session-Id")
	}
}
