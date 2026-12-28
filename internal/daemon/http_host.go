package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"mcp-local-hub/internal/mcpcompat"
	"mcp-local-hub/internal/process"
)

// HTTPHost is the stdio-bridge counterpart for MCP servers that speak
// native HTTP (Streamable HTTP or plain JSON-RPC-over-HTTP) instead of
// stdio. It spawns the server subprocess on an internal port and
// proxies client traffic through, applying the same ProtocolBridge
// transforms (capability-gated synthetic tools) that StdioHost applies.
//
// Transport differences vs StdioHost:
//   - No stdin/stdout pipe. Upstream runs its own HTTP listener.
//   - No internal id multiplexing. HTTP is request-scoped; each handler
//     invocation owns its own upstream request and response.
//   - Content-Type may be application/json (single response) or
//     text/event-stream (SSE stream of JSON-RPC frames).
//
// The SSE path transforms only parseable-JSON data: payloads, leaving
// event:, id:, retry:, comments, and multi-line data: continuations
// unchanged. This is sufficient for every MCP server we've seen —
// official clients emit one-shot single-line data: frames for
// request/response traffic.
type HTTPHost struct {
	cfg      HTTPHostConfig
	prepared *httpHostPreparedState

	cmd          *exec.Cmd
	httpClient   *http.Client  // request-response POSTs (60 s timeout)
	streamClient *http.Client  // long-lived GET SSE (no timeout)
	getTokens    chan struct{} // concurrency limiter for GET /mcp passthrough streams
	upstreamURL  string
	bridge       *ProtocolBridge

	getMu      sync.Mutex
	getStreams map[*httpHostGETStream]struct{}
	getDeletes map[httpHostGETScope]int

	mu          sync.Mutex
	started     bool
	stopped     bool
	wg          sync.WaitGroup
	done        chan struct{}
	childExited chan struct{}
	logCloser   io.Closer    // non-nil when LogPath was opened; closed by Stop
	job         *process.Job // Windows Job Object: kills descendant tree
	// (uvx → python → serena dashboards) when the parent daemon process
	// is force-killed. POSIX is a no-op stub for now. See
	// internal/process/jobobject_windows.go.
}

var errBodyTooLarge = errors.New("body too large")

const maxHTTPHostBodyBytes int64 = 4 << 20 // 4 MiB
const maxHTTPHostGETStreams = 32

var errHTTPHostGETDeleting = errors.New("session DELETE in progress")
var errHTTPHostGETUnavailable = errors.New("upstream unavailable")

type httpHostGETScope struct {
	endpoint   [sha256.Size]byte
	sessionID  string
	credential [sha256.Size]byte
}

func httpHostGETScopeForRequest(req *http.Request) httpHostGETScope {
	endpoint := *req.URL
	// A fragment is client-side metadata and never reaches the HTTP peer.
	endpoint.Fragment, endpoint.RawFragment = "", ""
	return httpHostGETScope{
		endpoint:   sha256.Sum256([]byte(endpoint.String())),
		sessionID:  req.Header.Get("Mcp-Session-Id"),
		credential: sha256.Sum256([]byte(req.Header.Get("Authorization"))),
	}
}

type httpHostGETStream struct {
	scope  httpHostGETScope
	cancel context.CancelFunc
}

// Observe the effective endpoint and credential at every GET hop, after the
// standard client has applied its redirect policy and header handling.
type httpHostGETTransport struct {
	host   *HTTPHost
	stream *httpHostGETStream
	next   http.RoundTripper
	origin url.URL
}

func httpHostSameHostname(a, b string) bool {
	if a == b {
		return true
	}
	// DNS case folding applies to ASCII. Unicode folds can conflate
	// distinct wire names, and IPv6 zone identifiers are case-sensitive.
	return !strings.Contains(a, "%") && len(a) == utf8.RuneCountInString(a) &&
		len(b) == utf8.RuneCountInString(b) && strings.EqualFold(a, b)
}

func httpHostPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (t httpHostGETTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The client can restore initial headers on every redirect. Check each
	// destination against the original upstream, even after multiple hops.
	if req.Header.Get(lastEventIDHeader) != "" && (req.URL.Scheme != t.origin.Scheme ||
		!httpHostSameHostname(req.URL.Hostname(), t.origin.Hostname()) ||
		httpHostPort(req.URL) != httpHostPort(&t.origin)) {
		req = req.Clone(req.Context())
		req.Header.Del(lastEventIDHeader)
	}
	if err := t.host.bindGET(t.stream, httpHostGETScopeForRequest(req)); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req)
}

// httpHostCleanupTimeout bounds the best-effort fire-and-forget DELETE the
// bridge forwards upstream on a client-origin session teardown (Invariant D,
// finding #1). The bridge has no per-request UpstreamTimeout config like the
// serena router's deps, so this is a fixed short budget. It mirrors the
// router-side serenaCleanupTimeout (internal/gui/serena_router.go) and the
// hub's 5s best-effort fan-out budget (internal/api/hub_mcp_handler.go
// handleDelete). The teardown context is DETACHED from r.Context() and
// bounded by this so a native-http client that disconnects right after
// sending DELETE neither cancels the upstream teardown (which would leak the
// upstream session) nor lets a hung upstream hold a goroutine for the full
// 60s httpClient timeout.
const httpHostCleanupTimeout = 5 * time.Second

