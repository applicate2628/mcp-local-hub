package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/mcpcompat"
	"mcp-local-hub/internal/mcpcompat/readinesswire"
	"mcp-local-hub/internal/process"
)

// HostConfig describes one stdio-host instance.
type HostConfig struct {
	Command string            // subprocess executable
	Args    []string          // subprocess args
	Env     map[string]string // appended to os.Environ() for the subprocess
	// UnsetEnv lists env keys to REMOVE from the inherited os.Environ() for
	// the subprocess — used for skipped OPTIONAL secrets so the child sees the
	// key as truly ABSENT (not present-but-empty), and does not inherit a
	// same-named ambient parent value (Codex #377).
	UnsetEnv   []string
	WorkingDir string // subprocess cwd; empty means inherit
	// LogPath, when set, receives subprocess stderr tee'd into a rotated
	// log file via rotatingFileWriter (10 MB, 5 rotations). Stdout is
	// the JSON-RPC protocol channel and is never written to the log;
	// only diagnostic stderr is captured. When empty AND mcphub's own
	// stderr is a real terminal, stderr goes to os.Stderr (interactive
	// debug). When empty + non-TTY (scheduler-spawned, stdio-child), the
	// subprocess output is dropped to io.Discard to avoid leaking
	// upstream chatter into the parent's inherited stdio (issue #162).
	LogPath string
	// LaunchCapability is set only for the supervisor-tracked CST frontend.
	// A nil value selects the ordinary stdio launch. When CST enrollment is
	// unavailable the child still starts without the locator so the existing six
	// CST tools remain available while the optional sampler stays default-off.
	LaunchCapability *LaunchCapabilityConfig
	// MCPProtocolCompatibilityProfile is resolved exactly once by NewStdioHost.
	// It is sourced from the selected daemon manifest field by the CLI layer.
	MCPProtocolCompatibilityProfile string
	// ProjectBindingObserver enables the CBuild project endpoint beside /mcp.
	ProjectBindingObserver *api.RegistrySnapshotObserver
	// ToolCallCompletionBudget optionally supplies the application-owned
	// execution and cleanup budget for recognized tools/call params. The
	// bridge controls its reply deadline and retains the existing default floor.
	ToolCallCompletionBudget func(params json.RawMessage) time.Duration
}

// composeChildEnv builds a subprocess environment: os.Environ() with every key
// in `unset` REMOVED, then the `env` overrides appended. Removing the unset
// keys (vs setting them empty) makes a skipped OPTIONAL secret truly ABSENT in
// the child, so a server that branches on env-var PRESENCE (os.LookupEnv,
// Node `process.env.KEY !== undefined`, Python membership) does not enter its
// credential path with an empty token, and a same-named ambient parent value
// is never inherited (Codex #377). Shared by StdioHost + HTTPHost.
func composeChildEnv(env map[string]string, unset []string) []string {
	return composeChildEnvFrom(os.Environ(), env, unset)
}

func ComposeChildEnvironment(env map[string]string, unset []string) []string {
	return composeChildEnv(env, unset)
}

// envKeyNorm normalizes an env-var key for comparison. Windows env keys are
// case-insensitive (the parent may hold `api_key` while the manifest declares
// `API_KEY`), so a skipped optional secret must be removed regardless of
// casing — otherwise the child inherits the ambient credential under a
// different case (Codex #377). POSIX env keys are case-sensitive, so the key
// is returned unchanged there.
func envKeyNorm(k string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(k)
	}
	return k
}

// StdioHost hosts a long-lived stdio subprocess and (in later tasks) exposes
// an HTTP endpoint that multiplexes concurrent MCP clients onto it.
type StdioHost struct {
	cfg                   HostConfig
	protocolCompatibility mcpcompat.ProtocolCompatibilityPolicy

	cmd            *exec.Cmd
	stdin          io.WriteCloser
	projectBackend atomic.Bool // selected through the original project runtime writer
	stdoutScan     *bufio.Scanner
	stdoutFailure  atomic.Pointer[stdioStdoutReadError]

	// Test-only unbuffered channel for readStdoutTest.
	testStdout chan []byte

	mu      sync.Mutex
	stdinMu sync.Mutex     // serializes writeStdin so concurrent callers cannot interleave on the wire
	wg      sync.WaitGroup // tracks reader goroutines so Stop() can drain them
	started bool
	stopped bool

	// HTTP-side multiplexing: each incoming JSON-RPC request id is rewritten
	// to a monotonic internal id; readStdoutLoop dispatches the response back
	// to the waiting handler via the matching channel in `pending`.
	nextInternalID atomic.Int64
	pendingMu      sync.Mutex
	pending        map[int64]chan json.RawMessage
	// A scoped child call occupies a pending slot until its child reply or
	// host stop, even after its HTTP waiter has disconnected. A zero owner
	// means the session retired and the slot still accounts for child work.
	requestOwners map[int64]stdioRequestOwner // protected by pendingMu

	// logFile is the optional rotated log file for child stderr.
	// nil when HostConfig.LogPath is empty.
	logFile io.Closer

	// bridge owns the shared initialize cache, capability probe, and
	// SyntheticTool-driven request/response transforms. Initialize-cache
	// was previously a pair of fields (initMu, initCached) on StdioHost;
	// moving them into ProtocolBridge lets HTTPHost reuse the same
	// machinery without duplication.
	bridge *ProtocolBridge

	// HTTP sessions are adapter-owned and intentionally independent from the
	// one shared stdio subprocess session. Every successful HTTP initialize
	// mints a distinct client token bound to the negotiated protocol version.
	sessionMu      sync.Mutex
	sessions       map[string]stdioHTTPSession
	nextSessionSeq uint64
	sessionClock   func() time.Time
	// An admitted scoped notification is protected from automatic retirement
	// only while its write is pending. stdinMu allows at most one such write.
	projectNotificationSequence uint64

	done        chan struct{}                   // closed by Stop() to unblock pending handlers
	procExited  chan struct{}                   // closed by the watcher goroutine when cmd.Process.Wait() returns (Phase 1 — OS-exit detected, before pipe drain)
	childExited chan struct{}                   // closed by the watcher goroutine after the bounded pipe-drain wait (Phase 4 — pipes drained or pipeDrainTimeout fired); cmd.Wait runs out-of-line AFTER this close
	exitState   atomic.Pointer[os.ProcessState] // saved by Phase 1 from cmd.Process.Wait's return; the out-of-line cmd.Wait would otherwise rewrite cmd.ProcessState to nil (Codex bot P2 on f2dbea0); read via ExitState()

	// job is a Windows Job Object (no-op on POSIX) configured with
	// KILL_ON_JOB_CLOSE so the kernel reaps any descendant tree the
	// subprocess spawned (e.g. npx → node → mcp server) when our
	// daemon process is force-killed without a chance to run cleanup.
	// Set after cmd.Start(); released in Stop after killProcessTree.
	// See internal/process/jobobject_windows.go.
	job                  *process.Job
	original             *stdioOriginalLifecycle
	originalLaunch       *stdioOriginalLaunchOps
	prepared             *StdioLaunchPreparation
	preparedGeneration   *stdioLaunchGeneration
	launchContext        *StdioLaunchContext
	private              *isolatedStdioSession
	stderrMode           stdioStderrMode
	privateStdoutInvalid atomic.Bool
}

const maxMCPPostBodyBytes int64 = 1 << 20 // 1 MiB

// maxPendingRequests caps the number of concurrent in-flight JSON-RPC
// requests routed through one StdioHost subprocess. Beyond this the
// handler returns 429; legitimate MCP usage rarely exceeds a handful of
// concurrent requests per client, so 128 is a generous bound.
const maxPendingRequests = 128

// maxStdioHTTPSessions bounds the shared HTTP session registry. At the cap,
// initialization retires the oldest session without admitted child work.
// A retired session receives 404 on reuse.
const maxStdioHTTPSessions = 256

type stdioHTTPSession struct {
	protocolVersion string
	projectSelector string
	projectStale    bool
	sequence        uint64
	lastActivity    time.Time
}

// ErrTooManyPending is the sentinel a SendRPC pending-cap refusal satisfies
// via errors.Is. It is a THIRD identity class in the #492 error-shape model
// (context-shaped ⇔ delivered; other io errors ⇔ backend failure ⇒ teardown):
// a saturation refusal is neither — the backend is HEALTHY and nothing was
// written (pre-delivery), so callers must map it to a retryable signal
// WITHOUT tearing the backend down. handlePOST expresses the same condition
// as HTTP 429.
var ErrTooManyPending = errors.New("too many pending requests")

