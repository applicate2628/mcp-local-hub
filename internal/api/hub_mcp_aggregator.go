// hub_mcp_aggregator.go — Phase 3 Task 3.4 (G4 unified hub MCP).
//
// Fan-out aggregator for the hub's three client-origin lifecycle
// methods: AggregateInitialize, AggregateToolsList, AggregateToolsCall.
// Plus ForwardCancellation for notifications/cancelled. Phase 4 wires
// these to the HTTP handler; Phase 3 exercises them via direct method
// calls in tests.
//
// Concurrency:
//
//   - FanOutConcurrency = 8: cap on simultaneous outbound HTTP calls
//     across all participating daemons within a single fan-out
//     invocation. Enforced with a buffered-channel semaphore.
//   - PerDaemonInitTimeout = 5s: each initialize sub-call has its own
//     context.WithTimeout. Independent of the wall-clock cap on the
//     fan-out as a whole.
//   - PerDaemonListTimeout = 10s: same shape for tools/list.
//   - PerCallWallClockCap = 60s: per-tools/call wall-clock cap that
//     also drives in-flight cleanup if the daemon hangs.
//
// SSE-or-JSON parsing reuses the pattern from health.go:687-805 —
// MCP daemons respond either as plain application/json or as a
// text/event-stream with a single `data: <json>` line. The aggregator
// accepts both shapes.
//
// Partial-failure surface:
//
//   - InitFailures append rows with stage="initialize".
//   - tools/list-time failures append rows with stage="tools/list".
//   - When ≥ 1 daemon succeeded, the failure rows surface in
//     result._meta.mcphub.partialFailures.
//   - When ALL participating daemons failed (no init successes AND
//     no list-time successes), the response is a JSON-RPC -32000
//     error envelope with data.mcphub.partialFailures.
//
// Tool-name namespacing:
//
//   - Exposed name = "<server>__<rawname>".
//   - The hub does NOT split on "__" — the route map is keyed by
//     the WHOLE exposed string.
//   - Hub rewrites params.name to RawName before forwarding tools/call.
//
// Resolver-snapshot revalidation on tools/call:
//
//   - Session captured a *ResolverSnapshot at initialize.
//   - tools/call loads the CURRENT snapshot via LoadResolverSnapshot.
//   - If the route's (Server, Daemon) tuple is NOT in the current
//     bindings for this client AND the snapshot pointer has changed,
//     refuse with -32601 "tool moved out of scope; reinitialize session".
//
// Spec: docs/superpowers/specs/2026-05-12-g4-unified-hub-mcp-design-v3.md
// §"Per-hub session model" + §"Partial-failure visibility" +
// §"Tool-name namespacing". Plan: Task 3.4.

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mcp-local-hub/internal/mcpcompat"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/clients"
)

// daemonHTTPError is the error doDaemonPost returns when the daemon RECEIVED the
// request but answered HTTP>=400 (as opposed to a transport failure where the
// request never landed). The distinction is load-bearing for the hot-swap (a)
// self-heal retry: an HTTP-level rejection means the daemon got the request and
// a non-idempotent tool's side effect may already have run, so it must NOT be
// retried (MCP tools/call has no idempotency key). Error() preserves the prior
// "HTTP %d" string so existing error messages are unchanged.
type daemonHTTPError struct {
	code int
	body []byte
}

func (e *daemonHTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

var errHubSessionDeletedDuringReinit = errors.New("hub session deleted during daemon reinit")
var errHubDaemonAdmission = errors.New("daemon endpoint unavailable")
var errHubDaemonRedirect = errors.New("daemon redirect failed")

// isRetriableTransportFailure reports whether err is a TRANSPORT-level failure
// where the request demonstrably never reached the daemon — connection refused
// or connection reset — and is therefore SAFE to retry against a freshly-
// restarted daemon. It deliberately returns false for:
//   - *daemonHTTPError (the daemon received the request; a side effect may have run),
//   - timeouts / context deadline (ambiguous — the request may have landed),
//   - any other error (conservative: never retry an unclassified failure).
func isRetriableTransportFailure(err error) bool {
	if err == nil || errors.Is(err, errHubDaemonAdmission) || errors.Is(err, errHubDaemonRedirect) {
		return false
	}
	var httpErr *daemonHTTPError
	if errors.As(err, &httpErr) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	// A DIAL-phase failure means the TCP connection was never established, so the
	// request bytes were never sent — unambiguously safe to retry. This is the
	// daemon-restarted / connection-refused case, detected PORTABLY via the dial
	// OpError (errors.Is(err, syscall.ECONNREFUSED) is unreliable across Windows
	// winsock WSAECONNREFUSED vs POSIX errno). A mid-stream reset is deliberately
	// NOT retried: the request may have partially landed (double-exec risk).
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// Concurrency + timing constants. Spec §"Concurrency + bounds".
const (
	FanOutConcurrency    = 8
	PerDaemonInitTimeout = 5 * time.Second
	PerDaemonListTimeout = 10 * time.Second
	PerCallWallClockCap  = 60 * time.Second

	// maxAggregatorResponseBytes caps a single per-daemon response.
	// Avoids OOM on a buggy or hostile daemon emitting unbounded
	// data. Mirrors maxHealthProbeResponseBytes scale.
	maxAggregatorResponseBytes = 4 * 1024 * 1024

	// hubProtocolVersionFallback is the MCP protocol version the hub
	// uses for outbound initialize when the session's
	// session.ProtocolVersion is empty (defensive — Phase 4 ensures
	// the session always has a version, but Phase 3 callers may
	// construct sessions without one).
	hubProtocolVersionFallback = "2025-11-25"
)

// AggregateInitialize fans out initialize to every daemon in
// sess.IntendedParticipants under FanOutConcurrency. Populates
// sess.InitSuccesses (per-daemon Mcp-Session-Id) and
// sess.InitFailures (rows with stage="initialize").
//
// Returns a synthetic hub-side initialize result body. The body shape
// reuses the daemon-facing protocol version + advertises tools as the
// hub's only capability (Phase 3 — prompts/resources are deferred).
//
// reqID is the CLIENT's JSON-RPC initialize-request id, echoed back
// verbatim in the synthetic response. Hardcoding it would break
// request/response correlation for clients sending string ids or
// non-1 number ids (codex bot r1 P1 closure on PR #157).
func AggregateInitialize(ctx context.Context, sess *hubSession, reqID json.RawMessage) ([]byte, error) {
	// codex bot r6 P2 closure on PR #157: persist the fallback onto
	// sess.ProtocolVersion when the session was allocated without a
	// negotiated version. Earlier code took a local copy, so fanOutToolsList
	// + postToolsCall (which re-read sess.ProtocolVersion at
	// hub_mcp_aggregator.go:210 + :429) would later send an EMPTY
	// MCP-Protocol-Version header — initialize used the fallback, but
	// tools/list and tools/call did not. The header mismatch is exactly
	// what the r4 protocol-version closure tried to prevent. Holding
	// sess.mu here matches the lock guarding session-state mutations.
	sess.mu.Lock()
	if sess.ProtocolVersion == "" {
		sess.ProtocolVersion = hubProtocolVersionFallback
	}
	protoVer := sess.ProtocolVersion
	sess.mu.Unlock()

	type initResult struct {
		ref             canonicalDaemonRef
		sessionID       string
		negotiatedProto string // codex bot r17 P1 closure on PR #157
		err             error
	}
	results := make([]initResult, len(sess.IntendedParticipants))

	sem := make(chan struct{}, FanOutConcurrency)
	var wg sync.WaitGroup
	for i, ref := range sess.IntendedParticipants {
		i, ref := i, ref
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			sid, negotiated, err := initializeDaemonSession(ctx, sess.daemonRequest(ref, false), protoVer)
			results[i] = initResult{ref: ref, sessionID: sid, negotiatedProto: negotiated, err: err}
		}()
	}
	wg.Wait()

	// Apply results to the session.
	sess.mu.Lock()
	defer sess.mu.Unlock()
	// Defensive lazy-init: tests + future direct constructors may
	// allocate a hubSession without the DaemonProtoVer map.
	if sess.DaemonProtoVer == nil {
		sess.DaemonProtoVer = make(map[canonicalDaemonRef]string)
	}
	for _, r := range results {
		if r.err == nil && (sess.deleteStarted || !sess.allowsDaemonBinding(LoadResolverSnapshot(), r.ref)) {
			deleteUncachedDaemonSession(sess.daemonRequest(r.ref, true), r.sessionID, r.negotiatedProto)
			r.err = errHubDaemonAdmission
		}
		if r.err != nil {
			sess.InitFailures = append(sess.InitFailures, DaemonFailure{
				Server: r.ref.Server,
				Daemon: r.ref.Daemon,
				Stage:  "initialize",
				Err:    r.err.Error(),
			})
			continue
		}
		sess.InitSuccesses[r.ref] = r.sessionID
		sess.DaemonProtoVer[r.ref] = r.negotiatedProto
	}

	// Build a synthetic initialize result envelope.
	body, err := buildSyntheticInitResult(reqID, protoVer)
	if err != nil {
		return nil, err
	}
	return body, nil
}

func initializeDaemonSession(ctx context.Context, target hubDaemonRequest, protoVer string) (sid, negotiated string, err error) {
	initCtx, initCancel := context.WithTimeout(ctx, PerDaemonInitTimeout)
	sid, negotiated, err = postInitialize(initCtx, target, protoVer)
	initCancel()
	if err != nil {
		return "", "", err
	}

	// MCP lifecycle: notifications/initialized is mandatory after a
	// successful initialize. If it fails, the daemon allocated a session
	// that cannot be used; delete it with the negotiated protocol header and
	// report initialize-stage failure instead of caching a half-initialized SID.
	notifyCtx, notifyCancel := context.WithTimeout(ctx, PerDaemonInitTimeout)
	notifyErr := postInitialized(notifyCtx, target, sid, negotiated)
	notifyCancel()
	if notifyErr == nil {
		return sid, negotiated, nil
	}

	// Fire-and-forget the orphaned-session cleanup so it does NOT block this
	// request's response on a background-ctx timeout. The DELETE runs on a
	// detached goroutine with its own bounded ctx (independent of the caller's
	// ctx, which is about to return) — best-effort by contract.
	deleteUncachedDaemonSession(target, sid, negotiated)
	return "", "", fmt.Errorf("notifications/initialized: %w", notifyErr)
}

// namespacedTool is one daemon's contribution to the merged tools/list
// response. Body is the original JSON blob with `name` rewritten to
// the exposed `<server>__<rawname>` form; Exposed and Ref let the
// merge step (assembleToolsListResponse) collision-detect by exact
// key match without re-parsing Body. codex bot r9 P2 closure on PR
// #157.
type namespacedTool struct {
	Exposed string
	Body    json.RawMessage
	Ref     canonicalToolRef
}

// listResult is the per-daemon outcome of a tools/list fan-out call.
// On err == nil, tools carries the daemon's namespaced contribution.
// On err != nil, the row turns into a stage="tools/list" partialFailure.
type listResult struct {
	ref   canonicalDaemonRef
	tools []namespacedTool
	err   error
}

// AggregateToolsList fans out tools/list to every daemon in
// sess.InitSuccesses. Merges into a flat exposed-name route map keyed
// "<server>__<rawname>". The session's RouteMap (atomic.Pointer) is
// swapped to the freshly-built map.
//
// _meta.mcphub.partialFailures combines stored InitFailures with
// list-time failures (stage="tools/list"). If no list calls succeeded
// (whether because no init succeeded OR every list call failed), the
// response is a JSON-RPC -32000 error envelope with
// data.mcphub.partialFailures. Note: initialize succeeding but EVERY
// list call failing also lands here — surfacing the call as a failure
// is intentional, since the caller can't discover any tools.
func AggregateToolsList(ctx context.Context, sess *hubSession, reqID json.RawMessage, instanceID string) ([]byte, error) {
	current := LoadResolverSnapshot()

	// Snapshot the inputs under the session mu. codex bot r17 P1
	// closure on PR #157: capture each daemon's NEGOTIATED protocol
	// version alongside its Mcp-Session-Id so the fan-out uses
	// per-daemon headers instead of the session-level one.
	sess.mu.Lock()
	successes := make(map[canonicalDaemonRef]daemonInitState, len(sess.InitSuccesses))
	for ref, sid := range sess.InitSuccesses {
		proto := sess.DaemonProtoVer[ref]
		if proto == "" {
			proto = sess.ProtocolVersion
		}
		successes[ref] = daemonInitState{SessionID: sid, ProtocolVersion: proto}
	}
	initFailures := make([]DaemonFailure, len(sess.InitFailures))
	copy(initFailures, sess.InitFailures)
	responseInstanceID := instanceID
	if sess.InstanceID != "" {
		responseInstanceID = sess.InstanceID
	}
	sess.mu.Unlock()

	allowEmptyKnown := false
	if sess.SnapshotAtInit != nil && current != nil && current != sess.SnapshotAtInit {
		successes, initFailures = sess.filterToolsListSuccessesByLiveSnapshot(current, successes, initFailures)
		initFailures = filterInitFailuresByLiveBindings(initFailures, current, sess.ScopeKey, sess.IntendedParticipants)
		liveParticipants := sess.countLiveParticipants(current, sess.ScopeKey, sess.IntendedParticipants)
		allowEmptyKnown = strings.HasPrefix(sess.ScopeKey, GroupScopeKeyPrefix) && liveParticipants == 0 && len(successes) == 0 && len(initFailures) == 0 && snapshotKnowsScope(current, sess.ScopeKey)
	}

	results := fanOutToolsList(ctx, sess, successes)
	// Re-read only the visibility filter from the latest published resolver
	// snapshot. The fan-out bindings above stay from the captured inputs, but a
	// tools_hidden republish only narrows what enters result.tools and RouteMap;
	// it never routes a tool to a daemon that was not already queried.
	hiddenSnapshot := LoadResolverSnapshot()
	for i := range results {
		if results[i].err == nil && !sess.allowsDaemonBinding(hiddenSnapshot, results[i].ref) {
			results[i].err = errHubDaemonAdmission
			results[i].tools = nil
		}
	}
	hiddenSet := buildHiddenToolSet(snapshotHiddenToolsForScope(hiddenSnapshot, sess.ScopeKey))
	// hiddenSnapshot is the freshest published resolver snapshot (or `current`
	// when no newer one exists); it also carries the LIVE per-group declared
	// member count the empty-group discriminator reads, so a groups.yaml
	// republished servers:[] after session open is labelled empty-group without
	// a client reinit.
	return assembleToolsListResponse(reqID, results, initFailures, sess, responseInstanceID, allowEmptyKnown, hiddenSet, hiddenSnapshot)
}

// filterToolsListSuccessesByLiveSnapshot reconciles the captured init successes
// against the CURRENT resolver snapshot before tools/list fans out. A binding
// that is gone from the live snapshot is dropped; a binding whose port is
// unchanged is kept; a binding that MOVED to a new port is kept ONLY if a fresh
// session for the new port is already cached (the same-port restart consumers
// — selfHealRetry / refreshStalePortBeforeDispatch — re-handshook it). When the
// moved binding has no cached fresh session, it is DROPPED here: the daemon's
// tools simply do not appear in this tools/list response, the same outcome as a
// removed binding. The client re-lists and rediscovers the tool at its new port
// via the hub's existing removed-binding/rediscover behavior — there is no
// synchronous re-initialize inside the tools/list request path.
func (s *hubSession) filterToolsListSuccessesByLiveSnapshot(current *ResolverSnapshot, successes map[canonicalDaemonRef]daemonInitState, initFailures []DaemonFailure) (map[canonicalDaemonRef]daemonInitState, []DaemonFailure) {
	if len(successes) == 0 {
		return successes, initFailures
	}

	filtered := make(map[canonicalDaemonRef]daemonInitState, len(successes))
	for ref, state := range successes {
		liveRef, ok := liveDaemonBinding(current, s.ScopeKey, ref)
		if !ok {
			continue
		}
		if liveRef.Port == ref.Port {
			filtered[liveRef] = state
			continue
		}
		// The daemon moved to a NEW port. If a same-port restart consumer
		// already re-handshook it, use that cached fresh session — fast path.
		if freshState, ok := s.cachedDaemonInitState(liveRef); ok {
			filtered[liveRef] = freshState
			continue
		}
		// Otherwise DROP the binding rather than synchronously re-initializing
		// inside tools/list. The daemon's tools simply do not appear in this
		// tools/list response (same outcome as the removed `!ok` branch above).
		// The client re-lists / re-handshakes and rediscovers the tool at its
		// new port via the existing removed-binding/rediscover behavior.
		_ = LogHubMcpEvent("info", "moved-binding-dropped-rediscover", map[string]any{
			"server": liveRef.Server, "daemon": liveRef.Daemon,
			"old_port": ref.Port, "new_port": liveRef.Port,
		})
	}
	return filtered, initFailures
}

func filterInitFailuresByLiveBindings(failures []DaemonFailure, current *ResolverSnapshot, scopeKey string, intended []canonicalDaemonRef) []DaemonFailure {
	if len(failures) == 0 {
		return failures
	}
	filtered := make([]DaemonFailure, 0, len(failures))
	for _, f := range failures {
		if initFailureDaemonStillBound(current, scopeKey, intended, f) {
			filtered = append(filtered, f)
		}
	}
	return filtered
}

func initFailureDaemonStillBound(current *ResolverSnapshot, scopeKey string, intended []canonicalDaemonRef, failure DaemonFailure) bool {
	for _, ref := range intended {
		if ref.Server != failure.Server || ref.Daemon != failure.Daemon {
			continue
		}
		liveRef, ok := liveDaemonBinding(current, scopeKey, ref)
		if ok && liveRef.Port == ref.Port {
			return true
		}
	}
	return false
}

// countLiveParticipants counts the intended participants that are LIVE in the
// current snapshot, using the SAME liveness predicate as
// filterToolsListSuccessesByLiveSnapshot so the empty-known decision stays
// symmetric with the set of bindings that actually contribute to tools/list. A
// binding present at its original port is live; a binding that MOVED to a new
// port is live ONLY when a fresh session for the new port is already cached
// (the same fast-path the filter keeps). A moved binding with NO cached fresh
// session is DROPPED by the filter (moved-no-cache → rediscover at the new
// port), so it is NOT live here either — counting it would wrongly make a
// last-participant-moved group report -32000 all-failed instead of the
// empty-known success the dropped-and-rediscover contract intends. A binding
// gone from the snapshot is never live.
func (s *hubSession) countLiveParticipants(current *ResolverSnapshot, scopeKey string, intended []canonicalDaemonRef) int {
	count := 0
	for _, ref := range intended {
		liveRef, ok := liveDaemonBinding(current, scopeKey, ref)
		if !ok {
			continue
		}
		if liveRef.Port == ref.Port {
			count++
			continue
		}
		// Moved to a new port — live only if a fresh session is cached
		// (matches filterToolsListSuccessesByLiveSnapshot's keep/drop split).
		if _, cached := s.cachedDaemonInitState(liveRef); cached {
			count++
		}
	}
	return count
}

func snapshotKnowsScope(current *ResolverSnapshot, scopeKey string) bool {
	if current == nil {
		return false
	}
	if _, ok := current.Bindings[scopeKey]; ok {
		return true
	}
	return strings.HasPrefix(scopeKey, GroupScopeKeyPrefix) && current.Groups[scopeKey]
}

// daemonInitState bundles a daemon's per-daemon Mcp-Session-Id and
// negotiated MCP protocol version. AggregateToolsList snapshots these
// under sess.mu and passes the snapshot to fanOutToolsList so each
// fan-out call carries the daemon's own negotiated header value
// (codex bot r17 P1 closure on PR #157).
type daemonInitState struct {
	SessionID       string
	ProtocolVersion string
}

// fanOutToolsList issues parallel tools/list calls to every daemon
// whose initialize succeeded. Returns one listResult per daemon. The
// caller (assembleToolsListResponse) merges + namespaces + publishes
// the route map.
//
// Each successes entry carries the daemon's negotiated MCP protocol
// version (codex bot r17 P1 closure on PR #157); postToolsList uses
// it as the MCP-Protocol-Version header.
func fanOutToolsList(ctx context.Context, sess *hubSession, successes map[canonicalDaemonRef]daemonInitState) []listResult {
	results := make([]listResult, 0, len(successes))
	var resultsMu sync.Mutex

	sem := make(chan struct{}, FanOutConcurrency)
	var wg sync.WaitGroup
	for ref, state := range successes {
		ref, state := ref, state
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			subCtx, cancel := context.WithTimeout(ctx, PerDaemonListTimeout)
			defer cancel()
			tools, err := postToolsList(subCtx, sess.daemonRequest(ref, false), state.SessionID, state.ProtocolVersion)
			r := listResult{ref: ref, err: err}
			if err == nil {
				r.tools = nameSpaceTools(ref, tools)
			}
			resultsMu.Lock()
			results = append(results, r)
			resultsMu.Unlock()
		}()
	}
	wg.Wait()
	return results
}

