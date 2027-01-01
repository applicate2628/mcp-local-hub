package gui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/api"
)

func TestGUIExitReasonObservedRetainsFirstSinkFailure(t *testing.T) {
	ResetExitReasonDedupForTest()
	t.Cleanup(ResetExitReasonDedupForTest)
	path := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(path, []byte("controlled fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := api.SetDaemonStateRootForTest(path)
	t.Cleanup(restore)
	first := EmitExitReasonEventObserved(GUIExitReasonTrayQuit, nil)
	if first == nil {
		t.Fatal("sink failure was hidden")
	}
	if second := EmitExitReasonEventObserved(GUIExitReasonTrayQuitAndStopAll, nil); second != first {
		t.Fatalf("first outcome replaced: %v / %v", first, second)
	}
}

// TestEmitExitReasonEvent_WritesBoundedRow proves EmitExitReasonEvent writes
// the expected gui-exit-reason row (event name + machine-filterable reason
// field) to supervisor-events.log, redirected to a temp state dir via the
// same api.SetDaemonStateRootForTest seam supervise_ensure_alive_test.go
// uses — this test never touches the developer's real %LOCALAPPDATA%.
//
// Resets the process-wide first-trigger-wins guard (P2-5 review fix) before
// and after so this test's outcome never depends on whether an earlier test
// in this binary already emitted a (dedup-consuming) row.
func TestEmitExitReasonEvent_WritesBoundedRow(t *testing.T) {
	ResetExitReasonDedupForTest()
	t.Cleanup(ResetExitReasonDedupForTest)

	stateDir := t.TempDir()
	restore := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restore)

	EmitExitReasonEvent(GUIExitReasonTrayQuit, map[string]any{"extra_field": "present"})

	raw, err := os.ReadFile(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
	if err != nil {
		t.Fatalf("read supervisor-events.log: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"event":"gui-exit-reason"`) {
		t.Fatalf("missing gui-exit-reason event: %s", body)
	}
	if !strings.Contains(body, `"reason":"tray-quit"`) {
		t.Fatalf("missing tray-quit reason: %s", body)
	}
	if !strings.Contains(body, `"extra_field":"present"`) {
		t.Fatalf("caller-supplied body field was dropped: %s", body)
	}
}

// TestEmitExitReasonEvent_EachReasonIsDistinct is a light sweep over the
// full GUIExitReason vocabulary confirming each constant round-trips as its
// own distinct reason string (guards against two constants accidentally
// sharing a value, which would make supervisor-events.log un-attributable).
//
// Each reason gets its own subtest with its own reset of the first-trigger-
// wins guard (P2-5 review fix): EmitExitReasonEvent now writes AT MOST ONE
// row per process, so testing five DIFFERENT reasons round-trip
// independently requires resetting the guard between them — a single
// process-wide sweep (the pre-fix shape of this test) would otherwise only
// ever observe the first reason's row.
func TestEmitExitReasonEvent_EachReasonIsDistinct(t *testing.T) {
	reasons := []GUIExitReason{
		GUIExitReasonSIGINT,
		GUIExitReasonSIGTERM,
		GUIExitReasonTrayQuit,
		GUIExitReasonTrayQuitAndStopAll,
		GUIExitReasonSelfRestart,
	}
	seen := map[GUIExitReason]bool{}
	for _, r := range reasons {
		if seen[r] {
			t.Fatalf("duplicate GUIExitReason value %q", r)
		}
		seen[r] = true

		t.Run(string(r), func(t *testing.T) {
			ResetExitReasonDedupForTest()
			t.Cleanup(ResetExitReasonDedupForTest)

			stateDir := t.TempDir()
			restore := api.SetDaemonStateRootForTest(stateDir)
			t.Cleanup(restore)

			EmitExitReasonEvent(r, nil)

			raw, err := os.ReadFile(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
			if err != nil {
				t.Fatalf("read supervisor-events.log: %v", err)
			}
			needle := `"reason":"` + string(r) + `"`
			if !strings.Contains(string(raw), needle) {
				t.Fatalf("missing row for reason %q; log=%s", r, raw)
			}
		})
	}
}

// TestEmitExitReasonEvent_FirstTriggerWins reproduces the P2-5 review
// finding directly: a signal racing a tray Quit (or any other pair of
// triggers) must never produce two conflicting exit-reason rows for one
// process's shutdown. Two DIFFERENT reasons are emitted back-to-back with
// NO reset between them (simulating the race — whichever trigger's
// EmitExitReasonEvent call happens to run first inside the real process);
// only the first must land.
//
// MUTATION: remove the exitReasonOnce.Do wrapper in EmitExitReasonEvent
// (call emitExitReasonEventOnce directly) — both reasons would then be
// written and this test's "second reason must be ABSENT" assertion fails.
func TestEmitExitReasonEvent_FirstTriggerWins(t *testing.T) {
	ResetExitReasonDedupForTest()
	t.Cleanup(ResetExitReasonDedupForTest)

	stateDir := t.TempDir()
	restore := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restore)

	EmitExitReasonEvent(GUIExitReasonSIGINT, nil)
	EmitExitReasonEvent(GUIExitReasonTrayQuit, nil) // races the first trigger; must be a no-op

	raw, err := os.ReadFile(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
	if err != nil {
		t.Fatalf("read supervisor-events.log: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"reason":"sigint"`) {
		t.Fatalf("first trigger's row is missing; log=%s", body)
	}
	if strings.Contains(body, `"reason":"tray-quit"`) {
		t.Fatalf("second (racing) trigger ALSO wrote a row — first-trigger-wins dedup did not fire; log=%s", body)
	}
	// Exactly one gui-exit-reason line, not two.
	if got := strings.Count(body, `"event":"gui-exit-reason"`); got != 1 {
		t.Fatalf("gui-exit-reason row count = %d, want exactly 1; log=%s", got, body)
	}
}

func TestRestartV3_ReleaseFailureIsReportedBeforeNonzeroExitAfterSignal(t *testing.T) {
	ResetExitReasonDedupForTest()
	t.Cleanup(ResetExitReasonDedupForTest)
	stateDir := t.TempDir()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	if err := EmitExitReasonEventObserved(GUIExitReasonSIGINT, nil); err != nil {
		t.Fatalf("emit the prior signal attribution: %v", err)
	}
	priorExit := selfRestartExitFn
	t.Cleanup(func() { selfRestartExitFn = priorExit })
	exits := 0
	selfRestartExitFn = func(code int) {
		exits++
		if code != 1 {
			t.Errorf("unconfirmed release exit code=%d, want 1", code)
		}
		raw, err := os.ReadFile(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
		if err != nil {
			t.Fatalf("read durable diagnostic before the exit seam: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], `"reason":"sigint"`) ||
			!strings.Contains(lines[1], `"event":"gui-restart-parent-lease-release-unconfirmed"`) ||
			!strings.Contains(lines[1], `"severity":"error"`) ||
			!strings.Contains(lines[1], `"operation":"release-parent-lease"`) ||
			!strings.Contains(lines[1], `"outcome":"unconfirmed"`) {
			t.Errorf("expected exactly the signal attribution and independent error, got %s", raw)
		}
	}
	if err := ReportRestartParentLeaseReleaseFailure(nil); err != nil {
		t.Fatalf("release diagnostic error=%v", err)
	}
	RequestSelfRestartReleaseFailureExit()
	if exits != 1 {
		t.Fatalf("exit calls=%d", exits)
	}
}

type recordingRestartDiagnosticWriter struct {
	strings.Builder
	deadline    time.Time
	deadlineErr error
	writes      int
}

func (w *recordingRestartDiagnosticWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return w.deadlineErr
}

func (w *recordingRestartDiagnosticWriter) Write(data []byte) (int, error) {
	w.writes++
	return w.Builder.Write(data)
}

func TestRestartV3_ReleaseDiagnosticUsesOnlyBoundedFallbackWhenLogUnavailable(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "unavailable-event-directory")
	if err := os.WriteFile(blocked, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.SetDaemonStateRootForTest(blocked))
	t.Run("supported writer", func(t *testing.T) {
		fallback := &recordingRestartDiagnosticWriter{}
		started := time.Now()
		err := ReportRestartParentLeaseReleaseFailure(fallback)
		if err == nil || !strings.Contains(err.Error(), "log settlement unconfirmed") || fallback.writes != 1 || !fallback.deadline.After(started) ||
			fallback.deadline.After(time.Now().Add(guiExitReasonEmitTimeout)) {
			t.Fatalf("fallback result=%v writes=%d deadline=%v", err, fallback.writes, fallback.deadline)
		}
		body := fallback.String()
		if !strings.Contains(body, "gui-restart-parent-lease-release-unconfirmed") ||
			!strings.Contains(body, "settle-diagnostic-log-append") || !strings.Contains(body, "unconfirmed") ||
			strings.Contains(body, "hidden-lease.lock") {
			t.Fatalf("fallback diagnostic=%q", body)
		}
	})
	t.Run("deadline unavailable", func(t *testing.T) {
		fallback := &recordingRestartDiagnosticWriter{deadlineErr: os.ErrNoDeadline}
		err := ReportRestartParentLeaseReleaseFailure(fallback)
		if err == nil || !strings.Contains(err.Error(), "delivery unconfirmed") || fallback.writes != 0 {
			t.Fatalf("fallback result=%v writes=%d, want explicitly unconfirmed", err, fallback.writes)
		}
	})
	t.Run("writer does not support deadlines", func(t *testing.T) {
		var fallback strings.Builder
		err := ReportRestartParentLeaseReleaseFailure(&fallback)
		if err == nil || !strings.Contains(err.Error(), "delivery unconfirmed") || fallback.Len() != 0 {
			t.Fatalf("fallback result=%v bytes=%d, want explicitly unconfirmed", err, fallback.Len())
		}
	})
}

func TestRestartV3_ReleaseDiagnosticSeparatesBusyAndReleaseOnlyLogSettlement(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			stateDir := t.TempDir()
			t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
			path := filepath.Join(stateDir, api.SupervisorEventLogFileLeaf)
			wantID := "gui-restart-diagnostic-log-release-unconfirmed"
			wantError := api.ErrSupervisorEventReleaseFailed
			if busy {
				lock := flock.New(path + ".lock")
				if err := lock.Lock(); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = lock.Unlock() }()
				wantID = "gui-restart-diagnostic-log-delivery-unconfirmed"
				wantError = api.ErrSupervisorEventEmitTimeout
			} else {
				t.Cleanup(api.SetSupervisorEventUnlockFnForTest(func(log *api.SupervisorEventLog) error {
					if err := api.ReleaseSupervisorEventFlockForTest(log); err != nil {
						return err
					}
					return errors.New("synthetic release failure at R:\\private\\synthetic-private-log.lock")
				}))
			}
			fallback := &recordingRestartDiagnosticWriter{}
			priorExit := selfRestartExitFn
			t.Cleanup(func() { selfRestartExitFn = priorExit })
			exits := 0
			selfRestartExitFn = func(code int) {
				exits++
				if code != 1 || fallback.writes != 1 {
					t.Errorf("failure exit code=%d followed %d completed settlement notices", code, fallback.writes)
				}
			}
			coordinator := &RestartCoordinator{deps: RestartCoordinatorDependencies{
				ReportReleaseFailure: func(error) error { return ReportRestartParentLeaseReleaseFailure(fallback) },
				ExitReleaseFailure:   RequestSelfRestartReleaseFailureExit,
			}}
			leaseErr := errors.New("synthetic parent release failure")
			result := coordinator.exitAfterUnconfirmedParentRelease(leaseErr, nil, nil)
			err := result.Err
			if exits != 1 || result.ParentLeaseReleased || !errors.Is(err, leaseErr) {
				t.Errorf("coordinator result=%+v exit count=%d", result, exits)
			}
			text := fallback.String()
			if !errors.Is(err, wantError) || fallback.writes != 1 ||
				!strings.Contains(text, wantID) || strings.Contains(text, "synthetic-private-log.lock") ||
				strings.Contains(text, "operation release-parent-lease, outcome unconfirmed") {
				t.Errorf("primary settlement=%v fallback writes=%d notice=%q", err, fallback.writes, text)
			}
			raw, readErr := os.ReadFile(path)
			if busy {
				if !os.IsNotExist(readErr) {
					t.Errorf("busy primary performed an append: %s, %v", raw, readErr)
				}
			} else if readErr != nil || strings.Count(string(raw), `"event":"gui-restart-parent-lease-release-unconfirmed"`) != 1 {
				t.Errorf("release-only fault did not retain exactly one original event: %s, %v", raw, readErr)
			}
		})
	}
}
