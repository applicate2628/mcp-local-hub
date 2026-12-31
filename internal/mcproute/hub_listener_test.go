package mcproute

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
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
	listener := &HubListener{srv: newHubMcpHTTPServer(http.NewServeMux()), serveDone: make(chan struct{})}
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

type originalHubServeCloseBarrier struct {
	net.Listener
	accepting chan struct{}
	closing   chan struct{}
	release   chan struct{}
}

func (l *originalHubServeCloseBarrier) Accept() (net.Conn, error) {
	close(l.accepting)
	return l.Listener.Accept()
}

func (l *originalHubServeCloseBarrier) Close() error {
	err := l.Listener.Close()
	close(l.closing)
	<-l.release
	return err
}

func TestHubListenerShutdownWaitsForOriginalServe(t *testing.T) {
	for _, tc := range []struct {
		name              string
		firstCallerBudget time.Duration
		installSuccessor  bool
	}{
		{name: "original-budget-available"},
		{name: "successor-while-first-context-live", installSuccessor: true},
		{name: "first-caller-deadline", firstCallerBudget: 300 * time.Millisecond},
		{name: "successor-after-first-caller-deadline", firstCallerBudget: 300 * time.Millisecond, installSuccessor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testHubListenerOriginalServeShutdown(t, tc.firstCallerBudget, tc.installSuccessor)
		})
	}
}

func testHubListenerOriginalServeShutdown(t *testing.T, firstCallerBudget time.Duration, installSuccessor bool) {
	dir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", dir)
	t.Cleanup(api.SetDaemonStateRootForTest(dir))
	reload, err := api.NewInternalReloadHandler(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	token, err := api.ReadHubMcpControlToken()
	if err != nil || token == "" {
		t.Fatalf("fixture reload token unavailable: %v", err)
	}
	probeReload := func() int {
		req := httptest.NewRequest(http.MethodHead, "http://127.0.0.1/internal/reload-tokens", nil)
		req.Header.Set("X-Mcphub-Control-Token", token)
		response := httptest.NewRecorder()
		reload.ServeHTTP(response, req)
		return response.Code
	}

	socket, err := api.NewListenerWithSOExclusiveContext(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	ln := &originalHubServeCloseBarrier{
		Listener:  socket,
		accepting: make(chan struct{}),
		closing:   make(chan struct{}),
		release:   make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(ln.release) })
	hub := &HubListener{srv: newHubMcpHTTPServer(nil), reload: reload, serveDone: make(chan struct{})}
	httpShutdown := make(chan struct{})
	hub.srv.RegisterOnShutdown(func() { close(httpShutdown) })
	hub.alive.Store(true)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		hub.serve(ln, nil)
	}()
	defer func() {
		release()
		_ = socket.Close()
		<-workerDone
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := hub.shutdown(cleanupCtx); err != nil &&
			(firstCallerBudget == 0 || !errors.Is(err, context.DeadlineExceeded)) {
			t.Errorf("settle original listener fixture: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	select {
	case <-ln.accepting:
	case <-ctx.Done():
		t.Fatal("original Serve did not enter Accept")
	}
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ln.closing:
	case <-ctx.Done():
		t.Fatal("original Serve did not reach its deferred listener Close")
	}

	firstCtx := ctx
	if firstCallerBudget > 0 {
		var cancelFirst context.CancelFunc
		firstCtx, cancelFirst = context.WithTimeout(ctx, firstCallerBudget)
		defer cancelFirst()
	}
	shutdown := make(chan error, 1)
	go func() { shutdown <- hub.shutdown(firstCtx) }()
	select {
	case <-httpShutdown:
	case <-ctx.Done():
		t.Fatal("HTTP shutdown did not begin")
	}
	// An external socket close makes Serve unregister the listener before
	// its deferred Close returns. HTTP shutdown can finish in this window.
	if firstCallerBudget > 0 {
		select {
		case err := <-shutdown:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("first caller while Serve is pending: got %v, want deadline exceeded", err)
			}
		case <-ctx.Done():
			t.Fatal("first caller did not return by its deadline")
		}
	} else {
		select {
		case err := <-shutdown:
			t.Fatalf("shutdown returned while original Serve was still in Close: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	expired, stopWaiting := context.WithCancel(ctx)
	stopWaiting()
	if err := hub.shutdown(expired); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled shutdown wait while Serve is pending: %v", err)
	}
	if got := probeReload(); got != http.StatusNoContent {
		t.Errorf("original reload before Serve return: HTTP %d", got)
	}
	if got, err := api.ReadHubMcpControlToken(); err != nil || got != token {
		t.Errorf("original reload file before Serve return: token matched=%t, err=%v", got == token, err)
	}

	preservedToken := token
	var successorURL string
	if installSuccessor {
		successorSocket, err := api.NewListenerWithSOExclusiveContext(ctx, socket.Addr().String())
		if err != nil {
			t.Fatalf("bind successor to the closed original address: %v", err)
		}
		defer successorSocket.Close()
		successor, err := api.NewInternalReloadHandler(ctx)
		if err != nil {
			t.Fatal(err)
		}
		preservedToken, err = api.ReadHubMcpControlToken()
		if err != nil || preservedToken == "" || preservedToken == token {
			t.Fatalf("fixture successor token was not replaced: %v", err)
		}
		successorHTTP := newHubMcpHTTPServer(successor)
		successorDone := make(chan error, 1)
		go func() { successorDone <- successorHTTP.Serve(successorSocket) }()
		defer func() {
			if err := successorHTTP.Close(); err != nil {
				t.Errorf("close successor HTTP server: %v", err)
			}
			if err := <-successorDone; !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("settle successor HTTP server: %v", err)
			}
		}()
		successorURL = "http://" + successorSocket.Addr().String() + "/internal/reload-tokens"
		if firstCallerBudget == 0 && firstCtx.Err() != nil {
			t.Fatalf("first caller must still be live after successor startup: %v", firstCtx.Err())
		}
	}

	release()
	if firstCallerBudget > 0 {
		if err := hub.shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("settled shutdown after first caller deadline: got %v with live waiter %v, want deadline exceeded", err, ctx.Err())
		}
		if err := hub.shutdown(expired); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("completed shutdown readback with canceled waiter: got %v, want original deadline exceeded", err)
		}
	} else {
		select {
		case err := <-shutdown:
			if err != nil {
				t.Fatalf("shutdown after original Serve: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("shutdown did not settle once original Serve returned")
		}
	}
	if hub.Alive() {
		t.Error("listener is still marked alive after shutdown")
	}
	if got := probeReload(); got != http.StatusUnauthorized {
		t.Errorf("original reload after shutdown: HTTP %d", got)
	}
	got, err := api.ReadHubMcpControlToken()
	if firstCallerBudget > 0 || installSuccessor {
		if err != nil || got != preservedToken {
			t.Errorf("reload file after original shutdown: token matched=%t, err=%v", got == preservedToken, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected removed original reload file: %v", err)
	}
	if installSuccessor {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, successorURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Mcphub-Control-Token", preservedToken)
		transport := &http.Transport{}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Errorf("successor reload after original shutdown: HTTP %d", response.StatusCode)
		}
	}
}