// assembleToolsListResponse merges per-daemon list results into the
// final response envelope. Publishes the session's RouteMap atomically
// before returning so a concurrent tools/call sees the new routes.
//
// Decision: all-failed (-32000) vs success-with-partial-failures uses
// listSuccessCount > 0, except for scopes the live resolver snapshot proves
// are known-empty after filtering stale successes and failures. An init success
// with zero list successes is otherwise treated as all-failed — the caller
// cannot discover any tools, so we surface the failures via the error envelope
// rather than returning result.tools=[].
//
// Namespace-collision handling: when two daemons under the same
// server expose the same raw tool name, the resulting exposed name
// "<server>__<rawname>" claims the same canonical route. Silent
// last-writer-wins routing produces non-deterministic tools/call
// targets across runs (codex bot r9 P2 closure on PR #157). Detect
// such collisions in a first pass, drop the colliding tool from
// BOTH the merged response AND the route map, and emit one
// stage="tools/list" partialFailure row per colliding daemon. The
// failure message names every daemon that claimed the key so
// operators can resolve the duplicate at the manifest layer.
func assembleToolsListResponse(reqID json.RawMessage, results []listResult, initFailures []DaemonFailure, sess *hubSession, instanceID string, allowEmptyKnown bool, hiddenSet hiddenToolSet, liveSnapshot *ResolverSnapshot) ([]byte, error) {
	// codex bot r14 P2 closure on PR #157: fanOutToolsList appends
	// results in goroutine-completion order, so identical inputs
	// produced different mergedTools / partialFailures order across
	// requests. Sort results by ref tuple here so all downstream
	// loops (collision-row emission, HTTP-failure-row emission,
	// flat-tools collection) become deterministic. Tool-level sort
	// happens at the end of pass 2 once flatTools is assembled.
	sorted := append([]listResult{}, results...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i].ref, sorted[j].ref
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		if a.Daemon != b.Daemon {
			return a.Daemon < b.Daemon
		}
		return a.Port < b.Port
	})
	results = sorted

	// Resolve the session's FINE-GRAINED per-tool visibility filter
	// (groups/namespaces Phase 5a) BEFORE collision detection. For a GROUP
	// scope key this is the live group's tools_hidden map (server → hidden raw
	// names) carried on the current resolver snapshot; for a CLIENT scope key it
	// is nil → NO filtering (the byte-identical fence). Reading it from the live
	// snapshot mirrors tools/call revalidation: a tools_hidden republish revokes
	// the listing surface on the next tools/list without a reconnect. Precomputed
	// into a (server → set-of-raw-names) lookup ONCE so each per-tool check is
	// O(1); nil/empty filter → nil set → hides() short-circuits to false,
	// preserving the client fence.
	//
	// CRITICAL (codex bot r2 — leak via diagnostics): this MUST be computed
	// before Pass 1 so a HIDDEN tool is excluded from collision detection
	// too. Otherwise a hidden tool that ALSO collides between two same-server
	// daemons is dropped from result.tools (Pass 2) yet still named in a
	// `partialFailures` collision row — leaking the hidden tool's existence.
	// Pass 1 — for each successful daemon, record the SET of unique
	// daemons that produced each exposed key. Keys claimed by more
	// than one DISTINCT daemon become collisions. codex bot r13 P2
	// closure on PR #157: a single daemon returning a duplicate tool
	// name (`tools=[{name:"read"},{name:"read"}]`) must NOT be treated
	// as a cross-daemon collision — routing is still unambiguous, and
	// dedupe happens in pass 2.
	keyDaemons := make(map[string]map[canonicalDaemonRef]bool)
	for _, r := range results {
		if r.err != nil {
			continue
		}
		for _, t := range r.tools {
			if hiddenSet.hides(t.Ref.Server, t.Ref.RawName) {
				continue // hidden tools never enter collision detection → never leak via partialFailures
			}
			set, ok := keyDaemons[t.Exposed]
			if !ok {
				set = make(map[canonicalDaemonRef]bool)
				keyDaemons[t.Exposed] = set
			}
			set[r.ref] = true
		}
	}
	collisions := make(map[string]bool)
	collisionFailures := make([]DaemonFailure, 0)
	collisionKeys := make([]string, 0)
	for k, set := range keyDaemons {
		if len(set) > 1 {
			collisions[k] = true
			collisionKeys = append(collisionKeys, k)
		}
	}
	// Sort collision keys + per-key daemon lists for deterministic
	// emission order — assembleToolsListResponse is the ONLY surface
	// that puts these in the response, so output stability matters
	// for test golden files and for operator-facing diagnostics.
	sort.Strings(collisionKeys)
	for _, k := range collisionKeys {
		// Drain the set into a slice and sort for deterministic
		// emission AND to dedupe daemon-ref rows (one row per unique
		// daemon, never two rows for the same daemon even if it
		// happened to claim the key via multiple tool occurrences).
		refs := make([]canonicalDaemonRef, 0, len(keyDaemons[k]))
		for ref := range keyDaemons[k] {
			refs = append(refs, ref)
		}
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].Server != refs[j].Server {
				return refs[i].Server < refs[j].Server
			}
			return refs[i].Daemon < refs[j].Daemon
		})
		daemonNames := make([]string, 0, len(refs))
		for _, ref := range refs {
			daemonNames = append(daemonNames, ref.Server+"/"+ref.Daemon)
		}
		joined := strings.Join(daemonNames, ", ")
		for _, ref := range refs {
			collisionFailures = append(collisionFailures, DaemonFailure{
				Server: ref.Server,
				Daemon: ref.Daemon,
				Stage:  "tools/list",
				Err:    fmt.Sprintf("namespace collision on exposed tool name %q claimed by daemons: %s", k, joined),
			})
		}
	}

	// Pass 2 — collect surviving tools into a flat slice, then sort
	// by exposed name for deterministic emission (codex bot r14 P2
	// closure on PR #157). A daemon's tools/list call counts as a
	// success even when every one of its tools is collided; the call
	// itself returned cleanly, and dropping the daemon from
	// listSuccessCount would mis-trigger the all-failed -32000
	// envelope path.
	//
	// `seenExposed` deduplicates within and across daemons even for
	// NON-collision keys: a daemon returning the same tool name twice
	// (intra-daemon duplicate — non-conformant but observed in the
	// wild) yields one mergedTools entry, not two. codex bot r13 P2
	// closure on PR #157.
	flatTools := make([]namespacedTool, 0)
	seenExposed := make(map[string]bool)
	listFailures := make([]DaemonFailure, 0)
	listSuccessCount := 0
	// hiddenDropCount counts tools dropped SOLELY because the group's
	// tools_hidden filter hides them — used by the C3 emptyReason
	// discriminator to tell an all-tools-hidden empty list apart from an
	// all-members-unresolved one (additive observability; does not affect
	// the merged tool set). Tools dropped by collision/dedupe are NOT
	// counted: a collision is a config defect surfaced via partialFailures,
	// not an operator-intended hide.
	hiddenDropCount := 0
	// otherDropCount counts tools dropped for a reason OTHER than the group's
	// tools_hidden filter — a namespace collision or an intra/cross-daemon
	// duplicate (dedupe). The C3 emptyReason discriminator requires this to be
	// zero before claiming "all-tools-hidden": hiding is the SOLE cause of an
	// empty list only when no tool was also removed by collision or dedupe.
	// When the cause is MIXED, the non-hidden removals are already explained by
	// partialFailures (collisions) and the response carries no all-tools-hidden
	// label. Additive observability; does not affect the merged tool set.
	otherDropCount := 0
	for _, r := range results {
		if r.err != nil {
			listFailures = append(listFailures, DaemonFailure{
				Server: r.ref.Server,
				Daemon: r.ref.Daemon,
				Stage:  "tools/list",
				Err:    r.err.Error(),
			})
			continue
		}
		listSuccessCount++
		for _, t := range r.tools {
			if collisions[t.Exposed] {
				otherDropCount++
				continue
			}
			if seenExposed[t.Exposed] {
				otherDropCount++
				continue
			}
			// Per-tool hide: drop a tool the group hides for its server.
			// Matched on the daemon-side (Server, RawName) — the same
			// (server → raw tool name) shape groups.yaml authors. A
			// dropped tool enters NEITHER the merged response NOR
			// mergedRoutes below, so a later tools/call for it returns
			// the existing -32601 (the dispatch path is untouched).
			if hiddenSet.hides(t.Ref.Server, t.Ref.RawName) {
				hiddenDropCount++
				continue
			}
			seenExposed[t.Exposed] = true
			flatTools = append(flatTools, t)
		}
	}
	// Sort tools by exposed name so identical daemon/tool sets
	// produce byte-identical result.tools across requests regardless
	// of which goroutine completed first.
	sort.Slice(flatTools, func(i, j int) bool {
		return flatTools[i].Exposed < flatTools[j].Exposed
	})
	mergedTools := make([]json.RawMessage, 0, len(flatTools))
	mergedRoutes := make(map[string]canonicalToolRef, len(flatTools))
	for _, t := range flatTools {
		mergedTools = append(mergedTools, t.Body)
		mergedRoutes[t.Exposed] = t.Ref
	}
	// Count NON-collision participant failures BEFORE collisionFailures are
	// folded into listFailures below. An init failure or a genuine tools/list
	// failure means a participant did not contribute its tools at all — a
	// SECOND reason for an empty merged list beyond hiding. The C3
	// all-tools-hidden label must be withheld when any such failure is present
	// (it would mis-claim hiding as the SOLE cause). Collisions are excluded
	// here: they are already gated by otherDropCount and explained via
	// partialFailures collision rows.
	participantFailureCount := len(initFailures) + len(listFailures)
	listFailures = append(listFailures, collisionFailures...)

	// Publish the route map to the session BEFORE returning so a
	// concurrent tools/call sees it. codex bot r6 P1 closure on PR
	// #157: skip the Store when every fan-out failed — otherwise a
	// single transient outage (DNS hiccup, daemon restart, host paged
	// out) wipes the entire previously-known routes table and any
	// follow-up tools/call returns -32601 "tool moved out of scope"
	// even though nothing structural changed. Preserve the last-good
	// map and surface the list failures via the error envelope only.
	allFailures := append([]DaemonFailure{}, initFailures...)
	allFailures = append(allFailures, listFailures...)

	if listSuccessCount == 0 {
		// Known-empty scopes are NOT the all-failed case: nothing is live to
		// attempt, so the route exposes an empty tool surface, not a -32000
		// "all daemons failed" envelope. allowEmptyKnown covers sessions whose
		// original participants were removed by the live resolver snapshot.
		// The IntendedParticipants branch preserves declared groups that were
		// empty from session creation.
		//
		// B2 (bot R3): the empty-success branch is restricted to GROUP scopes
		// (ScopeKey carries the GroupScopeKeyPrefix "g:"). A /clients/ session
		// with zero IntendedParticipants is NOT a declared-but-empty group —
		// it is a client with no bindings (a startup-publish failure, or a
		// client absent from the resolver snapshot). Returning empty-success
		// there would MASK a broken hub config AND change the byte-identical
		// client contract (pre-groups, a zero-binding client got the -32000
		// all-failed envelope). So a non-group scope with no known live
		// snapshot entry keeps the -32000 envelope.
		if allowEmptyKnown || (len(sess.IntendedParticipants) == 0 && strings.HasPrefix(sess.ScopeKey, GroupScopeKeyPrefix)) {
			sess.RouteMap.Store(&mergedRoutes) // empty map — no tools to route
			// C3 emptyReason: zero DECLARED members vs members-declared-but-
			// none-resolved. The discriminator is the group's DECLARED member
			// count (the authored groups.yaml `servers` list), NOT the RESOLVED
			// participant slice: a group that declares ghost members which map
			// to no live binding has an empty IntendedParticipants yet is NOT an
			// empty group — its members simply did not resolve. "empty-group"
			// fires ONLY when the group declares zero members. The declared
			// count is read from the LIVE resolver snapshot (the same snapshot
			// that drives this empty-known branch), NOT sess.SnapshotAtInit: a
			// groups.yaml republished servers:[] after the session opened must
			// label empty-group, not the stale init count's
			// all-members-unresolved. A nil snapshot, nil map, or missing key
			// yields 0 → treated as zero-declared.
			reason := emptyReasonAllMembersUnresolved
			if groupDeclaredMemberCount(liveSnapshot, sess.ScopeKey) == 0 {
				reason = emptyReasonEmptyGroup
			}
			return buildToolsListResponse(reqID, mergedTools, allFailures, instanceID, reason) // mergedTools is empty → result.tools=[]
		}
		return buildAllFailedToolsListResponse(reqID, allFailures, instanceID)
	}
	sess.RouteMap.Store(&mergedRoutes)
	// C3 emptyReason on the success path: members resolved AND ≥1 tools/list
	// succeeded, but the merged list is empty — name WHY. "all-tools-hidden"
	// is claimed ONLY when the group's tools_hidden filter is the SOLE cause of
	// emptiness: at least one tool was dropped by the filter (hiddenDropCount >
	// 0) AND no tool was dropped for any OTHER reason (otherDropCount == 0, i.e.
	// no collision or dedupe removal) AND no participant FAILED
	// (participantFailureCount == 0). When at least one daemon succeeds with
	// only-hidden tools WHILE another participant's initialize or tools/list
	// FAILED, the list is empty for TWO reasons (hidden + the failed
	// participant), so the all-tools-hidden label would over-claim hiding as
	// the SOLE cause — the partialFailures rows already explain the degraded
	// state, so leave emptyReason unset. When the cause is MIXED with a
	// collision/dedupe removal the label is likewise withheld; a list emptied
	// PURELY by collisions carries no reason. A non-empty list carries no
	// reason at all.
	emptyReason := ""
	if len(mergedTools) == 0 && hiddenDropCount > 0 && otherDropCount == 0 && participantFailureCount == 0 {
		emptyReason = emptyReasonAllToolsHidden
	}
	return buildToolsListResponse(reqID, mergedTools, allFailures, instanceID, emptyReason)
}

