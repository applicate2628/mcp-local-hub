package lsp_routing

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
)

// DefaultSessionTTL is the idle-expiration window for LSP router session
// disambiguation state.
const DefaultSessionTTL = 24 * time.Hour

type sessionBinding struct {
	// A nil workspace map marks a provisional session for legacy first calls.
	workspaces map[string]api.WorkspaceEntry
	lastSeen   time.Time
	pending    int
	project    ProjectScope

	consumer       *projectConsumer
	registration   *projectRegistration // kept when an initialized project goes idle
	enrollment     *projectEnrollment
	operations     int
	notifications  int
	lastCompletion time.Time
	idleReleaseDue bool
}

type projectRegistration struct {
	id        string
	port      int
	automatic bool
}

type projectEnrollment struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type projectConsumer struct {
	registration projectRegistration
	target       AutomaticProjectTarget
	done         chan struct{}      // current acquisition or release phase
	cancel       context.CancelFunc // non-nil while the acquisition is pending
	waiters      int
	retained     bool // a live request accepted the result for the session
	release      func()
	err          error
}

// ProjectScope is the exact binding of an initialized project session.
type ProjectScope struct {
	Selector string
	Language string
	// LocatorDirectory records the original directory for a session on the
	// bare route. URL-bound sessions leave it empty.
	LocatorDirectory string
}

const projectSessionPrefix = "lsp-project-"

// IsProjectSessionID reserves project IDs even after expiry or deletion, so
// the sessionless legacy route cannot recreate one as a provisional session.
func IsProjectSessionID(sessionID string) bool {
	return strings.HasPrefix(sessionID, projectSessionPrefix)
}

// SessionRouter tracks which workspaces a client-side LSP router session has
// touched. Path-bearing tools/call requests add a workspace; pathless calls can
// route only when exactly one workspace has been touched.
type SessionRouter struct {
	mu            sync.Mutex
	sessions      map[string]*sessionBinding
	clock         func() time.Time
	projectClosed bool
}

func NewSessionRouter() *SessionRouter {
	return NewSessionRouterWithClock(time.Now)
}

func NewSessionRouterWithClock(clock func() time.Time) *SessionRouter {
	if clock == nil {
		clock = time.Now
	}
	return &SessionRouter{
		sessions: make(map[string]*sessionBinding),
		clock:    clock,
	}
}

// WorkspaceTouch identifies the session instance observed by a path-bearing
// call. The request must call Finish when it completes, even after a failure.
type WorkspaceTouch struct {
	router    *SessionRouter
	sessionID string
	binding   *sessionBinding
}

