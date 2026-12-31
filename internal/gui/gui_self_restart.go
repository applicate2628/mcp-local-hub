// internal/gui/gui_self_restart.go
//
// POST /api/gui/restart — make the GUI HTTP listener re-exec ITSELF with
// a clean single-instance-lock HANDOFF.
//
// Why this is distinct from POST /api/supervisor/restart:
//
//   - /api/supervisor/restart kills + respawns the SUPERVISOR (and its
//     daemon children). It does NOT touch the GUI HTTP listener.
//   - A GUI-port change (gui_server.port) or a GUI-binary swap is a
//     GUI-LISTENER concern: the running listener is bound to the old
//     port / runs the old binary, and only relaunching the `mcphub gui`
//     PROCESS itself picks up the change. Before this endpoint the only
//     way to do that was to close the tray/window and reopen the app by
//     hand (see SectionGuiServer.tsx restart-required badges).
//
// The handoff problem (why this is delicate — it touches the
// single-instance lock):
//
//   The GUI owns the single-instance flock on <pidport>.lock. A freshly
//   spawned `mcphub gui` child acquires that lock with a SINGLE,
//   non-retrying TryLock() (see acquireSingleInstanceAt). If the parent
//   still holds the lock when the child boots, the child gets
//   ErrSingleInstanceBusy ONCE, handshakes (activate-window) with the
//   dying parent, and EXITS without ever starting a server — leaving NO
//   GUI running once the parent exits. There is no second attempt.
//
//   The v3 coordinator owns the safe handoff: it writes the authenticated
//   marker, starts a retained replacement child carrying a structured
//   MCPHUB_GUI_SELF_RESTART_HANDOFF value, and releases or terminates that
//   exact child according to the four-phase protocol. The child performs a
//   bounded acquire against the recorded handoff instead of relying on the
//   unsafe v1 spawn-and-exit race.
//
//   os.Exit (rather than triggering the cobra stop() context) is
//   deliberate: the GUI's normal return path runs a deferred
//   manager.Stop() that tears down the supervisor + its ~14 daemon
//   children. A self-RESTART must NOT kill the fleet — the child adopts
//   the still-live supervisor. os.Exit skips that defer, so the
//   supervisor survives and the flock is released by process death.
//
// The v3 spawn and process-exit boundaries remain seam-driven so tests never
// spawn a real process or exit the test binary.

package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
	processowner "mcp-local-hub/internal/process"
)

// SelfRestartHandoffEnv is the env var the parent sets on the spawned
// child to request the bounded lock-acquire retry. The child
// (internal/cli/gui.go) reads it; an absent/empty value means "normal
// single-shot acquire" (the default for every other launch path).
const SelfRestartHandoffEnv = "MCPHUB_GUI_SELF_RESTART_HANDOFF"

// guiSelfRestartResponse reports the spawn outcome. `spawned` false with
// a non-empty `spawn_error` means the child was NOT launched and the
// parent will NOT exit (so the operator is never left with no GUI).
type guiSelfRestartResponse struct {
	// HandoffID and Generation identify a gate-ON v3 handoff.
	HandoffID  string       `json:"handoff_id,omitempty"`
	Generation string       `json:"generation,omitempty"`
	Phase      HandoffPhase `json:"phase,omitempty"`
	// Spawned reports whether the replacement `mcphub gui` child started.
	Spawned bool `json:"spawned"`
	// SpawnedPID is the replacement child PID, or 0 when spawn failed.
	SpawnedPID int `json:"spawned_pid"`
	// SpawnError carries the spawn failure diagnostic, empty on success.
	SpawnError string `json:"spawn_error,omitempty"`
	// Restarting reports whether the parent is about to exit to hand off
	// the lock. True only when Spawned is true.
	Restarting bool `json:"restarting"`
	OldPort    int  `json:"old_port,omitempty"`
	TargetPort int  `json:"target_port,omitempty"`
}

// registerGUISelfRestartRoutes wires POST /api/gui/restart. Same-origin
// guarded exactly like /api/supervisor/restart.
func registerGUISelfRestartRoutes(s *Server) {
	s.mux.HandleFunc("/api/gui/restart", s.requireSameOrigin(s.guiSelfRestartHandler))
}

func (s *Server) guiSelfRestartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.cfg.RestartV3Enabled {
		writeAPIError(
			w,
			errors.New("automatic GUI restart is disabled; restart the GUI manually"),
			http.StatusServiceUnavailable,
			"GUI_RESTART_UNAVAILABLE",
		)
		return
	}
	s.guiRestartV3Handler(w)
}

