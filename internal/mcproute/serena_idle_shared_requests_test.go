package mcproute

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestSerenaSharedClientRequestsKeepProviderUntilIdleThreshold(t *testing.T) {
	const (
		wsPath     = "/proj/shared-idle"
		generation = "shared-idle-g1"
		threshold  = time.Minute
	)
	t.Setenv("LOCALAPPDATA", filepath.Join(t.TempDir(), "local"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "state"))

	type callBarrier struct {
		entered chan string
		release chan struct{}
	}
	barriers := [2]callBarrier{
		{entered: make(chan string, 1), release: make(chan struct{})},
		{entered: make(chan string, 1), release: make(chan struct{})},
	}
	daemon := newFakeSerenaDaemon(generation)
	daemon.tool = func(w http.ResponseWriter, req *http.Request, body []byte) {
		index := 0
		switch {
		case strings.Contains(string(body), "/client-a.go"):
		case strings.Contains(string(body), "/client-b.go"):
			index = 1
		default:
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		daemonSession := req.Header.Get("Mcp-Session-Id")
		select {
		case barriers[index].entered <- daemonSession:
		case <-req.Context().Done():
			return
		}
		select {
		case <-barriers[index].release:
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"generation\":%q,\"session\":%q}}", generation, daemonSession)
	}
	upstream := httptest.NewServer(daemon.handler())
	t.Cleanup(upstream.Close)
	ws := serenaWS("shared-idle", wsPath, testServerPort(t, upstream))
	s := newSerenaTestServer(t, &serenaRouterDeps{
		Resolver:      &listerStubResolver{stubResolver: stubResolver{entries: []*api.WorkspaceEntry{ws}}, list: []*api.WorkspaceEntry{ws}},
		Sessions:      NewInMemorySessionRouter(),
		UpstreamURLFn: func(*api.WorkspaceEntry) string { return upstream.URL },
		AuditFn:       func(string, string, map[string]any) error { return nil },
	})
	status := api.DaemonStatus{
		Server: "serena", Workspace: wsPath, TaskName: ws.TaskName, State: "Running",
		PID: 1000, Port: ws.Port, UptimeSec: 7200,
	}
	stops := withIdleSweeperSeams(t, threshold, true, func(context.Context) ([]api.DaemonStatus, error) {
		return []api.DaemonStatus{status}, nil
	})
	clientA := mintRouterSession(t, s, "2025-11-25")
	clientB := mintRouterSession(t, s, "2025-11-25")
	if clientA == clientB {
		t.Fatal("expected distinct client sessions")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	var active sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		active.Wait()
	})
	start := func(client, file string) <-chan *httptest.ResponseRecorder {
		body := buildToolCallBody(t, "find_symbol", map[string]any{"relative_path": wsPath + "/" + file})
		done := make(chan *httptest.ResponseRecorder, 1)
		active.Add(1)
		go func() {
			defer active.Done()
			done <- postSerenaCtx(t, s, ctx, body, map[string]string{"Mcp-Session-Id": client})
		}()
		return done
	}
	awaitEntry := func(b callBarrier) string {
		select {
		case id := <-b.entered:
			if !strings.HasPrefix(id, generation+"-daemon-session-") {
				t.Fatalf("unexpected fake-provider session %q", id)
			}
			return id
		case <-ctx.Done():
			t.Fatalf("request never reached the fake provider: %v", ctx.Err())
			return ""
		}
	}
	awaitResponse := func(done <-chan *httptest.ResponseRecorder, client, session string) {
		select {
		case rr := <-done:
			if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), generation) ||
				!strings.Contains(rr.Body.String(), session) {
				t.Fatalf("client %s did not receive its response from the original fake instance: %d %s", client, rr.Code, rr.Body.String())
			}
		case <-ctx.Done():
			t.Fatalf("client %s did not finish: %v", client, ctx.Err())
		}
	}

	a := start(clientA, "client-a.go")
	sidA := awaitEntry(barriers[0])
	b := start(clientB, "client-b.go")
	sidB := awaitEntry(barriers[1])
	if sidA == sidB {
		t.Fatal("client isolation missing: both calls forwarded one daemon session")
	}
	close(barriers[0].release)
	awaitResponse(a, "A", sidA)
	lastA, ok := s.lastSerenaActivity(ws.WorkspaceKey)
	if !ok || !s.hasSerenaForwardInFlight(ws.WorkspaceKey) {
		t.Fatal("A completion did not leave B's forward protected")
	}
	if n := s.SweepIdleSerenaDaemons(ctx, lastA.Add(threshold)); n != 0 || len(*stops) != 0 {
		t.Fatalf("idle decision while B is active: count=%d tasks=%v", n, *stops)
	}
	close(barriers[1].release)
	awaitResponse(b, "B", sidB)
	lastB, ok := s.lastSerenaActivity(ws.WorkspaceKey)
	if !ok || !lastB.After(lastA) || s.hasSerenaForwardInFlight(ws.WorkspaceKey) {
		t.Fatal("B completion did not restamp activity and close the final forward")
	}
	if n := s.SweepIdleSerenaDaemons(ctx, lastB.Add(threshold-time.Nanosecond)); n != 0 || len(*stops) != 0 {
		t.Fatalf("idle decision before B's threshold: count=%d tasks=%v", n, *stops)
	}
	if n := s.SweepIdleSerenaDaemons(ctx, lastB.Add(threshold)); n != 1 || !reflect.DeepEqual(*stops, []string{ws.TaskName}) {
		t.Fatalf("idle decision after B's threshold: count=%d tasks=%v", n, *stops)
	}
}
