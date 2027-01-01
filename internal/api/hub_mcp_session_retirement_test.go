package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/mcpcompat"
)

func TestHubSessionRetirementDeleteOnce(t *testing.T) {
	const sid = "backend-sid"
	daemon := newStubDaemon(t, sid)
	fixture := sessionWithParticipants(daemon)
	hub := newTestHandler(t)
	store := hub.sessions
	session, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	session.IntendedParticipants = fixture.IntendedParticipants

	started := make(chan struct{}, 2)
	release := make(chan struct{}, 1)
	daemon.onDelete = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Session-Id") != sid || r.Header.Get("MCP-Protocol-Version") != fixture.ProtocolVersion {
			t.Error("cleanup lost the backend session or protocol binding")
		}
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}
	t.Cleanup(func() { close(release) })
	if _, err := AggregateInitialize(context.Background(), session, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}

	newDelete := func() *http.Request {
		req := authedRequest(t, http.MethodDelete, "/clients/claude-code/mcp", nil)
		req.Header.Set("Mcp-Session-Id", session.ClientSessionID)
		req.Header.Set("MCP-Protocol-Version", session.ProtocolVersion)
		return req
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := newDelete().WithContext(ctx)
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, first)
		done <- rec.Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("DELETE did not reach the backend independently of the front disconnect")
	}
	second := httptest.NewRecorder()
	hub.ServeHTTP(second, newDelete())
	if second.Code != http.StatusNotFound {
		t.Fatalf("racing DELETE status = %d, want 404", second.Code)
	}
	if _, ok := store.Get(session.ClientSessionID); ok {
		t.Fatal("front remains usable while backend DELETE is in flight")
	}
	release <- struct{}{}
	select {
	case code := <-done:
		if code != http.StatusNoContent || daemon.deleteCount.Load() != 1 {
			t.Fatalf("first DELETE status = %d, backend attempts = %d", code, daemon.deleteCount.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first DELETE did not finish")
	}
}

func TestHubSessionRetirementReplyAndTarget(t *testing.T) {
	for _, status := range []int{204, 307, 404, 405, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			daemon := newStubDaemon(t, "backend-sid")
			fixture := sessionWithParticipants(daemon)
			ref := fixture.IntendedParticipants[0]
			daemon.onDelete = func(w http.ResponseWriter, r *http.Request) {
				if status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/another-session")
				}
				w.WriteHeader(status)
			}
			err := bestEffortDeleteDaemonSession(context.Background(), ref, "", fixture.ProtocolVersion)
			if err != nil || daemon.deleteCount.Load() != 0 {
				t.Fatalf("stateless cleanup attempted a DELETE or returned an error: %v", err)
			}
			err = bestEffortDeleteDaemonSession(context.Background(), ref, daemon.sessionID, fixture.ProtocolVersion)
			var rejected *mcpcompat.SessionDeleteReplyError
			if status == http.StatusNoContent {
				if err != nil {
					t.Fatalf("DELETE acknowledgment failed: %v", err)
				}
			} else if !errors.As(err, &rejected) || rejected.StatusCode != status {
				t.Fatalf("DELETE rejection = %v, want original HTTP %d", err, status)
			}
			if daemon.deleteCount.Load() != 1 {
				t.Fatalf("backend attempts = %d, want one", daemon.deleteCount.Load())
			}
		})
	}
}

