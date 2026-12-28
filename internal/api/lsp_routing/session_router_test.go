package lsp_routing

import (
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestWorkspaceTouch_ProvisionalLegacySession(t *testing.T) {
	s := NewSessionRouter()
	first := s.BeginWorkspaceTouch("legacy")
	second := s.BeginWorkspaceTouch("legacy")
	if s.Len() != 0 || s.Candidates("legacy") != nil {
		t.Fatal("pending legacy call exposed an unestablished session")
	}

	first.Finish(nil)
	second.Finish(&api.WorkspaceEntry{WorkspaceKey: "success"})
	if candidates := s.Candidates("legacy"); len(candidates) != 1 || candidates[0].WorkspaceKey != "success" {
		t.Fatalf("successful sibling did not establish its session after the first call failed: %+v", candidates)
	}
	s.UnbindSession("legacy")

	first = s.BeginWorkspaceTouch("failed")
	second = s.BeginWorkspaceTouch("failed")
	first.Finish(nil)
	if len(s.sessions) != 1 {
		t.Fatal("a failed call removed its sibling's pending session")
	}
	second.Finish(nil)
	if len(s.sessions) != 0 {
		t.Fatal("the last failed call retained a provisional session")
	}
}

func TestWorkspaceTouch_RejectsObservationFromReplacedSession(t *testing.T) {
	for _, expire := range []bool{false, true} {
		name := "DELETE"
		if expire {
			name = "idle expiry"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
			s := NewSessionRouterWithClock(func() time.Time { return now })
			const id = "reused"
			older := &api.WorkspaceEntry{WorkspaceKey: "old"}
			newer := &api.WorkspaceEntry{WorkspaceKey: "new"}

			s.TouchWorkspace(id, older)
			now = now.Add(DefaultSessionTTL)
			old := s.BeginWorkspaceTouch(id)
			if expire {
				if evicted := s.Cleanup(now); evicted != 1 {
					t.Fatalf("expired session at exact TTL retained by BeginWorkspaceTouch, evicted %d", evicted)
				}
			} else {
				s.UnbindSession(id)
			}
			s.BeginWorkspaceTouch(id).Finish(newer)
			replacementTime := now
			now = now.Add(time.Second)

			if candidates := old.Candidates(); len(candidates) != 0 {
				t.Fatalf("stale observation could read replacement workspaces: %+v", candidates)
			}
			old.Finish(older)
			if actual := s.sessions[id].lastSeen; !actual.Equal(replacementTime) {
				t.Fatalf("stale observation refreshed replacement activity to %s, want %s", actual, replacementTime)
			}
			if candidates := s.Candidates(id); len(candidates) != 1 || candidates[0].WorkspaceKey != "new" {
				t.Fatalf("stale observation changed replacement workspaces: %+v", candidates)
			}
		})
	}
}