// pipeDrainTimeout caps how long the watcher goroutine waits for
// stdout/stderr scanners to drain to EOF before calling cmd.Wait.
//
//   - Fast-exiting children: scanners reach EOF within milliseconds; the
//     wait is essentially a no-op and Go's StdoutPipe/StderrPipe contract
//     is preserved (no truncation of the final response).
//   - Inherited-stdio descendants (Codex Cloud finding 63b417d2): a
//     descendant that inherited stdout/stderr can keep pipes open after
//     the immediate child exits. Without a deadline, the watcher would
//     never call cmd.Wait, childExited would never close, the supervisor
//     would never trigger scheduler restart, and Stop would wedge.
//   - Five seconds is enough for legitimate slow-flush patterns and
//     short enough to fail fast when descendants are reparenting.
const pipeDrainTimeout = 5 * time.Second

// stdioToolResponseTimeout is the default reply backstop for a stdio child.
// A known tool can require a longer wait for its own execution and cleanup.
// Client cancellation, host shutdown, and child exit still end the wait.
const stdioToolResponseTimeout = 30 * time.Minute

// Allow the local child to encode and publish a reply after execution cleanup.
const stdioToolReplyAllowance = time.Second

// requireJSONContentType returns true if Content-Type parses as exactly
// `application/json` (case-insensitive media type, parameters allowed).
// Empty Content-Type is rejected — MCP POST clients are required to set
// it; admitting empty would let CSRF probes bypass the gate via simple
// `text/plain` form posts that browsers can issue cross-origin.
//
// strings.HasPrefix(ct, "application/json") was the prior shape and
// admits `application/jsonx`. mime.ParseMediaType handles params (e.g.
// `application/json; charset=utf-8`) correctly.
func requireJSONContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mt, "application/json")
}

func NewStdioHost(cfg HostConfig) (*StdioHost, error) {
	if cfg.Command == "" {
		return nil, errors.New("HostConfig.Command is required")
	}
	if cfg.LaunchCapability != nil {
		if cfg.LaunchCapability.DirectImage == nil || cfg.Command != cfg.LaunchCapability.DirectImage.ImagePath ||
			len(cfg.Args) != 1 || cfg.Args[0] != "--role=frontend" {
			return nil, errors.New("cst-direct-v1 launch must use the exact receipt image and frontend argv")
		}
	}
	protocolCompatibility, err := mcpcompat.ResolveProtocolCompatibilityProfile(cfg.MCPProtocolCompatibilityProfile)
	if err != nil {
		return nil, fmt.Errorf("HostConfig.MCPProtocolCompatibilityProfile: %w", err)
	}
	return &StdioHost{
		cfg:                   cfg,
		protocolCompatibility: protocolCompatibility,
		testStdout:            make(chan []byte, 16),
		pending:               make(map[int64]chan json.RawMessage),
		sessions:              make(map[string]stdioHTTPSession),
		sessionClock:          time.Now,
		bridge:                NewProtocolBridge(),
		done:                  make(chan struct{}),
		procExited:            make(chan struct{}),
		childExited:           make(chan struct{}),
	}, nil
}

// closePipeChildEnd closes an exec.Cmd child-side stream (cmd.Stdin /
// cmd.Stdout / cmd.Stderr) if it is a Closer. After a *Pipe() helper
// succeeds, exec's StdinPipe/StdoutPipe/StderrPipe store the child end of the
// pipe pair on the corresponding cmd.Std* field (a *os.File) and only reclaim
// it inside cmd.Start(). On a partial-init early return — a LATER *Pipe()
// failed, so Start() never runs — that child end must be closed manually or it
// leaks until GC. Called only from the *Pipe()-failure branches of Start,
// where the process has not been launched, so there is no double-close with
// Start's own cleanup.
func closePipeChildEnd(stream any) {
	if c, ok := stream.(io.Closer); ok {
		_ = c.Close()
	}
}

// Start spawns the subprocess and begins the stdout reader goroutine.
// Returns an error if the subprocess fails to start.
func (h *StdioHost) Start(ctx context.Context) error {
	return h.start(ctx, false)
}

// StartPrepared consumes the original context and exact command. Original
// source/manifest/overlay/reference rechecks remain the upper CLI owner.
func (h *StdioHost) StartPrepared() error {
	return h.start(nil, true)
}

var errProjectBackendStartUnavailable = errors.New("automatic project backend requires original Windows stdio creation")