// BeginWorkspaceTouch captures the current binding without refreshing its
// activity. An unknown legacy ID can acquire a binding on the first successful
// forward. Concurrent first calls share a provisional binding until then.
func (s *SessionRouter) BeginWorkspaceTouch(sessionID string) *WorkspaceTouch {
	if s == nil || sessionID == "" || IsProjectSessionID(sessionID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.sessions[sessionID]
	if b == nil {
		b = &sessionBinding{lastSeen: s.clock()}
		s.sessions[sessionID] = b
	}
	b.pending++
	return &WorkspaceTouch{router: s, sessionID: sessionID, binding: b}
}

// Finish records a forwarded workspace only on the original session instance.
// A nil workspace releases the observation without recording a visit.
func (touch *WorkspaceTouch) Finish(ws *api.WorkspaceEntry) {
	if touch == nil {
		return
	}
	s := touch.router
	s.mu.Lock()
	defer s.mu.Unlock()
	b := touch.binding
	touch.binding = nil
	if b == nil || s.sessions[touch.sessionID] != b {
		return
	}

	b.pending--
	if ws != nil && ws.WorkspaceKey != "" {
		b.establish()
		b.workspaces[ws.WorkspaceKey] = *ws
		b.lastSeen = s.clock()
	}
	if b.pending == 0 && b.workspaces == nil {
		delete(s.sessions, touch.sessionID)
	}
}

// Candidates returns only workspaces from the session instance this call
// observed. A relative-path fallback must not read or refresh its replacement.
func (touch *WorkspaceTouch) Candidates() []api.WorkspaceEntry {
	if touch == nil {
		return nil
	}
	s := touch.router
	s.mu.Lock()
	defer s.mu.Unlock()
	if touch.binding != s.sessions[touch.sessionID] {
		return nil
	}
	return s.candidatesLocked(touch.binding)
}

// TouchWorkspace records an immediate observation. Requests that may wait on
// resolution or forwarding use BeginWorkspaceTouch before either operation.
func (s *SessionRouter) TouchWorkspace(sessionID string, ws *api.WorkspaceEntry) {
	if ws == nil || ws.WorkspaceKey == "" {
		return
	}
	s.BeginWorkspaceTouch(sessionID).Finish(ws)
}

// Candidates returns the workspaces touched by sessionID, sorted by workspace
// path then key for stable ambiguous-error rendering. Successful lookup
// refreshes the idle timestamp even when no workspace has been touched yet.
func (s *SessionRouter) Candidates(sessionID string) []api.WorkspaceEntry {
	if s == nil || sessionID == "" || IsProjectSessionID(sessionID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.candidatesLocked(s.sessions[sessionID])
}

func (s *SessionRouter) candidatesLocked(b *sessionBinding) []api.WorkspaceEntry {
	if b == nil || b.workspaces == nil {
		return nil
	}
	b.lastSeen = s.clock()
	out := make([]api.WorkspaceEntry, 0, len(b.workspaces))
	for _, ws := range b.workspaces {
		out = append(out, ws)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WorkspacePath != out[j].WorkspacePath {
			return out[i].WorkspacePath < out[j].WorkspacePath
		}
		return out[i].WorkspaceKey < out[j].WorkspaceKey
	})
	return out
}

// EnsureSession records an initialized session before it touches any
// workspace. This lets empty sessions expire even if a client never makes a
// file-scoped call.
func (s *SessionRouter) EnsureSession(sessionID string) {
	if s == nil || sessionID == "" || IsProjectSessionID(sessionID) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.sessions[sessionID]
	if b == nil {
		b = &sessionBinding{}
		s.sessions[sessionID] = b
	}
	b.establish()
	b.lastSeen = s.clock()
}

func (b *sessionBinding) establish() {
	if b.workspaces == nil {
		b.workspaces = make(map[string]api.WorkspaceEntry)
	}
}

func (s *SessionRouter) UnbindSession(sessionID string) {
	if s == nil || sessionID == "" || IsProjectSessionID(sessionID) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sessionID)
}

// OpenProjectSession records a new scoped initialize in the same idle-expiry
// store as legacy sessions. A collision cannot overwrite an existing owner.
func (s *SessionRouter) OpenProjectSession(id string, scope ProjectScope) string {
	if s == nil || id == "" || scope.Selector == "" || scope.Language == "" {
		return ""
	}
	id = projectSessionPrefix + id
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projectClosed || s.sessions[id] != nil {
		return ""
	}
	s.sessions[id] = &sessionBinding{project: scope, lastSeen: s.clock()}
	return id
}

// ProjectSession holds the exact session observed before potentially slow
// path/registry validation. It cannot refresh or delete a replacement.
type ProjectSession struct {
	router    *SessionRouter
	sessionID string
	binding   *sessionBinding
}

