//go:build windows

package cli

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