func (h *StdioHost) start(ctx context.Context, prepared bool) (retErr error) {
	project := projectBackendStartFrom(ctx)
	h.mu.Lock()
	originalAcquired := false
	defer func() {
		original := h.original
		h.mu.Unlock()
		if retErr != nil && originalAcquired && original != nil && h.private == nil {
			settlement, cleanupErr := h.StopObserved(context.Background())
			retErr = errors.Join(retErr, cleanupErr)
			if project != nil {
				// The automatic writer needs the original settlement even
				// when its cleanup itself returned no error.
				retErr = h.originalSettlementError(settlement, retErr)
			}
		}
	}()
	if h.started || (h.private != nil && h.stopped) {
		return errors.New("already started")
	}
	if project == nil && projectOperationGuardsFrom(ctx) != nil {
		return errProjectOperationRefused
	}
	if project != nil {
		if runtime.GOOS != "windows" || prepared || h.private != nil || h.cfg.LaunchCapability != nil {
			return errProjectBackendStartUnavailable
		}
		if !project.used.CompareAndSwap(false, true) {
			return errors.New("automatic project backend start already consumed")
		}
		h.projectBackend.Store(true)
	}

	var cmd *exec.Cmd
	if prepared {
		if h.stopped || h.prepared == nil {
			return &StdioLaunchPreparationError{cause: ErrStdioLaunchPartial, partial: h.prepared}
		}
		if err := h.prepared.validateFor(h); err != nil {
			return err
		}
		if projectBackendStartFrom(h.prepared.context.ctx) != nil {
			return errProjectBackendStartUnavailable
		}
		if !h.prepared.consumed.CompareAndSwap(false, true) {
			return &StdioLaunchPreparationError{cause: ErrStdioLaunchConsumed, partial: h.prepared}
		}
		ctx, cmd = h.prepared.context.ctx, h.prepared.command
	} else {
		if h.prepared != nil {
			return &StdioLaunchPreparationError{cause: ErrStdioLaunchPartial, partial: h.prepared}
		}
		parent := os.Environ()
		if h.launchContext != nil {
			parent = h.launchContext.environment
		}
		cmd = prepareStdioCommand(ctx, h.cfg, parent)
	}
	launchUnset := append(append([]string{}, h.cfg.UnsetEnv...), LaunchCapabilityHandleEnv)
	if selected, err := h.startOriginal(ctx, cmd); selected {
		originalAcquired = true
		return err
	}
	if project != nil {
		return errProjectBackendStartUnavailable
	}
	if h.private != nil {
		return ErrIsolatedStdioUnavailable
	}

	// Partial-init pipe cleanup: each successful *Pipe() call opens a pipe
	// PAIR (2 fds). One end is returned to us (the parent end: stdin/stdout);
	// the OTHER end is stored on cmd.Stdin/cmd.Stdout (the child end, appended
	// to exec's childIOFiles) and is only auto-closed once cmd.Start() runs.
	// If a LATER *Pipe() call fails before Start(), BOTH ends of each earlier
	// pair leak — closing only the returned parent end still leaks the child
	// end held on cmd.Std* until GC. These paths are the in-process
	// LazyProxy.ensureMaterialized re-materialize routes (idle-reap,
	// onSendFailure, client-retry), so a leak compounds under fd pressure on a
	// long-lived process. Close the parent end AND the child end (via
	// closePipeChildEnd) before the early return.
	//
	// StdinPipe failure needs NO cleanup: os.Pipe() itself failed, so nothing
	// is open yet. cmd.Start() failure needs NO manual cleanup either: Go's
	// exec.Cmd.Start defers closeDescriptors on any error return before the
	// process spawns (verified against os/exec/exec.go), closing both parent
	// and child ends, so closing here would be a redundant double-close.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()            // parent write end (StdinPipe return)
		closePipeChildEnd(cmd.Stdin) // child read end (stored on cmd.Stdin)
		return fmt.Errorf("stdout pipe: %w", err)
	}
	// Stderr is NOT part of the JSON-RPC protocol channel. openStderrSink
	// below routes it through the daemonDiagWriter contract: log file
	// (durable) + os.Stderr (TTY only) / io.Discard (non-TTY).
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()             // parent write end
		_ = stdout.Close()            // parent read end (StdoutPipe return)
		closePipeChildEnd(cmd.Stdin)  // child read end (stored on cmd.Stdin)
		closePipeChildEnd(cmd.Stdout) // child write end (stored on cmd.Stdout)
		return fmt.Errorf("stderr pipe: %w", err)
	}
	var launchCapability *preparedLaunchCapability
	if h.cfg.LaunchCapability != nil {
		launchCapability, err = prepareLaunchCapability(ctx, *h.cfg.LaunchCapability, productionLaunchCapabilityOps())
		if err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			_ = stderr.Close()
			closePipeChildEnd(cmd.Stdin)
			closePipeChildEnd(cmd.Stdout)
			closePipeChildEnd(cmd.Stderr)
			return fmt.Errorf("prepare launch capability: %w", err)
		}
		if launchCapability != nil {
			if err := launchCapability.apply(cmd); err != nil {
				launchCapability.cancel()
				_ = launchCapability.close()
				_ = stdin.Close()
				_ = stdout.Close()
				_ = stderr.Close()
				closePipeChildEnd(cmd.Stdin)
				closePipeChildEnd(cmd.Stdout)
				closePipeChildEnd(cmd.Stderr)
				return fmt.Errorf("apply launch capability: %w", err)
			}
			cmd.Env = composeChildEnv(
				mapWithOverride(h.cfg.Env, LaunchCapabilityHandleEnv, launchCapability.environmentValue()),
				launchUnset,
			)
		}
	}

	start := cmd.Start
	if launchCapability != nil {
		start = func() error { return launchCapability.start(cmd.Start) }
	}
	if err := start(); err != nil {
		return fmt.Errorf("start subprocess: %w", err)
	}
	// Place subprocess into a Windows Job Object with KILL_ON_JOB_CLOSE
	// so descendant processes (npx → node → mcp server, etc.) cannot
	// outlive our parent on force-kill. POSIX is a no-op stub for now.
	// See internal/process/jobobject_windows.go.
	if job, jobErr := process.NewKillOnCloseJob(); jobErr == nil {
		if err := job.Assign(cmd); err != nil {
			_ = job.Close()
			fmt.Fprintf(daemonDiagWriter(), "warn: assign stdio child to Job Object: %v (orphan protection disabled for this child)\n", err)
		} else {
			h.job = job
		}
	} else {
		fmt.Fprintf(daemonDiagWriter(), "warn: create Job Object: %v (orphan protection disabled)\n", jobErr)
	}
	// Forward stderr through openStderrSink: rotated log file when
	// LogPath is set, plus os.Stderr only when mcphub's stderr is a
	// real terminal. Mirrors HTTPHost behavior so
	// `mcphub logs <server>` shows actual subprocess output instead of
	// "(no output yet)" for stdio-bridge daemons.
	stderrReader := h.stderrReader(stderr)
	var pipesDrained sync.WaitGroup
	pipesDrained.Add(2)

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer pipesDrained.Done()
		result := stderrReader()
		if h.stderrMode == stdioStderrPrivate {
			result.logPrivate()
		}
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxStdioResponseFrameBytes)

	h.cmd = cmd
	h.stdin = stdin
	h.stdoutScan = scanner
	h.started = true

	// Reader goroutine: pipes every stdout line to testStdout (and, in later
	// tasks, to the ID-routing map for HTTP response delivery).
	h.wg.Add(1)
	go func() {
		h.readStdoutLoop()
		pipesDrained.Done()
		if failure := h.stdoutFailure.Load(); failure != nil {
			// The reader is no longer counted in either drain. Stop may join both.
			err := h.Stop()
			h.LogSupervisorEvent(failure.Error())
			if err != nil {
				h.LogSupervisorEvent(fmt.Sprintf("stop after stdout failure: %v", err))
			}
		}
	}()

	// Watcher goroutine: five phases reconciling six constraints.
	//
	// 1. Codex Cloud finding 63b417d2: childExited must close in
	//    BOUNDED time after OS-exit even when a descendant inherited
	//    stdout/stderr — supervisor restart cannot wait indefinitely.
	//    PR #117's unbounded pipesDrained.Wait() before close was the
	//    bug; bounding it via pipeDrainTimeout below preserves the
	//    fix.
	//
	// 2. Go's StdoutPipe/StderrPipe contract: cmd.Wait closes the
	//    pipes once it returns, so calling Wait before the scanners
	//    have drained to EOF truncates the final buffered output.
	//    Fast-exiting children (a shell that writes one JSON line and
	//    exits) lose their last response otherwise.
	//
	// 3. Codex bot P1 on f2512fe: the bounded pipe-drain timeout must
	//    only arm after the child has exited. Otherwise any daemon
	//    that runs longer than `pipeDrainTimeout` always falls into
	//    the timeout path while it is still healthy, which both
	//    truncates final output AND emits a misleading "child exited"
	//    warning while the child is alive.
	//
	// 4. Codex bot P1 on 34b1a30: childExited must NOT close ahead of
	//    pipe drain. A child can write its final reply, exit, and have
	//    the scanner deliver that reply AFTER childExited closes —
	//    handlePOST's select would non-deterministically pick the
	//    childExited branch and return 502 even though a valid response
	//    arrived. Closing childExited after pipe drain (or the bounded
	//    timeout) ensures handlePOST sees a ready respCh first.
	//
	// 5. Codex bot P2 on f2dbea0: cmd.Process.Wait()'s returned
	//    ProcessState must be persisted somewhere readable so the exit
	//    code / signal info is recoverable for diagnostics. Phase 1
	//    saves it to h.exitState (read via ExitState()) — NOT to
	//    cmd.ProcessState, because Phase 3's cmd.Wait would rewrite
	//    cmd.ProcessState to nil during its ECHILD-returning internal
	//    Process.Wait re-call.
	//
	// 6. Codex bot P1 on 0e903bd: cmd.Wait MUST be called so os/exec
	//    releases its internal resources. exec.CommandContext's
	//    Start() launches a context-watcher goroutine that only
	//    exits when cmd.Wait drains its result channel; never
	//    calling cmd.Wait leaks that goroutine for the host context's
	//    lifetime. Phase 3 calls cmd.Wait — its closeDescriptors does
	//    double duty as the unblock-the-scanners path for inherited
	//    descendants holding the pipes.
	//
	// Phase 1: cmd.Process.Wait() reaps the OS child WITHOUT closing
	// the pipe read-ends. We persist the returned ProcessState onto
	// h.exitState (NOT cmd.ProcessState — Phase 3's cmd.Wait would
	// rewrite cmd.ProcessState to nil because its internal Process.Wait
	// re-call returns ECHILD). Callers read h.exitState via ExitState().
	// Codex bot P2 on f2dbea0: discarding the wait result drops exit
	// diagnostics and turns every exit into the same syscall error
	// shape. childExited stays unsignaled until Phase 4 (Codex bot P1
	// on 34b1a30: closing childExited ahead of pipe drain races with
	// response delivery — handlePOST's select could non-deterministically
	// pick the childExited branch and 502 a valid response that the
	// scanner is about to dispatch to respCh).
	//
	// Phase 2: bounded wait for scanners to drain the buffered output
	// the child wrote before exit. The bound only arms here, after
	// Phase 1 completes — so it cannot fire while the child is
	// healthy. h.done short-circuits this on Stop. The pipeDrainTimeout
	// is the upper bound on Codex Cloud finding 63b417d2 supervisor
	// restart latency for the inherited-stdio descendant case
	// (descendant holds parent's stdout/stderr fds open).
	//
	// Phase 3: close stdout/stderr read-ends manually. This unblocks
	// any scanners blocked on inherited-descendant pipes (read returns
	// "file already closed") quickly — without waiting for cmd.Wait's
	// internal Process.Wait re-call, which under heavy parallel load
	// on Windows has been observed to add seconds of latency to Stop.
	//
	// Phase 4: close(childExited) NOW — after scanners drained or the
	// bounded timeout fired. Any final response the child wrote before
	// exit has reached respCh by this point, so handlePOST's select
	// observes a ready respCh in the same iteration and prefers it
	// over childExited. Closing childExited here keeps Stop fast
	// because Stop's wait on h.childExited returns immediately.
	//
	// Phase 5: cmd.Wait() in a SEPARATE goroutine — REQUIRED so os/exec
	// releases its internal resources. exec.CommandContext's Start()
	// spawns a context-watcher goroutine that only exits when cmd.Wait
	// drains its result channel (Codex bot P1 on 0e903bd: never calling
	// cmd.Wait leaks that goroutine). Running it in a SEPARATE goroutine
	// after the watcher has already signaled childExited means the slow
	// cmd.Wait path (seconds under heavy parallel load on Windows due
	// to its internal Process.Wait re-call) does not extend Stop's wall
	// time. The ProcessState we want is already in h.exitState; pipes
	// are already closed; cmd.Wait's only remaining work is the watchCtx
	// drain plus an idempotent closeDescriptors on the parentIOPipes
	// we already closed manually.
	go func() {
		if launchCapability != nil {
			defer launchCapability.cancel()
		}
		state, _ := cmd.Process.Wait()
		if state != nil {
			h.exitState.Store(state)
		}
		close(h.procExited)

		drained := make(chan struct{})
		go func() {
			pipesDrained.Wait()
			close(drained)
		}()
		select {
		case <-drained:
		case <-h.done:
		case <-time.After(pipeDrainTimeout):
			fmt.Fprintf(daemonDiagWriter(),
				"warn: stdout/stderr scanners did not reach EOF within %s after stdio child exited; a descendant likely inherited the pipes — proceeding so daemon liveness is reported\n",
				pipeDrainTimeout)
		}
		_ = stdout.Close()
		_ = stderr.Close()
		close(h.childExited)

		go func() {
			_ = cmd.Wait()
			// cmd.Wait's internal Process.Wait re-call returns ECHILD
			// because Phase 1 already reaped the zombie, so cmd.Wait
			// leaves cmd.ProcessState = nil. Under GODEBUG=execwait=1|2
			// Go's exec leak checker panics on nil ProcessState with
			// "Cmd started a Process but leaked without a call to Wait"
			// even though we DID call Wait — Codex Cloud bot P2 on
			// d49cffc (host.go:345) flagged this as a debug/CI hazard.
			// Restore cmd.ProcessState from h.exitState so the leak
			// checker sees a non-nil state when its finalizer runs.
			if state := h.exitState.Load(); state != nil {
				cmd.ProcessState = state
			}
		}()
	}()

	return nil
}