func (s *SessionRouter) FindProjectSession(sessionID string, scope ProjectScope) *ProjectSession {
	if s == nil || !IsProjectSessionID(sessionID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.sessions[sessionID]
	if b == nil || b.project != scope {
		return nil
	}
	return &ProjectSession{s, sessionID, b}
}

// FindLocatedProjectSession returns the observation and original scope of a
// directory-bound session for the requested language. Lookup neither creates
// state nor refreshes the session's lifetime.
func (s *SessionRouter) FindLocatedProjectSession(sessionID, language string) (*ProjectSession, ProjectScope) {
	if s == nil || language == "" || !IsProjectSessionID(sessionID) {
		return nil, ProjectScope{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.sessions[sessionID]
	if b == nil || b.project.LocatorDirectory == "" || b.project.Language != language {
		return nil, ProjectScope{}
	}
	return &ProjectSession{s, sessionID, b}, b.project
}

func (p *ProjectSession) Refresh() bool {
	s := p.router
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[p.sessionID] != p.binding {
		return false
	}
	p.binding.lastSeen = s.clock()
	return true
}

// BeginProjectOperation protects a consumer through acquisition, forwarding and
// operation release. Finish must run on every exit after any operation hold is
// released. Ordinary session refreshes do not affect this activity clock.
func (p *ProjectSession) BeginProjectOperation() (finish func(), ok bool) {
	s := p.router
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[p.sessionID] != p.binding {
		return nil, false
	}
	p.binding.operations++
	p.binding.idleReleaseDue = false
	return p.finishProjectActivity(&p.binding.operations, &p.binding.lastCompletion), true
}

// BeginProjectNotification reserves an already held consumer through detached
// forwarding without changing the tool-call idle clock. A nil finish on a
// managed or closed session means skip forwarding. A live unpinned session
// retains its ordinary notification behavior.
func (p *ProjectSession) BeginProjectNotification(ws api.WorkspaceEntry) (finish func(), managed bool) {
	s := p.router
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[p.sessionID] != p.binding {
		return nil, true
	}
	pinned := p.binding.registration
	if pinned == nil {
		current := p.binding.consumer
		return nil, current != nil && current.registration.automatic
	}
	current := p.binding.consumer
	registration := projectRegistration{id: ws.LSPRegistrationID, port: ws.Port}
	if *pinned != registration || current == nil || !current.retained || current.release == nil || p.binding.idleReleaseDue {
		return nil, true
	}
	p.binding.notifications++
	return p.finishProjectActivity(&p.binding.notifications, nil), true
}

func (p *ProjectSession) finishProjectActivity(active *int, lastCompletion *time.Time) func() {
	s := p.router
	finished := false
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if finished || s.sessions[p.sessionID] != p.binding {
			return
		}
		finished = true
		(*active)--
		if lastCompletion != nil && *active == 0 {
			*lastCompletion = s.clock()
		}
	}
}

func (p *ProjectSession) Delete() bool {
	s := p.router
	s.mu.Lock()
	if s.sessions[p.sessionID] != p.binding {
		s.mu.Unlock()
		return false
	}
	release := s.removeSessionLocked(p.sessionID)
	s.mu.Unlock()
	if release != nil {
		release()
	}
	return true
}

var (
	ErrProjectSessionClosed       = errors.New("LSP project session closed")
	ErrProjectSessionRegistration = errors.New("LSP project session registration changed")
)

// BeginProjectEnrollment admits one first-use enrollment for this exact
// located session. The caller rechecks enrollment eligibility outside the
// router lock and must finish after the attempt has settled, even if canceled.
// Session removal cancels the returned context and wakes competing callers.
func (p *ProjectSession) BeginProjectEnrollment(ctx context.Context) (context.Context, func(), error) {
	s := p.router
	b := p.binding
	for {
		s.mu.Lock()
		if s.sessions[p.sessionID] != b {
			s.mu.Unlock()
			return nil, nil, ErrProjectSessionClosed
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, nil, err
		}
		if b.project.LocatorDirectory == "" || b.registration != nil || b.consumer != nil {
			s.mu.Unlock()
			return nil, nil, ErrProjectSessionRegistration
		}
		if current := b.enrollment; current != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-current.done:
				continue
			}
		}
		work, cancel := context.WithCancel(ctx)
		enrollment := &projectEnrollment{cancel: cancel, done: make(chan struct{})}
		b.enrollment = enrollment
		s.mu.Unlock()
		return work, func() {
			s.mu.Lock()
			b.finishProjectEnrollmentLocked(enrollment)
			s.mu.Unlock()
		}, nil
	}
}

func (b *sessionBinding) finishProjectEnrollmentLocked(enrollment *projectEnrollment) {
	if b.enrollment == enrollment {
		b.enrollment = nil
		enrollment.cancel()
		close(enrollment.done)
	}
}

// AcquireConsumer publishes one hold for this session and registration.
// Concurrent callers share a single acquisition while at least one is waiting.
// The callback owns its I/O timeouts, and its context is canceled when the
// last waiter departs or the session closes. Failed and legacy (nil release)
// acquisitions leave no hold for a subsequent request to reuse.
func (p *ProjectSession) AcquireConsumer(ctx context.Context, ws api.WorkspaceEntry, acquire func(context.Context) (func(), error)) (bool, error) {
	registration := projectRegistration{id: ws.LSPRegistrationID, port: ws.Port}
	_, managed, err := p.acquireProjectConsumer(ctx, registration, func(ctx context.Context, _ string) (AutomaticProjectTarget, func(), error) {
		release, err := acquire(ctx)
		return AutomaticProjectTarget{}, release, err
	})
	return managed, err
}

