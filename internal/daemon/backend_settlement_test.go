package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func retainedStdioSettlement(t *testing.T, result StdioHostSettlement) *StdioHost {
	t.Helper()
	host, err := NewStdioHost(HostConfig{Command: "test-fixture-never-spawn"})
	if err != nil {
		t.Fatal(err)
	}
	original := newStdioOriginalLifecycle()
	original.stopStarted = true
	original.terminal = result
	close(original.stopDone)
	host.original = original
	return host
}

func TestStdioBackendRetainsIncompleteOriginalStop(t *testing.T) {
	cause := errors.New("fixture root release unconfirmed")
	host := retainedStdioSettlement(t, StdioHostSettlement{Pending: true, CleanupError: cause})
	wrapper := &mcpLanguageServerStdio{}
	language := &goplsMCPStdio{}
	wrapper.host, language.host = host, host
	for _, lifecycle := range []BackendLifecycle{wrapper, language} {
		t.Run(lifecycle.Kind(), func(t *testing.T) {
			for attempt := range 2 {
				if err := lifecycle.Stop(); !errors.Is(err, cause) {
					t.Errorf("Stop attempt %d returned %v, want original settlement failure", attempt, err)
				}
			}
			endpoint, err := lifecycle.Materialize(context.Background())
			if endpoint != nil || !errors.Is(err, cause) {
				t.Fatalf("Materialize during incomplete settlement = (%v, %v)", endpoint, err)
			}
		})
	}
}

type failedHandshakeInput struct{ err error }

func (i failedHandshakeInput) Write([]byte) (int, error) { return 0, i.err }
func (failedHandshakeInput) Close() error                { return nil }

func TestStdioBackendHandshakeKeepsBothCauses(t *testing.T) {
	handshakeErr := errors.New("fixture initialize write failed")
	cleanupErr := errors.New("fixture reader not joined")
	host := retainedStdioSettlement(t, StdioHostSettlement{Pending: true, CleanupError: cleanupErr})
	host.stdin = failedHandshakeInput{err: handshakeErr}
	backend := &mcpLanguageServerStdio{}
	backend.host = host

	endpoint, err := backend.handshakeLocked(context.Background(), time.Second)
	if endpoint != nil || !errors.Is(err, handshakeErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("handshake = (%v, %v), want both original causes", endpoint, err)
	}
	if err := backend.Stop(); !errors.Is(err, cleanupErr) {
		t.Fatalf("Stop after failed handshake = %v, want cleanup cause", err)
	}
	endpoint, err = backend.Materialize(context.Background())
	if endpoint != nil || !errors.Is(err, cleanupErr) {
		t.Fatalf("Materialize after failed handshake = (%v, %v), want unresolved host", endpoint, err)
	}
}

func TestStdioBackendAllowsReplacementAfterCompleteSettlement(t *testing.T) {
	result := StdioHostSettlement{
		NoNativeAttempt: true, JobClosed: true, FilesClosed: true, ReadersJoined: true,
		WritersJoined: true, WatcherJoined: true, LifetimeJoined: true, LogClosed: true,
	}
	rootErr := errors.New("fixture root observation error after settlement")
	result.RootWait.Error = rootErr
	backend := &mcpLanguageServerStdio{}
	backend.host = retainedStdioSettlement(t, result)

	for attempt := range 2 {
		if err := backend.Stop(); !errors.Is(err, rootErr) {
			t.Fatalf("Stop attempt %d = %v, want retained root error", attempt, err)
		}
	}
	if endpoint, err := backend.Materialize(context.Background()); endpoint != nil || !IsMissingBinaryErr(err) {
		t.Fatalf("Materialize after settlement = (%v, %v), want normal command preflight", endpoint, err)
	}
}

func TestLazyProxyFailedReapDoesNotReplaceUnsettledHost(t *testing.T) {
	for _, path := range []string{"idle", "send-failure", "probation"} {
		t.Run(path, func(t *testing.T) {
			cause := errors.New("fixture original reader still pending")
			backend := &mcpLanguageServerStdio{}
			backend.host = retainedStdioSettlement(t, StdioHostSettlement{Pending: true, CleanupError: cause})
			proxy, regPath := newTestProxy(t, "mcp-language-server", nil)
			proxy.cfg.Lifecycle = backend
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			_, generation, err := proxy.ensureMaterialized(ctx)
			if err != nil {
				t.Fatal(err)
			}
			proxy.endBackendRequest()
			switch path {
			case "idle":
				proxy.cfg.IdleBackendTTL = time.Second
				proxy.reapIdleBackend(time.Now().Add(time.Minute))
			case "send-failure":
				proxy.onSendFailure(generation, errors.New("fixture send failure"))
			case "probation":
				proxy.reapWedgedProbation(time.Now().Add(2 * proxy.cfg.ColdStartMaxProbation))
			}
			if entry := readEntry(t, regPath); entry.Lifecycle != api.LifecycleFailed || !strings.Contains(entry.LastError, cause.Error()) {
				t.Fatalf("registry after failed reap = %s, %q", entry.Lifecycle, entry.LastError)
			}
			endpoint, _, err := proxy.ensureMaterialized(ctx)
			if endpoint != nil || !errors.Is(err, cause) {
				t.Fatalf("replacement request = (%v, %v), want original pending result", endpoint, err)
			}
			if err := proxy.Stop(ctx); !errors.Is(err, cause) {
				t.Fatalf("proxy Stop = %v, want original pending result", err)
			}
		})
	}
}

type delayedSettlementLifecycle struct {
	fakeLifecycle
	entered, release chan struct{}
	calls            atomic.Int32
	err              error
}

func (f *delayedSettlementLifecycle) Stop() error {
	if f.calls.Add(1) == 1 {
		close(f.entered)
	}
	<-f.release
	return f.err
}

func TestLazyProxyStopJoinsRetainedBackendSettlement(t *testing.T) {
	lifecycle := &delayedSettlementLifecycle{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		err:     errors.New("fixture backend still unsettled"),
	}
	release := sync.OnceFunc(func() { close(lifecycle.release) })
	defer release()
	proxy, _ := newTestProxy(t, "mcp-language-server", nil)
	proxy.cfg.Lifecycle = lifecycle

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	first := make(chan error, 1)
	go func() { first <- proxy.Stop(firstCtx) }()
	select {
	case <-lifecycle.entered:
	case <-time.After(time.Second):
		t.Fatal("original backend stop not reached")
	}
	cancelFirst()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first Stop = %v, want bounded receiver cancellation", err)
	}
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	cancelSecond()
	if err := proxy.Stop(secondCtx); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop before original settlement = %v, want bounded receiver cancellation", err)
	}
	release()
	finalCtx, cancelFinal := context.WithTimeout(context.Background(), time.Second)
	defer cancelFinal()
	for attempt := range 2 {
		if err := proxy.Stop(finalCtx); !errors.Is(err, lifecycle.err) {
			t.Errorf("Stop after settlement %d = %v, want original backend error", attempt, err)
		}
	}
	if count := lifecycle.calls.Load(); count != 1 {
		t.Fatalf("backend Stop invoked %d times, want one", count)
	}
}
