// internal/gui/gui_exit_reason.go
//
// GUI exit-reason attribution. `mcphub gui`'s RunE converges every shutdown
// trigger — an OS signal (Ctrl-C / service stop), a tray Quit / Quit-and-
// stop-all click, or a restart-v3 self-restart's os.Exit(0) — on the SAME
// `stop()` context-cancel -> normal RunE return -> deferred supervisor-
// manager shutdown (or, for self-restart, deliberately bypasses that defer
// via os.Exit so the fleet survives the handoff). Without per-site
// instrumentation, an operator reading supervisor-events.log cannot tell a
// deliberate shutdown from an unexpected one, or a self-restart from a
// crash. EmitExitReasonEvent is the single owner of that one diagnostic row.
package gui

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
)

// guiExitReasonEmitTimeout bounds EmitExitReasonEvent so a caller on an
// os.Exit-bound path (no defers run — see RequestSelfRestartExit in
// gui_self_restart.go) can call it SYNCHRONOUSLY immediately before exiting
// without risking an unbounded hang on a wedged supervisor-events.log flock.
const guiExitReasonEmitTimeout = 2 * time.Second

// GUIExitReason is the machine-filterable discriminator recorded on the
// single gui-exit-reason event every call site below converges on. Kept as
// a named type (not a bare string) so every call site is forced through one
// of the constants here rather than inventing a fresh literal.
type GUIExitReason string

const (
	GUIExitReasonSIGINT             GUIExitReason = "sigint"
	GUIExitReasonSIGTERM            GUIExitReason = "sigterm"
	GUIExitReasonTrayQuit           GUIExitReason = "tray-quit"
	GUIExitReasonTrayQuitAndStopAll GUIExitReason = "tray-quit-and-stop-all"
	GUIExitReasonSelfRestart        GUIExitReason = "self-restart-v3"
)

// exitReasonOnce is the process-wide first-trigger-wins guard (P2-5 review
// fix). A `mcphub gui` process exits exactly once, so at most one of its
// several possible triggers (an OS signal, a tray Quit/QuitAndStopAll click,
// a restart-v3 self-restart) is the TRUE reason; without this guard a signal
// racing a tray click (or any other pair of triggers firing close together
// during a fast shutdown) would each independently call EmitExitReasonEvent
// and write two conflicting rows for one shutdown. Reset only via
// ResetExitReasonDedupForTest — production never resets it.
var exitReasonOnce sync.Once
var exitReasonError error

// EmitExitReasonEvent records, AT MOST ONCE per process and as a bounded
// best-effort row in supervisor-events.log, WHICH trigger began a
// `mcphub gui` process's exit. EmitExitReasonEvent is the single owner of
// this invariant across every call site — internal/cli/gui.go's signal
// observer and tray Quit/QuitAndStopAll handlers, and this package's own
// RequestSelfRestartExit — so first-trigger-wins dedup lives here exactly
// once rather than being re-implemented at each call site (C1: one owner
// per cross-cutting invariant). The FIRST call in the process actually
// writes the row; every later call (any reason, any call site) is a silent
// no-op.
//
// Best-effort: an unresolvable state dir or a wedged event-log flock is
// silently swallowed (mirrors emitLivenessEvent's polarity in
// internal/cli/supervise_ensure_alive.go) — this is an observability aid,
// never a gate, and MUST NOT delay or fail the exit it is describing beyond
// the bounded guiExitReasonEmitTimeout.
func EmitExitReasonEvent(reason GUIExitReason, extra map[string]any) {
	_ = EmitExitReasonEventObserved(reason, extra)
}

// EmitExitReasonEventObserved retains the original first-trigger outcome.
// Intentional Quit receives it without making the event log its policy store.
func EmitExitReasonEventObserved(reason GUIExitReason, extra map[string]any) error {
	exitReasonOnce.Do(func() {
		exitReasonError = emitExitReasonEventOnce(reason, extra)
	})
	return exitReasonError
}

func emitExitReasonEventOnce(reason GUIExitReason, extra map[string]any) error {
	body := extra
	if body == nil {
		body = map[string]any{}
	}
	body["reason"] = string(reason)
	return emitGUIExitLifecycleEvent(api.SupervisorEvent{
		Severity: api.SupervisorEventSeverityInfo,
		Source:   api.SupervisorEventSourceLifecycle,
		Event:    "gui-exit-reason",
		Body:     body,
	}, time.Now().Add(guiExitReasonEmitTimeout))
}

func emitGUIExitLifecycleEvent(event api.SupervisorEvent, deadline time.Time) (err error) {
	stateDir, err := api.DaemonStateDirReadOnly()
	if err != nil {
		return err
	}
	logger, err := api.OpenSupervisorEventLog(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, logger.Close()) }()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	pending, err := logger.EmitWithTimeoutTracked(event, remaining)
	if pending != nil {
		// Observe a completion that has already arrived while preserving time
		// for the caller's settlement notice. Never start a second append.
		return pending.Wait(0)
	}
	return err
}

// ResetExitReasonDedupForTest clears the process-wide first-trigger-wins
// guard so a test can exercise EmitExitReasonEvent's per-reason round-trip
// (or the dedup itself) more than once in the same test binary. Production
// code never calls this. Test-only — mirrors ResetRestartV3ResolvedForTest's
// exported-from-a-production-file pattern (gui_restart_gate.go) so a test in
// THIS package can reset the guard between cases without a private
// per-file copy.
func ResetExitReasonDedupForTest() {
	exitReasonOnce = sync.Once{}
	exitReasonError = nil
}

// emitExitReasonEventFn is the injectable SEAM for RequestSelfRestartExit's
// synchronous attribution contract (residual 3(b) review fix — "directly
// test the self-restart synchronous attribution contract"). Production
// resolves to the package's own EmitExitReasonEvent; a test substitutes a
// recording fake so RequestSelfRestartExit's call ORDER (emit strictly
// before the os.Exit-bound seam) is directly assertable without touching a
// real supervisor-events.log or a real process exit. Mirrors
// selfRestartExitFn's sibling seam immediately above/below it in
// gui_self_restart.go. Production callers MUST NOT reassign this var
// directly.
var emitExitReasonEventFn = EmitExitReasonEvent
