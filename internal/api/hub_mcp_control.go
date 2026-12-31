// hub_mcp_control.go — Phase 4 Task 4.3 (G4 unified hub MCP).
//
// Internal control endpoint for the live-reload mechanism. Listens at
// POST /internal/reload-tokens on the SAME socket as the per-client
// /clients/{id}/mcp endpoints. Authenticated by a separate keyspace
// — `X-Mcphub-Control-Token: <64-hex>` — that rotates per hub start.
//
// Contract (spec §"Control endpoint contract"):
//
//   - HTTP method: POST only. Any other → 405 with `Allow: POST` +
//     empty body (RFC 9110 §15.5.6 compliance).
//   - Loopback-guard runs first; non-loopback Host / cross-site fetch
//     → 403.
//   - Per-client `X-Mcphub-Hub-Token` is IGNORED on this path: the
//     control token is a separate keyspace. A leaked client token
//     cannot reach this endpoint.
//   - Constant-time token compare via subtle.ConstantTimeCompare; the
//     64-hex shape gate precedes the compare to keep the timing path
//     identical between "wrong shape" and "wrong value".
//   - Body is ignored. Reload is global; no parameters.
//   - Rate-limit: a 2nd valid reload within 5s of the previous
//     SUCCESSFUL reload returns 429 with `Retry-After: 5`. Failed-auth
//     attempts do NOT count toward cooldown. Concurrent valid requests
//     serialize on reloadMutex; the 2nd inherits the 1st's outcome.
//
// Observability minimization: successful reloads emit one
// `event:"tokens-reloaded" source:"internal-reload"` log line with
// NO token bytes, NO instance ids, NO source PID. Failed reload
// attempts log only the reason category (unauth | method | loopback).
//
// Shutdown: removes <state-dir>/hub-mcp-control.token under flock so a
// crashed hub does not leave a stale token on disk (the next hub
// start re-generates and overwrites).
//
// Spec: docs/superpowers/specs/2026-05-12-g4-unified-hub-mcp-design-v3.md
// §"Control endpoint contract `/internal/reload-tokens`".
// Plan: docs/superpowers/plans/2026-05-12-g4-unified-hub-mcp.md Task 4.3.

package api

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// internalReloadCooldown is the minimum gap between two SUCCESSFUL
// token reloads. Failed-auth attempts (401/403/405) do not count.
// Concurrent requests serialize on reloadMutex; the 2nd inherits the
// 1st's outcome (204 if window opened, 429 otherwise).
const internalReloadCooldown = 5 * time.Second

// InternalReloadHandler implements POST /internal/reload-tokens. Wired
// onto the hub-mcp listener mux in internal/gui/hub_listener.go.
type InternalReloadHandler struct {
	// reloadMutex serializes the cooldown check + the ReloadHubTokens
	// call. Spec calls this "reloadMutex"; the name is preserved.
	reloadMutex sync.Mutex
	// lastReload records the time of the most recent SUCCESSFUL reload.
	// A zero value means "no reload has happened yet" — the first valid
	// reload always succeeds regardless of the cooldown.
	lastReload time.Time
	// controlTok is the freshly-generated per-hub-start control token.
	// atomic.Pointer so Shutdown can clear it without racing the
	// request handler's reads.
	controlTok atomic.Pointer[string]
}

