package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func completedPreparedWrapperCloseTestScope(t *testing.T) (*preparedWrapperServerScope, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	deadline, _ := ctx.Deadline()
	scope := &preparedWrapperServerScope{
		server:           &http.Server{},
		serveEntered:     true,
		serveReceived:    true,
		shutdownEntered:  true,
		shutdownReceived: true,
		deadline:         deadline,
	}
	scope.adapter = &preparedConsumerLifecycleAdapter{wrapper: scope}
	return scope, ctx
}

func TestPreparedWrapperCloseProofSeparatesServeOutcome(t *testing.T) {
	serveFailure := errors.New("synthetic Serve failure")
	shutdownFailure := errors.New("synthetic Shutdown failure")
	for _, tc := range []struct {
		name       string
		serveErr   error
		shutErr    error
		incomplete bool
		wantClose  bool
	}{
		{name: "completed_serve_failure", serveErr: serveFailure, wantClose: true},
		{name: "completed_clean", wantClose: true},
		{name: "shutdown_failure", serveErr: serveFailure, shutErr: shutdownFailure},
		{name: "serve_worker_not_received", serveErr: serveFailure, incomplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, ctx := completedPreparedWrapperCloseTestScope(t)
			scope.serveError = tc.serveErr
			scope.shutdownError = tc.shutErr
			scope.serveReceived = !tc.incomplete
			proof := scope.receive(ctx)
			if err := proof.validate(ctx, scope.adapter); (err == nil) != tc.wantClose {
				t.Fatalf("wrapper close qualified=%t, want %t: %v (proof cause: %v)", err == nil, tc.wantClose, err, proof.err)
			}
			if scope.serveError != tc.serveErr {
				t.Fatalf("Serve cause lost: got %v, want %v", scope.serveError, tc.serveErr)
			}
			if tc.shutErr != nil && !errors.Is(proof.err, tc.shutErr) {
				t.Fatalf("close proof lost Shutdown cause: %v", proof.err)
			}
		})
	}
}

func TestPreparedWrapperBindRefusalDiagnostic(t *testing.T) {
	// This fixture supplies the already-classified result; Windows tests own
	// the real raw-errno and original-close qualification.
	bindCause := errors.New("synthetic native bind refusal")
	earlierCause := errors.New("synthetic child failure before Serve receipt")
	result := errors.Join(earlierCause, &daemonBindRefusedExitError{err: bindCause})
	descriptor := api.SupervisorDaemon{Server: "serena", Daemon: "prepared-test"}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "qualified.log")

	if got := reportPreparedSerenaWrapperResult(result, descriptor, logPath); got != result {
		t.Fatalf("reported result = %v, want the original %v", got, result)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("missing prepared bind-refusal diagnostic: %v", err)
	}
	log := string(data)
	if strings.Count(log, "[mcphub-launch-failure ") != 1 ||
		!strings.Contains(log, "server=serena daemon=prepared-test]") ||
		!strings.Contains(log, bindCause.Error()) ||
		!strings.Contains(log, earlierCause.Error()) {
		t.Fatalf("expected one diagnostic containing both original causes: %q", log)
	}

	// Identical text without the qualified exit marker stays on the ordinary
	// error path and must not be sent to the special launch-log path.
	ordinary := errors.New(result.Error())
	ordinaryPath := filepath.Join(dir, "ordinary.log")
	if got := reportPreparedSerenaWrapperResult(ordinary, descriptor, ordinaryPath); got != ordinary {
		t.Fatalf("ordinary result = %v, want %v", got, ordinary)
	}
	if _, err := os.Stat(ordinaryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary error unexpectedly reached the bind diagnostic: %v", err)
	}
}
