//go:build windows

package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"

	"golang.org/x/sys/windows"
)

type preparedWrapperBindErrnoAlias struct{}

func (preparedWrapperBindErrnoAlias) Error() string { return "synthetic bind errno alias" }
func (preparedWrapperBindErrnoAlias) Is(target error) bool {
	return target == windows.WSAEADDRINUSE
}

func TestPreparedWrapperExitRequiresDirectBindAndQualifiedClose(t *testing.T) {
	operation := func(op, call string, err error) error {
		return &net.OpError{Op: op, Net: "tcp", Err: &os.SyscallError{Syscall: call, Err: err}}
	}
	bindBusy := operation("listen", "bind", windows.WSAEADDRINUSE)
	closedErr := errors.New("synthetic cleanup failure")
	childErr := errors.New("child exited before Serve was received")
	descriptor := api.SupervisorDaemon{Server: "serena", Daemon: "prepared-test"}
	for _, tc := range []struct {
		name       string
		serveErr   error
		cause      error
		shutErr    error
		stopErr    error
		receiveErr error
		incomplete bool
		wantExit   bool
	}{
		{name: "clean_shutdown"},
		{name: "direct_bind_refused", serveErr: bindBusy, wantExit: true},
		{name: "late_direct_listen_refused", serveErr: operation("listen", "listen", windows.WSAEACCES), cause: childErr, wantExit: true},
		{name: "accept_same_busy_error", serveErr: operation("accept", "accept", windows.WSAEADDRINUSE)},
		{name: "accept_same_access_error", serveErr: operation("accept", "accept", windows.WSAEACCES)},
		{name: "socket_setup_same_error", serveErr: operation("listen", "socket", windows.WSAEACCES)},
		{name: "unattributed_errno", serveErr: windows.WSAEADDRINUSE},
		{name: "ambiguous_join", serveErr: errors.Join(bindBusy, childErr)},
		{name: "joined_errno_under_bind", serveErr: operation("listen", "bind", errors.Join(windows.WSAEADDRINUSE, closedErr))},
		{name: "custom_is_under_bind", serveErr: operation("listen", "bind", preparedWrapperBindErrnoAlias{})},
		{name: "different_bind_errno", serveErr: operation("listen", "bind", windows.WSAEINVAL)},
		{name: "shutdown_failed", serveErr: bindBusy, shutErr: closedErr},
		{name: "stop_failed", serveErr: bindBusy, stopErr: closedErr},
		{name: "consumer_refused", serveErr: bindBusy, receiveErr: closedErr},
		{name: "original_serve_worker_unsettled", serveErr: bindBusy, incomplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, ctx := completedPreparedWrapperCloseTestScope(t)
			scope.serveError = tc.serveErr
			scope.shutdownError = tc.shutErr
			scope.serveReceived = !tc.incomplete
			receiveErr := scope.receive(ctx).validate(ctx, scope.adapter)
			logPath := filepath.Join(t.TempDir(), "logs", "serena-prepared-test.log")
			result := reportPreparedSerenaWrapperResult(scope.result(tc.cause, tc.stopErr, errors.Join(receiveErr, tc.receiveErr)), descriptor, logPath)
			var exit *daemonBindRefusedExitError
			if got := errors.As(result, &exit); got != tc.wantExit {
				t.Fatalf("bind-refused exit=%t, want %t: %v", got, tc.wantExit, result)
			}
			if exit != nil && (exit.ExitCode() != exitBindRefused || !exit.IsMcphubForceExit()) {
				t.Fatalf("wrong existing bind-refused exit contract: %v", exit)
			}
			for _, err := range []error{tc.serveErr, tc.cause, tc.shutErr, tc.stopErr, tc.receiveErr, receiveErr} {
				if err != nil && !errors.Is(result, err) {
					t.Fatalf("lost original cause %v in %v", err, result)
				}
			}
			data, logErr := os.ReadFile(logPath)
			if !tc.wantExit {
				if !errors.Is(logErr, os.ErrNotExist) {
					t.Fatalf("unexpected prepared bind-refusal diagnostic: %q (%v)", data, logErr)
				}
				return
			}
			if logErr != nil {
				t.Fatalf("missing prepared bind-refusal diagnostic: %v", logErr)
			}
			log := string(data)
			if strings.Count(log, "[mcphub-launch-failure ") != 1 ||
				!strings.Contains(log, "server=serena daemon=prepared-test]") ||
				!strings.Contains(log, tc.serveErr.Error()) {
				t.Fatalf("expected one diagnostic with the original bind cause %v: %q", tc.serveErr, log)
			}
			if tc.cause != nil && !strings.Contains(log, tc.cause.Error()) {
				t.Fatalf("diagnostic lost the independent earlier cause %v: %q", tc.cause, log)
			}
		})
	}
}