// resolvedCallTarget is the output of route lookup + resolver
// revalidation. Either errBody is set (the caller returns it verbatim
// as the final response) or the ref/daemonSID fields drive the
// outbound HTTP forward. daemonProto is the per-daemon NEGOTIATED MCP
// protocol version (codex bot r17 P1 closure on PR #157), used as
// the MCP-Protocol-Version header on the daemon-facing tools/call.
type resolvedCallTarget struct {
	ref         canonicalToolRef
	daemonSID   string
	daemonProto string
	errBody     []byte
}

// AggregateToolsCall looks up params.name in sess.RouteMap, revalidates
// (Client, Server, Daemon) against the CURRENT resolver snapshot, and
// forwards the call with params.name rewritten to RawName.
//
// On stale resolver → -32601 "tool moved out of scope".
// On unknown name → -32601 "Method not found: <name>".
// On daemon error → response body passed through verbatim.
func AggregateToolsCall(ctx context.Context, sess *hubSession, clientReqID json.RawMessage, paramsRaw json.RawMessage) ([]byte, error) {
	target, err := resolveToolsCallRoute(ctx, sess, clientReqID, paramsRaw)
	if err != nil {
		return nil, err
	}
	if target.errBody != nil {
		return target.errBody, nil
	}
	return dispatchToolsCall(ctx, sess, clientReqID, paramsRaw, target.ref, target.daemonSID, target.daemonProto)
}

// resolveToolsCallRoute parses params.name, looks it up in the
// session's RouteMap, revalidates against the current resolver
// snapshot, and resolves the daemon Mcp-Session-Id. On any client- or
// state-level rejection (-32602, -32601, -32603) returns the error
// envelope via target.errBody; the caller passes it through verbatim.
// Returns (nil-target, err) only on internal JSON-marshal failure
// inside buildJSONRPCError — never on routing rejection.
func resolveToolsCallRoute(ctx context.Context, sess *hubSession, clientReqID, paramsRaw json.RawMessage) (resolvedCallTarget, error) {
	// Parse params to extract name. Other fields (arguments, _meta,
	// extension attrs) survive verbatim through buildRewrittenParams's
	// generic-map round-trip; we only need name here to drive route
	// lookup.
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(paramsRaw, &p); err != nil {
		body, mErr := buildJSONRPCError(clientReqID, -32602, "Invalid params: "+err.Error(), nil)
		return resolvedCallTarget{errBody: body}, mErr
	}
	if p.Name == "" {
		body, mErr := buildJSONRPCError(clientReqID, -32602, "Invalid params: missing name", nil)
		return resolvedCallTarget{errBody: body}, mErr
	}

	// Route lookup on the session's RouteMap.
	rmPtr := sess.RouteMap.Load()
	if rmPtr == nil {
		body, mErr := buildJSONRPCError(clientReqID, -32601, "Method not found: "+p.Name, nil)
		return resolvedCallTarget{errBody: body}, mErr
	}
	ref, ok := (*rmPtr)[p.Name]
	if !ok {
		body, mErr := buildJSONRPCError(clientReqID, -32601, "Method not found: "+p.Name, nil)
		return resolvedCallTarget{errBody: body}, mErr
	}

	// Resolver-snapshot revalidation: refuse if (Server, Daemon) is not in the
	// calling client's current bindings, rederive moved bindings to their live
	// port, and enforce the current group visibility filter. The session RouteMap
	// is intentionally session-local, so a long-lived group session may still
	// contain a route that was visible at tools/list time.
	current := LoadResolverSnapshot()
	if current != nil && current != sess.SnapshotAtInit {
		liveRef, stillBound := liveDaemonBinding(current, sess.ScopeKey, canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port})
		if !stillBound || !sess.allowsDaemonBinding(current, liveRef) {
			body, mErr := buildJSONRPCError(clientReqID, -32601, "tool moved out of scope; reinitialize session", nil)
			return resolvedCallTarget{errBody: body}, mErr
		}
		if snapshotHidesTool(current, sess.ScopeKey, ref) {
			body, mErr := buildJSONRPCError(clientReqID, -32601, "tool moved out of scope; reinitialize session", nil)
			return resolvedCallTarget{errBody: body}, mErr
		}
		if liveRef.Port != ref.Port {
			// The daemon moved to a NEW port. Fast path: if a same-port restart
			// consumer already re-handshook it, dispatch to the cached fresh
			// session at the new port.
			if state, ok := sess.cachedDaemonInitState(liveRef); ok {
				ref.Port = liveRef.Port
				return resolvedCallTarget{ref: ref, daemonSID: state.SessionID, daemonProto: state.ProtocolVersion}, nil
			}
			// No cached fresh session: do NOT synchronously re-initialize inside
			// tools/call. Return the same -32601 the removed-binding branch above
			// returns. The client re-handshakes / re-lists and rediscovers the
			// tool at its new port — never dispatching to the dead old port.
			body, mErr := buildJSONRPCError(clientReqID, -32601, "tool moved out of scope; reinitialize session", nil)
			return resolvedCallTarget{errBody: body}, mErr
		}
	}

	// Look up the daemon's Mcp-Session-Id and negotiated protocol
	// version. codex bot r17 P1 closure on PR #157: every daemon-
	// facing header must use the version returned by the daemon's
	// initialize, not the session-level requested version.
	daemonKey := canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port}
	sess.mu.Lock()
	daemonSID, hasSID := sess.InitSuccesses[daemonKey]
	daemonProto := sess.DaemonProtoVer[daemonKey]
	sessProto := sess.ProtocolVersion
	sess.mu.Unlock()
	if !hasSID {
		body, mErr := buildJSONRPCError(clientReqID, -32603, "Internal error: no daemon session id for target", nil)
		return resolvedCallTarget{errBody: body}, mErr
	}
	if daemonProto == "" {
		daemonProto = sessProto
	}
	return resolvedCallTarget{ref: ref, daemonSID: daemonSID, daemonProto: daemonProto}, nil
}

