package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/mcpcompat"
)

// Keep the existing five-second cleanup budget. An earlier shutdown deadline
// bounds CloseContext's wait; work already owned by the store can settle later.
const hubDaemonRetirementTimeout = 5 * time.Second

type hubDaemonWork struct {
	session *hubSession
	port    int
}

type retiredHubSession struct {
	daemons []hubDaemonRetirement
}

// The backend owns the SID namespace at this exact endpoint. Per-front
// restart counters are used at dispatch, never compared between front rows.
type hubBackendSession struct {
	ref canonicalDaemonRef
	sid string
}

type hubDaemonRetirement struct {
	target hubDaemonRequest
	sid    string
	proto  string
	store  *HubSessionStore
}

func (d hubDaemonRetirement) backend() hubBackendSession {
	return hubBackendSession{ref: d.target.ref, sid: d.sid}
}

func (t hubDaemonRequest) work() hubDaemonWork {
	return hubDaemonWork{session: t.session, port: t.ref.Port}
}

// An acquire starts before the first request and retains a confirmed SID
// through cache publication. If a release overlaps an as-yet unknown SID,
// that acquisition cannot safely claim the matching reply later.
type hubDaemonAcquisition struct {
	target    hubDaemonRequest
	sid       string
	conflicts map[string]struct{}
}

func (t hubDaemonRequest) beginAcquisition() (*hubDaemonAcquisition, bool) {
	if t.session == nil || t.session.store == nil {
		return nil, true
	}
	store := t.session.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed || t.session.deleteStarted.Load() {
		return nil, false
	}
	acquisition := &hubDaemonAcquisition{target: t}
	for key := range store.releasing {
		if key.ref == t.ref {
			acquisition.conflict(key.sid)
		}
	}
	store.acquisitions[t.ref] = append(store.acquisitions[t.ref], acquisition)
	store.daemonWork[t.work()]++
	return acquisition, true
}

func (a *hubDaemonAcquisition) conflict(sid string) {
	if a.conflicts == nil {
		a.conflicts = make(map[string]struct{})
	}
	a.conflicts[sid] = struct{}{}
}

func (a *hubDaemonAcquisition) claim(sid string, generation uint64) bool {
	if a == nil || sid == "" {
		return true
	}
	store := a.target.session.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if _, conflict := a.conflicts[sid]; conflict {
		return false
	}
	a.sid = sid
	a.target.witness.generation = generation
	return true
}

// Cache publication transfers the claim under the store lock. The
// acquisition stays registered until its producer has fully unwound.
func (a *hubDaemonAcquisition) publishLocked() {
	if a != nil {
		a.sid = ""
	}
}

func (a *hubDaemonAcquisition) finish() {
	if a == nil {
		return
	}
	store := a.target.session.store
	store.mu.Lock()
	ref := a.target.ref
	active := store.acquisitions[ref]
	for i, candidate := range active {
		if candidate == a {
			last := len(active) - 1
			active[i] = active[last]
			active[last] = nil
			active = active[:last]
			break
		}
	}
	if len(active) == 0 {
		delete(store.acquisitions, ref)
	} else {
		store.acquisitions[ref] = active
	}
	store.finishDaemonWorkLocked(a.target.work())
	store.mu.Unlock()
}

// Caller holds s.mu. Cache publication takes this lock before session.mu,
// so a live peer either owns the SID already or sees its release reservation.
func (s *HubSessionStore) reserveDaemonReleaseLocked(daemon hubDaemonRetirement) bool {
	// An observed restart can reuse the same SID on the same port. Only a
	// claim current for its own front can own the replacement session.
	if !daemon.target.currentGeneration() {
		return false
	}
	key := daemon.backend()
	if _, exists := s.releasing[key]; exists {
		return false
	}
	for _, peer := range s.sessions {
		peer.mu.Lock()
		shared := peer.InitSuccesses[key.ref] == key.sid &&
			peer.InitSuccessWitness[key.ref].generation == peer.daemonPortGeneration(key.ref.Port)
		peer.mu.Unlock()
		if shared {
			return false
		}
	}
	pending := s.acquisitions[key.ref]
	for _, acquisition := range pending {
		if acquisition.sid == key.sid && acquisition.target.currentGeneration() {
			return false
		}
	}
	for _, acquisition := range pending {
		acquisition.conflict(key.sid)
	}
	s.releasing[key] = struct{}{}
	s.daemonWork[daemon.target.work()]++
	return true
}

func (s *HubSessionStore) finishDaemonWorkLocked(work hubDaemonWork) {
	if s.daemonWork[work] == 1 {
		delete(s.daemonWork, work)
	} else {
		s.daemonWork[work]--
	}
	s.markDrainedLocked()
}

func (s *HubSessionStore) markDrainedLocked() {
	if s.retirementCaptured && len(s.daemonWork) == 0 && !s.drained {
		s.drained = true
		close(s.workDone)
	}
}

func (d hubDaemonRetirement) finish() {
	if d.store != nil {
		d.store.mu.Lock()
		delete(d.store.releasing, d.backend())
		d.store.finishDaemonWorkLocked(d.target.work())
		d.store.mu.Unlock()
	}
}