func TestHubSessionRetirementLateInitializeGeneration(t *testing.T) {
	for _, entry := range []struct {
		name        string
		restart     bool
		shutdown    bool
		wantDeletes int32
	}{
		{name: "original", wantDeletes: 1},
		{name: "restarted", restart: true},
		{name: "shutdown-joins-pending", shutdown: true, wantDeletes: 1},
	} {
		t.Run(entry.name, func(t *testing.T) {
			daemon := newStubDaemon(t, "late-sid")
			fixture := sessionWithParticipants(daemon)
			ref := fixture.IntendedParticipants[0]
			store := NewHubSessionStore(SessionStoreOpts{})
			t.Cleanup(store.Close)
			session, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
			if err != nil {
				t.Fatal(err)
			}
			session.IntendedParticipants = fixture.IntendedParticipants
			daemon.onDelete = func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Mcp-Session-Id") != daemon.sessionID {
					t.Error("late initialize cleanup used the wrong SID")
				}
				w.WriteHeader(http.StatusNoContent)
			}

			entered := make(chan struct{})
			letReply := make(chan struct{}, 1)
			t.Cleanup(func() { close(letReply) })
			daemon.onInit = func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-letReply
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Mcp-Session-Id", daemon.sessionID)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`))
			}
			done := make(chan error, 1)
			go func() {
				_, err := AggregateInitialize(context.Background(), session, json.RawMessage("1"))
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("backend initialize did not begin")
			}
			if entry.shutdown {
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
				defer cancel()
				if err := store.CloseContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("shutdown while initialize is blocked = %v, want deadline", err)
				}
			} else if !store.Delete(session.ClientSessionID) {
				t.Fatal("expected to revoke initializing session")
			}
			if entry.restart && store.MarkPortStale(ref.Port) != 1 {
				t.Fatal("restart observation missed in-flight initialize after front revocation")
			}
			letReply <- struct{}{}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("initialize did not unwind after revocation")
			}
			if entry.shutdown {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := store.CloseContext(ctx); err != nil {
					t.Fatalf("shutdown did not receive late release: %v", err)
				}
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.RLock()
				pending := len(store.daemonWork)
				store.mu.RUnlock()
				if pending == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("late initialize did not settle retirement")
				}
				time.Sleep(time.Millisecond)
			}
			if daemon.deleteCount.Load() != entry.wantDeletes {
				t.Fatalf("backend DELETE attempts = %d, want %d", daemon.deleteCount.Load(), entry.wantDeletes)
			}
			if _, cached := session.cachedDaemonInitState(ref); cached {
				t.Fatal("late initialize restored a retired session")
			}
		})
	}
}

func TestHubSessionRetirementSharedBackendSID(t *testing.T) {
	for _, mode := range []string{"sequential", "concurrent", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			daemon := newStubDaemon(t, "shared-backend-sid")
			daemon.onDelete = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
			fixture := sessionWithParticipants(daemon)
			store := NewHubSessionStore(SessionStoreOpts{})
			t.Cleanup(store.Close)
			rows := make([]*hubSession, 2)
			for i := range rows {
				session, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
				if err != nil {
					t.Fatal(err)
				}
				session.IntendedParticipants = fixture.IntendedParticipants
				if _, err := AggregateInitialize(context.Background(), session, json.RawMessage("1")); err != nil {
					t.Fatal(err)
				}
				rows[i] = session
			}
			switch mode {
			case "sequential":
				if !store.Delete(rows[0].ClientSessionID) || daemon.deleteCount.Load() != 0 {
					t.Fatal("revoking one front attempted to release its neighbor's backend SID")
				}
				if !store.Delete(rows[1].ClientSessionID) {
					t.Fatal("failed to revoke the final front")
				}
			case "concurrent":
				var wg sync.WaitGroup
				for _, session := range rows {
					wg.Go(func() {
						if !store.Delete(session.ClientSessionID) {
							t.Error("failed to revoke a front")
						}
					})
				}
				wg.Wait()
			case "shutdown":
				if err := store.CloseContext(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if got := daemon.deleteCount.Load(); got != 1 {
				t.Fatalf("backend DELETE attempts = %d, want exactly one", got)
			}
		})
	}
}

