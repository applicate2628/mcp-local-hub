package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"mcp-local-hub/internal/api"
)

func TestStatusTablesKeepServiceSeparateFromProcess(t *testing.T) {
	for _, table := range []struct {
		name  string
		print func(*cobra.Command, []api.DaemonStatus, bool) error
	}{
		{"default", printDefaultStatusTable},
		{"workspace", printWorkspaceScopedTable},
	} {
		for _, mode := range []struct {
			name   string
			health bool
		}{{"plain", false}, {"with-health", true}} {
			t.Run(table.name+"/"+mode.name, func(t *testing.T) {
				rows := []api.DaemonStatus{
					{TaskName: "observed-stale", State: "Restarting", StalePID: 101, UptimeSec: 600,
						ReadinessObservation: &api.DaemonReadinessObservationV1{
							TaskName: "observed-stale", PID: 101, ProcessState: "Running",
							CurrentPIDGeneration: 7, ObservedPIDGeneration: 7,
							IntentPresent: true, IntentRunnable: true, WrapperStarted: true, DeadlineExceeded: true,
							Policy: api.ReadinessPolicyMCPUpstream,
						},
						ServiceState: api.ServiceStateDegraded, ReadinessStage: api.ReadinessStageUpstreamListener, Health: &api.HealthProbe{OK: true, ToolCount: 63}},
					{TaskName: "restart-in-progress", State: "Restarting"},
					{TaskName: "ordinary-running", State: "Running", PID: 103, ServiceState: api.ServiceStateDegraded},
					{TaskName: "conflicting-current-pid", State: "Restarting", PID: 102, StalePID: 101},
				}
				out := statusProjectionFixture(t, table.print, rows, mode.health)
				if !strings.Contains(out, "READINESS") {
					t.Errorf("table did not show typed readiness separately:\n%s", out)
				}
				seen := 0
				for _, line := range strings.Split(out, "\n") {
					switch {
					case strings.Contains(line, "observed-stale"):
						seen++
						if !strings.Contains(line, "Stale") || strings.Contains(line, "Restarting") ||
							!strings.Contains(line, "Degraded/upstream_listener") ||
							strings.Contains(line, "OK (63)") != mode.health {
							t.Errorf("snapshot evidence was conflated with a restart: %q", line)
						}
					case strings.Contains(line, "ordinary-running"):
						seen++
						if !strings.Contains(line, "Running") || strings.Contains(line, "Stale") || strings.Contains(line, "Degraded") {
							t.Errorf("running legacy row got a fabricated readiness: %q", line)
						}
					case strings.Contains(line, "restart-in-progress"), strings.Contains(line, "conflicting-current-pid"):
						seen++
						if !strings.Contains(line, "Restarting") || strings.Contains(line, "Degraded") {
							t.Errorf("real restart got a fabricated service state: %q", line)
						}
					}
				}
				if seen != 4 {
					t.Fatalf("expected all process observations in table, saw %d:\n%s", seen, out)
				}
				if rows[0].State != "Restarting" || rows[0].StalePID != 101 {
					t.Fatalf("presentation modified the shared state: %+v", rows[0])
				}
				legacy := statusProjectionFixture(t, table.print, rows[1:], mode.health)
				if strings.Contains(legacy, "READINESS") || !strings.Contains(legacy, "ordinary-running") {
					t.Errorf("legacy-only layout changed:\n%s", legacy)
				}
			})
		}
	}
}

func statusProjectionFixture(t *testing.T, print func(*cobra.Command, []api.DaemonStatus, bool) error, rows []api.DaemonStatus, health bool) string {
	t.Helper()
	var out strings.Builder
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := print(cmd, rows, health); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
