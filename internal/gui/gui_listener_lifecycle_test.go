package gui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

type phaseGCloseWaitListener struct {
	closed atomic.Bool
}

func (*phaseGCloseWaitListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }

func (l *phaseGCloseWaitListener) Close() error {
	l.closed.Store(true)
	return nil
}

func (*phaseGCloseWaitListener) Addr() net.Addr { return phaseGNetAddr{} }

func TestRestartV3_CloseListenerReportsPhysicalCloseWhenServeWaitTimesOut(t *testing.T) {
	owner := NewGUIListenerOwner(time.Second)
	listener := &phaseGCloseWaitListener{}
	owner.current = &guiListenerServeGeneration{
		listener: listener,
		serving:  true,
		done:     make(chan struct{}),
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := owner.CloseListener(closeCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseListener error = %v, want context deadline", err)
	}
	if !restartListenerPhysicallyClosed(err) || !listener.closed.Load() {
		t.Fatalf("physical close state = %v listener.closed=%v, want both true", restartListenerPhysicallyClosed(err), listener.closed.Load())
	}
	owner.mu.Lock()
	current := owner.current
	owner.mu.Unlock()
	if current != nil {
		t.Fatalf("owner retained physically closed generation: %+v", current)
	}
}

func TestNewServerDefersOccurrenceStoreClaimUntilListenerActivation(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	restoreState := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restoreState)
	s := NewServer(Config{Port: 0, PID: 4242, Version: "deferred-claim"})
	s.events.DisableGUIEventLog = true
	s.hubEndpointGateFn = func(*api.API) bool { return false }
	t.Cleanup(func() {
		s.auditLock.close()
		s.events.Close()
	})
	if s.auditLock.storeClaimed || s.auditLock.generation != 0 {
		t.Fatalf("constructor claimed occurrence store: claimed=%t generation=%d", s.auditLock.storeClaimed, s.auditLock.generation)
	}
	if _, err := os.Stat(filepath.Join(stateDir, auditLockOccurrenceFileLeaf)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("constructor touched occurrence store: %v", err)
	}

	owner := NewGUIListenerOwner(time.Second)
	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindStandby(bindCtx, 0, http.NotFoundHandler())
	bindCancel()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- s.ContinueWithGUIListener(ctx, ready, owner, bound) }()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("listener activation did not complete")
	}
	// runActivatedGUIListener starts this advisory asynchronously. Calling the
	// idempotent owner synchronously here joins any in-flight sync.Once body so
	// the per-test state-root override cannot be restored underneath it.
	detectSeparateProcessOnce(s)
	if !s.auditLock.storeClaimed || s.auditLock.generation == 0 {
		t.Fatalf("activated listener did not claim occurrence store: claimed=%t generation=%d", s.auditLock.storeClaimed, s.auditLock.generation)
	}
	store := readAuditLockStoreForTest(t, s.auditLock.storePath)
	if store.Generation != s.auditLock.generation || store.ActiveServerInstance != s.auditLock.serverInstance {
		t.Fatalf("activated store=%+v adapter=(%s,%d)", store, s.auditLock.serverInstance, s.auditLock.generation)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("activated server did not stop")
	}
}

func TestListenerActivationClaimFailureClosesStandbyAndPreservesPriorOwner(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	restoreState := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restoreState)
	prior := newDirectTestAuditLockAdapterInStateDir(nil, stateDir)
	before := readAuditLockStoreForTest(t, prior.storePath)
	prior.close()

	s := NewServer(Config{Port: 0, PID: 4343, Version: "claim-rollback"})
	s.events.DisableGUIEventLog = true
	t.Cleanup(func() {
		s.auditLock.close()
		s.events.Close()
	})
	installAuditLockWriterMode(t, s.auditLock, auditLockWriterBeforeWrite)
	owner := NewGUIListenerOwner(time.Second)
	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindStandby(bindCtx, 0, http.NotFoundHandler())
	bindCancel()
	if err != nil {
		t.Fatal(err)
	}
	address := bound.Addr().String()
	err = s.ContinueWithGUIListener(context.Background(), make(chan struct{}), owner, bound)
	if err == nil || !strings.Contains(err.Error(), "activate daemon recovery occurrence store") {
		t.Fatalf("activation error=%v", err)
	}
	after := readAuditLockStoreForTest(t, s.auditLock.storePath)
	if s.auditLock.storeClaimed || s.auditLock.generation != 0 || !reflect.DeepEqual(after, before) {
		t.Fatalf("failed activation changed prior owner: claimed=%t generation=%d after=%+v before=%+v", s.auditLock.storeClaimed, s.auditLock.generation, after, before)
	}
	conn, dialErr := net.DialTimeout("tcp", address, 100*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		t.Fatal("standby listener remained reachable after activation claim failure")
	}
}