// dispatchToolsCall builds the rewritten body, registers an in-flight
// row, forwards to the daemon under PerCallWallClockCap, and rewrites
// the daemon's response id back to the client's id. Removes the
// in-flight row via defer.
func dispatchToolsCall(ctx context.Context, sess *hubSession, clientReqID, paramsRaw json.RawMessage, ref canonicalToolRef, daemonSID, daemonProto string) ([]byte, error) {
	// The refresh may re-resolve the daemon's port (a dynamic-pool daemon can
	// come back on a NEW port across a restart) and cache the fresh sid under
	// that RESOLVED port. Re-point ref at the resolved port so the in-flight row
	// AND postToolsCall below target the daemon the sid was actually minted for —
	// otherwise a fresh moved-port sid would be dispatched to the stale ref.Port
	// (Codex #500 r6 P2). A same-port daemon resolves back to the original port.
	daemonSID, daemonProto, resolvedPort, err := sess.refreshStalePortBeforeDispatch(ctx, ref, daemonSID, daemonProto)
	if err != nil {
		return buildJSONRPCError(clientReqID, -32000, "tools/call failed: "+err.Error(), nil)
	}
	ref.Port = resolvedPort

	// Build the rewritten body. params.name → RawName.
	rewrittenParams, err := buildRewrittenParams(ref.RawName, paramsRaw)
	if err != nil {
		return buildJSONRPCError(clientReqID, -32603, "Internal error: "+err.Error(), nil)
	}

	// Hub-generated daemon request id. Use a hex prefix that callers
	// can grep on for diagnostics. The id MUST be a JSON value, not
	// a Go string — wrap with quotes when emitting.
	daemonReqID, err := generateDaemonRequestID()
	if err != nil {
		return buildJSONRPCError(clientReqID, -32603, "Internal error: "+err.Error(), nil)
	}

	// Insert in-flight row BEFORE issuing the HTTP call so a racing
	// cancel can find the entry.
	key, err := newRequestIDKey(clientReqID)
	if err != nil {
		// clientReqID failed validation (shouldn't reach this far —
		// handler validates earlier — but be defensive).
		return buildJSONRPCError(clientReqID, -32600, err.Error(), nil)
	}
	// Reject duplicate client request id (codex bot r1 P2 closure on
	// PR #157). InsertInFlight returns false on collision; we MUST
	// refuse the second call rather than overwrite the first entry,
	// otherwise cancellation/cleanup would target the wrong daemon
	// request and leave the original call untracked. JSON-RPC clients
	// MUST use distinct ids within a session — this is a protocol
	// contract violation, surfaced as -32600.
	inserted := sess.InsertInFlight(key, inflightEntry{
		DaemonRef:       canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port},
		DaemonSessionID: daemonSID,
		DaemonProtocol:  daemonProto,
		DaemonRequestID: daemonReqID,
		StartedAt:       time.Now(),
	})
	if !inserted {
		return buildJSONRPCError(clientReqID, -32600, "duplicate request id; original call still in flight", nil)
	}
	defer sess.RemoveInFlight(key)

	subCtx, cancel := context.WithTimeout(ctx, PerCallWallClockCap)
	defer cancel()

	// codex bot r17 P1 closure on PR #157: tools/call uses the
	// DAEMON-NEGOTIATED protocol version, not the session-level
	// requested one.
	body, err := postToolsCall(subCtx, sess.daemonRequest(canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port}, false), daemonSID, daemonProto, daemonReqID, rewrittenParams)
	if err != nil {
		// Hot-swap (a) self-heal: ONLY on a transport failure (the daemon was
		// restarted out from under the cached session — the request never
		// landed, so it is safe to retry). An HTTP-level rejection is NOT
		// retried (the daemon received it; a non-idempotent side effect may
		// have run). No timer: the trigger is this failure, not a backoff.
		if isRetriableTransportFailure(err) {
			if retryBody, ok := sess.selfHealRetry(subCtx, ref, key, rewrittenParams); ok {
				return rewriteResponseID(retryBody, clientReqID)
			}
		}
		return buildJSONRPCError(clientReqID, -32000, "tools/call failed: "+err.Error(), nil)
	}

	// Rewrite the daemon's response id back to the client's id.
	return rewriteResponseID(body, clientReqID)
}

// selfHealRetry is the hot-swap (a) failure-driven self-heal backstop. It runs
// ONLY after a tools/call failed with a TRANSPORT error. It re-resolves the
// daemon's current port from the resolver snapshot, re-initializes the daemon
// session under per-daemonKey singleflight (so a mass restart cannot trigger an
// init-storm), refreshes the cached session id under the same mu AggregateInitialize
// uses, and retries the call ONCE in-place. NO timer: the trigger is the call
// failure; the cadence is the client's own retries.
//
// Returns (retryBody, true) when the single retry completed with a daemon
// response; (nil, false) when the re-init or the retry itself failed (the caller
// then returns the original -32000). Hard-capped at one attempt; never recurses.
func (s *hubSession) selfHealRetry(ctx context.Context, ref canonicalToolRef, inflightKey requestIDKey, params json.RawMessage) ([]byte, bool) {
	initState, port, err := s.reinitDaemonSession(ctx, ref)
	if err != nil {
		return nil, false // daemon still down → caller returns the original -32000
	}
	sid, proto := initState.SessionID, initState.ProtocolVersion

	retryReqID, err := generateDaemonRequestID()
	if err != nil {
		return nil, false
	}
	// Update the in-flight row so a racing cancel targets the live retry, not
	// the never-landed first attempt. Net count change is zero (the dispatch's
	// defer RemoveInFlight still balances the original Insert).
	s.RemoveInFlight(inflightKey)
	s.InsertInFlight(inflightKey, inflightEntry{
		DaemonRef:       canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: port},
		DaemonSessionID: sid,
		DaemonProtocol:  proto,
		DaemonRequestID: retryReqID,
		StartedAt:       time.Now(),
	})

	target := s.daemonRequest(canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: port}, false)
	body, callErr := postToolsCall(ctx, target, sid, proto, retryReqID, params)
	if callErr != nil {
		return nil, false // hard count 1 — never retry again
	}
	return body, true
}

// refreshStalePortBeforeDispatch is the hot-swap (b) event-driven proactive
// re-init path. The DaemonRestartWatcher marks a daemon's port stale when it
// observes a per-port current_pid change (the daemon was restarted). If this
// port is stale, the first caller re-initializes the cached session BEFORE
// dispatching so the client never sees the stale-session failure that (a)
// recovers only reactively (one-call lag).
//
// Concurrent callers coalesce on ONE singleflight reinit and each reads the
// generation-stamped cache to decide reuse-vs-reinit — there is no shared clear
// step. See the loop below and work-items/decisions/2026-07-04-generation-
// stamped-hub-cache.md.

func (s *hubSession) refreshStalePortBeforeDispatch(ctx context.Context, ref canonicalToolRef, daemonSID, daemonProto string) (string, string, int, error) {
	if _, ok := s.stalePortStateFor(ref.Port); !ok {
		return daemonSID, daemonProto, ref.Port, nil // port never restarted → the caller's sid is current
	}

	// Freshness is a monotone generation compare, safe WITHOUT holding a lock
	// across the blocking handshake (holding state.mu across it was the store
	// freeze). A bounded reuse/reinit loop guarantees the caller ALWAYS dispatches
	// a sid fresh for the CURRENT daemon incarnation:
	//
	//   - RESOLVE the daemon's current port each pass (currentDaemonPort). A
	//     dynamic-pool daemon (serena) can come back on a NEW port, and the flight
	//     caches under the RESOLVED port; keying the freshness read on the stale
	//     ref.Port would never observe the fresh entry and would loop forever
	//     (fable-review Defect 2). Same-port daemons resolve back to ref.Port.
	//   - Read (sid, stampGen) under s.mu FIRST, then that port's current
	//     generation. `stampGen >= curGen` ⇒ the sid was produced for the current
	//     (or newer) incarnation ⇒ reuse. A restart landing between the reads bumps
	//     curGen → reinit (conservative). The stamp is co-located under s.mu with
	//     the sid, so observe-and-act on "(sid, its freshness)" is atomic.
	//   - The freshness CHECK runs before the reinit-count bound is tested, so the
	//     FINAL reinit's result is always re-checked before exhaustion (N reinits,
	//     N+1 checks — fable-review Defect 1: an off-by-one that discarded a fresh
	//     final reinit and returned the caller's pre-restart snapshot → -32000).
	//   - On exhaustion (a restart landed during EACH reinit — a restart storm) the
	//     freshest CACHED sid is returned (strictly newer than the caller's
	//     pre-restart snapshot), not the caller's stale copy. If that sid is itself
	//     stale (a further restart raced the last reinit), dispatch converges on the
	//     NEXT client call (which reinits for the newer generation); selfHealRetry
	//     only backstops the transport-failure case, NOT an HTTP-level stale-session
	//     rejection — so this is the at-most-one-call staleness, not a guaranteed
	//     reactive recovery.
	//
	// The reinit is singleflight-coalesced and caches its sid in-fn, stamped with
	// its own start generation, so there is no cross-lock clear window to re-check.
	//
	// `port` is the port re-resolved on each pass (a dynamic-pool daemon can move
	// ports across a restart — fable Defect 2); a FRESH sid is returned WITH this
	// resolved port because that is the port it was minted at. The caller's ORIGINAL
	// sid (returned on the reinit-fail / exhaustion-break paths) is instead paired
	// with ref.Port — see the invariant note on the reinit-fail return below.
	port := ref.Port
	for attempt := 0; ; attempt++ {
		port = s.currentDaemonPort(ref)
		daemonKey := canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: port}
		s.mu.Lock()
		freshSID, hasSID := s.InitSuccesses[daemonKey]
		freshProto := s.DaemonProtoVer[daemonKey]
		stampGen := s.InitSuccessGen[daemonKey]
		sessProto := s.ProtocolVersion
		s.mu.Unlock()

		var curGen uint64
		if st, ok := s.stalePortStateFor(port); ok {
			st.mu.Lock()
			curGen = st.generation
			st.mu.Unlock()
		}

		if hasSID && stampGen >= curGen {
			if freshProto == "" {
				freshProto = sessProto
			}
			return freshSID, freshProto, port, nil
		}

		if attempt >= maxProactiveReinitAttempts {
			// Exhausted without converging (a restart landed during each reinit).
			// Return the freshest CACHED sid if any (newer than the caller's
			// pre-restart snapshot; a subsequent client call converges), else the
			// caller's own sid. Logged on BOTH paths so the operator signal survives.
			_ = LogHubMcpEvent("debug", "proactive-reinit-exhausted", map[string]any{
				"server": ref.Server, "daemon": ref.Daemon, "port": port, "cached": hasSID,
			})
			if hasSID {
				if freshProto == "" {
					freshProto = sessProto
				}
				return freshSID, freshProto, port, nil
			}
			break
		}

		if _, _, err := s.reinitDaemonSession(ctx, ref); err != nil {
			if errors.Is(err, errHubDaemonAdmission) {
				return "", "", 0, errHubDaemonAdmission
			}
			// reinit failed → dispatch proceeds with the caller's cached sid and the
			// reactive selfHealRetry path backstops it.
			//
			// INVARIANT: the returned port is always the port the returned sid was
			// minted for. This path returns the caller's OLD sid, which was minted for
			// ref.Port — so it is returned WITH ref.Port, NOT the freshly-resolved port.
			// A session id is only valid at the daemon incarnation that issued it;
			// pairing the old sid with a moved-to port would post it to a daemon that
			// never issued it → HTTP-error rejection → non-retriable
			// (isRetriableTransportFailure is false for HTTP errors) → a hard fail.
			// Crucially, a mismatched pair also CORRUPTS that classifier: its "HTTP
			// error ⇒ the daemon received the request, a side effect may have executed"
			// premise is only true when the sid belongs to the port. Returning ref.Port
			// instead reproduces the pre-refresh baseline and keeps the pair coherent.
			//
			// Recovery is narrow, not guaranteed: on the moved-daemon case the old port
			// is usually dead, so the dial-refused transport failure is retriable and
			// selfHealRetry re-resolves + reinits — but that reinit repeats the same
			// handshake that just failed here, so it only recovers a sub-second
			// transient (the daemon rebound between the two attempts). Most of the
			// failure space still converges to -32000; the win is that ref.Port keeps
			// the recovery PATH open where the resolved port would guarantee a hard fail.
			//
			// Safety of "a foreign daemon at a recycled port rejects the old sid with a
			// 404" rests on the only port-moving family being serena's dynamic pool,
			// which is HTTPHost-bridged — the upstream (serena) validates the
			// Mcp-Session-Id and 404s an unknown one. StdioHost does NOT validate the
			// sid on POST, but StdioHost daemons sit on fixed manifest ports and never
			// enter this moved-port branch. Revisit this invariant if a sessionless
			// host ever joins a dynamic (port-moving) pool. (Codex #500 r7 P2; fable r8.)
			_ = LogHubMcpEvent("debug", "proactive-reinit-failed", map[string]any{
				"server": ref.Server, "daemon": ref.Daemon, "port": port,
			})
			return daemonSID, daemonProto, ref.Port, nil
		}
	}
	// Exhaustion break (no cached sid after the reinit storm): same invariant —
	// the caller's old sid is returned with its own minting port (ref.Port), not
	// the last-resolved port.
	return daemonSID, daemonProto, ref.Port, nil
}

