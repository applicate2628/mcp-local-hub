// internal/mcproute/serena_router_handshake.go
//
// Upstream MCP session handshake + the router-owned client→daemon
// session map for the /serena/mcp router (ROUTER-COMPLETION phase,
// design docs/superpowers/specs/2026-05-29-serena-migrate-redesign-descriptor-proxy.md).
//
// Why this exists (P1): the router synthesizes `initialize` for the
// CLIENT and mints a client-facing Mcp-Session-Id (serena_router_lifecycle.go),
// but it never told the workspace daemon about that session. A serena /
// native-http daemon creates a SEPARATE session per upstream initialize
// and returns its own Mcp-Session-Id; non-initialize POSTs require THAT
// id (internal/daemon/http_host.go forwards every native-http initialize
// so the upstream can mint a fresh session). Passing the router-minted
// client id straight upstream means the daemon has never seen that
// session and rejects the first real tool call.
//
// Fix: when a client session first binds to a workspace W (the first
// path-bearing tools/call, or a tools/list fetch), the router performs
// the real MCP handshake WITH W's daemon — POST initialize → capture the
// daemon's Mcp-Session-Id D → POST notifications/initialized with D — and
// records client-session → (workspace W, daemon-session D). Subsequent
// tool calls for that client session forward upstream with D, NOT the
// router-minted client id.
package mcproute

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
)

// errRouterSessionTerminated is returned by resolveDaemonSession when the
// client's router session was DELETEd or swept DURING the slow upstream
// handshake (Finding 4 — the store/bind-vs-DELETE TOCTOU class). It is a
// SENTINEL distinct from a transport/handshake failure: the handshake itself
// succeeded (a daemon session was minted), but the session it would have been
// bound to no longer exists, so the binding must NOT be stored. The handler
// distinguishes this from a 502/504 transport error via errors.Is and emits the
// router's "session terminated" -32600 (consistent with the round-10 post-gate
// touch abort, serena_router.go), having already best-effort-released the
// orphaned daemon session upstream (invariant D).
var errRouterSessionTerminated = errors.New("router session terminated during handshake")

// errDaemonSessionStoreFull is returned before an upstream handshake when a
// brand-new client supplied session id would exceed the router-owned daemon
// session cap. Returning before the handshake is important: it bounds both the
// local bindings map and the upstream daemon sessions that would otherwise be
// minted for arbitrary legacy Mcp-Session-Id values.
var errDaemonSessionStoreFull = errors.New("daemon session store full")

// errDaemonSessionHandshakeInFlight is returned when a concurrent FIRST request
// for the SAME fresh Mcp-Session-Id is already mid-handshake (an in-flight
// placeholder exists). The second caller rejects instead of minting a duplicate
// upstream daemon session — the cap is otherwise bypassable by reusing one id
// (bot PR #251 r2 P1). The client retries; the retry hits the completed binding.
var errDaemonSessionHandshakeInFlight = errors.New("daemon session handshake already in progress")

// daemonSessionTTL bounds how long an idle client→daemon session
// mapping survives before it is swept. It mirrors
// serena_routing.DefaultSessionTTL (24h) so the router-owned daemon
// session map and the sticky-routing SessionRouter age on the same
// idle clock. A successful reuse refreshes lastSeen, so an active
// session never expires.
const daemonSessionTTL = 24 * time.Hour

// handshakeInitializeProtocolVersion is the protocolVersion the router
// offers on its synthesized upstream handshake when the client did NOT
// supply one (an older client that omits the MCP-Protocol-Version
// header on its tool-call / tools/list). It uses the router's default
// (latest published) revision; serena daemons accept it and echo a
// supported version back.
//
// When the client DID negotiate a version (P1 finding 1), the router
// threads THAT version into the handshake instead so the daemon
// session's initialized version equals the version the client's
// subsequent tool-calls advertise on their MCP-Protocol-Version header.
// A strict daemon binds the header to the session's initialized version
// (see internal/api/hub_mcp_handler.go gate 7), so a fixed handshake
// version would make the first tool-call fail as a protocol-version
// mismatch whenever the client negotiated a different supported
// revision (e.g. 2025-06-18).
const handshakeInitializeProtocolVersion = defaultProtocolVersion

// effectiveHandshakeProtocolVersion picks the protocolVersion to send on
// the upstream handshake: the client's negotiated version when present,
// else the router default. clientProtocolVersion is the value the client
// put on the incoming request's MCP-Protocol-Version header (empty for an
// older client that omits it).
func effectiveHandshakeProtocolVersion(clientProtocolVersion string) string {
	if clientProtocolVersion != "" {
		return clientProtocolVersion
	}
	return handshakeInitializeProtocolVersion
}

