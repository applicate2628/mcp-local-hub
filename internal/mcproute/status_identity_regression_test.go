package mcproute

import (
	"context"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestIdleSweepSameWorkspaceProviderIdentity(t *testing.T) {
	now := time.Date(2026, 12, 1, 19, 0, 0, 0, time.UTC)
	ws := serenaWS("mixed-status", "/proj/mixed-status", 9204)
	lsp := api.DaemonStatus{Server: "mcp-language-server", Workspace: ws.WorkspacePath, TaskName: "lsp-mixed-status-go", State: "Running", PID: 2000, Port: 9206, UptimeSec: 600}
	fresh := api.DaemonStatus{Server: "serena", Workspace: ws.WorkspacePath, TaskName: ws.TaskName, State: "Running", PID: 1000, Port: ws.Port, UptimeSec: 20}
	old := fresh
	old.UptimeSec = 600
	for _, tc := range []struct {
		name string
		rows []api.DaemonStatus
		want int
	}{
		{"freshSerenaFirst", []api.DaemonStatus{fresh, lsp}, 0},
		{"freshLSPFirst", []api.DaemonStatus{lsp, fresh}, 0},
		{"absentSerena", []api.DaemonStatus{lsp}, 0},
		{"oldSerenaPositive", []api.DaemonStatus{lsp, old}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serenaSweeperServer(t, ws)
			s.startedAt = now.Add(-time.Hour)
			calls := withIdleSweeperSeams(t, time.Minute, true, func(context.Context) ([]api.DaemonStatus, error) { return tc.rows, nil })
			got := s.SweepIdleSerenaDaemons(context.Background(), now)
			if got != tc.want || len(*calls) != tc.want {
				t.Fatalf("stop-intent mock count=%d calls=%v want %d", got, *calls, tc.want)
			}
			if tc.want == 1 && (*calls)[0] != ws.TaskName {
				t.Fatalf("unexpected target %q", (*calls)[0])
			}
		})
	}
}

func TestSerenaSeedSameWorkspaceProviderIdentity(t *testing.T) {
	for _, lspFirst := range []bool{true, false} {
		name := "serenaFirst"
		if lspFirst {
			name = "lspFirst"
		}
		t.Run(name, func(t *testing.T) {
			withSerenaIdleReconcileGlobals(t)
			withTempSerenaStateRoot(t)
			ws := serenaWS("mixed-state", "/proj/mixed-state", 9301)
			s, sessions := newSerenaStoreSeedServer(t, ws)
			seedBoundSerenaSession(s, sessions, ws, "mixed-sid", "mixed-daemon")
			sr := api.DaemonStatus{Server: "serena", Workspace: ws.WorkspacePath, TaskName: ws.TaskName, State: "Running", PID: 3333, Port: ws.Port}
			lr := api.DaemonStatus{Server: "mcp-language-server", Workspace: ws.WorkspacePath, TaskName: "lsp-mixed-state", State: "Running", PID: 4444, Port: 9302}
			serenaBackendStatusFn = func(context.Context) ([]api.DaemonStatus, error) {
				if lspFirst {
					return []api.DaemonStatus{lr, sr}, nil
				}
				return []api.DaemonStatus{sr, lr}, nil
			}
			if n := s.ReconcileSerenaBackendLossViaIPC(context.Background()); n != 0 {
				t.Fatalf("first observation changed %d sessions", n)
			}
			if got, ok := serenaBackendBaselineForTest(s, ws.WorkspacePath); !ok || got != sr.PID {
				t.Errorf("baseline=(%d,%v), want Serena %d", got, ok, sr.PID)
			}
			lr.PID++
			if n := s.ReconcileSerenaBackendLossViaIPC(context.Background()); n != 0 {
				t.Errorf("peer-only generation change removed %d sessions", n)
			}
			assertSerenaSessionLive(t, s, sessions, ws.WorkspaceKey, "mixed-sid")
		})
	}
}

func TestSerenaWakeSameWorkspaceProviderIdentity(t *testing.T) {
	withSerenaIdleReconcileGlobals(t)
	withTempSerenaStateRoot(t)
	ws := serenaWS("mixed-wake", "/proj/mixed-wake", 9301)
	s, sessions := newSerenaStoreSeedServer(t, ws)
	seedBoundSerenaSession(s, sessions, ws, "mixed-wake-sid", "mixed-wake-daemon")
	sr := api.DaemonStatus{Server: "serena", Workspace: ws.WorkspacePath, TaskName: ws.TaskName, State: "Running", PID: 3333, Port: ws.Port}
	lr := api.DaemonStatus{Server: "mcp-language-server", Workspace: ws.WorkspacePath, TaskName: "other-lsp", State: "Running", PID: 4444, Port: 9302}
	active := []api.DaemonStatus{lr, sr}
	serenaBackendStatusFn = func(context.Context) ([]api.DaemonStatus, error) { return active, nil }
	s.seedSerenaBackendPIDBaseline(context.Background(), ws)
	if got, ok := serenaBackendBaselineForTest(s, ws.WorkspacePath); !ok || got != sr.PID {
		t.Errorf("seed=(%d,%v), want Serena %d", got, ok, sr.PID)
	}
	active = []api.DaemonStatus{lr}
	s.reseedSerenaBackendPIDAfterConfirmedWake(context.Background(), ws)
	if got, ok := serenaBackendBaselineForTest(s, ws.WorkspacePath); !ok || got != sr.PID {
		t.Errorf("unconfirmed wake baseline=(%d,%v), want preserved Serena %d", got, ok, sr.PID)
	}
	sr.PID++
	active = []api.DaemonStatus{lr, sr}
	s.reseedSerenaBackendPIDAfterConfirmedWake(context.Background(), ws)
	if got, ok := serenaBackendBaselineForTest(s, ws.WorkspacePath); !ok || got != sr.PID {
		t.Errorf("confirmed wake baseline=(%d,%v), want new Serena %d", got, ok, sr.PID)
	}
}