func releaseHubSessions(sessions []*retiredHubSession, explicit bool) {
	var daemons []hubDaemonRetirement
	for _, session := range sessions {
		daemons = append(daemons, session.daemons...)
	}
	if len(daemons) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), hubDaemonRetirementTimeout)
	defer cancel()
	workers := len(daemons)
	if !explicit {
		workers = min(FanOutConcurrency, workers)
	}
	done := make(chan struct{}, workers)
	var next atomic.Int64
	for range workers {
		go func() {
			var firstFailure *hubDaemonReleaseFailure
			failures, skipped := 0, 0
			for {
				i := next.Add(1) - 1
				if i >= int64(len(daemons)) {
					break
				}
				daemon := daemons[i]
				if ctx.Err() != nil {
					skipped++
				} else if err := deleteHubDaemonSession(ctx, daemon.target, daemon.sid, daemon.proto); err != nil {
					failures++
					if firstFailure == nil {
						firstFailure = summarizeHubDaemonReleaseFailure(daemon.target.ref.Port, err)
					}
				}
				daemon.finish()
			}
			done <- struct{}{}
			reportHubDaemonReleaseFailures(firstFailure, failures, skipped)
		}()
	}
	for range workers {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

// The producer transfers restart observation to a bounded cleanup task before
// letting go of the handshake's own observation.
func deleteUncachedDaemonSession(target hubDaemonRequest, sid, proto string, acquisition *hubDaemonAcquisition) {
	if sid == "" {
		return
	}
	daemon := hubDaemonRetirement{target: target, sid: sid, proto: proto}
	if target.session != nil {
		daemon.store = target.session.store
	}
	if store := daemon.store; store != nil {
		store.mu.Lock()
		// Give up the acquisition's claim before looking for other owners.
		// A claim refused due to an overlapping release is never retried.
		reserved := false
		if acquisition != nil && acquisition.sid == sid {
			acquisition.sid = ""
			reserved = store.reserveDaemonReleaseLocked(daemon)
		}
		store.mu.Unlock()
		if !reserved {
			return
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), hubDaemonRetirementTimeout)
		defer cancel()
		err := deleteHubDaemonSession(ctx, target, sid, proto)
		daemon.finish()
		if err != nil {
			reportHubDaemonReleaseFailures(summarizeHubDaemonReleaseFailure(target.ref.Port, err), 1, 0)
		}
	}()
}

// hubDaemonWitness qualifies a backend session ID using observations from its
// own handshake. scopeBound records exact selection by the front's resolver scope.
type hubDaemonWitness struct {
	generation uint64
	scopeBound bool
}

// The retirement route is the exact loopback endpoint that issued the SID.
// A restart or a currently published replacement invalidates that ownership.
type hubDaemonRequest struct {
	ref     canonicalDaemonRef
	session *hubSession
	witness hubDaemonWitness
}

func (t hubDaemonRequest) withCurrentGeneration() hubDaemonRequest {
	t.witness.generation = t.session.daemonPortGeneration(t.ref.Port)
	return t
}

func (t hubDaemonRequest) currentGeneration() bool {
	return t.session == nil || t.session.daemonPortGeneration(t.ref.Port) == t.witness.generation
}

func (t hubDaemonRequest) allowsRetirement() bool {
	if !t.currentGeneration() {
		return false
	}
	snapshot := LoadResolverSnapshot()
	if snapshot == nil {
		return true
	}
	for _, bindings := range snapshot.Bindings {
		for _, binding := range bindings {
			if binding.Port == t.ref.Port && binding != t.ref {
				return false
			}
		}
	}
	if t.witness.scopeBound {
		current, isBound := liveDaemonBinding(snapshot, t.session.ScopeKey, t.ref)
		if isBound && current != t.ref {
			return false
		}
	}
	return true
}

var errHubDaemonRetirementRefused = errors.New("hub daemon endpoint changed before session release")

type hubDaemonReleaseFailure struct {
	port, status int
	outcome      string
}

func summarizeHubDaemonReleaseFailure(port int, err error) *hubDaemonReleaseFailure {
	failure := &hubDaemonReleaseFailure{port: port}
	var reply *mcpcompat.SessionDeleteReplyError
	switch {
	case errors.As(err, &reply):
		failure.status = reply.StatusCode
		failure.outcome = "not-acknowledged"
	case errors.Is(err, errHubDaemonRetirementRefused):
		failure.outcome = "ownership-refused"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		failure.outcome = "deadline-or-cancellation"
	default:
		failure.outcome = "transport-error"
	}
	return failure
}

func reportHubDaemonReleaseFailures(first *hubDaemonReleaseFailure, failures, skipped int) {
	// Reporting runs after dispatch and releases its ownership first. Use the
	// process diagnostic sink to avoid waiting on the Hub log file's flock.
	if first != nil {
		log.Printf("Hub MCP session release incomplete: failed=%d skipped=%d first_port=%d first_outcome=%s first_status=%d", failures, skipped, first.port, first.outcome, first.status)
	} else if skipped != 0 {
		log.Printf("Hub MCP session release deadline: skipped=%d", skipped)
	}
}

func bestEffortDeleteDaemonSession(ctx context.Context, ref canonicalDaemonRef, sid, proto string) error {
	return deleteHubDaemonSession(ctx, hubDaemonRequest{ref: ref}, sid, proto)
}

func deleteHubDaemonSession(ctx context.Context, target hubDaemonRequest, sid, proto string) error {
	if sid == "" {
		return nil // a stateless backend issued no session to release
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	url := clients.HubLoopbackURL(target.ref.Port, "/mcp")
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Mcp-Session-Id", sid)
	if proto != "" {
		req.Header.Set("MCP-Protocol-Version", proto)
	}
	if !target.allowsRetirement() {
		return errHubDaemonRetirementRefused
	}
	client := &http.Client{Timeout: hubDaemonRetirementTimeout, CheckRedirect: mcpcompat.SessionDeleteNoRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	return mcpcompat.ConsumeSessionDeleteReply(resp)
}
