package cli

import (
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
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/gui"
)

func disableRestartV3ForGUICompletionTest(t *testing.T) {
	t.Helper()
	t.Setenv("MCPHUB_GUI_RESTART_V3", "0")
	gui.ResetRestartV3ResolvedForTest()
	t.Cleanup(gui.ResetRestartV3ResolvedForTest)
}

func TestGUIPingUsesCanonicalBuildVersion(t *testing.T) {
	disableRestartV3ForGUICompletionTest(t)
	previousVersion, previousCommit, previousDate := buildinfo.Get()
	t.Cleanup(func() { buildinfo.Set(previousVersion, previousCommit, previousDate) })
	const version = "0.99.0-ping-regression"
	buildinfo.Set(version, "abcdef0", "2026-04-28T12:00:00Z")

	for _, tc := range []struct {
		name       string
		envVersion string
	}{
		{name: "no override"},
		{name: "conflicting override", envVersion: "0.98.0-stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MCPHUB_VERSION", tc.envVersion)
			server, err := composeGuiServerRestartV3(t.Context(), nil, nil, 9125, "", nil, nil, restartV3ParentRuntime{})
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/api/ping", "/api/version"} {
				response := httptest.NewRecorder()
				server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9125"+path, nil))
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status = %d, body = %s", path, response.Code, response.Body)
				}
				var body struct {
					OK      bool   `json:"ok"`
					PID     int    `json:"pid"`
					Version string `json:"version"`
				}
				if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
					t.Fatalf("GET %s: decode: %v", path, err)
				}
				if body.Version != version {
					t.Errorf("GET %s: version = %q, want %q", path, body.Version, version)
				}
				if path == "/api/ping" && (!body.OK || body.PID != os.Getpid()) {
					t.Errorf("GET %s: ok = %t, pid = %d, want true and %d", path, body.OK, body.PID, os.Getpid())
				}
			}
		})
	}
}

type guiCompletionLease struct {
	*gui.SingleInstanceLock
	releases atomic.Int32
	released chan struct{}
}

func (l *guiCompletionLease) ReleaseErr() error {
	err := l.SingleInstanceLock.ReleaseErr()
	if l.releases.Add(1) == 1 {
		close(l.released)
	}
	return err
}

// The restart continuation refuses this foreign listener before Serve. The
// channels let the test delay its terminal outcome without opening a socket.
type guiCompletionListener struct {
	addrStarted chan struct{}
	bind        <-chan struct{}
	finish      <-chan struct{}
}

func (l guiCompletionListener) Addr() net.Addr {
	close(l.addrStarted)
	<-l.bind
	return &net.TCPAddr{Port: 19123}
}

func (l guiCompletionListener) Accept() (net.Conn, error) {
	return nil, errors.New("unexpected Accept on an unowned GUI listener")
}

func (l guiCompletionListener) Close() error {
	<-l.finish
	return nil
}