const parentLeaseReleaseFailureID = "gui-restart-parent-lease-release-unconfirmed"

// Restart diagnostics expose operation and proof without formatting internal
// filesystem or process errors. The error wrapper keeps those causes available
// to protocol callers through errors.Is and errors.As.
type restartFailureDiagnostic struct {
	failureID string
	operation string
	outcome   string
}

func (d restartFailureDiagnostic) message() string {
	return fmt.Sprintf("GUI restart settlement failed (%s, operation %s, outcome %s)", d.failureID, d.operation, d.outcome)
}

func (d restartFailureDiagnostic) addFields(body map[string]any) {
	body["error"] = d.message()
	body["failure_id"] = d.failureID
	body["operation"] = d.operation
	body["outcome"] = d.outcome
}

func (d restartFailureDiagnostic) wrap(cause error) error {
	return &restartDiagnosticError{diagnostic: d, cause: cause}
}

type restartDiagnosticError struct {
	diagnostic restartFailureDiagnostic
	cause      error
}

func (e *restartDiagnosticError) Error() string { return e.diagnostic.message() }
func (e *restartDiagnosticError) Unwrap() error { return e.cause }

func markerRestartDiagnostic(operation string, applied bool, cause error) restartFailureDiagnostic {
	switch operation {
	case "begin", "reserve", "commit", "interrupt", "interrupt-from-owned-free-probe", "read", "clear":
	case "clear-after-proved-pre-release-rollback":
		operation = "clear"
	default:
		operation = "marker"
	}
	d := restartFailureDiagnostic{failureID: string(HandoffMarkerFailureWrite), operation: operation, outcome: "not-applied"}
	switch {
	case errors.Is(cause, errHandoffMarkerRecordRelease):
		d.failureID = "gui-restart-marker-release-unconfirmed"
	case errors.Is(cause, errHandoffMarkerWriteUncertain):
		d.failureID = "gui-restart-marker-write-unconfirmed"
	case errors.Is(cause, ErrHandoffMarkerCASMismatch):
		d.failureID = string(HandoffMarkerFailureCAS)
	case operation == "read":
		d.failureID = string(HandoffMarkerFailureRead)
	}
	if applied {
		d.outcome = "applied"
	} else if errors.Is(cause, errHandoffMarkerWriteUncertain) || operation == "read" {
		d.outcome = "unconfirmed"
	}
	return d
}

// RestartMarkerSettlementError projects a marker error while preserving the
// original cause. The caller supplies whether the store proved the mutation.
func RestartMarkerSettlementError(operation string, applied bool, cause error) error {
	return markerRestartDiagnostic(operation, applied, cause).wrap(cause)
}

// RestartProbeLeaseReleaseError distinguishes the ensure-alive probe lease
// from the restart parent's lease and the marker record lock.
func RestartProbeLeaseReleaseError(cause error) error {
	return restartFailureDiagnostic{
		failureID: "gui-restart-owner-lease-release-unconfirmed",
		operation: "release-owned-probe-lease",
		outcome:   "unconfirmed",
	}.wrap(cause)
}

// RestartDiagnosticFields projects a typed restart error for a visible event.
// Unrelated errors are left to the calling surface's existing diagnostics.
func RestartDiagnosticFields(body map[string]any, cause error) bool {
	diagnostic, ok := restartDiagnosticFor(cause)
	if ok {
		diagnostic.addFields(body)
	}
	return ok
}

func parentLeaseReleaseDiagnostic() restartFailureDiagnostic {
	return restartFailureDiagnostic{
		failureID: parentLeaseReleaseFailureID,
		operation: "release-parent-lease",
		outcome:   "unconfirmed",
	}
}

func restartDiagnosticFor(err error) (restartFailureDiagnostic, bool) {
	var presentation *restartDiagnosticError
	if errors.As(err, &presentation) {
		return presentation.diagnostic, true
	}
	var marker *HandoffMarkerError
	if errors.As(err, &marker) {
		return markerRestartDiagnostic(marker.Operation, false, marker), true
	}
	var probe *GUIOwnerLeaseUnknownError
	if errors.As(err, &probe) {
		return restartFailureDiagnostic{
			failureID: "gui-restart-owner-probe-unconfirmed",
			operation: "probe-owner-lease",
			outcome:   "unconfirmed",
		}, true
	}
	return restartFailureDiagnostic{}, false
}