// defaultHTTPHostHealthTimeout is the readiness budget for a host whose caller
// declares NO OuterBindDeadline. It stays 30 s (the value since f80d4bbf, sized
// for the lightweight native-http bridges this host was written for) so daemons
// that do not run under a supervisory first-bind deadline keep byte-identical
// failure-detection latency.
const defaultHTTPHostHealthTimeout = 30 * time.Second

// httpHostReadyBudgetNum/Den are the fraction of an OuterBindDeadline that the
// readiness probe may consume — the SINGLE owner of the inner<outer margin, used
// both to DERIVE an unset HealthTimeout and to CLAMP an over-large one, so the
// two can never disagree.
//
// 3/4 is chosen against the measured numbers rather than picked round: serena's
// outer deadline is 120 s (api.serenaStartupBindDeadlineSeconds, sized off a
// measured 46 s cold Go-LSP index), so the inner budget lands at 90 s — ~2x the
// measured cold index, which is the headroom the probe actually needs when the
// machine is contended, while still leaving a 30 s absolute margin for the
// child's spawn latency, the final probe interval, stopLocked teardown, process
// exit, and the supervisor observing that exit. Expressing it as a FRACTION (not
// a fixed subtraction) keeps the margin proportional across the whole legal
// range of outer deadlines: an operator-set 600 s cap yields 450 s inner, not
// 570 s, which would leave a proportionally thin margin.
const (
	httpHostReadyBudgetNum = 3
	httpHostReadyBudgetDen = 4
)

// maxHealthTimeoutUnder returns the largest readiness budget permitted beneath
// an outer first-bind deadline. Total: the 1 ns floor keeps a degenerate
// sub-nanosecond-scale outer (unreachable from production, where the outer is
// whole seconds) from yielding a zero budget that would fail the probe before
// its first attempt.
func maxHealthTimeoutUnder(outer time.Duration) time.Duration {
	inner := outer * httpHostReadyBudgetNum / httpHostReadyBudgetDen
	if inner <= 0 {
		return 1
	}
	return inner
}

// HTTPHostConfig describes one native-http-host instance.
type HTTPHostConfig struct {
	PreparedAdmission HTTPHostPreparedAdmission
	// Original cleanup end is supplied before a prepared start. It is used
	// for partial startup; successful service Stop owns its one clipped 5s leg.
	PreparedStartupCleanupDeadline time.Time
	// Only the unpublished qualification composition supplies this closed
	// environment. Ordinary daemon env/overlay precedence remains unchanged.
	PreparedClosedEnvironment []string
	Command                   string            // subprocess executable (e.g. "uvx")
	Args                      []string          // subprocess args
	Env                       map[string]string // appended to os.Environ()
	// UnsetEnv lists env keys to REMOVE from inherited os.Environ() (skipped
	// optional secrets → truly absent, not present-but-empty; Codex #377).
	UnsetEnv     []string
	WorkingDir   string // subprocess cwd; empty means inherit
	UpstreamPort int    // port the subprocess listens on (internal)
	UpstreamPath string // MCP endpoint path; defaults to "/mcp"
	// HealthTimeout bounds how long Start() waits for the upstream
	// server to begin accepting connections. Resolution order:
	// explicit value → derived from OuterBindDeadline (see below) →
	// defaultHTTPHostHealthTimeout.
	HealthTimeout time.Duration
	// OuterBindDeadline is the SUPERVISORY first-bind deadline this host runs
	// under — the budget an outer lifecycle owner grants the whole daemon to
	// bind its port before IT declares a bind timeout. For a supervisor-spawned
	// daemon that is api.EffectiveStartupBindDeadlineSeconds for the descriptor;
	// zero means "no outer owner declared one" (a stdio child, a test).
	//
	// It exists to keep the INNER readiness budget (HealthTimeout) strictly
	// below the OUTER one. Those two budgets are set in different packages by
	// different owners, and nothing used to relate them: the serena path left
	// HealthTimeout unset (→ 30 s) while its descriptor granted 120 s, so the
	// child killed itself at 30 s and the supervisor's 120 s was unreachable
	// dead code for that failure mode — a slow-but-healthy backend was reported
	// as a launch failure and respawned forever. See NewHTTPHost for the
	// derive-and-clamp rule that now enforces inner < outer structurally.
	OuterBindDeadline time.Duration
	// LogPath, when set, receives subprocess stdout+stderr tee'd into
	// a rotated log file (10 MB, 5 rotations via rotatingFileWriter).
	// When empty AND mcphub's own stderr is a real terminal,
	// subprocess output goes to os.Stderr. When empty + non-TTY
	// (scheduler-spawned daemon, stdio-child), output is dropped to
	// io.Discard to avoid leaking upstream chatter into the parent's
	// inherited stdio (issue #162).
	LogPath string
}

