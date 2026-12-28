package lsp_routing

import (
	"sort"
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
}

// SessionRouter tracks which workspaces a client-side LSP router session has
// touched. Path-bearing tools/call requests add a workspace; pathless calls can
// route only when exactly one workspace has been touched.
type SessionRouter struct {
	mu       sync.Mutex
	sessions map[string]*sessionBinding
	clock    func() time.Time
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
	if s == nil || sessionID == "" {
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
	if s == nil || sessionID == "" {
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
	if s == nil || sessionID == "" {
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
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sessionID)
}

func (s *SessionRouter) Cleanup(now time.Time) int {
	return s.CleanupWithTTL(now, DefaultSessionTTL)
}

func (s *SessionRouter) CleanupWithTTL(now time.Time, ttl time.Duration) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-ttl)
	n := 0
	for id, b := range s.sessions {
		if b == nil || !b.lastSeen.After(cutoff) {
			delete(s.sessions, id)
			n++
		}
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
		if b.workspaces != nil {
			n++
		}
	}
	return n
}