// daemonSessionBinding records the upstream daemon session a client
// session is multiplexed onto: the workspace it bound to and the
// daemon-issued Mcp-Session-Id to send upstream. lastSeen drives idle
// expiry.
//
// Finding #8 (daemon-negotiated version): daemonProtocolVersion is the
// protocolVersion the DAEMON returned in its initialize result — which can
// DIFFER from the version the router requested (a daemon may negotiate down
// to a revision it supports). A strict daemon binds its session to the
// version IT negotiated, so every subsequent forward to this daemon session
// (tool-call POST, notifications/cancelled, the teardown DELETE) MUST carry
// the daemon-negotiated version on MCP-Protocol-Version, NOT the
// router-requested one — otherwise the daemon rejects the first forward as a
// version mismatch. Empty only when the daemon omitted protocolVersion from
// its result (then the requested version is the fallback).
type daemonSessionBinding struct {
	generation            uint64
	workspaceKey          string // == api.WorkspaceEntry.WorkspaceKey
	daemonSessionID       string
	daemonProtocolVersion string
	lastSeen              time.Time
	// reservations counts the in-flight reserveSlot holders that have NOT yet
	// stored a completed handshake on this entry. Two concurrent first requests
	// for the SAME fresh Mcp-Session-Id both reserveSlot the one placeholder:
	// the first creates it (reservations=1), the second increments it
	// (reservations=2). releaseReservation decrements; it removes the entry ONLY
	// when reservations<=0 AND daemonSessionID=="" (still a placeholder, no
	// completed handshake). Without this refcount, the first caller's
	// failed-handshake release would drop the shared placeholder while the second
	// caller's handshake is still in flight, letting another fresh session consume
	// that slot and making the second caller's store spuriously 429 after it
	// already minted an upstream session (Codex PR #251 finding 1). A completed
	// store sets daemonSessionID (leaving reservations as-is); a later release
	// then decrements but never removes (daemonSessionID != "").
	reservations int
}

// daemonSessionStore maps a client-facing Mcp-Session-Id to the real
// upstream daemon session it is multiplexed onto. It is router-owned
// state (NOT the sticky-routing sessionRouter, which lives in
// internal/api/serena_routing and maps client-session → workspace
// only): the daemon session id is a NEW concern introduced by the
// router's synthesize-initialize-at-the-router architecture, and it
// must be reachable from the forward path regardless of which
// sessionRouter implementation (in-memory or serena_routing) is wired.
// Keeping it here also avoids changing the cross-package sessionRouter
// interface.
//
// Concurrency: the map is shared across concurrent requests; every
// access holds mu.
type daemonSessionStore struct {
	generation uint64 // Incremented under mu on every new daemon binding, even if the daemon reuses an ID.
	mu         sync.Mutex
	bindings   map[string]*daemonSessionBinding
	clock      func() time.Time // injectable; nil -> time.Now
	lru        *list.List
	lruIndex   map[string]*list.Element
}

func (st *daemonSessionStore) ensureInitLocked() {
	if st.bindings == nil {
		st.bindings = make(map[string]*daemonSessionBinding)
	}
	if st.lru == nil {
		st.lru = list.New()
	}
	if st.lruIndex == nil {
		st.lruIndex = make(map[string]*list.Element)
	}
}

func (st *daemonSessionStore) removeLocked(clientSessionID string) {
	delete(st.bindings, clientSessionID)
	if el, ok := st.lruIndex[clientSessionID]; ok {
		if st.lru != nil {
			st.lru.Remove(el)
		}
		delete(st.lruIndex, clientSessionID)
	}
}

func (st *daemonSessionStore) promoteLocked(clientSessionID string) {
	st.ensureInitLocked()
	if el, ok := st.lruIndex[clientSessionID]; ok {
		st.lru.MoveToFront(el)
		return
	}
	st.lruIndex[clientSessionID] = st.lru.PushFront(clientSessionID)
}

// reclaimExpiredLocked drops COMPLETED bindings that are idle past
// daemonSessionTTL (the daemon has almost certainly expired its side already),
// freeing cap slots BEFORE store / reserveSlot apply the len>=cap check. Caller
// MUST hold mu. It is the at-cap counterpart to lookup's expire-on-read: the
// production sweep (SweepSerenaSessions) runs only periodically, so without this
// a long-running router sitting at maxRouterSessions with idle-expired entries
// would 429 valid new sessions until the next sweep tick (Codex PR #251 finding
// 2). It MUST NOT drop in-flight placeholders (daemonSessionID == "" with a live
// reservation) — those are active handshakes, not idle sessions. Only entries
// with a stored daemon session id AND past the idle TTL are reclaimed. A full
// map scan is acceptable at this scale (cap 4096).
func (st *daemonSessionStore) reclaimExpiredLocked() {
	if len(st.bindings) == 0 {
		return
	}
	now := st.now()
	var expired []string
	for id, b := range st.bindings {
		if b == nil {
			expired = append(expired, id)
			continue
		}
		// Only reclaim a COMPLETED, idle-expired binding with NO active reservation.
		// A placeholder (daemonSessionID == "") is an in-flight handshake; a
		// COMPLETED binding with reservations>0 is a workspace-switch re-handshake in
		// flight (bot PR #251 r2 P2). Reclaiming EITHER would let a fresh session evict
		// a slot whose handshake has not yet stored, so the original request's store
		// finds no reserved entry and 429s after minting+deleting an upstream session.
		if b.daemonSessionID != "" && b.reservations == 0 && now.Sub(b.lastSeen) > daemonSessionTTL {
			expired = append(expired, id)
		}
	}
	for _, id := range expired {
		st.removeLocked(id)
	}
}

func (st *daemonSessionStore) now() time.Time {
	if st.clock != nil {
		return st.clock()
	}
	return time.Now()
}

// lookup returns the daemon session id bound to clientSessionID for the
// given workspace, refreshing lastSeen on a hit. It returns ("", false)
// when there is no binding OR the binding is for a DIFFERENT workspace
// (the client session was re-routed to another workspace by a later
// path-arg, so the cached daemon session is stale and must be
// re-established).
//
// lookup is expire-on-read (P2 finding 3): a binding idle longer than
// daemonSessionTTL is treated as a miss AND deleted, so the caller
// re-handshakes and stores a fresh daemon session. This is self-
// contained — it does NOT depend on an external cleanup ticker being
// wired (the production sweep ticker only covers the cross-package
// serena_routing.SessionRouter, not this router-owned store). Without
// expire-on-read a long-idle binding would keep refreshing lastSeen on
// every reuse and forward a daemon session id the upstream daemon has
// already expired on its own idle clock, leaving the client stuck on
// upstream "unknown session" errors with no re-handshake. An expired
// binding is deleted regardless of the workspace it was bound to
// (it is stale either way); the `cleanup` method remains for symmetry
// and an optional periodic sweep.
// Finding #8: lookup also returns the daemon-negotiated protocolVersion
// stored on the binding, so a cache hit forwards under the SAME version the
// session was established with (not the per-request header).
func (st *daemonSessionStore) lookup(clientSessionID string, wsKey string) (daemonSessionID string, daemonProtocolVersion string, ok bool) {
	return st.lookupForAttempt(clientSessionID, wsKey, nil)
}