// This fixture owns only the wrapper receipt. It supplies no native child,
// prepared package, Ready publication, or consumer-intent acceptance evidence.
func preparedWrapperReceiptScope(ctx context.Context) (*preparedWrapperServerScope, *preparedConsumerLifecycleAdapter) {
	adapter := &preparedConsumerLifecycleAdapter{}
	scope := &preparedWrapperServerScope{
		adapter: adapter, server: &http.Server{}, serveEntered: true,
		serveReceived: true, shutdownEntered: true, shutdownReceived: true,
	}
	scope.deadline, _ = ctx.Deadline()
	adapter.wrapper = scope
	return scope, adapter
}

func TestPreparedSerenaWrapperServeFailureReceipt(t *testing.T) {
	childExit := errors.New("controlled upstream exit")
	for _, tc := range []struct {
		name        string
		preReceived bool
		cause       error
	}{
		{name: "serve-before-shutdown", preReceived: true},
		{name: "service-before-serve"},
		{name: "child-exit-before-serve", cause: childExit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// Both endpoints belong to this test. The first listener stays open
			// while the real server attempts the same private loopback address.
			held, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			server := &http.Server{Addr: held.Addr().String()}
			defer server.Close()
			serve := make(chan error, 1)
			serveComplete := make(chan struct{})
			go func() {
				defer close(serveComplete)
				defer close(serve)
				serve <- server.ListenAndServe()
			}()
			// Keep the bind result available but unread in the late-receive
			// cases. Shutdown must not win before the real listen attempt.
			select {
			case <-serveComplete:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var first error
			if tc.preReceived {
				select {
				case first = <-serve:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			scope, adapter := preparedWrapperReceiptScope(ctx)
			scope.server, scope.serveDone = server, serve
			scope.shutdownDone = make(chan error, 1)
			stopCalls := 0
			var stopErr error
			scope.shutdownError, stopErr, scope.serveError, scope.shutdownReceived, scope.serveReceived = receivePreparedWrapperShutdown(ctx, server.Shutdown, server.Close, func(stopCtx context.Context) error {
				stopCalls++
				if stopCtx != ctx {
					return errors.New("wrapper renewed the cleanup context")
				}
				return nil
			}, scope.shutdownDone, serve, tc.preReceived, first)
			if stopErr != nil || scope.shutdownError != nil || stopCalls != 1 || !scope.shutdownReceived || !scope.serveReceived {
				t.Fatalf("wrapper workers did not settle: stop=%v shutdown=%v stopCalls=%d shutdownReceived=%v serveReceived=%v", stopErr, scope.shutdownError, stopCalls, scope.shutdownReceived, scope.serveReceived)
			}
			if !errors.Is(scope.serveError, windows.WSAEADDRINUSE) && !errors.Is(scope.serveError, windows.WSAEACCES) {
				t.Fatalf("private occupied address did not produce a bind refusal: %v", scope.serveError)
			}
			proof := scope.receive(ctx)
			receiveErr := proof.validate(ctx, adapter)
			if receiveErr != nil {
				t.Errorf("received Serve failure poisoned resource closure: %v (cause=%v)", receiveErr, scope.serveError)
			}
			cause := tc.cause
			if tc.preReceived {
				cause = first
			}
			result := scope.result(cause, stopErr, receiveErr)
			var exit forceExitFace
			if !errors.As(result, &exit) || exit.ExitCode() != exitBindRefused || !exit.IsMcphubForceExit() {
				t.Errorf("settled bind refusal lost its reallocation exit: %v", result)
			}
			if !errors.Is(result, scope.serveError) || tc.cause != nil && !errors.Is(result, tc.cause) {
				t.Errorf("final result lost the original cause: %v", result)
			}
			if scope.receive(ctx) != proof {
				t.Error("wrapper close observation was replayed")
			}
		})
	}
}

func TestPreparedSerenaWrapperCombinedCauses(t *testing.T) {
	scope := &preparedWrapperServerScope{}
	if err := scope.result(nil, nil, nil); err != nil {
		t.Fatalf("clean result: %v", err)
	}
	serve := &net.OpError{Op: "listen", Net: "tcp", Err: &os.SyscallError{Syscall: "bind", Err: windows.WSAEADDRINUSE}}
	shutdown, stop, receive, child := errors.New("shutdown"), errors.New("stop"), errors.New("receive"), errors.New("child exit")
	scope.serveError, scope.shutdownError = serve, shutdown
	result := scope.result(child, stop, receive)
	for _, cause := range []error{child, serve, shutdown, stop, receive} {
		if !errors.Is(result, cause) {
			t.Fatalf("missing %v in %v", cause, result)
		}
	}
	var exit forceExitFace
	if errors.As(result, &exit) {
		t.Fatal("incomplete cleanup authorized reallocation")
	}
}

func TestPreparedSerenaWrapperCloseRequiresCompleteReceipt(t *testing.T) {
	for _, name := range []string{
		"serve-not-received", "shutdown-not-entered", "shutdown-not-received",
		"shutdown-failed", "foreign-adapter", "different-deadline", "no-deadline", "canceled",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			scope, adapter := preparedWrapperReceiptScope(ctx)
			scope.serveError = &net.OpError{Op: "listen", Net: "tcp", Err: &os.SyscallError{Syscall: "bind", Err: windows.WSAEADDRINUSE}}
			switch name {
			case "serve-not-received":
				scope.serveReceived = false
			case "shutdown-not-entered":
				scope.shutdownEntered = false
			case "shutdown-not-received":
				scope.shutdownReceived = false
			case "shutdown-failed":
				scope.shutdownError = errors.New("controlled shutdown failure")
			case "foreign-adapter":
				adapter.wrapper = nil
			case "different-deadline":
				scope.deadline = scope.deadline.Add(time.Second)
			case "no-deadline":
				ctx = context.Background()
			case "canceled":
				cancel()
			}
			receiveErr := scope.receive(ctx).validate(ctx, adapter)
			if receiveErr == nil {
				t.Fatal("incomplete or foreign closure was accepted")
			}
			result := scope.result(nil, nil, receiveErr)
			var exit forceExitFace
			if errors.As(result, &exit) {
				t.Fatalf("unsettled consumer was made reallocation-safe: %v", result)
			}
			if !errors.Is(result, windows.WSAEADDRINUSE) || !errors.Is(result, receiveErr) {
				t.Fatalf("refusal lost bind or cleanup cause: %v", result)
			}
		})
	}
}