// maxProactiveReinitAttempts bounds refreshStalePortBeforeDispatch's reuse/reinit
// loop so a daemon restart storm (a restart landing during each successive
// reinit) cannot spin it forever. 3 covers a double-restart-during-flight (the
// realistic worst case: reinit, restart, reinit, restart, reinit) and then yields
// to the reactive selfHealRetry backstop.
const maxProactiveReinitAttempts = 3

// reinitDaemonSession re-initializes the hub's MCP session to a daemon that was
// restarted, refreshing the cached session id + negotiated proto under the
// session mu (the same writer discipline AggregateInitialize uses). The
// initialize is coalesced per (Server,Daemon) via singleflight so a mass restart
// affecting many sessions/calls cannot trigger an init-storm. Returns the fresh
// session and its port, or the original error. Shared by failure-driven
// self-heal (selfHealRetry) and the
// (b) event-driven proactive re-init (the supervisor-state restart watcher).
func (s *hubSession) reinitDaemonSession(ctx context.Context, ref canonicalToolRef) (daemonInitState, int, error) {
	port := s.currentDaemonPort(ref)
	daemonRef := canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: port}
	state, err := s.reinitializeDaemonBinding(ctx, daemonRef)
	if err != nil {
		return daemonInitState{}, 0, err
	}
	return state, port, nil
}

func (s *hubSession) cachedDaemonInitState(ref canonicalDaemonRef) (daemonInitState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sid, ok := s.InitSuccesses[ref]
	if !ok {
		return daemonInitState{}, false
	}
	proto := s.DaemonProtoVer[ref]
	if proto == "" {
		proto = s.ProtocolVersion
	}
	return daemonInitState{SessionID: sid, ProtocolVersion: proto}, true
}

func (s *hubSession) reinitializeDaemonBinding(ctx context.Context, daemonRef canonicalDaemonRef) (daemonInitState, error) {
	if _, private := s.privateEndpoint(daemonRef); private {
		// Recreating a stateful provider silently loses the conversation. The
		// front must open a new session after its original provider has retired.
		return daemonInitState{}, errHubDaemonAdmission
	}
	s.mu.Lock()
	protoVer := s.ProtocolVersion
	s.mu.Unlock()
	type initResult struct{ sid, proto string }
	groupKey := fmt.Sprintf("%s\x00%s\x00%d", daemonRef.Server, daemonRef.Daemon, daemonRef.Port)
	ch := s.reinitGroup.DoChan(groupKey, func() (any, error) {
		// The shared initialize runs under a DETACHED context — NOT the first
		// caller's ctx. singleflight runs the work function for the FIRST caller
		// only and shares its result with all coalesced followers; binding it to
		// the first caller's ctx would let that one caller's cancellation fail the
		// re-handshake for everyone. initializeDaemonSession owns the
		// PerDaemonInitTimeout caps. Each caller's OWN ctx still bounds its wait via
		// the select below.
		//
		// Read the port's restart generation BEFORE dialing — this becomes the
		// cache stamp (InitSuccessGen) for the sid this flight produces. Read once,
		// shared by every coalesced follower, so a follower whose own snapshot
		// postdates a restart that landed AFTER this flight started never
		// over-stamps: the sid is stamped with the FLIGHT's generation, and a later
		// reader compares that against the port's current generation (the durable
		// form of the fable Defect 1 fix). 0 when the port has no stalePortState.
		var flightGen uint64
		if st, ok := s.stalePortStateFor(daemonRef.Port); ok {
			st.mu.Lock()
			flightGen = st.generation
			st.mu.Unlock()
		}
		sid, negotiated, err := initializeDaemonSession(context.Background(), s.daemonRequest(daemonRef, false), protoVer)
		if err != nil {
			return nil, err
		}
		// CACHE the result HERE, inside the singleflight work fn, while the group
		// key is still held — so a caller arriving AFTER the key is removed sees the
		// fresh cache and does NOT start a redundant second initialize (closes the
		// key-forget→cache-write window, Codex #500 P3). The fn runs on the detached
		// singleflight goroutine and completes regardless of any caller's ctx, so it
		// also removes the need for a detached-drain goroutine: the handshake always
		// caches, so a completed reinit never orphans a session. If a session DELETE
		// is in progress the result is not cacheable → best-effort DELETE it.
		proto, cacheErr := s.cacheReinitResult(daemonRef, sid, negotiated, protoVer, flightGen)
		if cacheErr != nil {
			deleteUncachedDaemonSession(s.daemonRequest(daemonRef, true), sid, proto)
			return nil, cacheErr
		}
		return initResult{sid: sid, proto: proto}, nil
	})

	select {
	case result := <-ch:
		if result.Err != nil {
			return daemonInitState{}, result.Err
		}
		ir := result.Val.(initResult)
		return daemonInitState{SessionID: ir.sid, ProtocolVersion: ir.proto}, nil
	case <-ctx.Done():
		// This caller stopped waiting, but the DETACHED singleflight fn is still
		// running (NOT bound to this ctx); it completes the handshake AND caches the
		// result itself (the in-fn cache above), so nothing orphans and no drain
		// goroutine is needed. Just return the caller's cancellation.
		return daemonInitState{}, ctx.Err()
	}
}

// cacheReinitResult records a completed reinit handshake's daemon session id +
// negotiated protocol + freshness stamp under the session mu so a later request
// for the same daemonRef can decide reuse-vs-reinit with the monotone generation
// compare in refreshStalePortBeforeDispatch. Shared by the live-waiter path and
// the detached drain that fires when the triggering caller's ctx cancelled.
// `flightGen` is the port's restart generation read once before the handshake;
// it is the SINGLE writer of InitSuccessGen (the freshness authority), co-located
// under s.mu with the sid it qualifies so the two are always read coherently.
// If a session DELETE has already started, the completed daemon-side session is
// not cacheable: the caller must best-effort DELETE it so the DELETE intent holds.
// Falls back to the session-requested protoVer when the daemon emitted no
// negotiated version. Returns the effective proto and whether it was cached.
func (s *hubSession) cacheReinitResult(daemonRef canonicalDaemonRef, sid, negotiated, protoVer string, flightGen uint64) (string, error) {
	proto := negotiated
	if proto == "" {
		proto = protoVer
	}

	s.mu.Lock()
	if s.deleteStarted {
		s.mu.Unlock()
		return proto, errHubSessionDeletedDuringReinit
	}
	if !s.allowsDaemonBinding(LoadResolverSnapshot(), daemonRef) {
		s.mu.Unlock()
		return proto, errHubDaemonAdmission
	}
	if s.InitSuccesses == nil {
		s.InitSuccesses = map[canonicalDaemonRef]string{}
	}
	if s.InitSuccessGen == nil {
		s.InitSuccessGen = map[canonicalDaemonRef]uint64{}
	}
	for cachedRef := range s.InitSuccesses {
		if !sameDaemonIdentity(cachedRef, daemonRef) {
			continue
		}
		if cachedRef != daemonRef {
			delete(s.InitSuccesses, cachedRef)
			delete(s.InitSuccessGen, cachedRef)
		}
	}
	s.InitSuccesses[daemonRef] = sid
	s.InitSuccessGen[daemonRef] = flightGen
	if s.DaemonProtoVer == nil {
		s.DaemonProtoVer = map[canonicalDaemonRef]string{}
	}
	for cachedRef := range s.DaemonProtoVer {
		if !sameDaemonIdentity(cachedRef, daemonRef) {
			continue
		}
		if cachedRef != daemonRef {
			delete(s.DaemonProtoVer, cachedRef)
		}
	}
	s.DaemonProtoVer[daemonRef] = proto
	s.mu.Unlock()
	return proto, nil
}

func sameDaemonIdentity(a, b canonicalDaemonRef) bool {
	return a.Server == b.Server && a.Daemon == b.Daemon
}

func deleteUncachedDaemonSession(target hubDaemonRequest, sid, proto string) {
	target.captured = true
	go func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), PerDaemonInitTimeout)
		defer cleanupCancel()
		_ = deleteHubDaemonSession(cleanupCtx, target, sid, proto)
	}()
}

// currentDaemonPort re-resolves the daemon's CURRENT port for (ref.Server,
// ref.Daemon) from the live resolver snapshot — so a self-heal retry reaches a
// daemon that came back on a NEW port. Falls back to the route's own port (the
// common same-port restart case).
func (s *hubSession) currentDaemonPort(ref canonicalToolRef) int {
	snap := LoadResolverSnapshot()
	if snap != nil {
		for _, b := range snap.Bindings[s.ScopeKey] {
			if b.Server == ref.Server && b.Daemon == ref.Daemon {
				return b.Port
			}
		}
	}
	return ref.Port
}

// ForwardCancellation looks up clientReqID in sess.InFlightRequests
// and forwards notifications/cancelled to the daemon with the daemon's
// request id. The in-flight row is NOT removed here.
//
// codex bot r15 P2 closure on PR #157: MCP cancellation is best-
// effort — the daemon may still finish the original call later. The
// original tools/call goroutine in dispatchToolsCall owns the
// in-flight row's lifecycle via its own `defer sess.RemoveInFlight`,
// and PerCallWallClockCap guarantees the goroutine returns within
// bounded time. Removing the row here would create a window in
// which a second tools/call reusing the same client request id
// would PASS InsertInFlight's duplicate-detection (the row is gone)
// even though the first call is still mid-flight on the daemon.
// Response correlation would then route both daemon responses to the
// same client id, and any subsequent cancellation would target the
// wrong daemon request. Hold the row until the original goroutine
// cleans up.
//
// Stdio-host daemons do NOT remap inbound requestId (per spec known
// limitation); the cancel may be dropped by the daemon — no harm
// done. If the daemon is unreachable, postCancellation's error is
// swallowed; the in-flight row still gets cleaned up by the
// original call's wall-clock cap.
func ForwardCancellation(ctx context.Context, sess *hubSession, clientReqID json.RawMessage) {
	key, err := newRequestIDKey(clientReqID)
	if err != nil {
		// Malformed cancellation — ignore silently per spec
		// (notifications/cancelled with null/array/object/boolean
		// requestId is treated as no-op).
		return
	}
	entry, ok := sess.LookupInFlight(key)
	if !ok {
		return // already removed or never existed
	}

	// codex bot r17 P1 closure on PR #157: notifications/cancelled
	// uses the DAEMON-NEGOTIATED protocol version stored on the
	// in-flight row at dispatch time, NOT the session-level requested
	// version. Strict daemons reject mismatched headers with 400.
	proto := entry.DaemonProtocol
	if proto == "" {
		proto = sess.ProtocolVersion
	}
	subCtx, cancel := context.WithTimeout(ctx, PerDaemonInitTimeout)
	defer cancel()
	_ = postCancellation(subCtx, sess.daemonRequest(entry.DaemonRef, true), entry.DaemonSessionID, proto, entry.DaemonRequestID)
}

// liveDaemonBinding returns the current binding for the stable
// (Server, Daemon) identity in the calling client's bindings.
func liveDaemonBinding(snap *ResolverSnapshot, client string, ref canonicalDaemonRef) (canonicalDaemonRef, bool) {
	if snap == nil {
		return canonicalDaemonRef{}, false
	}
	bindings, ok := snap.Bindings[client]
	if !ok {
		return canonicalDaemonRef{}, false
	}
	for _, b := range bindings {
		if b.Server == ref.Server && b.Daemon == ref.Daemon {
			return b, true
		}
	}
	return canonicalDaemonRef{}, false
}