func TestGUICommandJoinsServerBeforeOwnerRelease(t *testing.T) {
	for _, rejectPort := range []bool{false, true} {
		name := "cancel before bound"
		if rejectPort {
			name = "reject port publication"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := apitest.HardenedTempDir(t)
			t.Setenv("MCPHUB_STATE_DIR", stateDir)
			disableRestartV3ForGUICompletionTest(t)
			t.Setenv("MCPHUB_E2E_SUPERVISOR", "none")
			pidportPath := filepath.Join(stateDir, "gui.pidport")
			lock, err := gui.AcquireSingleInstanceAt(pidportPath, 19123)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			if rejectPort {
				if err := lock.OwnerLifecycle().TerminalSettle(); err != nil {
					t.Fatal(err)
				}
			}
			lease := &guiCompletionLease{SingleInstanceLock: lock, released: make(chan struct{})}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := make(chan struct{})
			stop := sync.OnceFunc(func() {
				cancel()
				close(stopped)
			})
			bound, finish := make(chan struct{}), make(chan struct{})
			allowBound := sync.OnceFunc(func() { close(bound) })
			allowFinish := sync.OnceFunc(func() { close(finish) })
			listener := guiCompletionListener{addrStarted: make(chan struct{}), bind: bound, finish: finish}
			server := gui.NewServer(gui.Config{})
			defer server.Broadcaster().Close()
			cmd := newGuiCmdReal()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			done := make(chan struct{})
			var outcome error
			go func() {
				outcome = startGuiServerWithStartup(cmd, ctx, stop, lease, 19123, true, true, false, false, pidportPath,
					&guiServerStartup{server: server, listenerOwner: server.GUIListenerOwner(), bound: listener})
				close(done)
			}()
			defer func() {
				cancel()
				allowBound()
				allowFinish()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("GUI test command remains live after releasing its gates")
				}
			}()

			select {
			case <-listener.addrStarted:
			case <-done:
				t.Fatalf("command exited before reaching listener bind: %v", outcome)
			case <-time.After(5 * time.Second):
				t.Fatal("server did not reach listener bind")
			}
			if rejectPort {
				allowBound()
			} else {
				cancel()
			}
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("command did not start shutdown")
			}
			select {
			case <-lease.released:
				t.Error("GUI flock released before the server returned its terminal result")
			case <-time.After(200 * time.Millisecond):
			}
			if !rejectPort {
				if record, err := gui.ReadGUIOwnerRecord(pidportPath); err != nil || record.State != "active" {
					t.Errorf("GUI owner while server is pending = %+v, %v; want active", record, err)
				}
			}
			allowBound()
			allowFinish()
			select {
			case <-done:
				err := outcome
				if rejectPort {
					if err == nil || !strings.Contains(err.Error(), "publish bound GUI owner record") {
						t.Errorf("command result = %v; want port publication failure", err)
					}
				} else if !errors.Is(err, context.Canceled) {
					t.Errorf("command result = %v; want context.Canceled", err)
				}
				if err == nil || !strings.Contains(err.Error(), "listener is not owned by this lifecycle") {
					t.Errorf("command result = %v; want the server terminal failure as well", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command did not finish after server completion")
			}
			if n := lease.releases.Load(); n != 1 {
				t.Errorf("GUI lease release calls = %d; want 1", n)
			}
			if record, err := gui.ReadGUIOwnerRecord(pidportPath); err != nil || record.State != "tombstone" {
				t.Errorf("settled GUI owner = %+v, %v; want tombstone", record, err)
			}
		})
	}
}

func TestAwaitRestartGUIActivationWaitsForCanceledRuntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finish := make(chan struct{})
		terminal := errors.New("injected restart runtime settlement failure")
		run := launchGUIRun(func() error {
			<-ctx.Done()
			<-finish
			return terminal
		})
		result := make(chan error, 1)
		go func() {
			result <- awaitRestartGUIActivation(ctx, make(chan struct{}), run)
		}()

		cancel()
		synctest.Wait()
		select {
		case err := <-result:
			t.Errorf("activation returned before the runtime settled: %v", err)
		default:
		}
		close(finish)
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) || !errors.Is(err, terminal) {
				t.Errorf("activation result = %v; want both cancellation and terminal failure", err)
			}
		default:
			t.Error("activation did not finish after the runtime settled")
		}
	})
}

func TestAwaitRestartGUIActivationTransfersToLiveRuntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		finish := make(chan struct{})
		run := launchGUIRun(func() error {
			<-finish
			return nil
		})
		defer close(finish)
		activated := make(chan struct{})
		close(activated)
		result := make(chan error, 1)
		go func() {
			result <- awaitRestartGUIActivation(t.Context(), activated, run)
		}()
		synctest.Wait()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("activation failed: %v", err)
			}
		default:
			t.Error("successful activation waited for the live runtime to exit")
		}
	})
}

func TestGUICommandReportsServerResultOnce(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR", stateDir)
	disableRestartV3ForGUICompletionTest(t)
	pidportPath := filepath.Join(stateDir, "gui.pidport")
	lock, err := gui.AcquireSingleInstanceAt(pidportPath, 19123)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	lease := &guiCompletionLease{SingleInstanceLock: lock, released: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := newGuiCmdReal()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	// An invalid TCP port yields a bind error before opening a socket.
	err = startGuiServerWithStartup(cmd, ctx, cancel, lease, -1, true, true, false, false, pidportPath, nil)
	if err == nil || strings.Count(err.Error(), "bind 127.0.0.1:-1") != 1 {
		t.Fatalf("command error = %v; want one instance of the server bind error", err)
	}
	if n := lease.releases.Load(); n != 1 {
		t.Errorf("GUI lease release calls = %d; want 1", n)
	}
}