func TestHubSessionRetirementEvictionKeepsInitializingFront(t *testing.T) {
	daemon := newStubDaemon(t, "evicted-backend-sid")
	fixture := sessionWithParticipants(daemon)
	store := NewHubSessionStore(SessionStoreOpts{MaxGlobal: 1})
	t.Cleanup(store.Close)
	deleteStarted := make(chan struct{})
	finishDelete := make(chan struct{}, 1)
	t.Cleanup(func() { close(finishDelete) })
	daemon.onDelete = func(w http.ResponseWriter, _ *http.Request) {
		close(deleteStarted)
		<-finishDelete
		w.WriteHeader(http.StatusNoContent)
	}
	first, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	first.IntendedParticipants = fixture.IntendedParticipants
	if _, err := AggregateInitialize(context.Background(), first, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	type created struct {
		session *hubSession
		err     error
	}
	admitted := make(chan created, 1)
	go func() {
		session, err := store.create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot(), true)
		admitted <- created{session, err}
	}()
	var second *hubSession
	select {
	case result := <-admitted:
		if result.err != nil {
			t.Fatal(result.err)
		}
		second = result.session
	case <-time.After(2 * time.Second):
		t.Fatal("new initialize waited for the evictee's backend DELETE")
	}
	select {
	case <-deleteStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("eviction did not start backend DELETE")
	}
	if _, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot()); !errors.Is(err, ErrSessionCapExceeded) {
		t.Fatalf("competing initialize = %v, want cap while current front initializes", err)
	}
	if _, ok := store.Get(second.ClientSessionID); !ok {
		t.Fatal("front was evicted before its initialize response")
	}
	finishDelete <- struct{}{}
}

func TestHubSessionRetirementExplicitDeleteStartsEveryParticipant(t *testing.T) {
	count := FanOutConcurrency + 1
	started := make(chan int, count)
	release := make(chan struct{})
	allowReplies := sync.OnceFunc(func() { close(release) })
	daemons := make([]*stubDaemon, count)
	for i := range daemons {
		daemon := newStubDaemon(t, "backend-sid")
		daemon.onDelete = func(w http.ResponseWriter, r *http.Request) {
			started <- i
			select {
			case <-release:
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			}
		}
		daemons[i] = daemon
	}
	fixture := sessionWithParticipants(daemons...)
	hub := newTestHandler(t)
	t.Cleanup(allowReplies)
	session, err := hub.sessions.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	session.IntendedParticipants = fixture.IntendedParticipants
	if _, err := AggregateInitialize(context.Background(), session, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	req := authedRequest(t, http.MethodDelete, "/clients/claude-code/mcp", nil)
	req.Header.Set("Mcp-Session-Id", session.ClientSessionID)
	req.Header.Set("MCP-Protocol-Version", session.ProtocolVersion)
	done := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		hub.ServeHTTP(response, req)
		done <- response.Code
	}()

	reached := make(map[int]bool, count)
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for len(reached) != count {
		select {
		case participant := <-started:
			if reached[participant] {
				t.Fatalf("participant %d received a second DELETE", participant)
			}
			reached[participant] = true
		case <-deadline.C:
			t.Fatalf("only %d of %d participants reached DELETE before any replied", len(reached), count)
		}
	}
	allowReplies()
	select {
	case status := <-done:
		if status != http.StatusNoContent {
			t.Fatalf("front DELETE status = %d, want 204", status)
		}
	case <-deadline.C:
		t.Fatal("front DELETE did not complete after the backend replies")
	}
}

func TestHubSessionRetirementKeepsVerifiedSIDDuringFanout(t *testing.T) {
	fast := newStubDaemon(t, "shared-pending-sid")
	slow := newStubDaemon(t, "slow-backend-sid")
	fixture := sessionWithParticipants(fast, slow)
	store := NewHubSessionStore(SessionStoreOpts{})
	t.Cleanup(store.Close)
	allowSlowReply := make(chan struct{}, 1)
	t.Cleanup(func() { close(allowSlowReply) })
	fastVerified := make(chan struct{})
	fast.onNotify = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if fast.notifyCount.Load() == 2 {
			close(fastVerified)
		}
		w.WriteHeader(http.StatusAccepted)
	}
	fast.onDelete = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	slow.onDelete = fast.onDelete
	slow.onInit = func(w http.ResponseWriter, r *http.Request) {
		<-allowSlowReply
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", slow.sessionID)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`))
	}
	previous, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	previous.IntendedParticipants = fixture.IntendedParticipants[:1]
	if _, err := AggregateInitialize(context.Background(), previous, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	pending.IntendedParticipants = fixture.IntendedParticipants
	done := make(chan error, 1)
	go func() {
		_, err := AggregateInitialize(context.Background(), pending, json.RawMessage("2"))
		done <- err
	}()
	select {
	case <-fastVerified:
	case <-time.After(2 * time.Second):
		t.Fatal("fast backend never confirmed the pending session's SID")
	}

	fastRef := fixture.IntendedParticipants[0]
	if _, cached := pending.cachedDaemonInitState(fastRef); cached {
		t.Fatal("fixture did not hold the pending session before aggregate publication")
	}
	if !store.Delete(previous.ClientSessionID) || fast.deleteCount.Load() != 0 {
		t.Fatal("revocation released a shared SID whose verified acquisition is pending publication")
	}
	allowSlowReply <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending initialize did not publish after the slow backend replied")
	}
	state, cached := pending.cachedDaemonInitState(fastRef)
	if !cached || state.SessionID != fast.sessionID {
		t.Fatal("verified SID did not transfer from acquisition to cache")
	}
	if !store.Delete(pending.ClientSessionID) || fast.deleteCount.Load() != 1 {
		t.Fatal("last owner did not release the backend SID exactly once")
	}
}