func (st *daemonSessionStore) lookupForAttempt(clientSessionID, wsKey string, attempt *backendLossAttempt) (daemonSessionID, daemonProtocolVersion string, ok bool) {
	if clientSessionID == "" {
		return "", "", false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	b, present := st.bindings[clientSessionID]
	if !present || b == nil {
		return "", "", false
	}
	// Expire-on-read: a binding past its idle TTL is stale (the daemon likely
	// expired its side already). Drop it so the caller re-handshakes — UNLESS a
	// reservation is active (reservations > 0): a concurrent workspace-switch
	// handshake owns this slot. Removing it here (e.g. a
	// concurrent request for the OLD workspace racing the switch) would free the
	// reserved capacity for another fresh id AND delete the serialization state, so
	// the switch's store() would 429 after it already minted an upstream session.
	// Treat as a miss WITHOUT removing; the reservation owner's store/release
	// manages the lifecycle (matching reclaimExpiredLocked + cleanup, which also
	// skip reservations > 0).
	if st.now().Sub(b.lastSeen) > daemonSessionTTL {
		if b.reservations > 0 {
			return "", "", false
		}
		st.removeLocked(clientSessionID)
		return "", "", false
	}
	if b.workspaceKey != wsKey || b.daemonSessionID == "" {
		return "", "", false
	}
	b.lastSeen = st.now()
	st.promoteLocked(clientSessionID)
	// Observe the exact binding returned to the caller under the same lock.
	if attempt != nil {
		attempt.daemonGeneration = b.generation
	}
	return b.daemonSessionID, b.daemonProtocolVersion, true
}

// store records (clientSessionID -> workspace, daemonSessionID),
// replacing any prior binding for the same client session. A nil/empty
// argument is ignored so the map never holds a half-binding.
//
// Round-9 (Finding 4 — revert the eager displaced-session teardown):
// store now simply OVERWRITES the binding. It used to return the displaced
// old binding (workspaceKey, daemonSessionID, daemonProtocolVersion) so the
// caller could best-effort upstream-DELETE a workspace-switch's orphaned old
// daemon session. The reviewer's round-9 guidance is to "leave it to the
// daemon/session TTL instead of deleting it synchronously on workspace
// switch": the router does not track per-daemon in-flight requests, so a
// client with a long-running tool call in workspace A that then starts a
// path-bearing call in workspace B would displace A and immediately DELETE
// A's daemon session while A's request may still be streaming — an upstream
// unknown/terminated-session failure. The eager teardown (rounds 7+8) traded
// a bounded-by-TTL leak for an in-flight race; reverting to TTL-based reclaim
// is race-safe. The LOCAL binding is overwritten here immediately (no local
// leak); the orphaned UPSTREAM daemon session is reclaimed by the daemon's
// own idle expiry, and the local store's idle entries by SweepSerenaSessions.
func (st *daemonSessionStore) store(clientSessionID string, wsKey string, daemonSessionID string, daemonProtocolVersion string) bool {
	return st.storeForAttempt(clientSessionID, wsKey, daemonSessionID, daemonProtocolVersion, nil)
}

func (st *daemonSessionStore) storeForAttempt(clientSessionID, wsKey, daemonSessionID, daemonProtocolVersion string, attempt *backendLossAttempt) bool {
	if clientSessionID == "" || daemonSessionID == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureInitLocked()
	prior, existed := st.bindings[clientSessionID]
	// A fresh id that would breach the cap first
	// reclaims COMPLETED idle-expired bindings, so a long-running router at cap
	// with idle-expired entries does not 429 a valid new session until the next
	// periodic sweep. Reclaim is gated on cap pressure (not run on every store) so
	// it neither perturbs the explicit SweepSerenaSessions accounting nor scans
	// the map on the common below-cap path. In-flight placeholders (reservations,
	// daemonSessionID == "") are never reclaimed.
	if !existed && len(st.bindings) >= maxRouterSessions {
		st.reclaimExpiredLocked()
		if len(st.bindings) >= maxRouterSessions {
			return false
		}
	}
	// Preserve the in-flight reservation refcount when
	// overwriting an existing placeholder. In the resolveDaemonSession flow a
	// reserveSlot always precedes this store, so the placeholder already holds the
	// caller's reservation; a concurrent second caller for the same id may still be
	// mid-handshake holding another. Resetting reservations to 0 here would let that
	// caller's later releaseReservation under-count. A fresh entry (direct store with
	// no prior reserveSlot — the test/legacy direct path) starts at 0.
	reservations := 0
	if existed && prior != nil {
		reservations = prior.reservations
	}
	st.generation++
	if attempt != nil {
		attempt.daemonGeneration = st.generation
	}
	st.bindings[clientSessionID] = &daemonSessionBinding{
		generation:            st.generation,
		workspaceKey:          wsKey,
		daemonSessionID:       daemonSessionID,
		daemonProtocolVersion: daemonProtocolVersion,
		lastSeen:              st.now(),
		reservations:          reservations,
	}
	st.promoteLocked(clientSessionID)
	return true
}

// reserveSlot reserves capacity for a brand-new daemon-session binding before
// the router performs the upstream initialize handshake. This pre-handshake
// reservation is what makes the cap effective against arbitrary legacy
// Mcp-Session-Id churn: if the store is full, the router rejects before the
// daemon mints another upstream session. Existing client ids do not consume a
// new slot (workspace switches overwrite in place), and an empty id is the
// existing one-shot/sessionless path.
func (st *daemonSessionStore) reserveSlot(clientSessionID string) (proceed bool, inFlight bool) {
	if clientSessionID == "" {
		return true, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureInitLocked()
	if b, ok := st.bindings[clientSessionID]; ok && b != nil {
		// An in-flight handshake for this id is already running — reject the duplicate
		// so it does not mint a SECOND upstream daemon session for the one local slot,
		// which is how a single reused id bypasses the cap. Two cases count as
		// in-flight:
		//   - a PLACEHOLDER (daemonSessionID == "") — a concurrent FIRST handshake for
		//     this fresh id (bot PR #251 r2 P1); OR
		//   - a COMPLETED binding with an active reservation (reservations > 0) — a
		//     workspace-switch re-handshake for this id is ALREADY running (bot PR #251
		//     r3 P1): concurrent same-id/different-wsKey requests all miss lookup and
		//     would otherwise each mint an upstream session, overwriting locally and
		//     orphaning all but the last. Serialize them — the second waits/retries.
		// The caller rejects with errDaemonSessionHandshakeInFlight; the client's retry
		// hits the now-COMPLETED, unreserved binding via lookup (or this reserve path).
		if b.daemonSessionID == "" || b.reservations > 0 {
			return false, true
		}
		// A COMPLETED binding at rest (reservations == 0 — a workspace switch whose
		// lookup missed on wsKey): the FIRST switch proceeds. Reserve it so a concurrent
		// switch is suppressed above and the binding survives reclaim/sweep until this
		// handshake stores; the matching releaseReservation decrements it back to 0.
		b.reservations++
		st.promoteLocked(clientSessionID)
		return true, false
	}
	// A fresh id at cap first reclaims COMPLETED idle-expired bindings before
	// returning the store-full rejection (Finding 2, round 1), so an
	// idle-expired-but-uncollected store does not 429 a valid new session before
	// the periodic sweep runs. Reclaim is gated on cap pressure so it does not scan
	// the map on the common below-cap path. In-flight placeholders + reserved
	// bindings are retained (see reclaimExpiredLocked).
	if len(st.bindings) >= maxRouterSessions {
		st.reclaimExpiredLocked()
		if len(st.bindings) >= maxRouterSessions {
			return false, false
		}
	}
	st.bindings[clientSessionID] = &daemonSessionBinding{lastSeen: st.now(), reservations: 1}
	st.promoteLocked(clientSessionID)
	return true, false
}

func (st *daemonSessionStore) releaseReservation(clientSessionID string) {
	if clientSessionID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	b, ok := st.bindings[clientSessionID]
	if !ok || b == nil {
		return
	}
	// Finding 1 (Codex PR #251): decrement the refcount; only drop the entry when
	// no in-flight reserveSlot holder remains AND it is still a placeholder (no
	// completed handshake stored). A completed store sets daemonSessionID, so this
	// decrements its refcount but never removes the live binding.
	if b.reservations > 0 {
		b.reservations--
	}
	if b.reservations <= 0 && b.daemonSessionID == "" {
		st.removeLocked(clientSessionID)
	}
}

// invalidateBindingLocked removes a completed binding immediately unless an
// in-flight handshake owns its reservation. A reserved entry keeps its map/LRU
// slot solely to serialize that handshake; its old workspace/session payload is
// cleared so it cannot be used after an idle stop or terminal unbind. The
// reservation owner's existing store/release path either replaces the payload
// or removes this placeholder.
func (st *daemonSessionStore) invalidateBindingLocked(clientSessionID string, b *daemonSessionBinding) {
	if b == nil || b.reservations <= 0 {
		st.removeLocked(clientSessionID)
		return
	}
	b.workspaceKey = ""
	b.daemonSessionID = ""
	b.daemonProtocolVersion = ""
	b.lastSeen = st.now()
}

// unbind drops the mapping for clientSessionID (no-op if absent). A reserved
// binding becomes a payload-free reservation placeholder until its handshake
// settles.
func (st *daemonSessionStore) unbind(clientSessionID string) {
	if clientSessionID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.invalidateBindingLocked(clientSessionID, st.bindings[clientSessionID])
}

// unbindIfMatch drops a completed daemon-session binding only when it is still
// the exact binding a just-completed upstream request used. A stale upstream
// response can race a workspace-switch handshake: in that case the entry may
// now name a different workspace or daemon session, or be a reserved
// placeholder. Those newer lifecycle states must survive the old response.
//
// The caller supplies every identity present in the cached binding: the
// client-session map key, workspace key, daemon session id, and daemon's
// negotiated protocol version. A reservation also prevents removal even if
// those fields still match, because a re-handshake owns that entry until it
// either stores its replacement or releases the reservation.
func (st *daemonSessionStore) unbindIfMatch(clientSessionID, wsKey, daemonSessionID, daemonProtocolVersion string) bool {
	if clientSessionID == "" || daemonSessionID == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	b, ok := st.bindings[clientSessionID]
	if !ok || b == nil || b.reservations > 0 || b.workspaceKey != wsKey ||
		b.daemonSessionID != daemonSessionID || b.daemonProtocolVersion != daemonProtocolVersion {
		return false
	}
	st.removeLocked(clientSessionID)
	return true
}

// unbindWorkspace drops only daemon-session bindings for wsKey. It is used when
// the idle sweeper intentionally stops a workspace daemon: the router session
// and sticky workspace binding survive for transparent wake, but the upstream
// daemon session id belongs to the old process generation and must be
// re-handshaken on the next request.
func (st *daemonSessionStore) unbindWorkspace(wsKey string) int {
	if wsKey == "" {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	for id, b := range st.bindings {
		if b == nil || b.workspaceKey != wsKey {
			continue
		}
		st.invalidateBindingLocked(id, b)
		n++
	}
	return n
}

// bindingFor returns the (workspaceKey, daemonSessionID, daemonProtocolVersion)
// bound to clientSessionID, or ok=false when there is none. Unlike lookup it
// does NOT refresh lastSeen, expire-on-read, or filter by workspace — it is
// the read a client-origin DELETE / cancel uses to find the upstream daemon
// session to tear down or forward to (Finding 3 / Finding H). An idle-expired
// binding is still returned so the DELETE fans out best-effort to the daemon
// that may still hold the session; the caller unbinds it afterwards regardless.
//
// Finding #8: the persisted daemon-negotiated protocolVersion is returned so
// the teardown DELETE / cancel forward carries the version the daemon session
// was established under (not the per-request header).
func (st *daemonSessionStore) bindingFor(clientSessionID string) (wsKey string, daemonSessionID string, daemonProtocolVersion string, ok bool) {
	if clientSessionID == "" {
		return "", "", "", false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	b, present := st.bindings[clientSessionID]
	if !present || b == nil || b.daemonSessionID == "" {
		return "", "", "", false
	}
	return b.workspaceKey, b.daemonSessionID, b.daemonProtocolVersion, true
}

// cleanup drops bindings idle longer than ttl before now and returns
// the count dropped. Bounded growth is already tied to live client
// sessions; cleanup exists for symmetry with the sticky-routing
// SessionRouter and for an optional periodic sweep.
func (st *daemonSessionStore) cleanup(now time.Time, ttl time.Duration) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	cutoff := now.Add(-ttl)
	n := 0
	for id, b := range st.bindings {
		if b == nil {
			st.removeLocked(id)
			n++
			continue
		}
		// bot PR #251 r3 P2: never sweep an IN-FLIGHT handshake. A placeholder
		// (daemonSessionID == "") or a binding with an active reservation
		// (reservations > 0 — e.g. a workspace-switch re-handshake on a near-expired
		// completed binding whose lastSeen was not refreshed on the wsKey miss) is NOT
		// idle; sweeping it would free the slot for another fresh session and 429 the
		// in-flight handshake's store, defeating the reservation protection. Mirror
		// reclaimExpiredLocked's guard.
		if b.daemonSessionID == "" || b.reservations > 0 {
			continue
		}
		if !b.lastSeen.After(cutoff) {
			st.removeLocked(id)
			n++
		}
	}
	return n
}

// establishDaemonSession performs the upstream MCP handshake with the
// workspace daemon at upstreamURL and returns the daemon-issued
// Mcp-Session-Id. Two steps per the MCP Streamable HTTP lifecycle:
//
//  1. POST initialize. The daemon (internal/daemon/http_host.go) forwards
//     it upstream and returns a fresh Mcp-Session-Id response header. We
//     require HTTP 200 + a JSON-RPC result (not an error) AND a non-empty
//     session-id header; a daemon that issues no id is treated as one
//     that does not require session affinity and yields ("", nil) — the
//     caller then forwards subsequent calls with no upstream session id
//     (back-compat with a sessionless daemon).
//  2. POST notifications/initialized with the captured session id, so the
//     daemon's upstream session reaches the operational state. The daemon
//     answers 2xx (202). A non-2xx is a handshake FAILURE (Finding 2): it
//     means the daemon did not advance the session, so the mapping must
//     NOT be cached (a later tools/list / tools/call would fail opaquely
//     against a half-initialized session). Both a transport error and a
//     non-2xx status fail the handshake so a dead OR rejecting daemon
//     fails loud rather than minting a phantom mapping.
//
// A 1 MiB read cap bounds the initialize response.
//
// clientProtocolVersion (P1 finding 1) is the version the client
// negotiated in the router-synthesized initialize, surfaced on the
// incoming request's MCP-Protocol-Version header. It is sent as the
// upstream initialize's params.protocolVersion AND on the
// notifications/initialized header so the daemon session's initialized
// version matches the version the client's later tool-calls advertise.
// Empty (older client) falls back to handshakeInitializeProtocolVersion.
//
// Finding #8: it ALSO returns the protocolVersion the DAEMON negotiated in
// its initialize result. The daemon may negotiate a DIFFERENT revision than
// the router requested; a strict daemon then binds its session to ITS
// version, so notifications/initialized AND every later forward to this
// daemon session must carry the daemon-negotiated version. When the daemon
// omits result.protocolVersion the requested version is the fallback (so the
// returned version is never empty for a session-bearing daemon).
func establishDaemonSession(ctx context.Context, httpClient *http.Client, upstreamURL string, clientProtocolVersion string, upstreamTimeout time.Duration) (daemonSessionID string, daemonProtocolVersion string, err error) {
	// Finding 3 (round-10): bound the handshake reads by the upstream timeout.
	// The handshake is part of the tool-call / tools/list the client is
	// AWAITING, so it stays attached to the request context (a client
	// disconnect cancels it) and uses the full upstreamTimeout — NOT the short
	// cleanup budget. Without this, a daemon that returns SSE headers on
	// initialize but never emits a complete response event makes
	// postHandshakeInitialize's readSSEJSONRPCResponse block forever (the
	// client's http.Client has Timeout==0; ResponseHeaderTimeout covers only
	// headers). The derived deadline makes the transport abort the body read so
	// postHandshakeInitialize returns an error and the caller fails loud.
	hsCtx, cancel := upstreamReadContext(ctx, upstreamTimeout)
	defer cancel()
	requestedVersion := effectiveHandshakeProtocolVersion(clientProtocolVersion)
	initBody := buildHandshakeInitializeBody(requestedVersion)
	daemonSessionID, negotiated, err := postHandshakeInitialize(hsCtx, httpClient, upstreamURL, initBody)
	if err != nil {
		return "", "", err
	}
	if daemonSessionID == "" {
		// Daemon did not issue a session id: it does not require session
		// affinity. Skip notifications/initialized (there is no session to
		// advance) and signal "no upstream session" to the caller.
		return "", "", nil
	}
	// Finding #8: the daemon session is bound to the version the DAEMON
	// negotiated; fall back to the requested version only when the daemon
	// omitted the field. notifications/initialized + later forwards use it.
	daemonProtocolVersion = negotiated
	if daemonProtocolVersion == "" {
		daemonProtocolVersion = requestedVersion
	}
	if err := postHandshakeInitialized(hsCtx, httpClient, upstreamURL, daemonSessionID, daemonProtocolVersion); err != nil {
		// Finding #3 (initialized-fail leak): initialize ALREADY succeeded and
		// the daemon minted daemonSessionID, but notifications/initialized then
		// errored / timed out / returned non-2xx (the Round-3 fail-handshake
		// path). Returning here WITHOUT releasing that session leaks one
		// upstream daemon session per failed initialized notification (tool-call
		// + tools/list handshakes both hit this) until the daemon's idle expiry.
		// Best-effort upstream-DELETE the just-created session BEFORE returning
		// the (still-loud) handshake error. Invariant D: the teardown uses a
		// DETACHED + short-bounded context (cleanupContext), NOT the handshake
		// ctx — that ctx is the inbound request context, which a disconnecting
		// client may have already cancelled, which would then drop the very
		// cleanup this finding adds. The handshake still fails loud (the wrapped
		// error is returned); it just no longer leaks the partial session.
		// Finding 2: pass the configured upstreamTimeout so the cleanup honors a
		// short injected timeout instead of the fixed 5s default.
		bestEffortDeleteDaemonSession(httpClient, upstreamURL, daemonSessionID, daemonProtocolVersion, upstreamTimeout)
		return "", "", fmt.Errorf("notifications/initialized: %w", err)
	}
	return daemonSessionID, daemonProtocolVersion, nil
}

// bestEffortDeleteDaemonSession issues a fire-and-forget DELETE to a daemon's
// /mcp carrying daemonSessionID + protocolVersion, so the daemon releases an
// upstream session the router established but cannot keep (Finding #3: the
// initialize succeeded and minted the session, but notifications/initialized
// then failed). It is the establishDaemonSession-local counterpart to the
// Server.forwardSerenaDeleteUpstream teardown — establishDaemonSession is a
// free function with no *Server / no ws / no auditFn, so this issues the DELETE
// directly. Invariant D: the request context is DETACHED (cleanupContext is
// context.Background()-derived, so an already-cancelled inbound request does
// not abort the cleanup) and SHORT-bounded. The result is fully discarded — the
// handshake error the caller returns is the loud signal; a teardown transport
// failure / non-2xx is itself best-effort and not separately surfaced here (the
// session would then age out on the daemon's own idle clock). An empty
// daemonSessionID is a no-op.
//
// Finding 2: the cleanup honors the caller's configured upstreamTimeout.
// establishDaemonSession knows the configured UpstreamTimeout (it participates
// in the handshake) and threads it here; cleanupContext caps the budget at
// min(serenaCleanupTimeout, upstreamTimeout>0). The pre-fix call passed 0 (a
// fixed serenaCleanupTimeout=5s), so a hung cleanup DELETE could add up to 5s
// even when a SHORTER UpstreamTimeout was configured (tests/deployments) — on
// top of the handshake failure the client already waited for. Passing the
// configured timeout makes this teardown use the same short cap as the other
// router-side teardown paths (#4 tools/list, #6 path-only, the DELETE forward).
// A non-positive upstreamTimeout keeps the serenaCleanupTimeout default.
func bestEffortDeleteDaemonSession(httpClient *http.Client, upstreamURL, daemonSessionID, protocolVersion string, upstreamTimeout time.Duration) {
	if daemonSessionID == "" {
		return
	}
	ctx, cancel := cleanupContext(upstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, upstreamURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", daemonSessionID)
	if protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	resp, doErr := httpClient.Do(req)
	if doErr != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
}

// buildHandshakeInitializeBody returns the JSON-RPC initialize envelope
// the router sends to a workspace daemon to mint an upstream session.
// id is a fixed sentinel (the response id is not threaded anywhere);
// clientInfo identifies the router as the originator. protocolVersion is
// the negotiated version the caller resolved via
// effectiveHandshakeProtocolVersion (the client's version, or the router
// default for an older client) — P1 finding 1.
func buildHandshakeInitializeBody(protocolVersion string) []byte {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "mcphub-router-handshake",
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "mcphub-serena-router",
				"version": serenaServerInfoVersion,
			},
		},
	})
	return body
}