func TestPreparedSerenaWrapperReceiveRequiresWorkerEnd(t *testing.T) {
	for _, name := range []string{"missing-frame", "duplicate-frame", "frame-without-close"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			serve := make(chan error, 2)
			firstReceived := false
			var first error
			switch name {
			case "missing-frame":
				close(serve)
			case "duplicate-frame":
				serve <- windows.WSAEADDRINUSE
				serve <- windows.WSAEADDRINUSE
				close(serve)
			case "frame-without-close":
				firstReceived, first = true, windows.WSAEADDRINUSE
				defer close(serve)
			}
			scope, adapter := preparedWrapperReceiptScope(ctx)
			scope.shutdownDone = make(chan error, 1)
			var stopErr error
			scope.shutdownError, stopErr, scope.serveError, scope.shutdownReceived, scope.serveReceived = receivePreparedWrapperShutdown(ctx,
				func(context.Context) error { return nil }, func() error { return nil }, func(context.Context) error {
					if name == "frame-without-close" {
						cancel()
					}
					return nil
				}, scope.shutdownDone, serve, firstReceived, first)
			// Even the intentionally canceled case receives this test-owned
			// immediate shutdown worker before the test returns.
			for range scope.shutdownDone {
			}
			if scope.serveReceived || scope.serveError == nil {
				t.Fatalf("Serve completion manufactured: received=%v err=%v", scope.serveReceived, scope.serveError)
			}
			if name == "missing-frame" && !strings.Contains(scope.serveError.Error(), "SERENA_WRAPPER_WORKER_RESULT_MISSING") ||
				name == "duplicate-frame" && !strings.Contains(scope.serveError.Error(), "SERENA_WRAPPER_WORKER_RESULT_DUPLICATE") ||
				name == "frame-without-close" && !errors.Is(scope.serveError, context.Canceled) {
				t.Errorf("worker error lost: %v", scope.serveError)
			}
			receiveErr := scope.receive(ctx).validate(ctx, adapter)
			if receiveErr == nil {
				t.Fatal("incomplete worker released the wrapper receipt")
			}
			var exit forceExitFace
			if result := scope.result(nil, stopErr, receiveErr); errors.As(result, &exit) {
				t.Fatalf("incomplete worker authorized reallocation: %v", result)
			}
		})
	}
}