func TestHubSessionRetirementCacheHandoffHasOneOwner(t *testing.T) {
	daemon := newStubDaemon(t, "published-sid")
	daemon.onDelete = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	fixture := sessionWithParticipants(daemon)
	ref := fixture.IntendedParticipants[0]
	store := NewHubSessionStore(SessionStoreOpts{})
	t.Cleanup(store.Close)
	session, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, LoadResolverSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	target := hubDaemonRequest{ref: ref, session: session}
	acquisition, ok := target.beginAcquisition()
	if !ok {
		t.Fatal("failed to reserve acquisition")
	}
	t.Cleanup(acquisition.finish)
	sid, proto, err := initializeDaemonSession(context.Background(), target, session.ProtocolVersion, acquisition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.cacheReinitResult(target, sid, proto, session.ProtocolVersion, acquisition); err != nil {
		t.Fatal(err)
	}
	// The acquisition remains registered here, as it would be if the front
	// were revoked between cache publication and the producer's defer.
	if !store.Delete(session.ClientSessionID) || daemon.deleteCount.Load() != 1 {
		t.Fatal("the former acquisition claim masked the last cache owner's release")
	}
}

func TestHubSessionRetirementReusedSIDAfterRestart(t *testing.T) {
	const sid = "reused-after-restart"
	daemon := newStubDaemon(t, sid)
	daemon.onDelete = func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Mcp-Session-Id"); got != sid {
			t.Errorf("backend session ID = %q, want %q", got, sid)
		}
		w.WriteHeader(http.StatusNoContent)
	}
	fixture := sessionWithParticipants(daemon)
	ref := fixture.IntendedParticipants[0]
	snapshot := &ResolverSnapshot{Bindings: map[string][]canonicalDaemonRef{fixture.ScopeKey: {ref}}}
	prior := LoadResolverSnapshot()
	PublishResolverSnapshot(snapshot)
	t.Cleanup(func() { PublishResolverSnapshot(prior) })
	store := NewHubSessionStore(SessionStoreOpts{})
	t.Cleanup(store.Close)

	initialize := func() *hubSession {
		t.Helper()
		row, err := store.create(fixture.ScopeKey, fixture.ProtocolVersion, snapshot, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := AggregateInitialize(t.Context(), row, json.RawMessage(`1`)); err != nil {
			t.Fatal(err)
		}
		row.initializing.Store(false)
		if cached, ok := row.cachedDaemonInitState(ref); !ok || cached.SessionID != sid {
			t.Fatalf("initialize cache = %+v (present=%v), want %q", cached, ok, sid)
		}
		return row
	}

	beforeRestart := initialize()
	if got := store.MarkPortStale(ref.Port); got != 1 {
		t.Fatalf("restart observation marked %d sessions, want 1", got)
	}
	afterRestart := initialize()
	if beforeRestart.InitSuccessWitness[ref].generation == beforeRestart.daemonPortGeneration(ref.Port) {
		t.Fatal("pre-restart cache is still current")
	}
	if afterRestart.InitSuccessWitness[ref].generation != afterRestart.daemonPortGeneration(ref.Port) {
		t.Fatal("post-restart cache is stale")
	}

	if !store.Delete(afterRestart.ClientSessionID) {
		t.Fatal("new front was not revoked")
	}
	attemptsWhenFreshOwnerLeft := daemon.deleteCount.Load()
	if !store.Delete(beforeRestart.ClientSessionID) {
		t.Fatal("old front was not revoked")
	}
	if total := daemon.deleteCount.Load(); attemptsWhenFreshOwnerLeft != 1 || total != 1 {
		t.Fatalf("backend DELETE attempts after fresh owner revoked = %d, after stale owner revoked = %d, want exactly 1 at both checkpoints", attemptsWhenFreshOwnerLeft, total)
	}
}