// NewHTTPHost validates config and returns a host ready to Start.
func NewHTTPHost(cfg HTTPHostConfig) (*HTTPHost, error) {
	if cfg.Command == "" {
		return nil, errors.New("HTTPHostConfig.Command is required")
	}
	if cfg.UpstreamPort <= 0 {
		return nil, errors.New("HTTPHostConfig.UpstreamPort is required")
	}
	path := cfg.UpstreamPath
	if path == "" {
		path = "/mcp"
	}
	// Resolve the readiness budget and ENFORCE inner < outer (see
	// HTTPHostConfig.OuterBindDeadline). The ordering is enforced here, at the
	// point the budget is consumed, rather than only at the call sites — a
	// caller that hand-sets an over-large HealthTimeout is clamped instead of
	// silently re-inverting the two layers. Mirrors the timeout-ordering
	// clamp+warn in NewLazyProxy (lazy_proxy.go:311-345).
	switch {
	case cfg.HealthTimeout <= 0 && cfg.OuterBindDeadline > 0:
		cfg.HealthTimeout = maxHealthTimeoutUnder(cfg.OuterBindDeadline)
	case cfg.HealthTimeout <= 0:
		cfg.HealthTimeout = defaultHTTPHostHealthTimeout
	case cfg.OuterBindDeadline > 0 && cfg.HealthTimeout > maxHealthTimeoutUnder(cfg.OuterBindDeadline):
		clamped := maxHealthTimeoutUnder(cfg.OuterBindDeadline)
		fmt.Fprintf(daemonDiagWriter(),
			"warn: http_host: HealthTimeout (%s) exceeds %d/%d of OuterBindDeadline (%s); clamping to %s so the readiness probe fails before the outer first-bind deadline\n",
			cfg.HealthTimeout, httpHostReadyBudgetNum, httpHostReadyBudgetDen, cfg.OuterBindDeadline, clamped)
		cfg.HealthTimeout = clamped
	}
	cfg.UpstreamPath = path
	return &HTTPHost{
		cfg: cfg,
		// httpClient is used for request-response POSTs (initialize,
		// tools/list, tools/call). Most MCP round-trips finish in tens of ms
		// to a few seconds, BUT a tools/call IS the tool's execution: a
		// long-running tool (e.g. drmemory_run instrumenting a binary under
		// DynamoRIO — slow on first run, default timeout_sec 1200; or a long
		// build/ctest via run_in_oneapi_env, default 600) legitimately holds
		// the request for many minutes. A 60 s cap here returned a spurious
		// 504 Gateway Timeout on those before the tool's own timeout could
		// fire (observed live: drmemory first-run). The real bounds are the
		// per-request context (line ~469 forwards r.Context() → client
		// disconnect / host Shutdown cancels) AND the tool's own timeout_sec
		// (it kills its subprocess and returns). 30 min is a generous backstop
		// above the longest tool default that still caps a truly-stuck upstream.
		// The short readiness-probe + DELETE-cleanup paths carry their own ctx
		// deadlines, so they are unaffected by this larger client timeout.
		httpClient: &http.Client{Timeout: 30 * time.Minute},
		// streamClient is used for the long-lived SSE subscription on
		// GET /mcp. Per Streamable HTTP spec, the server-to-client
		// notifications channel stays open for the lifetime of the
		// client session. A Timeout here would tear the stream down
		// roughly every minute — so the client is configured with no
		// overall deadline; cancellation is driven purely by the
		// per-request context (client disconnect or host Shutdown).
		streamClient: &http.Client{Timeout: 0},
		getTokens:    make(chan struct{}, maxHTTPHostGETStreams),
		upstreamURL:  fmt.Sprintf("http://127.0.0.1:%d%s", cfg.UpstreamPort, path),
		bridge:       NewProtocolBridge(),
		done:         make(chan struct{}),
		childExited:  make(chan struct{}),
	}, nil
}