// postHandshakeInitialize POSTs the initialize body to the daemon and
// returns the daemon's Mcp-Session-Id response header PLUS the
// protocolVersion the daemon negotiated in its initialize result (Finding
// #8). It requires HTTP 200 + a JSON-RPC result (rejecting a JSON-RPC error
// or a non-200 transport status); the session-id header may legitimately be
// empty (sessionless daemon), so an empty header is NOT an error. The
// returned daemon protocolVersion is empty when the daemon omits the field
// (the caller then falls back to the requested version).
func postHandshakeInitialize(ctx context.Context, httpClient *http.Client, upstreamURL string, body []byte) (sessionID string, daemonProtocolVersion string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("upstream initialize -> status %d", resp.StatusCode)
	}
	// Finding 4: read the response INCREMENTALLY. A Streamable-HTTP daemon
	// that answers initialize with text/event-stream may keep the stream
	// open after emitting the response event; io.ReadAll(resp.Body) would
	// then block until the client timeout (60s) on every first handshake.
	// readUpstreamJSONRPCResponse returns at the first JSON-RPC response
	// event for SSE, or does a bounded read for application/json. (Mirrors
	// internal/api/hub_mcp_aggregator.go's doDaemonPost SSE branch.)
	payload, rerr := readUpstreamJSONRPCResponse(resp.Header.Get("Content-Type"), resp.Body)
	if rerr != nil {
		return "", "", fmt.Errorf("read upstream initialize: %w", rerr)
	}
	var rpc struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if uerr := json.Unmarshal(payload, &rpc); uerr != nil {
		return "", "", fmt.Errorf("upstream initialize non-JSON-RPC body: %w", uerr)
	}
	if len(rpc.Error) > 0 {
		return "", "", fmt.Errorf("upstream initialize returned JSON-RPC error: %s", string(rpc.Error))
	}
	if len(rpc.Result) == 0 {
		return "", "", fmt.Errorf("upstream initialize returned no result")
	}
	// Finding #8: pull result.protocolVersion so the caller can bind this
	// daemon session to the version the DAEMON actually negotiated (it may
	// differ from the version the router requested). A missing/malformed
	// field yields "" — the caller falls back to the requested version.
	var resultFields struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(rpc.Result, &resultFields)
	return resp.Header.Get("Mcp-Session-Id"), resultFields.ProtocolVersion, nil
}