func TestContinueWithGUIListener_ServeFullFailureClosesEventsBeforeReturn(t *testing.T) {
	s := NewServer(Config{})
	owner := NewGUIListenerOwner(time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	entered := make(chan struct{})
	release := make(chan struct{})
	want := errors.New("injected ServeFull failure")
	s.serveFullFn = func(net.Listener, http.Handler) error {
		close(entered)
		<-release
		return want
	}

	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- s.ContinueWithGUIListener(context.Background(), ready, owner, ln) }()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("ContinueWithGUIListener did not publish readiness")
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("ServeFull failure seam was not entered")
	}

	// This publish happens after readiness but before the injected ServeFull
	// return, making the formerly-unowned error window deterministic.
	s.Broadcaster().Publish(Event{Type: "listener-lifecycle-window"})
	close(release)
	select {
	case got := <-done:
		if !errors.Is(got, want) {
			t.Fatalf("ContinueWithGUIListener error = %v, want %v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("ContinueWithGUIListener did not return after injected failure")
	}
	select {
	case <-s.Broadcaster().persistDoneCh:
	case <-time.After(time.Second):
		t.Fatal("ContinueWithGUIListener returned before broadcaster persistence drained")
	}
}

func TestRestartV3_ChildActivatesImmediatelyAndInitialHubBindRetriesFromNilThroughExistingDriver(t *testing.T) {
	s := NewServer(Config{Port: 0, PID: 4242, Version: "phase-f"})
	s.events.DisableGUIEventLog = true
	s.hubEndpointGateFn = func(*api.API) bool { return true }

	// An injected gate must use its own decision even while real settings are
	// busy. The holder uses an isolated file and the same process-wide mutex
	// that SettingsGet would otherwise acquire before reaching the test gate.
	settingsPath := filepath.Join(apitest.HardenedTempDir(t), "gui-preferences.yaml")
	settingsHeld := make(chan struct{})
	resumeSettings := make(chan struct{})
	settingsDone := make(chan error, 1)
	go func() {
		settingsDone <- s.api.WithGUIOwnerControlIn(settingsPath, func(api.GUIOwnerControl) error {
			close(settingsHeld)
			<-resumeSettings
			return nil
		})
	}()
	releaseSettings := sync.OnceFunc(func() {
		close(resumeSettings)
		if err := <-settingsDone; err != nil {
			t.Errorf("fixture settings holder: %v", err)
		}
	})
	defer releaseSettings()
	select {
	case <-settingsHeld:
	case <-time.After(time.Second):
		t.Fatal("fixture settings holder did not enter its callback")
	}
	recoveredHub := liveRestartTestComp(3439)
	driverAttempt := make(chan struct{})
	releaseDriver := make(chan struct{})
	var starts atomic.Int32
	s.startHubMcpListenerFn = func(ctx context.Context, _ bool, _ *api.API, _ startHubMcpListenerOptions) (*HubListenerComponents, error) {
		switch starts.Add(1) {
		case 1:
			return nil, fmt.Errorf("initial child hub bind blocked by outgoing parent")
		case 2:
			close(driverAttempt)
			select {
			case <-releaseDriver:
				return recoveredHub, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return nil, fmt.Errorf("unexpected extra hub start")
		}
	}

	owner := NewGUIListenerOwner(10 * time.Second)
	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindStandby(bindCtx, 0, http.NotFoundHandler())
	bindCancel()
	if err != nil {
		t.Fatalf("BindStandby: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = s.ContinueWithGUIListener(ctx, make(chan struct{}), owner, bound)
		close(done)
	}()
	defer func() {
		cancel()
		releaseSettings()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("test server did not finish after releasing fixture gates")
		}
	}()
	select {
	case <-owner.Activated():
	case <-time.After(time.Second):
		t.Fatal("child did not activate full handler immediately after the continuation started")
	}
	select {
	case <-driverAttempt:
	case <-time.After(2 * time.Second):
		t.Fatal("initial child hub bind failure did not enter the existing retry-from-nil driver")
	}
	releaseSettings()

	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/ping", s.Port()))
	if err != nil {
		t.Fatalf("full ping while hub retry is blocked: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("full ping status while hub retry is blocked = %d, want 200", response.StatusCode)
	}

	close(releaseDriver)
	deadline := time.Now().Add(2 * time.Second)
	for s.hubMcpComp.Load() != recoveredHub && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := s.hubMcpComp.Load(); got != recoveredHub {
		t.Fatalf("hub component after retry = %#v, want %#v", got, recoveredHub)
	}

	cancel()
	select {
	case <-done:
		if runErr != nil {
			t.Fatalf("ContinueWithGUIListener shutdown: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ContinueWithGUIListener did not stop after cancellation")
	}
}

func TestRestartV3_SamePort_ClosesOnlyGUIListenerAndKeepsHubEventsAlive(t *testing.T) {
	s := NewServer(Config{Port: 0})
	s.events.DisableGUIEventLog = true
	hubComp := liveRestartTestComp(3439)
	s.hubEndpointGateFn = func(*api.API) bool { return true }
	s.startHubMcpListenerFn = func(context.Context, bool, *api.API, startHubMcpListenerOptions) (*HubListenerComponents, error) {
		return hubComp, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	startDone := make(chan error, 1)
	go func() { startDone <- s.Start(ctx, ready) }()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("Server.Start did not signal GUI readiness")
	}

	deadline := time.Now().Add(2 * time.Second)
	for s.hubMcpComp.Load() != hubComp && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := s.hubMcpComp.Load(); got != hubComp {
		t.Fatalf("hub component = %#v, want startup component %#v", got, hubComp)
	}

	eventsCtx, cancelEvents := context.WithTimeout(context.Background(), 5*time.Second)
	request, err := http.NewRequestWithContext(eventsCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/events", s.Port()), nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		t.Fatalf("open SSE subscription: %v", err)
	}
	t.Cleanup(func() {
		cancelEvents()
		_ = response.Body.Close()
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", response.StatusCode)
	}

	owner := s.GUIListenerOwner()
	oldPort := s.Port()
	closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
	if err := owner.CloseListener(closeCtx); err != nil {
		closeCancel()
		t.Fatalf("CloseListener: %v", err)
	}
	closeCancel()
	select {
	case err := <-startDone:
		t.Fatalf("listener-only close returned full Server.Start lifecycle: %v", err)
	default:
	}
	if got := s.hubMcpComp.Load(); got != hubComp || !got.Alive() {
		t.Fatalf("hub component after GUI listener close = %#v alive=%v, want original live component", got, got != nil && got.Alive())
	}

	eventSeen := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			if scanner.Text() == "event: listener-owner-test" {
				eventSeen <- nil
				return
			}
		}
		eventSeen <- scanner.Err()
	}()
	s.Broadcaster().Publish(Event{Type: "listener-owner-test", Body: map[string]any{"alive": true}})
	select {
	case err := <-eventSeen:
		if err != nil {
			t.Fatalf("SSE subscription ended after listener-only close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("existing SSE subscription did not survive GUI listener close")
	}

	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindForRecovery(bindCtx, oldPort)
	bindCancel()
	if err != nil {
		t.Fatalf("BindForRecovery(%d): %v", oldPort, err)
	}
	if err := owner.ServeFull(bound, s.httpHandler()); err != nil {
		t.Fatalf("ServeFull after rebind: %v", err)
	}
	pingCtx, pingCancel := context.WithTimeout(context.Background(), time.Second)
	pingRequest, err := http.NewRequestWithContext(pingCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/ping", oldPort), nil)
	if err != nil {
		pingCancel()
		t.Fatalf("new ping request: %v", err)
	}
	ping, err := (&http.Client{}).Do(pingRequest)
	pingCancel()
	if err != nil {
		t.Fatalf("ping rebound listener: %v", err)
	}
	_, _ = io.Copy(io.Discard, ping.Body)
	_ = ping.Body.Close()
	if ping.StatusCode != http.StatusOK {
		t.Fatalf("rebound ping status = %d, want 200", ping.StatusCode)
	}

	cancelEvents()
	cancel()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Server.Start shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Server.Start did not stop after context cancellation")
	}
}

func TestGUIListenerOwner_EnterGraceRejectsNewMutatorsAndDrainsAdmitted(t *testing.T) {
	owner := NewGUIListenerOwner(10 * time.Second)
	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindForRecovery(bindCtx, 0)
	bindCancel()
	if err != nil {
		t.Fatalf("BindForRecovery: %v", err)
	}

	mutatorEntered := make(chan struct{})
	releaseMutator := make(chan struct{})
	full := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			close(mutatorEntered)
			<-releaseMutator
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := owner.ServeFull(bound, full); err != nil {
		t.Fatalf("ServeFull: %v", err)
	}
	select {
	case <-owner.Activated():
	case <-time.After(time.Second):
		t.Fatal("ServeFull did not close Activated gate")
	}

	url := fmt.Sprintf("http://127.0.0.1:%d/mutate", bound.Addr().(*net.TCPAddr).Port)
	client := &http.Client{Timeout: time.Second}
	firstDone := make(chan error, 1)
	go func() {
		resp, err := client.Post(url, "text/plain", strings.NewReader("first"))
		if err == nil {
			_ = resp.Body.Close()
		}
		firstDone <- err
	}()
	select {
	case <-mutatorEntered:
	case <-time.After(time.Second):
		t.Fatal("first mutator did not enter full handler")
	}

	grace := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "GUI restart in progress", http.StatusServiceUnavailable)
	})
	graceDone := make(chan error, 1)
	graceCtx, graceCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer graceCancel()
	go func() { graceDone <- owner.EnterGrace(graceCtx, grace) }()

	deadline := time.Now().Add(time.Second)
	for {
		resp, postErr := client.Post(url, "text/plain", strings.NewReader("new"))
		if postErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusServiceUnavailable {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("new mutator was not rejected by grace handler; last error=%v", postErr)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-graceDone:
		t.Fatalf("EnterGrace returned before admitted mutator drained: %v", err)
	default:
	}

	close(releaseMutator)
	if err := <-firstDone; err != nil {
		t.Fatalf("admitted mutator request: %v", err)
	}
	select {
	case err := <-graceDone:
		if err != nil {
			t.Fatalf("EnterGrace: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("EnterGrace did not finish after admitted mutator drained")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := owner.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// TestGUIListenerOwner_ShutdownClosesBoundButUnservedListenerFreeingPort proves the
// Shutdown(done == nil) fix (Sol commission finding): a generation bound via
// BindForRecovery but never adopted/served must be closed by Shutdown so its port is
// released for a subsequent same-port recovery bind. net/http Server.Shutdown does
// NOT close an unserved listener, so without the explicit close the port would stay
// bound and the recovery bind below would fail.
func TestGUIListenerOwner_ShutdownClosesBoundButUnservedListenerFreeingPort(t *testing.T) {
	owner := NewGUIListenerOwner(10 * time.Second)
	bindCtx, bindCancel := context.WithTimeout(context.Background(), time.Second)
	bound, err := owner.BindForRecovery(bindCtx, 0)
	bindCancel()
	if err != nil {
		t.Fatalf("BindForRecovery: %v", err)
	}
	port := bound.Addr().(*net.TCPAddr).Port

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := owner.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown of an unserved bound generation: %v", err)
	}

	rebind, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("port %d still bound after Shutdown of an unserved listener (leak): %v", port, err)
	}
	_ = rebind.Close()
}