// daemonStillBound reports whether the stable (Server, Daemon) identity
// is still in the calling client's bindings within the current snapshot.
func daemonStillBound(snap *ResolverSnapshot, client string, ref canonicalToolRef) bool {
	_, ok := liveDaemonBinding(snap, client, canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port})
	return ok
}

// ---------------- HTTP plumbing ----------------

// doDaemonPost issues a JSON-RPC POST to a daemon at 127.0.0.1:<port>
// /mcp and returns the JSON-RPC envelope bytes plus the response
// header. The envelope is ready to feed into `json.Unmarshal`
// directly — no SSE framing remains in the returned slice.
//
// `expectResponse` controls how the response body is processed:
//   - true (postInitialize, postToolsList, postToolsCall): the caller
//     sent a JSON-RPC method call and expects a response envelope
//     with a matching `id`. SSE bodies route through readSSEResponse
//     to find the response event; plain JSON returns the raw bytes.
//   - false (postInitialized, postCancellation): the caller sent a
//     JSON-RPC NOTIFICATION which by spec has no response. The body
//     (if any — daemons routinely return 200/202 with an empty body,
//     an SSE keepalive comment, or even a future event we don't
//     care about) is drained and discarded. Returning success on
//     2xx is the contract; trying to extract a JSON-RPC response
//     event from a stream that legitimately has none was the
//     codex bot r16 P1 bug — successful notifications got mis-
//     reported as init/cancel failures.
//
// Content-Type dispatch (codex bot r12 P1 closures on PR #157):
//   - `application/json` (or default): read body to EOF up to
//     maxAggregatorResponseBytes. Return raw bytes (or nil when
//     !expectResponse).
//   - `text/event-stream`: when expectResponse, stream-parse SSE
//     events incrementally via readSSEResponse and return the FIRST
//     event whose data is a JSON-RPC response (has an `id` field).
//     When !expectResponse, drain + discard. In the response-
//     expected case the connection is closed as soon as the
//     response event arrives, so a daemon that keeps the SSE stream
//     open for additional notifications never blocks us until the
//     timeout.
//
// HTTP >= 400 turns into an error with the raw body returned for
// the caller's error message. Body-read failure or oversize response
// also turns into an error.
//
// Used by postInitialize, postToolsList, postToolsCall (response
// callers), postCancellation, and postInitialized (notification
// callers). The single helper keeps the request-shape + retry policy
// + body-cap logic in one auditable place.
//
// protoVer is the MCP-Protocol-Version header value to send. Per MCP
// Streamable HTTP lifecycle, subsequent requests (after initialize)
// MUST carry this header; strict daemons may reject tools/list,
// tools/call, or notifications/cancelled despite a successful init
// (codex bot r4 P1 closure on PR #157). For the initialize call
// itself, callers pass "" — initialize is the negotiation step and
// the header is not yet known.
// countingReader wraps a reader and tracks the total bytes read through it, so
// the aggregator can charge the ACTUAL wire bytes consumed — including SSE
// framing that readSSEResponse reads then discards — against a per-daemon budget
// (bot PR #517 r4).
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type hubDaemonRequest struct {
	ref      canonicalDaemonRef
	scope    string
	captured bool // cancellation and retirement keep their exact owned endpoint
	session  *hubSession
}

func (t hubDaemonRequest) allowed() bool {
	snapshot := LoadResolverSnapshot()
	if endpoint, private := t.session.privateEndpoint(t.ref); private {
		if t.session.stdioSessions == nil || t.session.stdioLifetime == nil || t.session.stdioLifetime.Err() != nil || !t.session.stdioSessions.Allows(endpoint) {
			return false
		}
		if t.captured {
			return endpoint.Server == t.ref.Server && endpoint.Daemon == t.ref.Daemon && endpoint.Port == t.ref.Port
		}
		return t.session.allowsDaemonBinding(snapshot, t.ref)
	}
	if t.captured {
		return snapshot.allowsOrdinaryEndpoint(t.ref)
	}
	return snapshot.allowsOrdinaryBinding(t.scope, t.ref)
}

type hubDaemonTransportOutcome uint8

const (
	hubDaemonRedirectSeen hubDaemonTransportOutcome = iota + 1
	hubDaemonAdmissionRefused
)

// One transport instance belongs to one Client.Do call and its serial hops.
type hubDaemonTransport struct {
	target    hubDaemonRequest
	scheme    string
	host      string
	transport http.RoundTripper
	outcome   hubDaemonTransportOutcome
}

func (t *hubDaemonTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != t.scheme || req.URL.Host != t.host || req.URL.User != nil || !t.target.allowed() {
		t.outcome = hubDaemonAdmissionRefused
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errHubDaemonAdmission
	}
	resp, err := t.transport.RoundTrip(req)
	// Observe the response before the Client examines Location. It owns
	// redirect eligibility and count, including failures before the next hop.
	if err == nil && resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
		t.outcome = hubDaemonRedirectSeen
	}
	return resp, err
}

// The original Client policy controls timeouts and redirect count. Each actual
// hop still needs current authority at the same origin before transport.
func doHubDaemonRequest(req *http.Request, target hubDaemonRequest, timeout time.Duration) (*http.Response, error) {
	var backend http.RoundTripper = http.DefaultTransport
	if endpoint, private := target.session.privateEndpoint(target.ref); private {
		backend = hubStdioTransport{session: target.session, endpoint: endpoint, target: target}
	}
	transport := &hubDaemonTransport{target: target, scheme: req.URL.Scheme, host: req.URL.Host, transport: backend}
	client := &http.Client{Timeout: timeout, Transport: transport}
	resp, err := client.Do(req)
	switch {
	case transport.outcome == hubDaemonAdmissionRefused || errors.Is(err, errHubDaemonAdmission):
		// The Client may replace the refusal with a timeout and include its URL.
		return resp, errHubDaemonAdmission
	case err != nil && transport.outcome == hubDaemonRedirectSeen:
		return resp, errHubDaemonRedirect
	default:
		return resp, err
	}
}

func doDaemonPost(ctx context.Context, target hubDaemonRequest, body []byte, daemonSID, protoVer string, timeout time.Duration, expectResponse bool) ([]byte, http.Header, error) {
	raw, _, hdr, err := doDaemonPostSized(ctx, target, body, daemonSID, protoVer, timeout, expectResponse)
	return raw, hdr, err
}

// doDaemonPostSized is doDaemonPost plus bytesRead — the number of bytes
// actually read off the wire. For the SSE path this is the FULL framed stream
// length (via countingReader), not just the extracted JSON-RPC event, so a
// caller draining pagination can enforce a cumulative read budget that a
// framing-padded SSE daemon cannot evade (bot PR #517 r4). doDaemonPost keeps
// its original signature for the other five callers.
func doDaemonPostSized(ctx context.Context, target hubDaemonRequest, body []byte, daemonSID, protoVer string, timeout time.Duration, expectResponse bool) (payload []byte, bytesRead int, header http.Header, err error) {
	var expected mcpcompat.RequestIDKey
	if expectResponse {
		kind, id, err := mcpcompat.ClassifyRPCFrame(body)
		if err != nil || kind != mcpcompat.RPCRequest {
			return nil, 0, nil, mcpcompat.ErrRPCResponseUnpaired
		}
		expected = id
	}
	url := clients.HubLoopbackURL(target.ref.Port, "/mcp")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if daemonSID != "" {
		req.Header.Set("Mcp-Session-Id", daemonSID)
	}
	if protoVer != "" {
		req.Header.Set("MCP-Protocol-Version", protoVer)
	}
	resp, err := doHubDaemonRequest(req, target, timeout)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAggregatorResponseBytes+1))
		if len(raw) > maxAggregatorResponseBytes {
			raw = raw[:maxAggregatorResponseBytes]
		}
		// Typed error so callers (hot-swap (a) self-heal) can tell a
		// received-but-rejected HTTP failure from a never-landed transport
		// failure. Error() still renders "HTTP %d", so messages are unchanged.
		return raw, len(raw), resp.Header, &daemonHTTPError{code: resp.StatusCode, body: raw}
	}

	// Notification path: return IMMEDIATELY on 2xx without reading
	// the body. codex bot r18 P1 closure on PR #157: io.Copy-then-
	// discard would block until EOF for daemons that keep
	// text/event-stream connections open after accepting a
	// notification, turning successful notifications into ~5s stalls
	// (and cascading into initialize-timeout failures under tighter
	// parent contexts). The deferred resp.Body.Close() above tears
	// down the connection without waiting for EOF, which is correct:
	// JSON-RPC notifications by spec have no response payload so the
	// body bytes are not load-bearing. The trade-off is a lost
	// keep-alive slot (Go's transport pool won't reuse a connection
	// whose body wasn't fully drained), but we open a fresh
	// connection per call regardless.
	if !expectResponse {
		return nil, 0, resp.Header, nil
	}

	if isSSEContentType(resp.Header.Get("Content-Type")) {
		// Count every byte the SSE scanner reads off the wire — a daemon can
		// precede a tiny response event with near-maxAggregatorResponseBytes of
		// ignored notification/comment framing, and that read cost must be
		// charged to the cumulative budget (bot PR #517 r4).
		cr := &countingReader{r: resp.Body}
		payload, err := readMatchedSSEResponse(cr, maxAggregatorResponseBytes, expected)
		if err != nil {
			return nil, cr.n, resp.Header, err
		}
		return payload, cr.n, resp.Header, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAggregatorResponseBytes+1))
	if err != nil {
		return nil, len(raw), resp.Header, fmt.Errorf("read: %w", err)
	}
	if len(raw) > maxAggregatorResponseBytes {
		return nil, len(raw), resp.Header, fmt.Errorf("response too large (> %d bytes)", maxAggregatorResponseBytes)
	}
	if err := mcpcompat.CheckRPCReply(raw, expected); err != nil {
		return nil, len(raw), resp.Header, err
	}
	return raw, len(raw), resp.Header, nil
}

// postInitialize sends an initialize call to a single daemon and
// returns the Mcp-Session-Id from the response header.
//
// The outbound JSON-RPC id is 1 and is matched before extracting the
// daemon session; downstream clients see their hub-generated session id.
//
// The envelope is built with json.Marshal — never fmt.Sprintf into a
// JSON template literal — so a protocolVersion containing `"` or `\`
// (Phase 4 will receive this from the client handshake) cannot
// corrupt the outbound JSON. codex bot r8 P2 closure on PR #157.
// Same shape as postCancellation in this file.
func postInitialize(ctx context.Context, target hubDaemonRequest, protoVer string) (sid string, negotiated string, err error) {
	hubVer, _, _ := buildinfo.Get()
	envelope := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		} `json:"params"`
	}{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
	}
	envelope.Params.ProtocolVersion = protoVer
	envelope.Params.Capabilities = map[string]any{}
	envelope.Params.ClientInfo.Name = "mcphub-hub"
	envelope.Params.ClientInfo.Version = hubVer
	body, err := json.Marshal(envelope)
	if err != nil {
		return "", "", fmt.Errorf("marshal initialize envelope: %w", err)
	}
	raw, hdr, err := doDaemonPost(ctx, target, body, "", "", PerDaemonInitTimeout, true)
	if err != nil {
		return "", "", err
	}
	// codex bot r3 P1 closure on PR #157: inspect the JSON-RPC envelope
	// for an `error` object. Daemons returning HTTP 200 + JSON-RPC
	// error (protocol-version rejection, capability mismatch, etc.)
	// would otherwise be recorded as init successes with an empty
	// session id — misrouting follow-up tools/list / tools/call and
	// surfacing the wrong stage in partialFailures.
	//
	// `raw` is the JSON-RPC envelope: doDaemonPost already peeled off
	// any SSE framing in the text/event-stream path (codex bot r12 P1
	// closures on PR #157).
	//
	// codex bot r17 P1 closure on PR #157: parse `result.protocolVersion`
	// from the daemon's response. MCP version negotiation lets the
	// daemon return a SUPPORTED version different from the requested
	// `protoVer`; every subsequent header (notifications/initialized,
	// tools/list, tools/call, notifications/cancelled) MUST use the
	// daemon-negotiated value or strict daemons reject with 400.
	// codex bot r18 P2 closure on PR #157: use a pointer for `result`
	// so the absent case is distinguishable from an empty object. A
	// malformed daemon returning `{"jsonrpc":"2.0","id":1}` (no error,
	// no result) plus the Mcp-Session-Id header would otherwise be
	// treated as a successful initialize and recorded in InitSuccesses
	// — masking the real protocol violation until a follow-up call.
	var env struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if uerr := json.Unmarshal(raw, &env); uerr != nil {
		return "", "", fmt.Errorf("parse initialize response: %w", uerr)
	}
	if env.Error != nil {
		return "", "", fmt.Errorf("daemon initialize error code=%d: %s", env.Error.Code, env.Error.Message)
	}
	if env.Result == nil {
		return "", "", fmt.Errorf("daemon initialize response missing `result` field")
	}
	// codex bot r6 P1 closure on PR #157: reject HTTP 200 + no
	// JSON-RPC error + empty Mcp-Session-Id. The header is mandatory
	// per the MCP Streamable HTTP spec — every follow-up tools/list /
	// tools/call / cancellation MUST echo it back. Treating the empty
	// case as success would record the daemon in InitSuccesses with
	// daemonSID="", and subsequent calls would post without the
	// session header. Surface this as an init-stage failure instead.
	sid = hdr.Get("Mcp-Session-Id")
	if sid == "" {
		return "", "", fmt.Errorf("daemon initialize succeeded with empty Mcp-Session-Id header")
	}
	// Fall back to the requested protoVer when the daemon doesn't
	// emit a result.protocolVersion (older MCP daemons predating the
	// version-negotiation field).
	negotiated = env.Result.ProtocolVersion
	if negotiated == "" {
		negotiated = protoVer
	}
	return sid, negotiated, nil
}