func TestHubSessionRetirementDistinguishesResolverOwnership(t *testing.T) {
	for _, tc := range []struct {
		name         string
		currentScope string
		change       func(canonicalDaemonRef) canonicalDaemonRef
		wantDeletes  int32
	}{
		{name: "unrelated-scope", currentScope: "codex-cli", change: func(ref canonicalDaemonRef) canonicalDaemonRef {
			ref.Port++
			return ref
		}, wantDeletes: 1},
		{name: "original-scope-moved", currentScope: "claude-code", change: func(ref canonicalDaemonRef) canonicalDaemonRef {
			ref.Port++
			return ref
		}},
		{name: "original-port-reassigned", currentScope: "codex-cli", change: func(ref canonicalDaemonRef) canonicalDaemonRef {
			ref.Server = "replacement"
			return ref
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemon := newStubDaemon(t, "captured-backend-sid")
			daemon.onDelete = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
			fixture := sessionWithParticipants(daemon)
			ref := fixture.IntendedParticipants[0]
			original := &ResolverSnapshot{Bindings: map[string][]canonicalDaemonRef{fixture.ScopeKey: {ref}}}
			prior := LoadResolverSnapshot()
			PublishResolverSnapshot(original)
			t.Cleanup(func() { PublishResolverSnapshot(prior) })
			store := NewHubSessionStore(SessionStoreOpts{})
			t.Cleanup(store.Close)
			row, err := store.create(fixture.ScopeKey, fixture.ProtocolVersion, original, true)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := AggregateInitialize(t.Context(), row, json.RawMessage(`1`)); err != nil {
				t.Fatal(err)
			}
			row.initializing.Store(false)
			PublishResolverSnapshot(&ResolverSnapshot{Bindings: map[string][]canonicalDaemonRef{tc.currentScope: {tc.change(ref)}}})
			if !store.Delete(row.ClientSessionID) {
				t.Fatal("front was not revoked")
			}
			if got := daemon.deleteCount.Load(); got != tc.wantDeletes {
				t.Fatalf("backend DELETE attempts = %d, want %d", got, tc.wantDeletes)
			}
		})
	}
}