// NewInternalReloadHandler generates a fresh control token via
// crypto/rand (64-lower-hex) and persists it to
// <state-dir>/hub-mcp-control.token under flock. Returns a handler
// ready to mount on the hub-mcp mux.
//
// The control token is intentionally NEVER written to a log file,
// echoed via `mcphub hub-mcp status`, or copied into client configs
// — it is consumed only by the rotation CLI which reads the file
// directly under the same flock the hub used to write it.
//
// codex bot phase4 r5 P2 closure on PR #158: persistence failure is
// surfaced as a returned error (rather than logged + ignored). An
// empty hub-mcp-control.token on disk means no external caller can
// discover the in-memory token, so /internal/reload-tokens is
// effectively unusable for the lifetime of the process. Listener
// startup callers (internal/gui/hub_listener.go) propagate the
// error so the hub listener refuses to come up rather than coming
// up with a silently-broken reload control plane. Operators can fix
// the state-dir DACL / disk-full / antivirus interference, then
// restart.
//
// codex bot phase4 r11 P1 closure on PR #158: ctx threads through to
// writeHubMcpControlTokenLockedContext so the flock acquisition
// honors caller cancellation. Without this, gui-server startup
// (internal/gui/server.go) could see ctx.Done() fire, give up after
// the 2 s hubInitDone wait with hubMcpComp == nil, AND the goroutine
// would later resume from a blocking acquireHubMcpLock() and bring
// up the hub listener after Start has already returned — exactly the
// race the r10 cycle was supposed to close. Test sites that don't
// need cancellation can pass context.Background().
func NewInternalReloadHandler(ctx context.Context) (*InternalReloadHandler, error) {
	tok, err := generateHexToken()
	if err != nil {
		_ = LogHubMcpEvent("error", "control-token-generate-failed", map[string]any{
			"err": err.Error(),
		})
		return nil, fmt.Errorf("generate hub-mcp control token: %w", err)
	}
	if writeErr, cleanupErr := writeHubMcpControlTokenLockedContext(ctx, tok); writeErr != nil {
		_ = LogHubMcpEvent("error", "control-token-persist-failed", map[string]any{
			"err": writeErr.Error(),
		})
		if cleanupErr != nil {
			_ = LogHubMcpEvent("warn", "control-token-cleanup-on-persist-fail", map[string]any{
				"err": cleanupErr.Error(),
			})
		}
		return nil, fmt.Errorf("persist hub-mcp control token: %w", writeErr)
	}
	h := &InternalReloadHandler{}
	h.controlTok.Store(&tok)
	return h, nil
}

// ReadHubMcpControlToken loads the persisted control token from
// <state-dir>/hub-mcp-control.token. Used by the rotation CLI
// (mcphub hub-mcp regenerate-token / regenerate-instance-id) to POST
// /internal/reload-tokens so the live hub picks up the new tokens
// without restart.
//
// Returns the trimmed token (no trailing newline) on success.
// Returns os.ErrNotExist if the hub has not run yet (or
// SecureWriteClientConfig pre-write verify failed at constructor
// time — r24 P2 closure: the file is cleaned up on persist failure).
//
// The read goes through readHubMcpStateFile, which uses the inode-anchored
// reader to refuse symlinks, foreign owners, and non-allowlist DACL ACEs.
// Same secure-read pipeline the listener uses on startup.
func ReadHubMcpControlToken() (string, error) {
	raw, err := readHubMcpStateFile(hubMcpControlTokenFileLeaf)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// ServeHTTP implements the POST-only contract with loopback-guard,
// constant-time token compare, rate-limit, and the ReloadHubTokens
// + log-event pipeline. Every failure path emits exactly one
// LogHubMcpEvent log line.
func (h *InternalReloadHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Loopback-guard first. The same Host / Origin / Sec-Fetch-Site
	// rules that protect /clients/{id}/mcp apply here.
	if !isSafeLoopbackHubRequest(r) {
		_ = LogHubMcpEvent("warn", "internal-reload-rejected", map[string]any{
			"reason": "loopback",
		})
		http.Error(w, "forbidden loopback request", http.StatusForbidden)
		return
	}
	// codex bot phase5 r9 P2 closure on PR #160: HEAD is the
	// non-mutating liveness-probe variant. Goes through the same
	// loopback + auth gate, returns 204 on auth pass without
	// touching reloadMutex / lastReload / ReloadHubTokens. POST
	// keeps its existing mutate-and-204 semantics. The probe
	// caller (hubProbeAlive in internal/cli/hubmcp.go) uses HEAD
	// so that running `mcphub hub-mcp regenerate-instance-id` —
	// which probes liveness BEFORE refusing on a live hub — does
	// not consume the 5s reload cooldown that a subsequent
	// `regenerate-token` immediately needs.
	if r.Method != http.MethodPost && r.Method != http.MethodHead {
		// RFC 9110 §15.5.6 — Allow header on 405 enumerates supported
		// methods. Body empty.
		w.Header().Set("Allow", "HEAD, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = LogHubMcpEvent("warn", "internal-reload-rejected", map[string]any{
			"reason": "method",
		})
		return
	}

	tok := r.Header.Get("X-Mcphub-Control-Token")
	// Per-client X-Mcphub-Hub-Token is IGNORED on this path — separate
	// keyspace. A request that ONLY carries X-Mcphub-Hub-Token falls
	// through the shape gate below (control token empty) → 401.
	if !isLowerHex64(tok) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = LogHubMcpEvent("warn", "internal-reload-rejected", map[string]any{
			"reason": "unauth",
		})
		return
	}
	storedPtr := h.controlTok.Load()
	if storedPtr == nil || subtle.ConstantTimeCompare([]byte(tok), []byte(*storedPtr)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		_ = LogHubMcpEvent("warn", "internal-reload-rejected", map[string]any{
			"reason": "unauth",
		})
		return
	}

	// HEAD = non-mutating liveness probe. Auth passed → return 204
	// immediately. No reloadMutex acquisition, no cooldown bump, no
	// ReloadHubTokens call. The successful HEAD response is the
	// hub-specific signal the probe needs (a stranger HTTP service
	// holding the port would either 405 the unknown route or 401
	// against an arbitrary control token).
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// POST → proceed with cooldown check + reload (existing path).
	// Serialize the cooldown check + reload under
	// reloadMutex so two concurrent valid requests cannot both swap
	// the token table (spec §"Control endpoint contract" — codex r5
	// MED: minimum 5s between consecutive successful reloads enforced
	// via a single timestamp guarded by reloadMutex).
	h.reloadMutex.Lock()
	defer h.reloadMutex.Unlock()

	if !h.lastReload.IsZero() && time.Since(h.lastReload) < internalReloadCooldown {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		// Cooldown rejections are observable but not logged as
		// security events — they are an expected operator-side
		// outcome of double-clicking the rotation CLI.
		return
	}

	if _, err := ReloadHubTokens(); err != nil {
		_ = LogHubMcpEvent("error", "internal-reload-failed", map[string]any{
			"err": err.Error(),
		})
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	h.lastReload = time.Now()
	// Successful reload: ONE log line, no token bytes / no instance id
	// / no source PID. The fields are constants — RedactToken in
	// LogHubMcpEvent has nothing to scrub but the choke-point still
	// applies as defense-in-depth.
	_ = LogHubMcpEvent("info", "tokens-reloaded", map[string]any{
		"source": "internal-reload",
	})
	w.WriteHeader(http.StatusNoContent)
}