// postToolsList sends a tools/list call to a single daemon and
// returns the tool entries from result.tools. Each entry is raw JSON
// so we can re-emit it verbatim in the merged list (preserves any
// extension fields).
//
// Each page receives a fresh hub-generated JSON-RPC id. A provider session
// spans HTTP requests and can reject any id already used in that session.
// The paginated tools/list drain is bounded THREE ways so a compliant
// small-page daemon is never falsely cut off yet a buggy or hostile one cannot
// exhaust the hub (bot PR #517 review + fable F3):
//   - a CUMULATIVE byte budget (maxToolsListTotalBytes) — restores the
//     per-daemon 4 MiB bound doDaemonPost enforced per-response before
//     pagination existed, bounding heap across pages × FanOutConcurrency;
//   - repeated-cursor detection — a daemon returning a cursor already seen is
//     looping;
//   - a generous page backstop (maxToolsListPages) — last resort for an
//     always-new-cursor empty-page loop; PerDaemonListTimeout (10s) is the
//     primary bound there.
//
// Page COUNT is deliberately NOT the primary limit: an MCP server may choose
// page_size=1, so a legitimate 101-tool daemon pages 101 times (the old cap of
// 100 wrongly failed it).
const maxToolsListPages = 10000

// maxToolsListTotalBytes caps the cumulative tool JSON one daemon may return
// across ALL pages. var (not const) so tests can lower it.
var maxToolsListTotalBytes = maxAggregatorResponseBytes