// Start spawns the subprocess and waits for the upstream HTTP server to
// become reachable. Returns an error if the upstream does not respond
// within HealthTimeout.
func (h *HTTPHost) Start(ctx context.Context) error {
	if h.cfg.PreparedAdmission != nil {
		_, err := h.StartObserved(ctx)
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started {
		return errors.New("already started")
	}

	cmd := exec.CommandContext(ctx, h.cfg.Command, h.cfg.Args...)
	process.NoConsole(cmd) // Windows: suppress console pop (windowsgui parent)
	// Linux: PR_SET_PDEATHSIG=SIGKILL — best-effort direct-child
	// orphan mitigation if mcphub is force-killed. Strictly weaker
	// than Windows Job Object: does NOT cascade through wrappers
	// like uvx/npx that fork-and-stay. See pdeathsig_linux.go.
	process.SetParentDeathSignal(cmd)
	cmd.Dir = h.cfg.WorkingDir
	if len(h.cfg.Env) > 0 || len(h.cfg.UnsetEnv) > 0 {
		cmd.Env = composeChildEnv(h.cfg.Env, h.cfg.UnsetEnv)
	}
	// Upstream logs to its own stdout+stderr. There is no protocol
	// channel on stdout for native-http servers (JSON-RPC is carried by
	// the HTTP endpoint), so both streams are diagnostic-only.
	//
	// openLogWriters routes them per LogPath × TTY (see its matrix):
	// rotated log file when LogPath is set; os.Stderr only when TTY;
	// io.Discard when both LogPath is empty AND non-TTY (issue #162).
	stdoutWriter, stderrWriter, logCloser := h.openLogWriters()
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter
	h.logCloser = logCloser

	if err := cmd.Start(); err != nil {
		// h.started is still false, so stopLocked() would short-circuit and
		// never reclaim the just-opened log file handle. Close it directly
		// on this early return. (Unlike a stdio pipe, Go's exec package does
		// NOT auto-close an operator-supplied cmd.Stdout/Stderr writer, so
		// this handle really would leak.) Callers here are single-shot daemon
		// processes so process-exit usually reclaims it, but close it anyway
		// for correctness.
		if h.logCloser != nil {
			_ = h.logCloser.Close()
			h.logCloser = nil
		}
		return fmt.Errorf("start upstream subprocess: %w", err)
	}
	h.cmd = cmd
	h.started = true
	// Place the freshly-spawned upstream into a Windows Job Object with
	// KILL_ON_JOB_CLOSE so that if our daemon process is force-killed
	// (taskkill /F mcphub.exe) the kernel reaps the upstream tree
	// (uvx → python → serena dashboards) instead of leaving orphans.
	// POSIX implementation is a no-op pending PR_SET_PDEATHSIG / kqueue
	// follow-up. Failures are logged but not fatal — orphan protection
	// is defense-in-depth, not a startup precondition.
	//
	// Why Start-then-Assign here (and NOT process.StartWithJob):
	// HTTPHost sets cmd.Stdout/cmd.Stderr to log writers above and
	// relies on process.NoConsole(cmd) to suppress console pop-ups
	// via cmd.SysProcAttr. process.StartWithJob_windows.go builds
	// STARTUPINFOEX directly and honors NEITHER cmd.Stdout/Stderr NOR
	// SysProcAttr — using it here would silently drop upstream logs
	// to LogPath/stderr (regression in operator diagnostics) AND
	// reintroduce console flashes on Windows GUI runs. The
	// Start-then-Assign race window is microscopic in practice
	// (uvx → python child fork takes >1ms even on warm cache; Assign
	// lands within nanoseconds of Start return) and the failure-mode
	// scope is bounded to descendants spawned BEFORE Assign lands for
	// this specific upstream process. Multiple parallel native-http
	// daemons each retain that same bounded window independently, and
	// an outright Assign failure removes Job protection entirely for
	// this child until next supervisor restart (logged via
	// daemonDiagWriter below). The daemon-exited audit emit added in
	// this same PR gives operators diagnostic data to recognize when
	// this happens. A proper fix would extend StartWithJob_windows.go
	// to wire STARTUPINFO.hStdOutput / hStdError + STARTF_USESTDHANDLES
	// + HideWindow handling — out of scope for this PR.
	if job, jobErr := process.NewKillOnCloseJob(); jobErr == nil {
		if err := job.Assign(cmd); err != nil {
			_ = job.Close()
			fmt.Fprintf(daemonDiagWriter(), "warn: assign upstream to Job Object: %v (orphan protection disabled for this child)\n", err)
		} else {
			h.job = job
		}
	} else {
		fmt.Fprintf(daemonDiagWriter(), "warn: create Job Object: %v (orphan protection disabled)\n", jobErr)
	}

	// Watcher goroutine owns Wait() so Stop() never double-waits.
	go func() {
		_ = cmd.Wait()
		h.signalGETShutdown(h.childExited)
	}()

	if err := h.waitForReady(ctx); err != nil {
		// Full lifecycle cleanup: tree-kill the child, mark stopped,
		// wait for the watcher to observe exit, close the log file,
		// drain the waitgroup. Previously this path only killed the
		// process tree — leaving h.done open, the watcher goroutine
		// orphaned, and the logCloser unflushed. stopLocked is shared
		// with Stop() so the readiness-fail and normal-shutdown
		// branches end in the same state.
		_ = h.stopLocked()
		return fmt.Errorf("upstream not ready: %w", err)
	}
	return nil
}

// waitForReady probes the upstream URL until it accepts connections or
// HealthTimeout elapses. Any HTTP response — including 4xx — is treated
// as "listening"; only transport-level failures (ECONNREFUSED, context
// cancel) count as not-ready.
func (h *HTTPHost) waitForReady(ctx context.Context) error {
	deadline := time.Now().Add(h.cfg.HealthTimeout)
	attempt := 0
	for time.Now().Before(deadline) {
		attempt++
		probeCtx, cancel := context.WithDeadline(ctx, deadline)
		req, _ := http.NewRequestWithContext(probeCtx, http.MethodGet, h.upstreamURL, nil)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := h.httpClient.Do(req)
		cancel()
		if err == nil {
			_ = resp.Body.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.childExited:
			return errors.New("subprocess exited before upstream became ready")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("upstream not ready after %v (attempts=%d)", h.cfg.HealthTimeout, attempt)
}

// ChildExited returns a channel closed when the subprocess exits.
func (h *HTTPHost) ChildExited() <-chan struct{} { return h.childExited }

// HealthTimeout returns the RESOLVED upstream-readiness budget — after the
// default / OuterBindDeadline-derivation / clamp rules in NewHTTPHost, not the
// caller's raw request. Exposed so a cross-package test can assert the
// inner-budget-vs-outer-deadline ordering against the value the host will
// actually enforce.
func (h *HTTPHost) HealthTimeout() time.Duration { return h.cfg.HealthTimeout }

// ExitState returns the subprocess's ProcessState after it has exited,
// or nil if the process has not yet been spawned or is still running.
// Callers should select on ChildExited() before reading this — calling
// it before exit is racy and may return a partially-populated state.
//
// The returned state carries the exit code and (on POSIX) signal info,
// useful for diagnosing silent failures: a `ProcessState.ExitCode()` of
// 1 with empty stderr is an obvious "controlled sys.exit()" pattern;
// negative or 137 hints at parent SIGKILL; a Windows status like
// 0xC0000005 points at a native crash. Without this, the caller only
// knows "child exited" — the actual reason was lost.
func (h *HTTPHost) ExitState() *os.ProcessState {
	if h.cmd == nil {
		return nil
	}
	return h.cmd.ProcessState
}

// Stop kills the subprocess and waits briefly for the watcher to
// observe exit. Mirrors StdioHost.Stop semantics.
func (h *HTTPHost) Stop() error {
	if h.cfg.PreparedAdmission != nil {
		_, err := h.StopObserved(context.Background())
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopLocked()
}

// stopLocked is the shared teardown path used by Stop() and by Start()'s
// readiness-fail branch. Assumes the caller already holds h.mu. Runs
// the full lifecycle cleanup (close done, tree-kill child, wait for
// childExited + wg, close log) so every callsite ends in the same
// resource-free state. Previously the readiness-fail branch only
// tree-killed and left h.done open, h.logFile unclosed, and the
// childExited watcher dangling — any subsequent Stop() silently
// returned nil because h.started was already true but setup was
// incomplete.
func (h *HTTPHost) stopLocked() error {
	if !h.started || h.stopped {
		return nil
	}
	h.stopped = true
	h.signalGETShutdown(h.done)
	if h.cmd != nil && h.cmd.Process != nil {
		// Only tree-kill if the watcher has not already observed process
		// exit. This avoids PID-reuse hazards from issuing a fresh
		// PID-based taskkill/pkill after the original process is gone.
		select {
		case <-h.childExited:
			// already exited; no kill needed
		default:
			_ = killProcessTree(h.cmd.Process.Pid)
		}
	}
	select {
	case <-h.childExited:
	case <-time.After(5 * time.Second):
	}
	h.wg.Wait()
	if h.logCloser != nil {
		_ = h.logCloser.Close()
	}
	if h.job != nil {
		// Closing the job handle releases the kill-on-close limit.
		// killProcessTree above already terminated members; this is
		// the final handle release so the kernel can reclaim the
		// job. No-op on POSIX.
		_ = h.job.Close()
	}
	return nil
}

// openLogWriters returns the stdout and stderr writers to attach to
// the subprocess, plus an io.Closer for the log file (or nil).
//
// Path matrix (issue #162 closure — every branch is non-TTY safe):
//
//	LogPath set    + TTY     → tee(logFile, os.Stderr) on both, closer=logFile
//	LogPath set    + non-TTY → logFile only on both, closer=logFile
//	LogPath empty  + TTY     → os.Stderr on both, no closer
//	LogPath empty  + non-TTY → io.Discard on both, no closer
//	mkdir/rotate/open error  → daemonDiagWriter() warn + io.Discard for child output
//	                            (LogPath is broken; there is no durable channel)
//
// The "non-TTY + LogPath empty" path was the residual leak after
// commit 401885b gated only the happy path; the fallback paths in
// this function (mkdir fail, file-open fail) returned raw os.Stderr
// before this fix.
func (h *HTTPHost) openLogWriters() (stdout, stderr io.Writer, closer io.Closer) {
	if h.cfg.LogPath == "" {
		w := daemonDiagWriter()
		return w, w, nil
	}
	if err := os.MkdirAll(filepath_Dir(h.cfg.LogPath), 0o755); err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: mkdir log dir: %v\n", err)
		w := daemonDiagWriter()
		return w, w, nil
	}
	if err := RotateIfLarge(h.cfg.LogPath, 10*1024*1024, 5); err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: rotate log: %v\n", err)
	}
	logFile, err := os.OpenFile(h.cfg.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: open log %q: %v\n", h.cfg.LogPath, err)
		w := daemonDiagWriter()
		return w, w, nil
	}
	// codex deep-sec PR #164 r2 P2: same mutex-honoring helper as
	// StdioHost.openStderrSink.
	if isStderrTerminal() {
		multi := io.MultiWriter(logFile, os.Stderr)
		return multi, multi, logFile
	}
	return logFile, logFile, logFile
}

// HTTPHandler returns the http.Handler for /mcp.
func (h *HTTPHost) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			h.handlePOST(w, r)
		case http.MethodGet:
			h.forwardPassthrough(w, r) // SSE subscription — no transforms
		case http.MethodDelete:
			// The native HTTP server owns the session. Forward its DELETE
			// before acknowledging locally. Only upstream confirmation
			// authorizes closing this session's forwarding streams.
			h.forwardDeleteUpstream(r)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	return mux
}

func (h *HTTPHost) handlePOST(w http.ResponseWriter, r *http.Request) {
	body, err := readAllWithLimit(r.Body, maxHTTPHostBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	var msg map[string]json.RawMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		// Body not JSON-RPC — forward bytes unchanged.
		h.forwardBytes(w, r, body)
		return
	}

	origIDRaw, hasID := msg["id"]
	var origMethod string
	if m, ok := msg["method"]; ok {
		_ = json.Unmarshal(m, &origMethod)
	}

	// NOTE on initialize caching: unlike StdioHost (whose subprocess
	// expects exactly one initialize per process lifetime), the native-http
	// upstream creates a separate session per initialize and returns a
	// distinct Mcp-Session-Id header. Replaying a cached body would (1)
	// strip upstream's session-id header from the response, breaking every
	// subsequent POST/GET the client issues, and (2) hide per-client state
	// that the upstream server expects to manage itself. Therefore HTTPHost
	// does NOT short-circuit initialize — every initialize is forwarded to
	// upstream so the upstream creates and returns a fresh session. The
	// bridge still CacheInitialize()s the first successful response so the
	// capability probe (hasCapability) has a stable answer for tools/list
	// injection, but the cached body is used for capability inspection
	// only, never replayed as a response.

	// Synthetic-tool request rewrite (shared with StdioHost).
	var action BridgeAction
	if hasID {
		action = h.bridge.TransformRequest(msg)
		if action.SynthError != nil {
			writeToolCallError(w, origIDRaw, action.SynthError.Error())
			return
		}
	}

	// Re-marshal potentially-rewritten msg and forward.
	forwardBody, err := json.Marshal(msg)
	if err != nil {
		http.Error(w, "marshal rewritten: "+err.Error(), http.StatusInternalServerError)
		return
	}
	upstreamReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, h.upstreamURL, bytes.NewReader(forwardBody))
	if err != nil {
		http.Error(w, "build upstream request: "+err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeadersForUpstream(upstreamReq, r)

	resp, err := h.httpClient.Do(upstreamReq)
	if err != nil {
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Copy upstream response headers but skip hop-by-hop and body-size
	// fields — our writes may change the body length (InjectTools, reshape)
	// so Content-Length from upstream is not valid after transform. The
	// Go http server recomputes Content-Length / Transfer-Encoding based
	// on what we actually write.
	copyResponseHeaders(w.Header(), resp.Header)

	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "text/event-stream") {
		w.WriteHeader(resp.StatusCode)
		h.streamSSEResponse(w, resp.Body, origMethod, action.Active)
		return
	}

	// Plain JSON response.
	respBody, err := readAllWithLimit(resp.Body, maxHTTPHostBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, "upstream response too large", http.StatusBadGateway)
			return
		}
		http.Error(w, "read upstream response: "+err.Error(), http.StatusBadGateway)
		return
	}
	if origMethod == "initialize" {
		h.bridge.CacheInitialize(respBody)
	}
	respBody = h.bridge.TransformResponse(origMethod, action.Active, respBody)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

// forwardDeleteUpstream forwards a client-origin DELETE /mcp to the
// native-http upstream so the upstream releases the session this client
// established (Finding 4). It is best-effort: the caller has already
// decided to answer 204, so a transport failure or a non-2xx upstream
// status (a daemon whose upstream does not implement DELETE answers
// 404/405) must NOT fail the client's teardown — it is logged to the
// daemon diagnostic writer and otherwise ignored.
//
// Invariant D (#1): the teardown is DETACHED from r.Context() and bounded
// by the SHORT httpHostCleanupTimeout, NOT r.Context() (the previous bound).
// A native-http client that disconnects before the bridge's 204 would
// otherwise cancel r.Context() immediately and short-circuit the upstream
// DELETE — leaking the upstream session this finding exists to release. The
// short detached bound mirrors the serena router's one-shot teardown
// (internal/gui/serena_router.go forwardSerenaDeleteUpstream via
// cleanupContext) and the hub's detached best-effort DELETE fan-out
// (internal/api/hub_mcp_handler.go handleDelete: context.Background() +
// 5s budget).
//
// Finding #5: forward headers via copyHeadersForUpstream (the SAME allowlist
// the POST/GET paths use at handlePOST / forwardPassthrough / forwardBytes)
// so an auth-protected native-http upstream sees the Authorization header —
// the prior hand-rolled session-only copy 401'd the teardown DELETE and
// leaked the upstream session while the bridge returned 204. DELETE also
// requires the negotiated version even though it has no event cursor.
func (h *HTTPHost) forwardDeleteUpstream(r *http.Request) {
	ctx, cancel := context.WithTimeout(context.Background(), httpHostCleanupTimeout)
	defer cancel()
	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.upstreamURL, nil)
	if err != nil {
		fmt.Fprintln(daemonDiagWriter(), "warn: build upstream DELETE failed (local DELETE response remains 204)")
		return
	}
	// Use the same upstream header allowlist as POST/GET (handlePOST L461,
	// forwardPassthrough L591, forwardBytes L622) so Authorization reaches an
	// auth-protected upstream (#5). The DELETE allowlist omits MCP-Protocol-Version,
	// so set it explicitly afterwards (it identifies the session's negotiated
	// version a strict upstream binds the teardown against).
	copyHeadersForUpstream(upstreamReq, r)
	if pv := r.Header.Get("MCP-Protocol-Version"); pv != "" {
		upstreamReq.Header.Set("MCP-Protocol-Version", pv)
	}
	finishGETDelete := h.fenceGETsForDelete(httpHostGETScopeForRequest(upstreamReq))
	confirmed := false
	defer func() { finishGETDelete(confirmed) }()
	client := *h.httpClient // Keep the shared client policy for POST and GET.
	client.CheckRedirect = mcpcompat.SessionDeleteNoRedirect
	resp, err := client.Do(upstreamReq)
	if err != nil {
		// net/http can include the upstream's Location in an error
		// before CheckRedirect runs. Log only a fixed failure category.
		reason := "request failed"
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "request timed out"
		}
		fmt.Fprintf(daemonDiagWriter(), "warn: upstream DELETE: %s (local DELETE response remains 204)\n", reason)
		return
	}
	if err := mcpcompat.ConsumeSessionDeleteReply(resp); err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: upstream DELETE not confirmed: HTTP status %d (local DELETE response remains 204)\n", resp.StatusCode)
		return
	}
	confirmed = true

}

