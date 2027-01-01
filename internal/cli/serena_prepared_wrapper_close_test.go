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

func TestPreparedWrapperSettlementDoesNotRenewClosure(t *testing.T) {
	service, cancel := context.WithTimeout(t.Context(), time.Second)
	hard, _ := service.Deadline()
	cancel()
	settlement, finish := preparedSerenaSettlementContext(service)
	defer finish()
	if d, ok := settlement.Deadline(); !ok || !d.Equal(hard) || settlement.Err() != nil {
		t.Fatal("service cancellation changed the caller's hard deadline")
	}

	scope, _ := completedPreparedWrapperCloseTestScope(t)
	stop, stopNow := context.WithCancel(settlement)
	scope.deadline = hard
	stopNow()
	if err := scope.commitTerminal(stop, settlement); !errors.Is(err, context.Canceled) || scope.adapter.finishAttempted || scope.adapter.wrapperClose != nil {
		t.Fatalf("late stop reached terminal publication: %v", err)
	}
	if err := scope.receive(settlement).validate(settlement, scope.adapter); err == nil {
		t.Fatal("settlement revived late closure")
	}

	started := time.Now()
	unbounded, end := preparedSerenaSettlementContext(context.Background())
	defer end()
	limit := api.DefaultSerenaPreparationPolicy().CleanupLimit
	if deadline, ok := unbounded.Deadline(); !ok || deadline.Before(started.Add(limit)) || deadline.After(time.Now().Add(limit)) {
		t.Fatal("receipt must use the existing Serena cleanup allowance")
	}
}

func TestPreparedWrapperSettlementKeepsTimelyProofAfterStop(t *testing.T) {
	scope, ctx := completedPreparedWrapperCloseTestScope(t)
	stop, cancel := context.WithCancel(ctx)
	proof := scope.receive(stop)
	cancel()
	if err := proof.validate(ctx, scope.adapter); err != nil {
		t.Fatalf("lost timely receipt: %v", err)
	}
	// No host result exists in this test. It must reach the missing-host
	// check, never report success or treat the already received proof as late.
	if err := scope.commitTerminal(stop, ctx); err == nil || err.Error() != "SERENA_PREPARED_TERMINAL_SOURCE_UNDEFINED" || scope.adapter.finishAttempted {
		t.Fatalf("unexpected receipt outcome: %v", err)
	}
	if err := scope.commitTerminal(stop, stop); !errors.Is(err, context.Canceled) || scope.adapter.finishAttempted {
		t.Fatalf("expired publication entered persistent state: %v", err)
	}
}

// Model a deadline whose timer notification has not yet been delivered.
type delayedStopNotification struct {
	context.Context
	deadline time.Time
}

func (d delayedStopNotification) Deadline() (time.Time, bool) { return d.deadline, true }

func TestPreparedWrapperRejectsExpiredStopBeforeTimerNotification(t *testing.T) {
	scope, live := completedPreparedWrapperCloseTestScope(t)
	scope.deadline = time.Now().Add(-time.Second)
	overdue := delayedStopNotification{live, scope.deadline}
	if err := scope.receive(overdue).validate(live, scope.adapter); err == nil {
		t.Fatal("an expired stop was accepted before timer notification")
	}
}
