// Package cli — workspace-weekly-refresh subcommand (Phase 3, M5 Task 17).
//
// This is the CLI counterpart to api.WeeklyRefreshAll. It is invoked by the
// shared scheduler task (api.WeeklyRefreshTaskName) created at register
// time: once a week, Task Scheduler fires `mcphub workspace-weekly-refresh`
// which calls WeeklyRefreshAll() and requests a run for every per-(workspace,
// language) scheduler task whose WeeklyRefresh flag is true.
//
// Hidden (not exposed in --help) so it does not pollute the default CLI
// surface — only operators debugging the refresh path or the scheduler
// task itself invoke it.
package cli

import (
	"encoding/json"
	"fmt"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

// newWeeklyRefreshCmdReal wires the hidden `workspace-weekly-refresh`
// subcommand. Flags: --json for machine output. Delegates to
// api.WeeklyRefreshAll; prints the submission count + any per-entry warnings.
func newWeeklyRefreshCmdReal() *cobra.Command {
	var jsonOut bool
	c := &cobra.Command{
		Use:   "workspace-weekly-refresh",
		Short: "Submit a run for each weekly-refresh-enabled proxy",
		Long: `Internal subcommand invoked by the shared scheduler task
'mcp-local-hub-workspace-weekly-refresh'. Reads the workspace registry
and triggers a scheduler Run for every entry with weekly_refresh=true.

The proxy's own startup stamps Lifecycle=Configured; the next tools/call
lazily re-materializes the heavy backend. This command never blocks on
backend materialization — it returns as soon as the scheduler has
responded to every Run request. A submitted request is not a confirmed restart.
In JSON output, restarted is retained but not populated by this action.

Human invocation is supported for diagnostics; operators typically let
the weekly trigger fire the command on its own schedule.

Examples:
  mcphub workspace-weekly-refresh         # pretty report
  mcphub workspace-weekly-refresh --json  # machine-readable
`,
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			a := api.NewAPI()
			report, err := a.WeeklyRefreshAll()
			if err != nil {
				return err
			}
			return writeWeeklyRefreshReport(cmd, report, jsonOut)
		},
	}
	c.Flags().BoolVar(&jsonOut, "json", false, "machine-readable JSON output")
	return c
}

func writeWeeklyRefreshReport(cmd *cobra.Command, report *api.WeeklyRefreshReport, jsonOut bool) error {
	if jsonOut {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Weekly refresh: submitted %d run request(s); restarts not verified\n", len(report.Submitted))
	for _, name := range report.Submitted {
		fmt.Fprintf(cmd.OutOrStdout(), "  submitted: %s\n", name)
	}
	for _, warning := range report.Warnings {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
	}
	return nil
}