// ChildExited returns a channel that is closed when the subprocess exits
// for any reason. Callers may select on it to react to unexpected death
// (the outer daemon loop) or to confirm clean shutdown (Stop()).
func (h *StdioHost) ChildExited() <-chan struct{} {
	return h.childExited
}

// LogSupervisorEvent appends a structured "supervisor: <event>" line
// to the daemon's LogPath (if configured) AND mirrors to os.Stderr
// when mcphub's own stderr is a real terminal.
//
// Designed for callers in the cobra supervisor (internal/cli/daemon.go)
// to record Stop errors and other late-stage events with end-to-end
// durability — Codex CLI xhigh re-review on 479cbc3 (P2 #4): stderr
// alone is not durable under scheduled paths (Task Scheduler etc. can
// drop daemon stderr), and embedding the error in the cobra exit
// message routes it through the same os.Stderr channel via
// cmd.PrintErrln, providing zero additional durability. The rotated
// LogPath file IS durable because it is the same file `mcphub logs`
// reads from, the same file the scheduler does NOT need to redirect
// stderr to capture, and the same file rotated under the daemon's
// own retention.
//
// Re-opens the log file on each call rather than reusing h.logFile so
// it remains usable AFTER Stop has closed h.logFile (the supervisor
// callers run after Stop returns).
//
// Issue #162 closure: the stderr leg now goes through daemonDiagWriter,
// so the operator sees the event on an interactive console (TTY) but
// pipe/file stderr (scheduler-spawned daemon, OR mcphub running as a
// stdio child of an MCP client) gets io.Discard instead of corrupting
// the parent's inherited stdio with "warn: supervisor: ..." lines.
// The durable LogPath append is unchanged.
//
// Best effort: open / write errors are absorbed.
func (h *StdioHost) LogSupervisorEvent(event string) {
	fmt.Fprintf(daemonDiagWriter(), "warn: supervisor: %s\n", event)
	if h.cfg.LogPath == "" {
		return
	}
	f, err := os.OpenFile(h.cfg.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] supervisor: %s\n", time.Now().UTC().Format(time.RFC3339Nano), event)
}

// ExitState returns the subprocess's ProcessState after it has exited,
// or nil before exit. Mirrors HTTPHost.ExitState() so the supervisor
// can capture exit code / signal info for diagnostics. Codex bot P2
// on f2dbea0 — without this, callers that want to distinguish a
// controlled sys.exit from a native crash from a parent kill see only
// "subprocess died unexpectedly" with no further detail.
//
// Backed by an atomic.Pointer rather than cmd.ProcessState because the
// watcher's Phase 3 cmd.Wait rewrites cmd.ProcessState to nil during
// its ECHILD-returning internal Process.Wait re-call. Reading is safe
// concurrent with the writer in Phase 1.
func (h *StdioHost) ExitState() *os.ProcessState {
	return h.exitState.Load()
}

// Stop terminates the subprocess and closes all pipes.
//
// Stop does NOT call cmd.Process.Wait(); that call is owned exclusively by
// the watcher goroutine spawned in Start() so there is no double-Wait race.
// Instead, Stop signals Kill() (if the child is still alive) and then blocks
// on h.childExited to confirm the watcher saw the exit and closed the pipes.
//
// Returns a non-nil error if the subprocess did not exit within the 1s
// post-kill window. This communicates the leaked-daemon risk to callers
// (Codex bot P2 on 34b1a30) so they can log, alert, or escalate; previously
// Stop returned nil unconditionally and callers believed shutdown succeeded
// while the old child + watcher could still be alive.
func (h *StdioHost) Stop() error {
	h.mu.Lock()
	if h.original != nil {
		h.mu.Unlock()
		_, err := h.StopObserved(context.Background())
		return err
	}
	defer h.mu.Unlock()
	if !h.started || h.stopped {
		return nil
	}
	h.stopped = true
	h.retireHTTPSessions()
	close(h.done) // unblock any pending HTTP handlers waiting on the subprocess
	_ = h.stdin.Close()
	if h.cmd != nil && h.cmd.Process != nil {
		// Only tree-kill if the OS has not already exited the immediate
		// child. After cmd.Process.Wait() reaps the zombie (Phase 1), the
		// PID is eligible for reuse on POSIX, so issuing a fresh
		// PID-based taskkill/pkill could kill an unrelated process.
		// procExited (closed in Phase 1) — NOT childExited (closed in
		// Phase 4 after pipe drain) — is the correct gate: childExited
		// can stay open for up to pipeDrainTimeout after OS-exit when an
		// inherited-stdio descendant holds pipes, and during that window
		// the original PID may already have been reused.
		select {
		case <-h.procExited:
			// already exited; no kill needed
		default:
			// Tree-kill so wrappers (npx, uvx, uv, node launchers) and
			// their real child servers all go down together. Plain
			// Process.Kill only kills the wrapper; its child would keep
			// its stdin/stdout pipes open past the Wait-watcher close
			// and the port bound past Stop's return. POSIX uses SIGKILL
			// (not SIGTERM) so TERM-ignoring children cannot survive.
			//
			// Codex CLI xhigh re-review on 479cbc3 (P2): the outer
			// default-arm-then-kill shape is racy — procExited can
			// close BETWEEN the arm and the syscall, freeing the PID
			// for OS reuse, and we'd kill an unrelated reused PID.
			// Re-check inside the inner select to narrow the race
			// window from "any time" to "between the inner default
			// and the actual syscall" — microseconds rather than
			// scheduling-bounded.
			select {
			case <-h.procExited:
				// raced; just exited, skip kill
			default:
				_ = killProcessTree(h.cmd.Process.Pid)
			}
		}
	}
	// Wait for the watcher goroutine to close childExited (Phase 4 —
	// after pipe drain). Capped at 1s: h.done was just closed which
	// unblocks the watcher's pipe-drain select immediately, killProcessTree
	// terminates the child synchronously on both Windows (taskkill /F)
	// and POSIX (SIGKILL via the updated treekill.go), and Phase 4 only
	// needs the watcher's cmd.Wait reap to run. Returning an error on
	// timeout surfaces the leaked-daemon risk per Codex bot P2.
	var stopErr error
	select {
	case <-h.childExited:
	case <-time.After(1 * time.Second):
		pid := -1
		if h.cmd != nil && h.cmd.Process != nil {
			pid = h.cmd.Process.Pid
		}
		stopErr = fmt.Errorf("stdio host stop: subprocess did not exit within 1s after tree-kill (pid=%d) — child or watcher may still be alive, expect port-collision on restart", pid)
	}
	// Release the Job Object handle BEFORE waiting on reader goroutines.
	// On Windows, KILL_ON_JOB_CLOSE then terminates any descendants that
	// inherited stdout/stderr fds, which unblocks the readers and lets
	// h.wg.Wait() return. Doing this AFTER h.wg.Wait() created the
	// deadlock Codex finding 63b417d2 reported: a reparented descendant
	// holding the pipes open made the readers wait forever, and the job
	// object was never closed because we were stuck.
	if h.job != nil {
		_ = h.job.Close()
		h.job = nil
	}
	// Bound the reader-goroutine wait. POSIX has no equivalent of the
	// Windows Job Object kill-on-close path, so an inherited-stdio
	// descendant on Linux/macOS may still block reader EOF after the
	// watcher saw cmd.Wait() return. Cap is short — the outer daemon
	// will exit the host process anyway, and orphaned descendants are
	// reparented to PID 1 / launchd / systemd which will reap them on
	// session teardown.
	wgDone := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(wgDone)
	}()
	select {
	case <-wgDone:
	case <-time.After(1 * time.Second):
	}
	if h.logFile != nil {
		_ = h.logFile.Close()
	}
	return stopErr
}