type projectConsumerOpener func(context.Context, string) (AutomaticProjectTarget, func(), error)

func (p *ProjectSession) acquireProjectConsumer(ctx context.Context, requested projectRegistration, open projectConsumerOpener) (AutomaticProjectTarget, bool, error) {
	s := p.router
	for {
		if err := ctx.Err(); err != nil {
			return AutomaticProjectTarget{}, false, err
		}
		s.mu.Lock()
		if s.sessions[p.sessionID] != p.binding {
			s.mu.Unlock()
			return AutomaticProjectTarget{}, false, ErrProjectSessionClosed
		}
		registration := requested
		if registration.automatic && (p.binding.project.LocatorDirectory == "" || p.binding.enrollment != nil) {
			s.mu.Unlock()
			return AutomaticProjectTarget{}, false, ErrProjectSessionRegistration
		}
		if pinned := p.binding.registration; pinned != nil {
			if registration.automatic {
				registration.id = pinned.id
			}
			if *pinned != registration {
				s.mu.Unlock()
				return AutomaticProjectTarget{}, false, ErrProjectSessionRegistration
			}
		}
		current := p.binding.consumer
		if current != nil && current.registration.automatic != registration.automatic {
			s.mu.Unlock()
			return AutomaticProjectTarget{}, false, ErrProjectSessionRegistration
		}
		if current != nil && current.waiters == 0 && current.release == nil {
			// An abandoned acquisition or a consumer release is settling.
			done := current.done
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return AutomaticProjectTarget{}, false, ctx.Err()
			case <-done:
				continue
			}
		}
		var sharedCtx context.Context
		if current == nil {
			var cancel context.CancelFunc
			sharedCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
			current = &projectConsumer{registration: registration, done: make(chan struct{}), cancel: cancel}
			p.binding.consumer = current
		} else if current.registration != registration {
			s.mu.Unlock()
			return AutomaticProjectTarget{}, false, ErrProjectSessionRegistration
		}
		current.waiters++
		done := current.done
		s.mu.Unlock()
		if sharedCtx != nil {
			go p.acquireConsumer(sharedCtx, current, registration.id, open)
		}
		return p.waitForConsumer(ctx, current, done)
	}
}

func (p *ProjectSession) acquireConsumer(ctx context.Context, current *projectConsumer, expectedID string, open projectConsumerOpener) {
	s := p.router
	target, release, err := open(ctx, expectedID)
	s.mu.Lock()
	if s.sessions[p.sessionID] != p.binding {
		err = ErrProjectSessionClosed
	} else if err == nil {
		err = ctx.Err()
		if err == nil && release == nil && p.binding.registration != nil {
			// An initialized demand session cannot fall back to a direct
			// proxy if its launch mode has changed while it was idle.
			err = ErrProjectSessionRegistration
		}
	}
	if err == nil {
		current.target = target
		current.release = release
	} else if release != nil {
		s.mu.Unlock()
		release()
		s.mu.Lock()
	}
	current.cancel()
	current.cancel = nil
	if current.release == nil && p.binding.consumer == current {
		p.binding.consumer = nil
	}
	current.err = err
	close(current.done)
	s.mu.Unlock()
}

func (p *ProjectSession) waitForConsumer(ctx context.Context, current *projectConsumer, done <-chan struct{}) (AutomaticProjectTarget, bool, error) {
	select {
	case <-ctx.Done():
	case <-done:
	}
	s := p.router
	s.mu.Lock()
	current.waiters--
	err := ctx.Err()
	if err == nil {
		if s.sessions[p.sessionID] != p.binding {
			err = ErrProjectSessionClosed
		} else {
			err = current.err
		}
	}
	managed := err == nil && current.release != nil
	var target AutomaticProjectTarget
	if managed {
		target = current.target
	}
	if managed && !current.retained {
		current.retained = true
		if current.registration.automatic {
			current.registration.id = target.RegistrationID
		}
		if p.binding.registration == nil {
			registration := current.registration
			p.binding.registration = &registration
		}
		if p.binding.operations == 0 {
			p.binding.lastCompletion = s.clock()
		}
	}
	var release func()
	if !current.retained && current.waiters == 0 && p.binding.consumer == current {
		if current.cancel != nil {
			current.cancel()
		} else if current.release != nil {
			release = s.claimConsumerReleaseLocked(p.binding, current)
		}
	}
	s.mu.Unlock()
	if release != nil {
		release()
	}
	return target, managed, err
}

