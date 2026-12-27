package mcproute

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
)

func TestHubMcpHTTPServerHasSlowClientTimeouts(t *testing.T) {
	srv := newHubMcpHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout=%v want 10s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout <= 0 {
		t.Fatalf("ReadTimeout must bound slow request bodies")
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout=%v want 0 so large fan-out compute is not capped by server write timeout", srv.WriteTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Fatalf("IdleTimeout=%v want 120s", srv.IdleTimeout)
	}
}

type fatalHubAcceptListener struct{}

func (fatalHubAcceptListener) Accept() (net.Conn, error) {
	return nil, errors.New("fatal accept failure")
}
func (fatalHubAcceptListener) Close() error   { return nil }
func (fatalHubAcceptListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestHubListenerServeFailureClearsAlive(t *testing.T) {
	listener := &HubListener{srv: newHubMcpHTTPServer(http.NewServeMux())}
	listener.alive.Store(true)
	var reported error
	listener.serve(fatalHubAcceptListener{}, func(err error) {
		reported = err
		if listener.Alive() {
			t.Error("listener still reported alive when Serve failure was delivered")
		}
	})
	if listener.Alive() || reported == nil {
		t.Fatalf("alive=%t, callback error=%v", listener.Alive(), reported)
	}
	listener.Shutdown(context.Background())
}

func TestHubListenerShutdownKeepsRestartObservationAfterCallerCancellation(t *testing.T) {
	const backendSID = "fixture-backend-session"
	listenerCtx, stopListener := context.WithCancel(t.Context())
	t.Cleanup(stopListener)
	restartCtx, stopRestart := context.WithCancel(context.WithoutCancel(listenerCtx))
	t.Cleanup(stopRestart)
	deleted := make(chan string, 1)
	releaseDelete := make(chan struct{})
	finishDelete := sync.OnceFunc(func() { close(releaseDelete) })
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodDelete {
			if listenerCtx.Err() == nil || restartCtx.Err() != nil {
				t.Errorf("at backend DELETE: listener context = %v, restart context = %v", listenerCtx.Err(), restartCtx.Err())
			}
			select {
			case deleted <- r.Header.Get("Mcp-Session-Id"):
			default:
				t.Error("duplicate backend DELETE")
			}
			<-releaseDelete
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var request struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", backendSID)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(backend.Close)

	prior := api.LoadResolverSnapshot()
	t.Cleanup(func() { api.PublishResolverSnapshot(prior) })
	const client = "codex-cli"
	snapshot := api.BuildResolverSnapshotFromManifests([]config.ServerManifest{{
		Name: "retirement-fixture", Kind: config.KindGlobal, Transport: config.TransportStdioBridge,
		Daemons:        []config.DaemonSpec{{Name: "default", Port: backend.Listener.Addr().(*net.TCPAddr).Port}},
		ClientBindings: []config.ClientBinding{{Client: client, Daemon: "default", URLPath: "/mcp"}},
	}})
	api.PublishResolverSnapshot(snapshot)
	store := api.NewHubSessionStore(api.SessionStoreOpts{})
	t.Cleanup(store.Close)
	session, err := store.Create(client, "2025-11-25", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	session.IntendedParticipants = snapshot.Bindings[client]
	if _, err := api.AggregateInitialize(t.Context(), session, json.RawMessage(`1`)); err != nil || len(session.InitSuccesses) != 1 {
		t.Fatalf("seed backend session: %v; successful participants = %d", err, len(session.InitSuccesses))
	}

	hub := &HubListener{
		store: store, listenerCancel: stopListener, restartCancel: stopRestart,
	}
	hub.watchers.Go(func() { <-restartCtx.Done() })

	shutCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer finishDelete()
	shutdown := make(chan error, 1)
	go func() { shutdown <- hub.shutdown(shutCtx) }()
	select {
	case got := <-deleted:
		if got != backendSID {
			t.Fatalf("deleted backend session = %q, want %q", got, backendSID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown never started the backend DELETE")
	}
	cancel()
	select {
	case err := <-shutdown:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown = %v, want caller cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown caller outlived cancellation while backend DELETE was pending")
	}
	if restartCtx.Err() != nil {
		t.Fatal("restart observation stopped before the pending backend DELETE completed")
	}
	finishDelete()
	settleCtx, settleCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer settleCancel()
	if err := hub.shutdown(settleCtx); err != nil || restartCtx.Err() == nil {
		t.Fatalf("watcher settlement = %v; restart context = %v", err, restartCtx.Err())
	}
}

func TestHubListenerShutdownWaitsForOriginalSettlementAfterHTTPDeadline(t *testing.T) {
	requestStarted := make(chan struct{})
	requestClosed := make(chan struct{})
	httpServer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(requestStarted)
		<-r.Context().Done()
		close(requestClosed)
	}))
	t.Cleanup(httpServer.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		if response, err := httpServer.Client().Do(request); err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-requestStarted:
	case <-ctx.Done():
		t.Fatal("test HTTP handler did not start")
	}

	allowWatcherExit := make(chan struct{})
	settleWatcher := sync.OnceFunc(func() { close(allowWatcherExit) })
	defer settleWatcher()
	hub := &HubListener{srv: httpServer.Config}
	hub.watchers.Go(func() { <-allowWatcherExit })
	shutdown := make(chan error, 1)
	go func() { shutdown <- hub.shutdown(ctx) }()
	select {
	case <-requestClosed:
	case err := <-shutdown:
		t.Fatalf("listener returned before bounded HTTP drain forced the connection closed: %v", err)
	case <-ctx.Done():
		t.Fatal("HTTP drain did not force the connection closed within the parent deadline")
	}
	select {
	case err := <-shutdown:
		t.Fatalf("listener returned while the original watcher still owned work: %v", err)
	case <-clientDone:
	case <-ctx.Done():
		t.Fatal("HTTP client did not observe the forced connection close")
	}
	settleWatcher()
	select {
	case err := <-shutdown:
		if err != nil {
			t.Fatalf("listener did not wait through the HTTP deadline for original settlement: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("listener did not finish after original settlement")
	}
}