// postHandshakeInitialized POSTs notifications/initialized to the daemon
// carrying the daemon session id, advancing the upstream session to the
// operational state. The daemon answers 2xx (202); a non-2xx is a
// handshake FAILURE (Finding 2) — it means the daemon did not advance the
// session, so caching it would make subsequent tools/list / tools/call
// fail opaquely. Both a transport error and a non-2xx status are surfaced
// so a dead OR rejecting daemon fails the handshake loud.
//
// protocolVersion is set on the MCP-Protocol-Version header (P1 finding
// 1): notifications/initialized is a POST that follows initialize, so a
// strict daemon binding the header to the session's initialized version
// requires it. It is the same version sent on the initialize params.
func postHandshakeInitialized(ctx context.Context, httpClient *http.Client, upstreamURL, daemonSessionID, protocolVersion string) error {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", daemonSessionID)
	if protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	// Finding 2: a non-2xx on notifications/initialized means the daemon
	// did NOT advance the session to operational (a bad session/protocol
	// header is the usual cause). Caching that half-initialized session
	// would make the NEXT tools/list / tools/call fail opaquely with an
	// upstream "unknown/!operational session" rejection. Fail the
	// handshake instead — establishDaemonSession wraps this, so
	// resolveDaemonSession does NOT store the binding and the caller
	// surfaces the diagnosable 502/504 handshake-failure path. (Mirrors
	// the hub treating a post-initialize notification failure as an init
	// failure — internal/api/hub_mcp_handler.go.)
	//
	// P2 (Codex PR #249) — do NOT block-drain a 2xx notification body.
	// notifications/initialized is a NOTIFICATION: it has no response
	// payload to read, and the status code is the SOLE part of the
	// contract this function reads (the error message below uses only
	// resp.StatusCode, never the body). The status check therefore runs
	// FIRST, before any body handling. On a 2xx the body is simply CLOSED
	// by the deferred Close with no io.Copy: a daemon that answers 2xx with
	// an open/never-EOF text/event-stream body would otherwise make
	// io.Copy(io.Discard, ...) block until the handshake context's
	// upstreamTimeout fires, so the handshake "succeeds" only after the
	// full upstream delay. The hub's notification path returns right after
	// the 2xx headers for exactly this reason
	// (internal/api/hub_mcp_handler.go). The defer above frees the
	// connection on every path (the body is small/empty for a notification
	// even on the non-2xx branch, where the status alone drives the error).
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("notifications/initialized -> status %d", resp.StatusCode)
	}
	return nil
}