// openStderrSink returns a writer for child stderr.
//
// Path matrix (issue #162 closure — every branch is non-TTY safe):
//
//	LogPath set    + TTY     → tee(rotatingFileWriter, os.Stderr)
//	LogPath set    + non-TTY → rotatingFileWriter only (log file is the durable record)
//	LogPath empty  + TTY     → os.Stderr (interactive debug — operator wants live output)
//	LogPath empty  + non-TTY → io.Discard (no log file, no terminal — bytes are dropped to
//	                            avoid corrupting the parent's inherited stdio)
//	mkdir/rotate/open error  → daemonDiagWriter() (file-or-discard) for the warn line +
//	                            io.Discard for child output (LogPath is broken; there is no
//	                            durable channel to surface the child to)
//
// The "non-TTY + LogPath empty" path was the residual leak after the 401885b commit gated
// only the happy path; the fallback paths in this function (mkdir fail, file-open fail)
// also leaked because they returned raw os.Stderr.
//
// The file leg is wrapped in a best-effort writer that rotates inline when the on-disk
// size grows past the cap and absorbs all rotation / write / open errors.
func (h *StdioHost) openStderrSink() io.Writer {
	if h.cfg.LogPath == "" {
		return daemonDiagWriter()
	}
	if err := os.MkdirAll(filepath_Dir(h.cfg.LogPath), 0o755); err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: mkdir log dir: %v\n", err)
		// LogPath is broken — there is no durable sink for child output.
		// Returning daemonDiagWriter() (not raw os.Stderr) preserves the
		// non-TTY silence contract; on a real terminal the operator still
		// sees the subprocess for debug.
		return daemonDiagWriter()
	}
	if err := RotateIfLarge(h.cfg.LogPath, 10*1024*1024, 5); err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: rotate log: %v\n", err)
	}
	f, err := os.OpenFile(h.cfg.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(daemonDiagWriter(), "warn: open log %q: %v\n", h.cfg.LogPath, err)
		return daemonDiagWriter()
	}
	rfw := &rotatingFileWriter{path: h.cfg.LogPath, file: f, maxBytes: 10 * 1024 * 1024, keep: 5}
	h.logFile = rfw
	// codex deep-sec PR #164 r2 P2: read the probe through the
	// mutex-honoring helper so concurrent SetStderrIsTerminalForTest
	// doesn't race with this hot-path check.
	if isStderrTerminal() {
		return io.MultiWriter(rfw, os.Stderr)
	}
	return rfw
}

// rotatingFileWriter writes to a log file, rotating it inline when its
// on-disk size grows past maxBytes. All errors (rotation, reopen, write)
// are absorbed and surfaced as a single warn line on os.Stderr so that
// the surrounding io.MultiWriter(rfw, os.Stderr) keeps the stderr leg
// alive when the file leg breaks.
//
// Write always returns (len(p), nil) — Codex-finding fix for PR #72.
type rotatingFileWriter struct {
	mu          sync.Mutex
	path        string
	file        *os.File
	maxBytes    int64
	keep        int
	written     int64
	rotateBroke bool // log "leg disabled" once
}

func (r *rotatingFileWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.maybeRotateLocked()
	if r.file != nil {
		if n, werr := r.file.Write(p); werr != nil {
			r.disableLocked(fmt.Errorf("write log: %w", werr))
		} else {
			r.written += int64(n)
		}
	}
	return len(p), nil
}

func (r *rotatingFileWriter) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeLocked()
}

func (r *rotatingFileWriter) closeLocked() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

func (r *rotatingFileWriter) maybeRotateLocked() {
	if r.file == nil || r.maxBytes <= 0 {
		return
	}
	if r.written < r.maxBytes {
		// Cheap path — no stat call until our write counter hints we
		// might be near the threshold.
		return
	}
	r.written = 0
	if err := r.closeLocked(); err != nil {
		r.disableLocked(fmt.Errorf("close before rotate: %w", err))
		return
	}
	if err := RotateIfLarge(r.path, r.maxBytes, r.keep); err != nil {
		r.disableLocked(fmt.Errorf("rotate: %w", err))
		return
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.disableLocked(fmt.Errorf("reopen after rotate: %w", err))
		return
	}
	r.file = f
}

func (r *rotatingFileWriter) disableLocked(cause error) {
	_ = r.closeLocked()
	if !r.rotateBroke {
		fmt.Fprintf(daemonDiagWriter(), "warn: stdio log file leg disabled (%v); stderr forwarding continues\n", cause)
		r.rotateBroke = true
	}
}

// writeStdin sends a line (terminated with '\n') to the subprocess stdin.
// Safe for concurrent callers: the buffer+newline are concatenated into a
// single slice and sent under stdinMu so two callers cannot interleave on
// the JSON-RPC wire to the subprocess.
func (h *StdioHost) writeStdin(line []byte) error {
	h.stdinMu.Lock()
	defer h.stdinMu.Unlock()
	return h.writeStdinLocked(line)
}

func (h *StdioHost) writeRPCStdin(ctx context.Context, methodJSON json.RawMessage, line []byte) error {
	project := h.projectBackend.Load()
	guards := projectOperationGuardsFrom(ctx)
	if !project && guards == nil {
		return h.writeStdin(line)
	}
	var method string
	_ = json.Unmarshal(methodJSON, &method)
	if method != "tools/call" {
		return h.writeStdin(line)
	}
	if !project || guards == nil {
		return errProjectOperationRefused
	}
	h.stdinMu.Lock()
	defer h.stdinMu.Unlock()
	if failure := h.stdoutFailure.Load(); failure != nil {
		return failure
	}
	if err := guards.admit(ctx); err != nil {
		return err
	}
	return h.writeStdinLocked(line)
}

func (h *StdioHost) writeStdinLocked(line []byte) error {
	if failure := h.stdoutFailure.Load(); failure != nil {
		return failure
	}
	_, err := h.stdin.Write(stdioLine(line))
	return err
}

func stdioLine(line []byte) []byte {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		b := make([]byte, 0, len(line)+1)
		b = append(b, line...)
		return append(b, '\n')
	}
	return line
}

// stdioOutputMember records field presence without copying the payload.
type stdioOutputMember bool

func (present *stdioOutputMember) UnmarshalJSON([]byte) error {
	*present = true
	return nil
}

type stdioOutputMethod bool

func (present *stdioOutputMethod) UnmarshalJSON(raw []byte) error {
	*present = true
	// Preserve the stdout decoder's method type check for private hosts.
	var method string
	return json.Unmarshal(raw, &method)
}