func postToolsList(ctx context.Context, target hubDaemonRequest, daemonSID, protoVer string) ([]json.RawMessage, error) {
	// MCP `tools/list` is paginated: a daemon MAY return a `nextCursor` and
	// expects the client to re-request with `params.cursor` until the cursor
	// is absent. The hub must drain every page server-side before publishing
	// the merged route map — a single un-cursored request drops page-2+ tools,
	// which then 404 with -32601 on tools/call (bug 2026-07-03). A
	// non-paginating daemon (no nextCursor) makes exactly one request, so this
	// is behaviour-preserving for the common case.
	// Non-nil so an all-empty (tools:[]) daemon returns [] — not null —
	// preserving the pre-change `return *env.Result.Tools` slice semantics for
	// any downstream serialization (bot review compat point).
	tools := []json.RawMessage{}
	seenCursors := map[string]struct{}{}
	totalBytes := 0
	hasCursor := false
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxToolsListPages {
			return nil, fmt.Errorf("daemon tools/list exceeded %d pages (runaway pagination)", maxToolsListPages)
		}
		// A provider session survives pages and repeated discovery requests.
		// Each request needs its own downstream ID, including private sessions
		// whose lifetime fence rejects reuse even after a response has arrived.
		requestID, err := generateDaemonRequestID()
		if err != nil {
			return nil, fmt.Errorf("allocate tools/list request id: %w", err)
		}
		req := map[string]any{"jsonrpc": "2.0", "id": requestID, "method": "tools/list"}
		// Send params.cursor whenever a cursor is PRESENT — including the empty
		// string, which is a valid opaque MCP token (bot PR #517 r2). The first
		// page has no cursor at all, so params is omitted only there.
		if hasCursor {
			req["params"] = map[string]any{"cursor": cursor}
		}
		body, err := json.Marshal(req)
		if err != nil {
			return nil, fmt.Errorf("marshal tools/list request: %w", err)
		}
		raw, bytesRead, _, err := doDaemonPostSized(ctx, target, body, daemonSID, protoVer, PerDaemonListTimeout, true)
		if err != nil {
			return nil, err
		}
		// Charge the ACTUAL wire bytes read this page against the cumulative
		// budget. bytesRead is the full framed stream length even for an SSE
		// response (where raw is only the extracted event), so a daemon padding
		// each page with ignored SSE framing cannot evade the per-daemon read
		// bound (bot PR #517 r3/r4; restores the pre-pagination 4 MiB per-daemon
		// cap, now summed across pages).
		totalBytes += bytesRead
		if totalBytes > maxToolsListTotalBytes {
			return nil, fmt.Errorf("daemon tools/list exceeded %d cumulative response bytes across pages (runaway payload)", maxToolsListTotalBytes)
		}
		// `raw` is the JSON-RPC envelope; doDaemonPost peeled off any SSE
		// framing (codex bot r12 P1 closures on PR #157).
		//
		// codex bot r17 P1 closure on PR #157: pointer types let us
		// distinguish "result absent / result.tools absent" from "valid
		// empty tools list". A daemon returning {"jsonrpc":"2.0","id":2}
		// (no result, no error) must be surfaced as a list-stage failure
		// — counting it as success would publish an empty route map and
		// silently wipe routes from a previous good list, then later
		// tools/call would 404 with -32601 instead of the operator
		// seeing the real malformed-response error.
		var env struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Result *struct {
				Tools *[]json.RawMessage `json:"tools"`
				// *string so an ABSENT nextCursor (nil → done) is distinguished
				// from a PRESENT empty-string cursor (a valid MCP token → keep
				// paging). bot PR #517 r2.
				NextCursor *string `json:"nextCursor"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("parse: %w", err)
		}
		if env.Error != nil {
			return nil, fmt.Errorf("daemon error code=%d: %s", env.Error.Code, env.Error.Message)
		}
		if env.Result == nil {
			return nil, fmt.Errorf("daemon tools/list response missing `result` field")
		}
		if env.Result.Tools == nil {
			return nil, fmt.Errorf("daemon tools/list response missing `result.tools` field")
		}
		tools = append(tools, *env.Result.Tools...)
		nc := env.Result.NextCursor
		if nc == nil {
			// Absent nextCursor → the MCP spec says results are complete.
			break
		}
		if _, seen := seenCursors[*nc]; seen {
			return nil, fmt.Errorf("daemon tools/list returned a repeated cursor (pagination loop)")
		}
		seenCursors[*nc] = struct{}{}
		cursor = *nc
		hasCursor = true
	}
	return tools, nil
}

// postToolsCall forwards a tools/call to a single daemon with the
// hub-generated daemon request id. Returns the full daemon response
// body (the caller rewrites the response id back to the client's
// id; we keep the raw form here so partial-failure surfaces have
// access to any structured error payload).
func postToolsCall(ctx context.Context, target hubDaemonRequest, daemonSID, protoVer string, daemonReqID, params json.RawMessage) ([]byte, error) {
	body, err := buildToolsCallEnvelope(daemonReqID, params)
	if err != nil {
		return nil, err
	}
	raw, _, err := doDaemonPost(ctx, target, body, daemonSID, protoVer, PerCallWallClockCap, true)
	if err != nil {
		return nil, err
	}
	// `raw` is the JSON-RPC envelope; doDaemonPost peeled off any SSE
	// framing (codex bot r12 P1 closures on PR #157).
	return raw, nil
}

// postCancellation sends a notifications/cancelled to a daemon.
// Best-effort: errors are swallowed by the caller.
func postCancellation(ctx context.Context, target hubDaemonRequest, daemonSID, protoVer string, daemonReqID json.RawMessage) error {
	envelope := struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  struct {
			RequestID json.RawMessage `json:"requestId"`
		} `json:"params"`
	}{
		JSONRPC: "2.0",
		Method:  "notifications/cancelled",
	}
	envelope.Params.RequestID = daemonReqID
	body, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	// expectResponse=false: notifications/cancelled has no response
	// per JSON-RPC spec. doDaemonPost drains+discards the body so a
	// daemon emitting text/event-stream by default (common with
	// streamable endpoints) doesn't trip the readSSEResponse error
	// path. codex bot r16 P1 closure on PR #157.
	if _, _, err := doDaemonPost(ctx, target, body, daemonSID, protoVer, PerDaemonInitTimeout, false); err != nil {
		return err
	}
	return nil
}

// postInitialized sends notifications/initialized to a daemon after
// a successful initialize. Per MCP lifecycle the client MUST send
// this notification before issuing any other method calls; callers
// decide whether failure is best-effort or initialize-fatal.
func postInitialized(ctx context.Context, target hubDaemonRequest, daemonSID, protoVer string) error {
	body := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// expectResponse=false: notifications/initialized has no response
	// per JSON-RPC spec. Same rationale as postCancellation above
	// (codex bot r16 P1 closure on PR #157).
	if _, _, err := doDaemonPost(ctx, target, body, daemonSID, protoVer, PerDaemonInitTimeout, false); err != nil {
		return err
	}
	return nil
}

// isSSEContentType reports whether the Content-Type header value
// denotes Server-Sent Events. Accepts media-type parameters and
// case-insensitive match per RFC 7231.
func isSSEContentType(ct string) bool {
	base, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(base), "text/event-stream")
}

// readSSEResponse parses a text/event-stream body INCREMENTALLY,
// returning as soon as it sees the first event whose data is a
// JSON-RPC response envelope (jsonrpc=="2.0" with a non-empty `id`
// and no `method` field). codex bot r12 P1 closures on PR #157:
//
//   - Stops at the response event without waiting for stream EOF —
//     compliant Streamable HTTP daemons may keep the connection open
//     to send post-response notifications. Earlier `io.ReadAll`
//     blocked until timeout in that case.
//   - Respects SSE event boundaries (empty line terminates an event).
//     Earlier code flattened every `data:` line across the whole
//     stream into one blob, producing invalid concatenated JSON when
//     a daemon sent a notification before the response.
//   - Skips non-data SSE fields (`event:`, `id:`, `retry:`) and
//     comment lines (`:` prefix), matching HTML5 EventSource spec.
//   - Strips at most one leading space from the data value per spec.
//   - Joins multiple `data:` lines within a single event with `\n`.
//
// maxBytes caps total bytes read; exceeding it returns an error so
// a runaway daemon can't OOM the hub.
func readSSEResponse(r io.Reader, maxBytes int) ([]byte, error) {
	return readSSESelectedResponse(r, maxBytes, selectJSONRPCResponse, "JSON-RPC response event")
}

func readMatchedSSEResponse(r io.Reader, maxBytes int, expected mcpcompat.RequestIDKey) ([]byte, error) {
	return readSSESelectedResponse(r, maxBytes, func(lines [][]byte) ([]byte, bool) {
		body := bytes.Join(lines, []byte("\n"))
		return body, mcpcompat.MatchesRPCReply(body, expected)
	}, "matching JSON-RPC response event")
}

func readSSESelectedResponse(r io.Reader, maxBytes int, selectResponse func([][]byte) ([]byte, bool), responseDescription string) ([]byte, error) {
	scanner := bufio.NewScanner(r)
	// Allow a single line up to maxBytes — some daemons emit one
	// large `data:` line containing the full JSON envelope.
	scanner.Buffer(make([]byte, 64*1024), maxBytes+1)

	var dataLines [][]byte
	totalBytes := 0
	for scanner.Scan() {
		raw := scanner.Bytes()
		totalBytes += len(raw) + 1 // +1 for the LF the scanner consumed
		if totalBytes > maxBytes {
			return nil, fmt.Errorf("SSE response too large (> %d bytes)", maxBytes)
		}
		line := bytes.TrimSuffix(raw, []byte("\r"))

		if len(line) == 0 {
			// Empty line: dispatch the accumulated event.
			if len(dataLines) > 0 {
				if payload, ok := selectResponse(dataLines); ok {
					return payload, nil
				}
				dataLines = nil
			}
			continue
		}
		if line[0] == ':' {
			// SSE comment line — ignored.
			continue
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			// Other SSE field (`event:`, `id:`, `retry:`, unknown).
			continue
		}
		value := line[len("data:"):]
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
		// Copy: scanner reuses its buffer on the next Scan call, so
		// retaining the slice across iterations would corrupt the
		// accumulated event.
		valueCopy := make([]byte, len(value))
		copy(valueCopy, value)
		dataLines = append(dataLines, valueCopy)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read SSE: %w", err)
	}
	// Stream ended without a trailing blank line — dispatch any
	// final partial event.
	if len(dataLines) > 0 {
		if payload, ok := selectResponse(dataLines); ok {
			return payload, nil
		}
	}
	return nil, fmt.Errorf("SSE stream ended without a %s", responseDescription)
}

// selectJSONRPCResponse joins the accumulated `data:` lines of an SSE
// event with `\n`, parses the result, and returns it as the response
// payload IFF it is a JSON-RPC response envelope (jsonrpc=="2.0"
// with non-empty `id` and no `method`). Notifications (id absent,
// method present) and unrelated events are rejected so the caller
// keeps reading for the actual response.
func selectJSONRPCResponse(dataLines [][]byte) ([]byte, bool) {
	payload := bytes.Join(dataLines, []byte("\n"))
	var env struct {
		Jsonrpc string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, false
	}
	if env.Jsonrpc != "2.0" {
		return nil, false
	}
	// JSON-RPC responses ALWAYS have an `id`. Notifications carry
	// `method` and never `id`. Reject anything without an id or with
	// a method field.
	if len(env.ID) == 0 || env.Method != "" {
		return nil, false
	}
	return payload, true
}

// ---------------- Response builders ----------------

// buildSyntheticInitResult assembles the hub-side initialize response.
// reqID echoes back the CLIENT's JSON-RPC id (codex bot r1 P1 closure
// on Phase 3 PR #157 — hardcoded id:1 broke request/response
// correlation for clients sending string ids or non-1 numbers). The
// id is passed through as raw JSON (json.RawMessage) so the
// discriminator between number and string ids is preserved verbatim.
func buildSyntheticInitResult(reqID json.RawMessage, protoVer string) ([]byte, error) {
	hubVer, _, _ := buildinfo.Get()
	// Default to JSON null if reqID is empty (notification-shaped
	// initialize would be invalid per MCP, but we never want to emit
	// invalid JSON).
	idField := reqID
	if len(idField) == 0 {
		idField = json.RawMessage(`null`)
	}
	body := map[string]any{
		"jsonrpc": "2.0",
		"id":      idField,
		"result": map[string]any{
			"protocolVersion": protoVer,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "mcphub-hub",
				"version": hubVer,
			},
		},
	}
	return json.Marshal(body)
}

// emptyReason enum (C3): a stable discriminator placed on
// _meta.mcphub.emptyReason ONLY when a tools/list response carries an
// EMPTY tool set, so the three distinct causes of an empty group view do
// not collapse to the same silent empty envelope. Values:
//
//   - emptyReasonEmptyGroup           — the group declares NO members.
//   - emptyReasonAllMembersUnresolved — members are declared but NONE
//     resolved to a live daemon binding in the current snapshot.
//   - emptyReasonAllToolsHidden       — members resolved and tools/list
//     succeeded, but EVERY tool is hidden by the group's tools_hidden
//     filter.
//
// Additive observability: the field is absent on a NON-empty response and
// absent when the empty list has no determinable operator-intended cause
// (e.g. emptied purely by a namespace collision, which partialFailures
// already explains). It never changes routing/auth or the tool set.
const (
	emptyReasonEmptyGroup           = "empty-group"
	emptyReasonAllMembersUnresolved = "all-members-unresolved"
	emptyReasonAllToolsHidden       = "all-tools-hidden"
)

// groupDeclaredMemberCount returns how many member servers the session's
// group scope key DECLARES in groups.yaml, read from the LIVE resolver
// snapshot (the current per-group declaration). It is the C3 emptyReason
// discriminator's "did this group declare any members" source — distinct from
// the RESOLVED IntendedParticipants, so a group declaring only ghost members
// reports a non-zero count even with zero resolved bindings.
//
// The LIVE snapshot (not sess.SnapshotAtInit) is authoritative here because
// the empty-known branch that consults this is itself driven by the CURRENT
// resolver snapshot: a groups.yaml republished with the same group as
// `servers: []` AFTER the session opened must label "empty-group", not the
// stale init count's "all-members-unresolved". A nil snapshot, nil map, or
// missing key yields 0 (treated as zero-declared).
func groupDeclaredMemberCount(live *ResolverSnapshot, scopeKey string) int {
	if live == nil {
		return 0
	}
	return live.GroupDeclaredMembers[scopeKey]
}

// buildToolsListResponse assembles a successful (≥1 daemon ok)
// tools/list response with the merged tool list and partialFailures.
//
// emptyReason (C3) is a diagnostic discriminator added to _meta.mcphub
// ONLY when the merged tool set is empty AND a reason was determined; it
// is omitted on a non-empty response or an empty one with no determinable
// cause. The existing partialFailures/instance_id fields are unchanged.
func buildToolsListResponse(reqID json.RawMessage, tools []json.RawMessage, failures []DaemonFailure, instanceID, emptyReason string) ([]byte, error) {
	mcphub := map[string]any{
		"partialFailures": failuresOrEmpty(failures),
		"instance_id":     instanceID,
	}
	// Only annotate the EMPTY case, and only when a cause was determined.
	// A non-empty list never carries emptyReason.
	if len(tools) == 0 && emptyReason != "" {
		mcphub["emptyReason"] = emptyReason
	}
	result := map[string]any{
		"tools": tools,
		"_meta": map[string]any{"mcphub": mcphub},
	}
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"result":  result,
	}
	return json.Marshal(envelope)
}

// buildAllFailedToolsListResponse assembles a JSON-RPC -32000 error
// envelope when every participating daemon failed.
func buildAllFailedToolsListResponse(reqID json.RawMessage, failures []DaemonFailure, instanceID string) ([]byte, error) {
	data := map[string]any{
		"mcphub": map[string]any{
			"partialFailures": failuresOrEmpty(failures),
			"instance_id":     instanceID,
		},
	}
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"error": map[string]any{
			"code":    -32000,
			"message": "all participating daemons failed",
			"data":    data,
		},
	}
	return json.Marshal(envelope)
}

// buildJSONRPCError emits a generic error envelope. dataField may be
// nil; when present it populates error.data.
func buildJSONRPCError(reqID json.RawMessage, code int, message string, dataField any) ([]byte, error) {
	errObj := map[string]any{
		"code":    code,
		"message": message,
	}
	if dataField != nil {
		errObj["data"] = dataField
	}
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"error":   errObj,
	}
	return json.Marshal(envelope)
}

// buildToolsCallEnvelope assembles a tools/call request body with the
// hub-generated daemon request id.
func buildToolsCallEnvelope(daemonReqID, params json.RawMessage) ([]byte, error) {
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      daemonReqID,
		"method":  "tools/call",
		"params":  params,
	}
	return json.Marshal(envelope)
}

// buildRewrittenParams returns paramsRaw with `name` replaced by
// rawName. Other fields (arguments, _meta, etc.) survive VERBATIM as
// raw JSON — preserves number precision for large integers (>2^53)
// inside arguments. Decoding into `map[string]any` would force every
// number through float64 and silently round (codex bot r3 P1 closure
// on PR #157 — tools could execute against the wrong resource id).
//
// Pattern: decode into `map[string]json.RawMessage`; rewrite ONLY the
// `name` field as a fresh JSON string; re-marshal. The other fields'
// RawMessage values pass through unchanged.
func buildRewrittenParams(rawName string, paramsRaw json.RawMessage) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(paramsRaw, &m); err != nil {
		return nil, err
	}
	nameRaw, err := json.Marshal(rawName)
	if err != nil {
		return nil, err
	}
	m["name"] = nameRaw
	out, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// rewriteResponseID swaps the `id` field in a daemon response with
// clientReqID. Used after a tools/call to hand the client back its
// original id (daemon-side id is hub-generated and the client must
// not see it).
func rewriteResponseID(body []byte, clientReqID json.RawMessage) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	// codex bot r5 P1 closure on PR #157: guard against null/non-object
	// daemon body. json.Unmarshal of `null` into a map type succeeds
	// but leaves the map nil; the subsequent `m["id"] = ...` would panic
	// with "assignment to entry in nil map". A buggy or non-conformant
	// daemon returning HTTP 200 + body=`null` would crash the request
	// path instead of surfacing a controlled JSON-RPC error.
	if m == nil {
		return nil, fmt.Errorf("daemon response body is not a JSON object")
	}
	m["id"] = clientReqID
	out, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// nameSpaceTools rewrites each tool's `name` field to
// "<server>__<rawname>" and returns one namespacedTool per accepted
// input. The caller (assembleToolsListResponse) does collision
// detection across daemons via the Exposed field — silent overwrites
// in a map would route tools/call non-deterministically when two
// daemons under the same server expose the same raw tool name (codex
// bot r9 P2 closure on PR #157).
//
// codex bot r4 P2 closure on PR #157: rewrite ONLY the name field;
// every other field passes through as raw JSON bytes. Earlier
// `map[string]any` round-trip forced numeric fields in tool
// schemas (default values, enum members, min/max constraints in
// inputSchema) through float64, silently rounding integers > 2^53
// in tool metadata. Clients would receive corrupted definitions
// even though only `name` should change.
func nameSpaceTools(ref canonicalDaemonRef, tools []json.RawMessage) []namespacedTool {
	out := make([]namespacedTool, 0, len(tools))
	for _, t := range tools {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(t, &m); err != nil {
			continue
		}
		var rawName string
		if nameField, ok := m["name"]; ok {
			if uerr := json.Unmarshal(nameField, &rawName); uerr != nil {
				continue
			}
		}
		if rawName == "" {
			continue
		}
		exposed := ref.Server + "__" + rawName
		exposedJSON, err := json.Marshal(exposed)
		if err != nil {
			continue
		}
		m["name"] = exposedJSON
		nb, err := json.Marshal(m)
		if err != nil {
			continue
		}
		out = append(out, namespacedTool{
			Exposed: exposed,
			Body:    nb,
			Ref: canonicalToolRef{
				Server:  ref.Server,
				Daemon:  ref.Daemon,
				Port:    ref.Port,
				RawName: rawName,
			},
		})
	}
	return out
}

// snapshotHiddenToolsForScope returns the FINE-GRAINED per-tool visibility
// filter (server name -> hidden raw tool names) for scopeKey from the resolver
// snapshot already selected for this tools/list assembly.
func snapshotHiddenToolsForScope(snap *ResolverSnapshot, scopeKey string) map[string][]string {
	if snap == nil || snap.ToolsHidden == nil {
		return nil
	}
	return snap.ToolsHidden[scopeKey]
}

// hiddenToolSet is the precomputed O(1)-lookup form of a group's per-tool
// visibility filter: server name → set of hidden raw tool names. Built ONCE
// per tools/list assembly (buildHiddenToolSet) so the per-tool check in the
// merge loop is a map lookup, not a linear scan over the slice form. nil for
// a CLIENT scope key (no filter) or any group with no hidden tools.
type hiddenToolSet map[string]map[string]bool

// buildHiddenToolSet converts the snapshot's (server → []rawName) slice
// filter into the set form. nil/empty filter → nil set (the byte-identical
// client fence: hides() short-circuits to false). The conversion is a pure
// reshape — the same (server, rawName) pairs, just indexed for O(1) lookup.
func buildHiddenToolSet(filter map[string][]string) hiddenToolSet {
	if len(filter) == 0 {
		return nil
	}
	set := make(hiddenToolSet, len(filter))
	for server, names := range filter {
		if len(names) == 0 {
			continue
		}
		m := make(map[string]bool, len(names))
		for _, n := range names {
			m[n] = true
		}
		set[server] = m
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// hides reports whether the filter hides the raw tool name for the given
// server. nil/empty set → never hidden (the fence). The match is on
// (server, rawName) — the exact (server → raw tool name) shape groups.yaml's
// tools_hidden authors. A filter entry naming a server not in the session's
// fan-out, or a tool the server never advertises, simply matches nothing — a
// harmless no-op (decision claim 5: a stale/bad filter never faults, only
// narrows). O(1) per call (vs the prior linear scan over the slice form).
func (s hiddenToolSet) hides(server, rawName string) bool {
	if len(s) == 0 {
		return false
	}
	return s[server][rawName]
}

// snapshotHidesTool reports whether snap's live per-tool visibility filter
// currently hides ref for scopeKey. It is used on tools/call revalidation to
// close stale group sessions whose RouteMap was built before a tools_hidden
// republish. Client scope keys have no ToolsHidden entry by invariant, so
// this remains a no-op for /clients/ sessions.
//
// This runs on the tools/call hot path (once per call), so it does a DIRECT
// scan of the one server's hidden-name slice rather than calling
// buildHiddenToolSet — that helper allocates a whole map-of-maps over EVERY
// hidden tool in the scope just to answer a single (server, rawName) lookup,
// which is wasted work per call. The per-server hidden list is tiny
// (operator-authored), so a linear scan is both faster and allocation-free.
func snapshotHidesTool(snap *ResolverSnapshot, scopeKey string, ref canonicalToolRef) bool {
	if snap == nil || snap.ToolsHidden == nil {
		return false
	}
	for _, hidden := range snap.ToolsHidden[scopeKey][ref.Server] {
		if hidden == ref.RawName {
			return true
		}
	}
	return false
}

// failuresOrEmpty returns failures if non-nil, otherwise an empty
// slice (so JSON marshal emits `[]` rather than `null`).
func failuresOrEmpty(f []DaemonFailure) []DaemonFailure {
	if f == nil {
		return []DaemonFailure{}
	}
	return f
}

// generateDaemonRequestID returns a hex-encoded request id wrapped
// in JSON-string form (e.g. `"hub-abc123"`).
func generateDaemonRequestID() (json.RawMessage, error) {
	tok, err := generateHexToken()
	if err != nil {
		return nil, err
	}
	// Truncate to keep daemon-side logs readable; 16 hex chars = 64
	// bits of entropy, plenty for in-process correlation.
	if len(tok) > 16 {
		tok = tok[:16]
	}
	return json.RawMessage(`"hub-` + tok + `"`), nil
}