func TestHubSelfHealRetryCannotDispatchAfterRetirement(t *testing.T) {
	daemon := newStubDaemon(t, "replacement-sid")
	daemon.onDelete = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	fixture := sessionWithParticipants(daemon)
	backend := fixture.IntendedParticipants[0]
	tool := canonicalToolRef{Server: backend.Server, Daemon: backend.Daemon, Port: backend.Port, RawName: "read"}
	snapshot := &ResolverSnapshot{Bindings: map[string][]canonicalDaemonRef{fixture.ScopeKey: {backend}}}
	prior := LoadResolverSnapshot()
	PublishResolverSnapshot(snapshot)
	t.Cleanup(func() { PublishResolverSnapshot(prior) })
	store := NewHubSessionStore(SessionStoreOpts{})
	t.Cleanup(store.Close)
	row, err := store.Create(fixture.ScopeKey, fixture.ProtocolVersion, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	key, err := newRequestIDKey(json.RawMessage(`1`))
	if err != nil {
		t.Fatal(err)
	}
	if !row.InsertInFlight(key, inflightEntry{DaemonRef: backend, DaemonSessionID: "original-sid"}) {
		t.Fatal("could not install original in-flight row")
	}
	defer row.RemoveInFlight(key)

	// Hold the in-flight lock while reinitialization publishes its replacement
	// backend session. This pins retry admission until after explicit DELETE.
	row.inflightMu.Lock()
	allowRetry := sync.OnceFunc(row.inflightMu.Unlock)
	defer allowRetry()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	retried := make(chan bool, 1)
	go func() {
		_, ok := row.selfHealRetry(ctx, tool, key, json.RawMessage(`{"name":"read","arguments":{}}`))
		retried <- ok
	}()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if state, ok := row.cachedDaemonInitState(backend); ok && state.SessionID == daemon.sessionID {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("retry never published its replacement backend session")
		}
	}
	if !store.Delete(row.ClientSessionID) || daemon.deleteCount.Load() != 1 {
		t.Fatal("explicit DELETE did not retire the replacement backend session")
	}
	allowRetry()
	select {
	case ok := <-retried:
		if calls := daemon.callCount.Load(); ok || calls != 0 {
			t.Fatalf("retry result = %t, backend tools/call attempts after DELETE = %d, want false and 0", ok, calls)
		}
	case <-ctx.Done():
		t.Fatal("retry did not settle after retirement")
	}
	if row.InFlightCount() != 1 {
		t.Fatal("retry revoked the original caller's in-flight entry")
	}
}

func TestHubSessionRetirementRefusesDisplacedReinit(t *testing.T) {
	original := newStubDaemon(t, "original-sid")
	replacement := newStubDaemon(t, "replacement-sid")
	replacement.onDelete = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	next := newStubDaemon(t, "next-sid")
	fixture := sessionWithParticipants(original)
	ref := fixture.IntendedParticipants[0]
	bindingAt := func(port int) canonicalDaemonRef {
		return canonicalDaemonRef{Server: ref.Server, Daemon: ref.Daemon, Port: port}
	}
	snapshotAt := func(port int) *ResolverSnapshot {
		return &ResolverSnapshot{Bindings: map[string][]canonicalDaemonRef{fixture.ScopeKey: {bindingAt(port)}}}
	}
	prior := LoadResolverSnapshot()
	t.Cleanup(func() { PublishResolverSnapshot(prior) })
	originalSnapshot := snapshotAt(original.port)
	PublishResolverSnapshot(originalSnapshot)
	store := NewHubSessionStore(SessionStoreOpts{})
	t.Cleanup(store.Close)
	row, err := store.create(fixture.ScopeKey, fixture.ProtocolVersion, originalSnapshot, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AggregateInitialize(t.Context(), row, json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	row.initializing.Store(false)
	if initial, ok := row.cachedDaemonInitState(ref); !ok || initial.SessionID != original.sessionID {
		t.Fatalf("initial session = %+v (cached=%v), want %q", initial, ok, original.sessionID)
	}

	PublishResolverSnapshot(snapshotAt(replacement.port))
	tool := canonicalToolRef{Server: ref.Server, Daemon: ref.Daemon, Port: ref.Port, RawName: "read"}
	state, port, ok := row.reinitDaemonSession(t.Context(), tool)
	if !ok || port != replacement.port || state.SessionID != replacement.sessionID {
		t.Fatalf("reinit = %+v on %d (ok=%v), want %q on %d", state, port, ok, replacement.sessionID, replacement.port)
	}
	if _, ok := row.cachedDaemonInitState(bindingAt(replacement.port)); !ok {
		t.Fatal("cache did not retain the reinitialized session")
	}
	PublishResolverSnapshot(snapshotAt(next.port))
	if !store.Delete(row.ClientSessionID) {
		t.Fatal("front session was not revoked")
	}
	if old, moved, current := original.deleteCount.Load(), replacement.deleteCount.Load(), next.deleteCount.Load(); old != 0 || moved != 0 || current != 0 {
		t.Fatalf("DELETE attempts on original, displaced reinit, current ports = %d, %d, %d, want 0, 0, 0", old, moved, current)
	}
}