// Shutdown revokes this handler's reload authority and removes its token file
// if it still owns the published generation. The caller's context bounds the
// flock wait. A failed removal leaves the handler revoked and is not retried.
func (h *InternalReloadHandler) Shutdown(ctx context.Context) error {
	token := h.controlTok.Swap(nil)
	if token == nil || *token == "" {
		return nil
	}

	lk, err := acquireHubMcpLockContext(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Unlock() }()

	path := filepath.Join(filepath.Dir(lk.Path()), hubMcpControlTokenFileLeaf)
	return removeOwnedHubMcpControlToken(ctx, path, *token)
}

// removeOwnedHubMcpControlToken reads and removes only under the caller's
// hub-mcp flock in the same namespace as path. A valid different token
// belongs to another generation and is already outside this owner's custody.
func removeOwnedHubMcpControlToken(ctx context.Context, path, expected string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := readStateFileInodeAnchored(path)
	if err != nil && !isHubMcpStateMissingErr(err) {
		return fmt.Errorf("read hub-mcp control token for removal: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		return nil
	}

	token, terminated := strings.CutSuffix(string(raw), "\n")
	if !terminated || !isLowerHex64(token) {
		return fmt.Errorf("hub-mcp control token has invalid persisted format")
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
		return nil
	}
	if err := os.Remove(path); err != nil && !isHubMcpStateMissingErr(err) {
		return err
	}
	return nil
}

// Publication and any compensation share one flock, path, and caller context.
// The secure writer can report an error after rename, so a failed write may
// need to remove its own generated token. Lock acquisition failure writes
// nothing and requires no compensation.
func writeHubMcpControlTokenLockedContext(ctx context.Context, tok string) (writeErr, cleanupErr error) {
	lk, err := acquireHubMcpLockContext(ctx)
	if err != nil {
		return err, nil
	}
	defer func() { _ = lk.Unlock() }()

	path := filepath.Join(filepath.Dir(lk.Path()), hubMcpControlTokenFileLeaf)
	if err := writeHubMcpStateFileAt(path, []byte(tok+"\n")); err != nil {
		return err, removeOwnedHubMcpControlToken(ctx, path, tok)
	}
	return nil, nil
}