func (s *Server) guiRestartV3Handler(w http.ResponseWriter) {
	resp := guiSelfRestartResponse{}
	if s.restartCoordinator == nil {
		resp.SpawnError = "restart v3 parent coordinator is not configured"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	started, err := s.restartCoordinator.Start()
	alreadyInProgress := errors.Is(err, ErrRestartAlreadyInProgress) && started.HandoffID != ""
	if err != nil && !alreadyInProgress {
		fields := make(map[string]any)
		if diagnostic, ok := restartDiagnosticFor(err); ok {
			diagnostic.addFields(fields)
			resp.SpawnError = diagnostic.message()
		} else {
			resp.SpawnError = err.Error()
			fields["error"] = resp.SpawnError
		}
		_ = api.LogHubMcpEvent("error", "gui-self-restart-v3-spawn-failed", fields)
		w.Header().Set("Content-Type", "application/json")
		// The current frontend reads spawn_error only after fetch has accepted
		// a 2xx response. Keep pre-accept failures on the established 200 body.
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	resp.HandoffID = started.HandoffID
	resp.Generation = started.Generation
	resp.Phase = started.Phase
	resp.Spawned = true
	resp.SpawnedPID = started.SpawnedPID
	resp.Restarting = true
	resp.OldPort = started.OldPort
	if started.TargetPort != started.OldPort {
		resp.TargetPort = started.TargetPort
	}
	eventType := "gui-self-restart-v3-in-progress"
	if alreadyInProgress {
		eventType = "gui-self-restart-v3-already-in-progress"
	}
	_ = api.LogHubMcpEvent("info", eventType, map[string]any{
		"handoff_id": started.HandoffID, "generation": started.Generation,
		"spawned_pid": started.SpawnedPID, "old_port": started.OldPort, "target_port": started.TargetPort,
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(resp)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if !alreadyInProgress {
		// Encode has completed, and Flush was attempted when the writer exposes
		// it. A wrapper without http.Flusher must still open the coordinator's
		// response barrier or same-port handoff can remain quiesced forever.
		started.AcknowledgeResponseFlushed()
	}
}

// selfRestartExitFn is the v3 process-exit seam. Tests replace it so the
// coordinator can exercise the release boundary without terminating the test
// binary. The v3 spawn seam is restartV3ParentRuntime.Spawn, whose production
// implementation is SpawnRestartV3GUI.
var selfRestartExitFn = os.Exit

// RequestSelfRestartExit crosses the self-restart-specific process boundary.
// The production seam is os.Exit, intentionally bypassing normal-return
// defers such as CLI supervisor manager.Stop — which is exactly why
// startGUIExitSignalObserver's RunE-level join (internal/cli/gui_exit_signal.go)
// provides NO guarantee on this path: os.Exit runs no deferred functions in
// ANY goroutine, so nothing downstream of this call ever executes again.
//
// The exit-reason event is emitted SYNCHRONOUSLY and bounded
// (guiExitReasonEmitTimeout) BEFORE selfRestartExitFn runs — via the
// emitExitReasonEventFn seam, never a bare `defer`, since os.Exit executes
// no deferred functions and a deferred emit here would never fire. This
// ordering is directly tested by
// TestRequestSelfRestartExit_EmitsSynchronouslyBeforeExit (residual 3(b)
// review fix — "directly test the self-restart synchronous attribution
// contract"), which injects both seams to assert emit happens strictly
// before exit. Production code path is otherwise unchanged: no test calls
// this function through the real seams (tests inject their own Exit closure
// into the restart coordinator instead — see defaultRestartV3ParentRuntime
// in internal/cli/gui.go), so this call never touches a real
// supervisor-events.log during `go test`.
func RequestSelfRestartExit() {
	emitExitReasonEventFn(GUIExitReasonSelfRestart, nil)
	selfRestartExitFn(0)
}

// ReportRestartParentLeaseReleaseFailure attempts delivery before the process
// exit boundary. It uses one shared deadline for the primary log and the
// captured fallback, independent of first-wins GUI exit attribution.
func ReportRestartParentLeaseReleaseFailure(fallback io.Writer) error {
	deadline := time.Now().Add(guiExitReasonEmitTimeout)
	primaryDeadline := deadline
	writer, fallbackErr := armRestartReleaseDiagnosticFallback(fallback, deadline)
	if fallbackErr == nil {
		// Keep the majority of the existing exit budget for the append and
		// reserve the last quarter for one short, deadline-armed notice.
		primaryDeadline = deadline.Add(-guiExitReasonEmitTimeout / 4)
	}
	diagnostic := parentLeaseReleaseDiagnostic()
	body := make(map[string]any)
	diagnostic.addFields(body)
	logErr := emitGUIExitLifecycleEvent(api.SupervisorEvent{
		Severity: api.SupervisorEventSeverityError,
		Source:   api.SupervisorEventSourceLifecycle,
		Event:    parentLeaseReleaseFailureID,
		Body:     body,
	}, primaryDeadline)
	if logErr == nil {
		return nil
	}
	if fallbackErr == nil {
		// The primary append may already have taken effect. Report unknown
		// log settlement independently, without replaying the original event.
		failureID := "gui-restart-diagnostic-log-delivery-unconfirmed"
		operation := "settle-diagnostic-log-append"
		if errors.Is(logErr, api.ErrSupervisorEventReleaseFailed) {
			failureID = "gui-restart-diagnostic-log-release-unconfirmed"
			operation = "release-diagnostic-log-lock"
		}
		notice := fmt.Sprintf("GUI restart diagnostic log settlement unconfirmed (%s, operation %s, outcome unconfirmed, incident %s)",
			failureID, operation, parentLeaseReleaseFailureID)
		fallbackErr = writeRestartReleaseDiagnosticBefore(writer, notice, deadline)
	}
	if fallbackErr != nil {
		return errors.Join(errors.New("restart release diagnostic delivery unconfirmed"), logErr, fallbackErr)
	}
	return fmt.Errorf("restart release diagnostic log settlement unconfirmed: %w", logErr)
}

func armRestartReleaseDiagnosticFallback(fallback io.Writer, deadline time.Time) (io.Writer, error) {
	writer, ok := fallback.(interface {
		io.Writer
		SetWriteDeadline(time.Time) error
	})
	if !ok {
		return nil, errors.New("restart diagnostic fallback has no write deadline")
	}
	if err := writer.SetWriteDeadline(deadline); err != nil {
		return nil, err
	}
	return writer, nil
}

func writeRestartReleaseDiagnosticBefore(writer io.Writer, message string, deadline time.Time) error {
	if time.Until(deadline) <= 0 {
		return context.DeadlineExceeded
	}
	line := []byte(message + "\n")
	n, err := writer.Write(line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}

// RequestSelfRestartReleaseFailureExit exits after the caller receives the
// independent diagnostic delivery result.
func RequestSelfRestartReleaseFailureExit() {
	selfRestartExitFn(1)
}

// RetainedGUIProcess owns the exact process handle returned by one detached GUI
// launch until the caller either settles the newly-owned tree or transfers
// lifetime ownership to the operating system. Both bare launch and RestartV3
// use this one low-level owner.
type RetainedGUIProcess interface {
	PID() int
	TerminateBeforeRelease(context.Context) error
	DetachAtRelease() error
}

type retainedGUIProcess struct {
	mu          sync.Mutex
	cmd         *exec.Cmd
	waitStarted bool
	detached    bool
	waitDone    chan struct{}
}

func (p *retainedGUIProcess) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *retainedGUIProcess) TerminateBeforeRelease(ctx context.Context) error {
	if ctx == nil {
		return errors.New("terminate detached GUI child: nil context")
	}
	p.mu.Lock()
	if p.detached {
		p.mu.Unlock()
		return errors.New("terminate detached GUI child: retained handle already detached")
	}
	if !p.waitStarted {
		if p.cmd == nil || p.cmd.Process == nil {
			p.mu.Unlock()
			return errors.New("terminate detached GUI child: no retained process")
		}
		treeErr := processowner.TreeKillByPID(p.cmd.Process.Pid)
		directErr := p.cmd.Process.Kill()
		if errors.Is(directErr, os.ErrProcessDone) {
			directErr = nil
		}
		p.waitStarted = true
		p.waitDone = make(chan struct{})
		cmd := p.cmd
		done := p.waitDone
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		p.mu.Unlock()
		select {
		case <-done:
			return errors.Join(
				wrapRetainedGUITerminationError("terminate detached GUI child tree", treeErr),
				wrapRetainedGUITerminationError("terminate detached GUI child", directErr),
			)
		case <-ctx.Done():
			return errors.Join(
				wrapRetainedGUITerminationError("terminate detached GUI child tree", treeErr),
				wrapRetainedGUITerminationError("terminate detached GUI child", directErr),
				ctx.Err(),
			)
		}
	}
	done := p.waitDone
	p.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func wrapRetainedGUITerminationError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func (p *retainedGUIProcess) DetachAtRelease() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.detached || p.waitStarted {
		return nil
	}
	if p.cmd == nil || p.cmd.Process == nil {
		return errors.New("detach restart child: no retained process")
	}
	if err := p.cmd.Process.Release(); err != nil {
		return fmt.Errorf("detach restart child: %w", err)
	}
	p.detached = true
	return nil
}

// newDetachedGUICmd builds the one detached-GUI command shape shared by bare
// launch and RestartV3. Package-level so the spawn configuration can be
// asserted without starting a GUI.
//
// The replacement GUI uses configureDetachedGUI for its GUI launch policy.
// This child is a replacement GUI, not a supervisor, and it re-parses the
// SAME argv — so under --foreground / --no-tray the operator has explicitly
// asked for a console-attached GUI, and suppressing the attach would
// silently remove the restarted GUI's terminal output. In the default
// background mode the parent has already released its console, so there is
// none for this child to attach to and suppression would be a no-op that
// verifies nothing. Neither case wants it, so applying it here would be a
// defensive call with no verified precondition.
//
// The justification is terminal OUTPUT only. Ctrl-C is NOT part of it: the
// operator's Ctrl-C is already severed by CREATE_NEW_PROCESS_GROUP, which
// configureDetachedGUI sets and which supervisor_restart_windows.go
// documents as not propagating. That holds with or without the attach
// marker, so citing it here would argue from a false premise.
func newDetachedGUICmd(exe string, childArgs, childEnv []string) *exec.Cmd {
	cmd := exec.Command(exe, childArgs...)
	cmd.Env = childEnv
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetachedGUI(cmd)
	return cmd
}

// StartDetachedGUI starts one GUI entry point and retains its exact process
// handle. The caller must terminate-and-wait the newly-owned tree on failure or
// release the handle only after application ownership and readiness are proven.
func StartDetachedGUI(exe string, childArgs, childEnv []string, policy processowner.BreakawayPolicy) (RetainedGUIProcess, error) {
	if strings.TrimSpace(exe) == "" {
		return nil, errors.New("start detached GUI: executable path is empty")
	}
	args := append([]string(nil), childArgs...)
	env := append([]string(nil), childEnv...)
	build := func() *exec.Cmd { return newDetachedGUICmd(exe, args, env) }
	cmd, err := startDetachedSupervisorTolerant(build, policy)
	if err != nil {
		return nil, fmt.Errorf("start retained detached GUI: %w", err)
	}
	if cmd == nil || cmd.Process == nil {
		return nil, errors.New("start retained detached GUI: start returned no process")
	}
	return &retainedGUIProcess{cmd: cmd}, nil
}

// SpawnRestartV3GUI starts the parser-rebuilt CLI argv with a structured,
// non-secret handoff descriptor and RETAINS the OS process handle. Unlike the
// v1 helper it does not start cmd.Wait: the coordinator alone may terminate
// and reap the exact authenticated child before lease release, or detach the
// handle without terminating at the release boundary.
func SpawnRestartV3GUI(argv []string, handoff SelfRestartHandoff) (RestartParentChild, error) {
	rawHandoff, err := EncodeSelfRestartHandoff(handoff)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("os.Executable: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(exe); resolveErr == nil {
		exe = resolved
	}
	childArgs := append([]string(nil), argv...)
	childEnv := replaceEnvironmentValue(os.Environ(), SelfRestartHandoffEnv, rawHandoff)
	process, err := StartDetachedGUI(exe, childArgs, childEnv, processowner.BreakawayPolicyForCurrentProcess())
	if err != nil {
		return nil, fmt.Errorf("start retained replacement gui: %w", err)
	}
	return process, nil
}

func replaceEnvironmentValue(environment []string, key, value string) []string {
	prefix := strings.ToUpper(key) + "="
	replaced := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if strings.HasPrefix(strings.ToUpper(entry), prefix) {
			continue
		}
		replaced = append(replaced, entry)
	}
	return append(replaced, key+"="+value)
}