// claimConsumerReleaseLocked transfers the callback without removing the slot.
// Reacquisition waits for settlement, and DELETE cannot claim the callback again.
func (s *SessionRouter) claimConsumerReleaseLocked(b *sessionBinding, current *projectConsumer) func() {
	release := current.release
	current.release = nil
	current.done = make(chan struct{})
	return func() {
		release()
		s.mu.Lock()
		if b.consumer == current {
			b.consumer = nil
		}
		close(current.done)
		s.mu.Unlock()
	}
}

func (b *sessionBinding) idleProjectConsumerLocked(cutoff time.Time) *projectConsumer {
	current := b.consumer
	if current == nil || !current.retained || current.release == nil || current.waiters != 0 ||
		b.operations != 0 || b.lastCompletion.After(cutoff) {
		return nil
	}
	return current
}

// ReleaseIdleProjectConsumers releases demand holds when the tool-call idle
// interval has elapsed. It fences new notifications while earlier forwards
// settle. The session and its registration pin remain available for later calls.
func (s *SessionRouter) ReleaseIdleProjectConsumers(now time.Time, idle time.Duration) int {
	if s == nil || idle < 0 {
		return 0
	}
	cutoff := now.Add(-idle)
	type candidate struct {
		sessionID  string
		binding    *sessionBinding
		consumer   *projectConsumer
		completion time.Time
	}
	var candidates []candidate
	s.mu.Lock()
	for id, b := range s.sessions {
		current := b.idleProjectConsumerLocked(cutoff)
		if current == nil {
			continue
		}
		b.idleReleaseDue = true
		if b.notifications == 0 {
			candidates = append(candidates, candidate{id, b, current, b.lastCompletion})
		}
	}
	s.mu.Unlock()

	released := 0
	for _, candidate := range candidates {
		// Claim just before running the callback. Unrelated sessions can
		// operate or DELETE while this sweep settles a different hold.
		s.mu.Lock()
		b := s.sessions[candidate.sessionID]
		if b != candidate.binding || !b.idleReleaseDue || b.notifications != 0 ||
			!b.lastCompletion.Equal(candidate.completion) || b.idleProjectConsumerLocked(cutoff) != candidate.consumer {
			s.mu.Unlock()
			continue
		}
		release := s.claimConsumerReleaseLocked(b, candidate.consumer)
		s.mu.Unlock()
		release()
		released++
	}
	return released
}

func (s *SessionRouter) removeSessionLocked(id string) func() {
	b := s.sessions[id]
	delete(s.sessions, id)
	if b == nil {
		return nil
	}
	if b.enrollment != nil {
		b.finishProjectEnrollmentLocked(b.enrollment)
	}
	if b.consumer != nil {
		current := b.consumer
		if current.registration.automatic && b.notifications != 0 {
			// The last detached notification owns release after removal.
			return nil
		}
		b.consumer = nil
		if current.cancel != nil {
			current.cancel()
		}
		return current.release
	}
	return nil
}

// CloseProjectSessions prevents new project sessions and settles existing
// consumer holds. Each in-flight call owns its operation hold separately.
func (s *SessionRouter) CloseProjectSessions() {
	s.mu.Lock()
	s.projectClosed = true
	var releases []func()
	for id, b := range s.sessions {
		if b.project.Selector != "" {
			if release := s.removeSessionLocked(id); release != nil {
				releases = append(releases, release)
			}
		}
	}
	s.mu.Unlock()
	for _, release := range releases {
		release()
	}
}

func (s *SessionRouter) Cleanup(now time.Time) int {
	return s.CleanupWithTTL(now, DefaultSessionTTL)
}

func (s *SessionRouter) CleanupWithTTL(now time.Time, ttl time.Duration) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	cutoff := now.Add(-ttl)
	n := 0
	var releases []func()
	for id, b := range s.sessions {
		if b == nil || !b.lastSeen.After(cutoff) {
			if release := s.removeSessionLocked(id); release != nil {
				releases = append(releases, release)
			}
			n++
		}
	}
	s.mu.Unlock()
	for _, release := range releases {
		release()
	}
	return n
}

func (s *SessionRouter) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.sessions {
		if b.workspaces != nil || b.project.Selector != "" {
			n++
		}
	}
	return n
}