// resolveDaemonSession returns the upstream daemon session id to forward
// for clientSessionID against workspace ws, performing the MCP handshake
// once if no live mapping exists. The returned id may be empty when the
// daemon does not require session affinity (a sessionless daemon); the
// caller then forwards with no upstream Mcp-Session-Id.
//
// clientProtocolVersion (P1 finding 1) is threaded into the handshake so
// the daemon session's initialized version matches the version the
// client's subsequent tool-calls advertise; the caller passes the
// incoming request's MCP-Protocol-Version header (empty for an older
// client). It is used ONLY when a handshake actually runs — a cache hit
// reuses the session established under the version negotiated on the
// first call.
//
// The handshake is performed lazily, OUTSIDE the store lock, so a slow
// daemon does not serialize unrelated client sessions. Two concurrent
// first calls for the same client session may each handshake; the last
// store() wins and both calls forward a valid daemon session — serena
// daemons mint independent sessions per initialize, and an orphaned
// extra session ages out on the daemon's own idle sweep. This is the
// same "re-bind drops the previous binding without ceremony" tradeoff
// the sticky-routing SessionRouter already documents.
//
// Round-9 (Finding 4): the workspace-switch displaced-session teardown is
// REMOVED. rounds 7+8 invoked a teardownDisplaced callback here to
// best-effort upstream-DELETE the old workspace's daemon session when a
// client session rebound to a new workspace. The reviewer found that still
// races — the router does not track per-daemon in-flight requests, so a
// long-running tool call in the OLD workspace can still be streaming when
// the switch DELETEs its daemon session. Per the reviewer's accepted
// resolution, we revert to TTL-based reclaim: store() simply overwrites the
// LOCAL binding (no local leak), and the orphaned UPSTREAM daemon session
// ages out on the daemon's own idle clock (the local store's idle entries via
// SweepSerenaSessions). The DELETE-driven teardown (handleSerenaDelete) and
// the partial-handshake cleanup (establishDaemonSession's
// bestEffortDeleteDaemonSession on a notifications/initialized failure) are
// NOT racy and are kept — only the switch-time teardown is gone.
//
// Finding #8: it returns the daemon-negotiated protocolVersion alongside the
// session id (from a fresh handshake, or persisted on a cache hit) so the
// caller forwards subsequent requests to this daemon session under the
// version the daemon bound the session to.
//
// Finding 4 (store-vs-DELETE TOCTOU class): sessionLive, when non-nil, is
// re-evaluated AFTER the slow handshake establishes a daemon session but BEFORE
// the binding is stored. A client DELETE (or the idle sweeper) can terminate the
// router session WHILE this handshake is in flight; storing the binding then
// would RECREATE a daemon mapping for a now-dead client session, and the
// post-response sticky BindSession in the handler would re-bind it too — so a
// later pathless call with that terminated id would keep routing as a legacy
// sticky session, defeating the DELETE. When sessionLive reports the router
// session is no longer live, this best-effort upstream-DELETEs the just-minted
// daemon session (invariant D — detached + short-bounded, the configured
// cleanup budget) and returns errRouterSessionTerminated WITHOUT storing; the
// handler then aborts with -32600 before BindSession runs. A nil sessionLive
// (a genuinely sessionless / legacy path-only call that carries no router
// session) skips the recheck and keeps today's behavior. The recheck is
// atomic-enough — the peek runs immediately before the store under the same
// logical step; a sub-microsecond window between the peek and the store remains
// (a concurrent DELETE landing in that gap), bounded and accepted rather than
// adding cross-store locking machinery (consistent with the round-11 #3
// decision).
func (st *daemonSessionStore) resolveDaemonSession(
	ctx context.Context,
	httpClient *http.Client,
	upstreamURL string,
	clientSessionID string,
	ws *api.WorkspaceEntry,
	clientProtocolVersion string,
	upstreamTimeout time.Duration,
	sessionLive func() bool, attempt *backendLossAttempt,
) (daemonSessionID string, daemonProtocolVersion string, cached bool, err error) {
	if ws == nil {
		return "", "", false, fmt.Errorf("resolveDaemonSession: nil workspace")
	}
	if clientSessionID != "" {
		if dsid, dpv, ok := st.lookupForAttempt(clientSessionID, ws.WorkspaceKey, attempt); ok {
			return dsid, dpv, true, nil
		}
		proceed, inFlight := st.reserveSlot(clientSessionID)
		if !proceed {
			if inFlight {
				// bot PR #251 r2 P1: a concurrent first handshake for this same fresh
				// id is already in flight — reject this duplicate so it does not mint a
				// second upstream session. The client retries; the retry hits the
				// completed binding via lookup.
				return "", "", false, errDaemonSessionHandshakeInFlight
			}
			return "", "", false, errDaemonSessionStoreFull
		}
		defer st.releaseReservation(clientSessionID)
	}
	// Finding 3 (round-10): thread the upstream timeout into the handshake so a
	// daemon that opens an SSE stream on initialize but never sends a complete
	// response event cannot hang this tool-call indefinitely.
	dsid, dpv, err := establishDaemonSession(ctx, httpClient, upstreamURL, clientProtocolVersion, upstreamTimeout)
	if err != nil {
		return "", "", false, err
	}
	// Finding 4: re-check the router session is STILL live before storing. The
	// handshake above is the slow upstream work; a DELETE/sweep can have
	// terminated the session meanwhile. If it is gone, release the daemon
	// session we just minted (so it does not leak — invariant D) and signal the
	// caller to abort instead of recreating a binding for a dead session. Only
	// when a daemon session was actually minted (dsid != "") is there anything to
	// release; a sessionless daemon has nothing to clean up.
	if clientSessionID != "" && sessionLive != nil && !sessionLive() {
		if dsid != "" {
			bestEffortDeleteDaemonSession(httpClient, upstreamURL, dsid, dpv, upstreamTimeout)
		}
		return "", "", false, errRouterSessionTerminated
	}
	// A path-only call has no client binding to replace. A successful
	// workspace switch leaves the displaced upstream session to age out.
	if clientSessionID != "" {
		if dsid == "" {
			// A sessionless switch supersedes the prior binding too. Clear
			// its payload under the reservation so a concurrent handshake
			// cannot claim the slot until the deferred release removes it.
			st.unbind(clientSessionID)
		} else if !st.storeForAttempt(clientSessionID, ws.WorkspaceKey, dsid, dpv, attempt) {
			bestEffortDeleteDaemonSession(httpClient, upstreamURL, dsid, dpv, upstreamTimeout)
			return "", "", false, errDaemonSessionStoreFull
		}
	}
	return dsid, dpv, false, nil
}