func readAllWithLimit(r io.Reader, maxBytes int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, errBodyTooLarge
	}
	return body, nil
}

// copyResponseHeaders propagates selected upstream response headers to
// the client. Skips Content-Length, Transfer-Encoding, Connection, and
// other hop-by-hop or body-size-specific headers that would mismatch
// after the bridge rewrites the response body.
func copyResponseHeaders(dst, src http.Header) {
	skip := map[string]bool{
		"Content-Length":    true,
		"Transfer-Encoding": true,
		"Connection":        true,
		"Keep-Alive":        true,
	}
	for k, vv := range src {
		if skip[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

// registerGET tracks a stream only while it owns an existing GET slot.
func (h *HTTPHost) registerGET(stream *httpHostGETStream) error {
	h.getMu.Lock()
	defer h.getMu.Unlock()
	select {
	case <-h.done:
		return errHTTPHostGETUnavailable
	case <-h.childExited:
		return errHTTPHostGETUnavailable
	default:
	}
	if h.getDeletes[stream.scope] != 0 {
		return errHTTPHostGETDeleting
	}
	if h.getStreams == nil {
		h.getStreams = make(map[*httpHostGETStream]struct{})
	}
	h.getStreams[stream] = struct{}{}
	return nil
}

func (h *HTTPHost) bindGET(stream *httpHostGETStream, scope httpHostGETScope) error {
	h.getMu.Lock()
	defer h.getMu.Unlock()
	if stream.scope != scope && h.getDeletes[scope] != 0 {
		return errHTTPHostGETDeleting
	}
	stream.scope = scope
	return nil
}

func (h *HTTPHost) unregisterGET(stream *httpHostGETStream) {
	h.getMu.Lock()
	defer h.getMu.Unlock()
	delete(h.getStreams, stream)
}

// Each DELETE holds its fence through response confirmation. Only a complete
// acknowledgement retires GETs still bound to that scope.
func (h *HTTPHost) fenceGETsForDelete(scope httpHostGETScope) func(bool) {
	if scope.sessionID == "" {
		return func(bool) {}
	}
	h.getMu.Lock()
	if h.getDeletes == nil {
		h.getDeletes = make(map[httpHostGETScope]int)
	}
	h.getDeletes[scope]++
	h.getMu.Unlock()

	return func(confirmed bool) {
		h.getMu.Lock()
		defer h.getMu.Unlock()
		if confirmed {
			for stream := range h.getStreams {
				if stream.scope == scope {
					stream.cancel()
				}
			}
		}
		h.getDeletes[scope]--
		if h.getDeletes[scope] == 0 {
			delete(h.getDeletes, scope)
		}
	}
}

func writeHTTPHostGETError(w http.ResponseWriter, err error) {
	if errors.Is(err, errHTTPHostGETDeleting) {
		http.Error(w, errHTTPHostGETDeleting.Error(), http.StatusConflict)
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}

// signalGETShutdown publishes the owner's lifecycle event and cancels the
// active forwarding requests. Registration checks that event before admitting
// a new stream.
func (h *HTTPHost) signalGETShutdown(signal chan struct{}) {
	close(signal)
	h.getMu.Lock()
	for stream := range h.getStreams {
		stream.cancel()
	}
	h.getMu.Unlock()
}

// forwardPassthrough keeps the upstream event stream open until an owner
// cancels it, while still enforcing the existing GET concurrency limit.
func (h *HTTPHost) forwardPassthrough(w http.ResponseWriter, r *http.Request) {
	select {
	case h.getTokens <- struct{}{}:
		defer func() { <-h.getTokens }()
	default:
		http.Error(w, "too many active streams", http.StatusTooManyRequests)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	upstreamReq, err := http.NewRequestWithContext(ctx, r.Method, h.upstreamURL, r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeadersForUpstream(upstreamReq, r)
	stream := &httpHostGETStream{scope: httpHostGETScopeForRequest(upstreamReq), cancel: cancel}
	if err := h.registerGET(stream); err != nil {
		writeHTTPHostGETError(w, err)
		return
	}
	defer h.unregisterGET(stream)

	controller := http.NewResponseController(w)
	var writing atomic.Bool
	writeResponse := func(write func() error) error {
		writing.Store(true)
		defer writing.Store(false)
		if err := ctx.Err(); err != nil {
			return err
		}
		return write()
	}
	writeDeadlineDone := make(chan struct{})
	stopWriteDeadline := context.AfterFunc(ctx, func() {
		defer close(writeDeadlineDone)
		// Cancellation of an idle upstream read must leave the downstream
		// response free to send its normal end-of-stream framing.
		if writing.Load() {
			_ = controller.SetWriteDeadline(time.Now())
		}
	})
	defer func() {
		// Keep the callback within ServeHTTP so a reused connection
		// cannot receive the previous response's cancellation deadline.
		if !stopWriteDeadline() {
			<-writeDeadlineDone
		}
	}()

	client := *h.streamClient
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = httpHostGETTransport{host: h, stream: stream, next: transport, origin: *upstreamReq.URL}
	resp, err := client.Do(upstreamReq)
	if err != nil {
		_ = writeResponse(func() error {
			writeHTTPHostGETError(w, err)

			return nil
		})
		return
	}
	defer resp.Body.Close()
	if err := writeResponse(func() error {
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		return nil
	}); err != nil {
		return
	}
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			writeErr := writeResponse(func() error {
				if _, err := w.Write(buf[:n]); err != nil {
					return err
				}
				flushErr := controller.Flush()
				if errors.Is(flushErr, http.ErrNotSupported) {
					return nil
				}
				return flushErr
			})
			if writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (h *HTTPHost) forwardBytes(w http.ResponseWriter, r *http.Request, body []byte) {
	upstreamReq, err := http.NewRequestWithContext(r.Context(), r.Method, h.upstreamURL, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	copyHeadersForUpstream(upstreamReq, r)
	resp, err := h.httpClient.Do(upstreamReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// streamSSEResponse forwards an SSE stream frame-by-frame and applies
// the bridge transform to each JSON-bearing data: line. Non-JSON data,
// multi-line data continuations, and non-data fields pass through
// unchanged. Flushes after each frame boundary (blank line).
func (h *HTTPHost) streamSSEResponse(w http.ResponseWriter, upstream io.Reader,
	origMethod string, active *SyntheticTool) {
	flusher, _ := w.(http.Flusher)
	scanner := bufio.NewScanner(upstream)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "data: "):
			payload := []byte(strings.TrimPrefix(line, "data: "))
			if json.Valid(payload) {
				// Cache initialize response BEFORE transform so the
				// cached body keeps the original shape (capabilities
				// probe reads it as-is).
				if origMethod == "initialize" {
					h.bridge.CacheInitialize(payload)
				}
				transformed := h.bridge.TransformResponse(origMethod, active, payload)
				_, _ = fmt.Fprintf(w, "data: %s\n", transformed)
			} else {
				// Non-JSON data — passthrough unchanged.
				_, _ = fmt.Fprintf(w, "%s\n", line)
			}
		default:
			// event:, id:, retry:, comments, blank line
			_, _ = fmt.Fprintf(w, "%s\n", line)
			if line == "" && flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// copyHeadersForUpstream copies the request headers the upstream needs.
// Explicit allowlist rather than full pass-through to avoid leaking
// hop-by-hop headers (Connection, Keep-Alive, Transfer-Encoding, etc.)
// that would confuse upstream.
func copyHeadersForUpstream(dst, src *http.Request) {
	names := []string{
		"Accept",
		"Content-Type",
		"Mcp-Session-Id",
		"Authorization",
	}
	// Only GET continues an existing stream. A cursor must never accompany a new POST.
	if dst.Method == http.MethodGet {
		names = append(names, lastEventIDHeader, mcpProtocolVersionHeader)
	}
	for _, name := range names {
		if v := src.Header.Get(name); v != "" {
			dst.Header.Set(name, v)
		}
	}
}