// stdioResponseID identifies response envelopes with a Hub-style integer ID.
func stdioResponseID(line []byte) (int64, bool, error) {
	var envelope struct {
		JSONRPC json.RawMessage   `json:"jsonrpc"`
		ID      json.RawMessage   `json:"id"`
		Method  stdioOutputMethod `json:"method"`
		Result  stdioOutputMember `json:"result"`
		Error   stdioOutputMember `json:"error"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return 0, false, err
	}
	if envelope.Method || envelope.Result == envelope.Error {
		return 0, false, nil
	}
	var version string
	if err := json.Unmarshal(envelope.JSONRPC, &version); err != nil || version != "2.0" {
		return 0, false, nil
	}
	id, err := strconv.ParseInt(string(envelope.ID), 10, 64)
	if err != nil {
		return 0, false, nil
	}
	return id, true, nil
}

// maxStdioResponseFrameBytes bounds the complete JSON-RPC line, including
// the delimiter. Keep the HDF5 producer's frame budget within this bound.
const maxStdioResponseFrameBytes = 1024 * 1024

type stdioStdoutReadError struct{ cause error }

func (e *stdioStdoutReadError) Error() string {
	if errors.Is(e.cause, bufio.ErrTooLong) {
		return fmt.Sprintf("subprocess stdout frame exceeds %d bytes", maxStdioResponseFrameBytes)
	}
	return "subprocess stdout read failed"
}

func (e *stdioStdoutReadError) Unwrap() error { return e.cause }

func (h *StdioHost) respondStdoutFailure(w http.ResponseWriter) bool {
	if failure := h.stdoutFailure.Load(); failure != nil {
		http.Error(w, failure.Error(), http.StatusBadGateway)
		return true
	}
	return false
}

// readStdoutLoop dispatches JSON-RPC responses to waiting callers.
// All other lines and unmatched responses go only to the raw test observer.
func (h *StdioHost) readStdoutLoop() {
	defer h.wg.Done()
	for h.stdoutScan.Scan() {
		line := append([]byte(nil), h.stdoutScan.Bytes()...)
		id, isResponse, decodeErr := stdioResponseID(line)
		if decodeErr != nil && h.private != nil {
			h.privateStdoutInvalid.Store(true)
		}
		if isResponse && h.receiveStdioResponse(id, line) {
			continue
		}
		select {
		case h.testStdout <- line:
		default:
		}
	}
	if err := h.stdoutScan.Err(); err != nil {
		if errors.Is(err, os.ErrClosed) {
			select {
			case <-h.done:
				return
			case <-h.procExited:
				return
			default:
			}
		}
		h.stdoutFailure.Store(&stdioStdoutReadError{cause: err})
	}
}

func (h *StdioHost) receiveStdioResponse(id int64, line json.RawMessage) bool {
	h.pendingMu.Lock()
	ch, ok := h.pending[id]
	if _, owned := h.requestOwners[id]; owned {
		delete(h.requestOwners, id)
		delete(h.pending, id)
	}
	h.pendingMu.Unlock()
	if ch != nil {
		select {
		case ch <- line:
		default:
		}
	}
	return ok
}

// HTTPHandler serves JSON-RPC over POST /mcp and retires sessions on DELETE.
// Subprocess output is routed to the matching POST, so a valid GET returns 405.
func (h *StdioHost) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", h.handleMCPHTTP)
	if h.cfg.ProjectBindingObserver != nil {
		mux.HandleFunc(projectMCPPath+"{selector}", h.handleMCPHTTP)
	}
	return mux
}

func (h *StdioHost) handleMCPHTTP(w http.ResponseWriter, r *http.Request) {
	if rejectUnsafeLoopbackRequest(w, r) {
		return
	}
	if selector := r.PathValue("selector"); selector != "" {
		if r.URL.EscapedPath() != projectMCPPath+selector {
			http.NotFound(w, r)
			return
		}
		if len(r.Header.Values("Mcp-Session-Id")) > 1 {
			http.Error(w, "multiple session ids", http.StatusBadRequest)
			return
		}
	}
	switch r.Method {
	case http.MethodPost:
		h.handlePOST(w, r)
	case http.MethodDelete:
		sid, session, ok := h.validateRequestSession(w, r)
		if !ok {
			return
		}
		h.sessionMu.Lock()
		deleted := h.retireHTTPSessionLocked(sid, session.sequence)
		h.sessionMu.Unlock()
		if !deleted {
			http.Error(w, "unknown session id", http.StatusNotFound)
			return
		}
		// The subprocess stays alive because it is shared across HTTP
		// sessions; only this adapter-owned session is terminated.
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if _, ok := h.validateRequestProtocolVersion(w, r); !ok {
			return
		}
		fallthrough
	default:
		writeMCPMethodNotAllowed(w, stdioHTTPAllowedMethods)
	}
}

func (h *StdioHost) handlePOST(w http.ResponseWriter, r *http.Request) {
	post, ok := parseStdioPOST(w, r, false)
	if ok {
		h.handleParsedPOST(w, r, post)
	}
}

type stdioPOST struct {
	body   []byte
	msg    map[string]json.RawMessage
	method string
}

func parseStdioPOST(w http.ResponseWriter, r *http.Request, private bool) (stdioPOST, bool) {
	// Content-Type gate runs FIRST — before body read, JSON parse, or
	// pending-slot reservation. A `text/plain` CSRF probe must not
	// consume the body parser, the unmarshal path, or a pending slot.
	// Codex finding: PR #62 placed this AFTER body parse (still
	// readable to CSRF as far as DoS goes); PR #123 used a prefix
	// match that admits `application/jsonx`.
	if !requireJSONContentType(r.Header.Get("Content-Type")) {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return stdioPOST{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMCPPostBodyBytes)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return stdioPOST{}, false
		}
		message := "unable to read request"
		if !private {
			message = "read body: " + err.Error()
		}
		http.Error(w, message, http.StatusBadRequest)
		return stdioPOST{}, false
	}
	if private && !utf8.Valid(body) {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return stdioPOST{}, false
	}
	var msg map[string]json.RawMessage
	var errJSON error
	if r.PathValue("selector") != "" {
		msg, errJSON = decodeProjectRequest(body)
	} else {
		errJSON = json.Unmarshal(body, &msg)
	}
	if errJSON != nil {
		message := "invalid JSON"
		if !private {
			message += ": " + errJSON.Error()
		}
		http.Error(w, message, http.StatusBadRequest)
		return stdioPOST{}, false
	}

	// Snapshot the original method once. Used by the initialize cache,
	// the __read_resource__ rewrite, and the post-response injection hook.
	var origMethod string
	if m, ok := msg["method"]; ok {
		_ = json.Unmarshal(m, &origMethod)
	}
	return stdioPOST{body: body, msg: msg, method: origMethod}, true
}

func (h *StdioHost) handleParsedPOST(w http.ResponseWriter, r *http.Request, post stdioPOST) {
	if h.private == nil && h.respondStdoutFailure(w) {
		return
	}
	body, msg, origMethod := post.body, post.msg, post.method
	origIDRaw, hasID := msg["id"]
	requestedProtocolVersion := initializeRequestProtocolVersion(msg)
	var privateOperation *isolatedStdioOperation
	var sid string
	var session stdioHTTPSession
	if h.private != nil {
		var admitted bool
		privateOperation, admitted = h.private.beginPOST(w, r, post)
		if !admitted {
			return
		}
		if privateOperation != nil {
			defer h.private.finishOperation(privateOperation)
		}
	} else if origMethod == "initialize" {
		if _, ok := h.validateRequestProtocolVersion(w, r); !ok {
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "" {
			http.Error(w, "initialize must not include a session id", http.StatusBadRequest)
			return
		}
	} else {
		var ok bool
		sid, session, ok = h.validateRequestSession(w, r)
		if !ok {
			return
		}
	}

	selector := r.PathValue("selector")
	var requestOwner stdioRequestOwner
	if h.private == nil && origMethod == "notifications/cancelled" {
		h.cancelOwnedRequest(w, r, post, sid, session)
		return
	}
	if h.private == nil && hasID && sid != "" {
		if id := sharedRequestID(origIDRaw); id != "" {
			requestOwner = stdioRequestOwner{session: sid, sequence: session.sequence, id: id}
		}
	}
	if selector != "" {
		if session.projectStale {
			http.Error(w, "project binding unavailable", http.StatusNotFound)
			return
		}
		entry, err := api.ResolveProjectBinding(h.cfg.ProjectBindingObserver, selector, "")
		if err != nil {
			h.markProjectSessionStale(sid, session.sequence)
			http.Error(w, "project binding unavailable", http.StatusNotFound)
			return
		}
		if origMethod == "tools/call" {
			if err := bindProjectToolCall(msg, selector, entry.WorkspacePath); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}

	// Initialize-cache short-circuit. Stdio MCP servers expect `initialize`
	// once per process lifetime; on a cache hit we replay the prior response
	// with the caller's id substituted, without touching the subprocess.
	if h.private == nil && hasID && origMethod == "initialize" {
		if cached := h.bridge.InitCached(); cached != nil {
			var respMsg map[string]json.RawMessage
			_ = json.Unmarshal(cached, &respMsg)
			respMsg["id"] = origIDRaw
			out, _ := json.Marshal(respMsg)
			h.writeStdioJSONResponse(w, r, origMethod, requestedProtocolVersion, out)
			return
		}
	}

	// Capability bridge: rewrite tools/call targeting a synthetic tool
	// (__read_resource__ today, __get_prompt__/__list_prompts__ once
	// Phase 2 lands) into the underlying MCP method. action.Active
	// stays non-nil through the response path so TransformResponse can
	// reshape the body.
	var action BridgeAction
	if hasID {
		action = h.bridge.TransformRequest(msg)
		if action.SynthError != nil {
			writeToolCallError(w, origIDRaw, action.SynthError.Error())
			return
		}
	}

	// Notifications have no id; we forward-and-forget.
	if !hasID {
		if h.private != nil || selector != "" {
			body, _ = json.Marshal(msg)
		} else if h.cfg.ProjectBindingObserver != nil {
			// The child reads one JSON value per line, including when a legacy
			// caller sends a pretty-printed notification.
			var line bytes.Buffer
			_ = json.Compact(&line, body)
			body = line.Bytes()
		}
		if !h.writePOST(w, r, body, privateOperation, 0, sid, session) {
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// Rewrite id to an internal counter to avoid collisions across HTTP clients.
	internalID := h.nextInternalID.Add(1)
	if selector != "" && origMethod == "tools/call" {
		// Keep scoped tool requests in their reserved child ID range.
		internalID = -internalID
	}
	msg["id"] = json.RawMessage(strconv.FormatInt(internalID, 10))
	rewritten, _ := json.Marshal(msg)

	respCh := make(chan json.RawMessage, 1)
	h.pendingMu.Lock()
	if len(h.pending) >= maxPendingRequests {
		h.pendingMu.Unlock()
		http.Error(w, "too many pending requests", http.StatusTooManyRequests)
		return
	}
	h.pending[internalID] = respCh
	h.pendingMu.Unlock()
	defer func() {
		h.pendingMu.Lock()
		if _, awaitingChild := h.requestOwners[internalID]; awaitingChild {
			h.pending[internalID] = nil
		} else {
			delete(h.pending, internalID)
		}
		h.pendingMu.Unlock()
	}()

	if requestOwner.session != "" {
		if !h.writeOwnedRequest(w, r, rewritten, requestOwner, internalID) {
			return
		}
	} else if !h.writePOST(w, r, rewritten, privateOperation, internalID, sid, session) {
		return
	}

	// Prefer a ready subprocess response over child-exit so a valid final
	// reply is not dropped when the child exits immediately after writing it.
	select {
	case respBody := <-respCh:
		h.cacheValidInitializeResponse(origMethod, requestedProtocolVersion, respBody)
		respBody = h.bridge.TransformResponse(origMethod, action.Active, respBody)
		var respMsg map[string]json.RawMessage
		if err := json.Unmarshal(respBody, &respMsg); err != nil {
			http.Error(w, "subprocess returned invalid JSON", http.StatusBadGateway)
			return
		}
		respMsg["id"] = origIDRaw
		out, _ := json.Marshal(respMsg)
		h.writeStdioJSONResponse(w, r, origMethod, requestedProtocolVersion, out)
		return
	default:
	}

	responseTimeout := stdioToolResponseTimeout
	if origMethod == "tools/call" && h.cfg.ToolCallCompletionBudget != nil {
		if owned := h.cfg.ToolCallCompletionBudget(msg["params"]); owned > 0 {
			responseTimeout = max(responseTimeout, owned+stdioToolReplyAllowance)
		}
	}
	responseTimer := time.NewTimer(responseTimeout)
	defer responseTimer.Stop()
	select {
	case respBody := <-respCh:
		// Cache initialize responses so subsequent clients can short-circuit.
		// First responder wins; concurrent first-callers still get a correct
		// answer (they each forwarded once before the cache existed).
		h.cacheValidInitializeResponse(origMethod, requestedProtocolVersion, respBody)
		// Bridge response transforms. Inside TransformResponse:
		//   - if action.Active != nil (synthetic tool call), respBody is
		//     reshaped via Active.MapResult (e.g. resources/read → tools/call)
		//   - else if origMethod == "tools/list", synthetic tools whose
		//     capability is declared get injected into result.tools[]
		//   - otherwise passthrough
		respBody = h.bridge.TransformResponse(origMethod, action.Active, respBody)
		// Restore the original id before returning to the HTTP client.
		var respMsg map[string]json.RawMessage
		if err := json.Unmarshal(respBody, &respMsg); err != nil {
			http.Error(w, "subprocess returned invalid JSON", http.StatusBadGateway)
			return
		}
		respMsg["id"] = origIDRaw
		out, _ := json.Marshal(respMsg)
		h.writeStdioJSONResponse(w, r, origMethod, requestedProtocolVersion, out)
	case <-h.done:
		// Codex CLI xhigh re-review on 479cbc3 (P2): a race-filled response
		// must beat the failure verdict — re-check respCh non-blockingly
		// before declaring shutdown, so a reply that arrived between the
		// peer-arm select and now is not lost.
		select {
		case respBody := <-respCh:
			respBody = h.bridge.TransformResponse(origMethod, action.Active, respBody)
			var respMsg map[string]json.RawMessage
			if err := json.Unmarshal(respBody, &respMsg); err != nil {
				http.Error(w, "subprocess returned invalid JSON", http.StatusBadGateway)
				return
			}
			respMsg["id"] = origIDRaw
			out, _ := json.Marshal(respMsg)
			h.writeStdioJSONResponse(w, r, origMethod, requestedProtocolVersion, out)
			return
		default:
		}
		if h.private != nil && origMethod != "initialize" {
			http.Error(w, "unknown session id", http.StatusNotFound)
			return
		}
		if h.respondStdoutFailure(w) {
			return
		}
		http.Error(w, "host shutting down", http.StatusServiceUnavailable)
	case <-h.childExited:
		// Child died while we were waiting for its reply. Return 502 so the
		// client sees a distinct, immediate failure instead of blocking the
		// full stdioToolResponseTimeout. The outer daemon loop observes the same signal
		// and exits non-zero so the scheduler can restart the whole task.
		// Codex CLI xhigh re-review on 479cbc3 (P2): re-check respCh — a
		// reply that landed between the peer-arm select and here must win.
		select {
		case respBody := <-respCh:
			respBody = h.bridge.TransformResponse(origMethod, action.Active, respBody)
			var respMsg map[string]json.RawMessage
			if err := json.Unmarshal(respBody, &respMsg); err != nil {
				http.Error(w, "subprocess returned invalid JSON", http.StatusBadGateway)
				return
			}
			respMsg["id"] = origIDRaw
			out, _ := json.Marshal(respMsg)
			h.writeStdioJSONResponse(w, r, origMethod, requestedProtocolVersion, out)
			return
		default:
		}
		if h.private == nil && h.respondStdoutFailure(w) {
			return
		}
		if origMethod == "initialize" {
			if err := readinesswire.WriteFailure(w, readinesswire.Failure{
				FailureID:  readinesswire.FailureReadinessChildExited,
				Stage:      readinesswire.StageInitialize,
				HTTPStatus: http.StatusBadGateway,
				Retryable:  true,
			}); err == nil {
				return
			}
		}
		if h.private != nil {
			http.Error(w, "unknown session id", http.StatusNotFound)
			return
		}
		http.Error(w, "subprocess died unexpectedly", http.StatusBadGateway)
	case <-r.Context().Done():
		http.Error(w, "client canceled", http.StatusRequestTimeout)
	case <-responseTimer.C:
		http.Error(w, "subprocess response timeout", http.StatusGatewayTimeout)
	}
}

func (h *StdioHost) writePOST(w http.ResponseWriter, r *http.Request, body []byte, op *isolatedStdioOperation, id int64, sid string, session stdioHTTPSession) bool {
	if h.private != nil {
		return h.private.writePOST(w, r, body, op, id)
	}
	var err error
	if id == 0 && session.projectSelector != "" {
		err = h.writeProjectNotification(sid, session.sequence, body)
	} else {
		err = h.writeStdin(body)
	}
	if err == nil {
		return true
	}

	failure := h.stdoutFailure.Load()
	switch {
	case errors.Is(err, errProjectNotificationSessionUnavailable):
		http.Error(w, err.Error(), http.StatusNotFound)
	case failure != nil && errors.Is(err, failure):
		http.Error(w, failure.Error(), http.StatusBadGateway)
	default:
		http.Error(w, "write stdin: "+err.Error(), http.StatusInternalServerError)
	}
	return false
}

func (h *StdioHost) cacheValidInitializeResponse(method, requestedVersion string, body json.RawMessage) {
	if method != "initialize" {
		return
	}
	_, success, err := h.initializeResponseProtocolVersion(body, requestedVersion)
	if err == nil && success {
		h.bridge.CacheInitialize(body)
	}
}

func initializeRequestProtocolVersion(msg map[string]json.RawMessage) string {
	paramsRaw, ok := msg["params"]
	if !ok {
		return ""
	}
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		return ""
	}
	return params.ProtocolVersion
}

func (h *StdioHost) initializeResponseProtocolVersion(body []byte, requested string) (string, bool, error) {
	var envelope struct {
		Error  json.RawMessage `json:"error"`
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", false, fmt.Errorf("decode initialize response: %w", err)
	}
	if len(envelope.Error) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Error), []byte("null")) {
		return "", false, nil
	}
	if envelope.Result == nil {
		return "", false, errors.New("initialize response missing result")
	}
	version := envelope.Result.ProtocolVersion
	if version == "" {
		version = requested
	}
	if !h.protocolCompatibility.Supports(version) {
		return "", false, &unsupportedStdioProtocolError{negotiated: version}
	}
	return version, true, nil
}

// unsupportedStdioProtocolError preserves the negotiated value for the HTTP
// boundary. Its text remains the legacy diagnostic for callers that consume
// initializeResponseProtocolVersion directly; writeStdioJSONResponse upgrades
// only the HTTP wire shape to the typed readiness envelope.
type unsupportedStdioProtocolError struct{ negotiated string }

func (e *unsupportedStdioProtocolError) Error() string {
	if e == nil {
		return "initialize negotiated unsupported protocol version"
	}
	return fmt.Sprintf("initialize negotiated unsupported protocol version %q", e.negotiated)
}

func (h *StdioHost) writeStdioJSONResponse(
	w http.ResponseWriter,
	r *http.Request,
	origMethod string,
	requestedProtocolVersion string,
	body []byte,
) {
	if origMethod == "initialize" {
		version, success, err := h.initializeResponseProtocolVersion(body, requestedProtocolVersion)
		if h.private != nil {
			if err != nil || !success {
				http.Error(w, "invalid protected provider initialize response", http.StatusBadGateway)
				return
			}
			if !h.private.publish(w, r, version) {
				http.Error(w, "protected provider unavailable", http.StatusServiceUnavailable)
				return
			}
		} else {
			if err != nil {
				var unsupported *unsupportedStdioProtocolError
				if errors.As(err, &unsupported) {
					if wireErr := readinesswire.WriteFailure(w, readinesswire.Failure{
						FailureID:          readinesswire.FailureBackingProtocolUnsupported,
						Stage:              readinesswire.StageInitialize,
						HTTPStatus:         http.StatusBadGateway,
						RequestedProtocol:  requestedProtocolVersion,
						NegotiatedProtocol: unsupported.negotiated,
						SupportedFloor:     "2025-03-26",
					}); wireErr == nil {
						return
					}
				}
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			if success {
				sid, err := h.createSession(version, r.PathValue("selector"))
				if err != nil {
					http.Error(w, "create MCP session: "+err.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Mcp-Session-Id", sid)
			}
		}
	} else if h.private != nil {
		if !h.private.resultAllowed(r) {
			http.Error(w, "unknown session id", http.StatusNotFound)
			return
		}
		body = sanitizeStdioPrivateResponse(origMethod, body)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	n, err := w.Write(body)
	if h.private != nil && origMethod == "initialize" && (err != nil || n != len(body) || r.Context().Err() != nil) {
		h.private.retire()
	}
}

func (h *StdioHost) createSession(protocolVersion, projectSelector string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return "", errors.New("host stopped")
	}
	for attempt := 0; attempt < 4; attempt++ {
		sid, err := randomSessionID()
		if err != nil {
			return "", err
		}

		h.sessionMu.Lock()
		if h.sessions == nil {
			h.sessions = make(map[string]stdioHTTPSession)
		}
		if _, exists := h.sessions[sid]; exists {
			h.sessionMu.Unlock()
			continue
		}
		now := h.sessionClock()
		if !h.reclaimHTTPSessionsLocked(now, true) {
			h.sessionMu.Unlock()
			return "", errors.New("no idle slot in MCP session registry")
		}
		h.nextSessionSeq++
		session := stdioHTTPSession{
			protocolVersion: protocolVersion,
			projectSelector: projectSelector,
			sequence:        h.nextSessionSeq,
		}
		if projectSelector != "" {
			session.lastActivity = now
		}
		h.sessions[sid] = session
		h.sessionMu.Unlock()
		return sid, nil
	}
	return "", errors.New("session id collision limit exceeded")
}

func (h *StdioHost) lookupSession(sid string) (stdioHTTPSession, bool) {
	h.sessionMu.Lock()
	defer h.sessionMu.Unlock()
	session, ok := h.sessions[sid]
	return session, ok
}

func (session stdioHTTPSession) projectIdleAt(now time.Time) bool {
	return session.projectSelector != "" && !session.lastActivity.After(now.Add(-lsp_routing.DefaultSessionTTL))
}

// Caller holds sessionMu. New child owners cannot appear while it is held.
// Child replies can only make this snapshot of occupied sequences more
// conservative. Automatic retirement never detaches an admitted child call.
func (h *StdioHost) reclaimHTTPSessionsLocked(now time.Time, needSlot bool) bool {
	atCapacity := needSlot && len(h.sessions) >= maxStdioHTTPSessions
	h.pendingMu.Lock()
	busy := make(map[string]uint64, len(h.requestOwners))
	for _, owner := range h.requestOwners {
		if owner.session != "" {
			busy[owner.session] = owner.sequence
		}
	}
	h.pendingMu.Unlock()

	var oldestID string
	var oldestSequence uint64
	for sid, session := range h.sessions {
		if h.projectNotificationSequence == session.sequence {
			continue
		}
		if sequence, occupied := busy[sid]; occupied && sequence == session.sequence {
			continue
		}
		if session.projectIdleAt(now) {
			h.removeHTTPSessionLocked(sid, session.sequence)
			continue
		}
		if atCapacity && (oldestID == "" || session.sequence < oldestSequence) {
			oldestID, oldestSequence = sid, session.sequence
		}
	}
	if !atCapacity || len(h.sessions) < maxStdioHTTPSessions {
		return true
	}
	// At most maxPendingRequests reply-bearing sessions and one writing
	// notification are protected, fewer than maxStdioHTTPSessions.
	// Retain the bound even if that changes.
	return oldestID != "" && h.removeHTTPSessionLocked(oldestID, oldestSequence)
}

// Check the sequence so a delayed retirement cannot remove a replacement.
func (h *StdioHost) removeHTTPSessionLocked(sid string, sequence uint64) bool {
	session, ok := h.sessions[sid]
	if !ok || session.sequence != sequence {
		return false
	}
	delete(h.sessions, sid)
	return true
}

func (h *StdioHost) retireHTTPSessionLocked(sid string, sequence uint64) bool {
	if !h.removeHTTPSessionLocked(sid, sequence) {
		return false
	}
	h.pendingMu.Lock()
	for id, request := range h.requestOwners {
		if request.session == sid && request.sequence == sequence {
			h.requestOwners[id] = stdioRequestOwner{}
		}
	}
	h.pendingMu.Unlock()
	return true
}

func (h *StdioHost) retireHTTPSessions() {
	h.sessionMu.Lock()
	h.sessions = nil
	h.pendingMu.Lock()
	for id := range h.requestOwners {
		delete(h.pending, id)
	}
	clear(h.requestOwners)
	h.pendingMu.Unlock()
	h.sessionMu.Unlock()
}

func (h *StdioHost) validateRequestProtocolVersion(w http.ResponseWriter, r *http.Request) (string, bool) {
	protocolVersion := r.Header.Get("MCP-Protocol-Version")
	if protocolVersion != "" && !h.protocolCompatibility.Supports(protocolVersion) {
		http.Error(w, "unsupported MCP-Protocol-Version", http.StatusBadRequest)
		return "", false
	}
	return protocolVersion, true
}

func (h *StdioHost) validateRequestSession(w http.ResponseWriter, r *http.Request) (string, stdioHTTPSession, bool) {
	protocolVersion, ok := h.validateRequestProtocolVersion(w, r)
	if !ok {
		return "", stdioHTTPSession{}, false
	}
	sid := r.Header.Get("Mcp-Session-Id")
	if sid == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return "", stdioHTTPSession{}, false
	}
	selector := r.PathValue("selector")
	h.sessionMu.Lock()
	if selector != "" {
		h.reclaimHTTPSessionsLocked(h.sessionClock(), false)
	}
	session, ok := h.sessions[sid]
	h.sessionMu.Unlock()
	if !ok || session.projectSelector != selector {
		http.Error(w, "unknown session id", http.StatusNotFound)
		return "", stdioHTTPSession{}, false
	}
	if protocolVersion != "" && protocolVersion != session.protocolVersion {
		http.Error(w, "protocol version does not match session", http.StatusBadRequest)
		return "", stdioHTTPSession{}, false
	}
	return sid, session, true
}

const stdioHTTPAllowedMethods = http.MethodPost + ", " + http.MethodDelete

func writeMCPMethodNotAllowed(w http.ResponseWriter, allowedMethods string) {
	w.Header().Set("Allow", allowedMethods)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func randomSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", b[:]), nil
}

// readStdoutTest exposes the raw stdout stream for unit tests only.
func (h *StdioHost) readStdoutTest(timeout time.Duration) ([]byte, error) {
	select {
	case line := <-h.testStdout:
		return line, nil
	case <-time.After(timeout):
		return nil, errors.New("timeout waiting for stdout line")
	}
}
