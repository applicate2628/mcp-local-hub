package cli

import (
	"fmt"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

func newSchedulerCmdReal() *cobra.Command {
	return newSchedulerCmdRealWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{})
}

func newSchedulerCmdRealWithWindowsCanonicalEntryInput(input windowsCanonicalEntryCommandInput) *cobra.Command {
	root := &cobra.Command{
		Use:   "scheduler",
		Short: "Scheduler-level operations (upgrade tasks, manage weekly refresh)",
		// VISIBLE, under Maintenance. Low-level Task Scheduler metadata
		// surgery: since v0.5 the supervisor owns daemon lifecycle, so this
		// is an advanced repair tool rather than part of any normal operator
		// flow — but it IS operator-facing, and it is named in no runtime
		// error, so the top-level listing and shell completion are its only
		// discovery surfaces. Hiding it deleted both (cobra's
		// IsAvailableCommand() is false for a hidden command, so hidden
		// commands drop out of tab-completion too, not just --help).
		// "Advanced repair tool" is precisely what the Maintenance group is
		// for, and root.go groups it there (grouping is root-owned;
		// visibility is owned here).
		Long: `Manage Windows Task Scheduler task metadata directly, without
reinstalling servers.

Subcommands:
  scheduler upgrade                  # rewrite every task's <Command> to
                                     # the current canonical mcphub path.
                                     # Fixes tasks left by an old install
                                     # after 'mcphub setup' moved the binary.
  scheduler weekly-refresh set <DAY>  # install a hub-wide weekly task that
                  <HH:MM>              # runs 'mcphub restart --all' on the
                                       # given schedule (3-letter day, 24h time)
  scheduler weekly-refresh disable    # remove the hub-wide weekly task

See also: install, setup, restart.`,
	}
	root.AddCommand(newSchedulerUpgradeCmdWithWindowsCanonicalEntryInput(input))
	root.AddCommand(newSchedulerWeeklyRefreshCmdWithWindowsCanonicalEntryInput(input))
	return root
}

func newSchedulerUpgradeCmd() *cobra.Command {
	return newSchedulerUpgradeCmdWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{})
}

func newSchedulerUpgradeCmdWithWindowsCanonicalEntryInput(input windowsCanonicalEntryCommandInput) *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade",
		Short: "Regenerate scheduler tasks with the current binary path (after move/rename)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := input.persistentTaskBindingError(); err != nil {
				return fmt.Errorf("persistent scheduler entry: %w", err)
			}
			a := api.NewAPI()
			results, err := a.SchedulerUpgradeForInstalledProduct(cmd.Context(), input.binding)
			if err != nil {
				return err
			}
			anyFail := false
			for _, r := range results {
				if r.Err != "" {
					anyFail = true
					fmt.Fprintf(cmd.OutOrStderr(), "✗ %s: %s\n", r.TaskName, r.Err)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "✓ Upgraded %s → %s\n", r.TaskName, r.NewCmd)
				}
			}
			if anyFail {
				return fmt.Errorf("one or more scheduler tasks failed to upgrade")
			}
			return nil
		},
	}
}

func newSchedulerWeeklyRefreshCmd() *cobra.Command {
	return newSchedulerWeeklyRefreshCmdWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{})
}

func newSchedulerWeeklyRefreshCmdWithWindowsCanonicalEntryInput(input windowsCanonicalEntryCommandInput) *cobra.Command {
	var setFlag string
	var disableFlag bool
	c := &cobra.Command{
		Use:   "weekly-refresh",
		Short: "Configure the hub-wide weekly-refresh task",
		Long: `Manages a single scheduler task that runs 'mcphub restart --all' weekly.
Pass --set "SUN 03:00" to create an absent task. Existing tasks are retained.
Pass --disable to explicitly remove the current task.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a := api.NewAPI()
			if disableFlag {
				if err := a.WeeklyRefreshDisable(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "✓ Disabled weekly refresh")
				return nil
			}
			if setFlag == "" {
				return fmt.Errorf("--set or --disable is required")
			}
			if err := input.persistentTaskBindingError(); err != nil {
				return fmt.Errorf("persistent weekly entry: %w", err)
			}
			if err := a.WeeklyRefreshSetForInstalledProduct(cmd.Context(), input.binding, setFlag); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "✓ Weekly refresh scheduled: %s\n", setFlag)
			return nil
		},
	}
	c.Flags().StringVar(&setFlag, "set", "", `schedule as "<DAY> <HH:MM>", e.g. "SUN 03:00"`)
	c.Flags().BoolVar(&disableFlag, "disable", false, "remove the weekly-refresh task")
	return c
}
