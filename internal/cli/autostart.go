// Package cli — `mcphub autostart {enable|disable|status}` cobra
// command (plan §2531-2541 Task 11.1).
//
// The CLI is a thin shell over `internal/autostart.Backend`. It owns:
//
//   - Flag wiring (--strict-mode threads into Options.StrictMode).
//   - Output formatting (Status prints the state String() verbatim
//     so scripts can grep for "absent" / "enabled-running" / …).
//   - Backend factory swap for tests (autostartBackendFactoryFn).
//
// All OS-specific logic — Task Scheduler XML, systemctl unit, launchctl
// plist — lives in the autostart package, not here. This file is
// portable across all three target OSes.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/autostart"
)

// autostartBackendFactoryFn is the test seam — production paths leave
// it pointing at autostart.New, but autostart_test.go injects a
// recording fake. Restored via t.Cleanup between tests.
var autostartBackendFactoryFn = newAutostartBackendForCLI

// newAutostartCmd returns the parent `mcphub autostart` cobra command
// with three subcommands attached. Registered in root.go next to
// newSuperviseCmd() so operators discover it via `mcphub --help`.
func newAutostartCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "autostart {enable|disable|status}",
		Short: "Manage supervisor autostart at logon",
		Long: `mcphub autostart installs (or removes) an OS-native shim that
re-runs ` + "`mcphub gui [--strict-mode]`" + ` whenever the current user
signs in by default, or ` + "`mcphub supervise [--strict-mode]`" + ` when the
persisted Windows owner mode is supervise.

  - Windows: Task Scheduler entry  \mcp-local-hub-supervisor
  - Linux:   systemd-user unit     ~/.config/systemd/user/mcphub-supervisor.service
  - macOS:   LaunchAgent plist     ~/Library/LaunchAgents/com.applicate2628.mcphub-supervisor.plist

` + "`status`" + ` prints one of: absent, enabled-running, enabled-stopped, drifted,
stale-residue. Drifted means the on-disk shim's args or binary path
disagree with what ` + "`mcphub autostart enable [--strict-mode]`" + ` would
write today; re-run ` + "`mcphub autostart enable`" + ` to reconcile.

On Windows, enable/disable changes the logon preference without starting or
stopping the current GUI. Quit remains effective until ` + "`mcphub gui --resume`" + `;
enabling logon autorun does not resume a GUI stopped by the user.
Linux and macOS retain their supervisor lifecycle start/stop behavior.`,
	}
	cmd.AddCommand(newAutostartEnableCmd())
	cmd.AddCommand(newAutostartDisableCmd())
	cmd.AddCommand(newAutostartStatusCmd())
	return cmd
}

// newAutostartEnableCmd returns the `enable` subcommand.
//
// --strict-mode threads through autostart.Options into the per-OS
// shim's argv, so the supervisor process started by the shim sees the
// same `--strict-mode` flag mcphub would pass during a foreground
// `mcphub supervise` run.
func newAutostartEnableCmd() *cobra.Command {
	var strictMode bool
	var ownerMode string
	cmd := &cobra.Command{
		Use:   "enable",
		Short: "Install or replace the autostart shim",
		Long: `Installs (or replaces) the autostart shim for the current OS. The
shim re-runs the persisted owner at each user logon: GUI by default, or
supervise when ` + "`--owner-mode supervise`" + ` is selected.

Idempotent — re-running with the same flags is safe and re-writes the
intent plus canonical shim as one recoverable transaction. Without explicit
flags, the persisted owner and strict policy are preserved.
On Windows this records autorun ON without launching now or undoing Quit.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return enableAutostartForPlatform(
				autostart.OwnerMode(ownerMode),
				cmd.Flags().Changed("owner-mode"),
				strictMode,
				cmd.Flags().Changed("strict-mode"),
			)
		},
	}
	cmd.Flags().BoolVar(&strictMode, "strict-mode", false,
		"pass --strict-mode through to the supervisor process the shim launches")
	cmd.Flags().StringVar(&ownerMode, "owner-mode", "gui",
		"Windows owner mode: gui or supervise (persists atomically with the canonical task)")
	return cmd
}

// newAutostartDisableCmd returns the `disable` subcommand. Disable
// takes no flags — the shim is identified by its canonical per-OS
// name, no options needed.
func newAutostartDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable",
		Short: "Remove the autostart shim",
		Long: `Removes the autostart shim for the current OS.

On Windows this records autorun OFF and removes only the logon Task;
the currently running GUI is not terminated. Later automatic installation
or strict-mode reconciliation preserves this explicit OFF preference.
On Linux, stop must succeed before the unit is disabled or its file is
removed. If stop or disable fails, this command does not remove the unit
file or restart the supervisor. A failed stop is reported unless the unit
file is missing and systemd confirms the unit is absent. After removal the
command reports an error if absence cannot be confirmed; it does not
prevent another command from starting the unit later.
macOS retains its existing launchctl bootout behavior.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := autostartBackendFactoryFn()
			if err != nil {
				return fmt.Errorf("autostart backend: %w", err)
			}
			return disableAutostartForPlatform(b)
		},
	}
}

// newAutostartStatusCmd returns the `status` subcommand. The output is
// the State.String() value verbatim followed by a newline — scripts
// can grep for "absent" / "enabled-running" / "enabled-stopped" /
// "drifted" / "stale-residue".
//
// Status resolves the persisted owner + strict policy before drift detection;
// this prevents a plain status call from treating a valid supervise owner as
// a GUI-shaped drift. --strict-mode remains an explicit comparison override.
func newAutostartStatusCmd() *cobra.Command {
	var strictMode bool
	var details bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Print the current autostart shim state",
		Long: `Prints one of:

  absent           — no shim installed
  enabled-running  — shim installed AND supervisor process is alive
  enabled-stopped  — shim installed but supervisor is not currently running
  drifted          — shim installed but on-disk args/path disagree with
                     what ` + "`mcphub autostart enable [--strict-mode]`" + ` would
                     write today; re-run enable to reconcile
  stale-residue    — leftover entries from a prior install (reserved)

On Linux, absent means the unit file was not found. It does not
confirm that the systemd unit is inactive and has no queued job.

Pass --strict-mode to check drift against the strict-mode shim shape.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := autostartBackendFactoryFn()
			if err != nil {
				return fmt.Errorf("autostart backend: %w", err)
			}
			opts, policyDetails, err := autostartStatusOptionsForPlatform(strictMode, cmd.Flags().Changed("strict-mode"))
			if err != nil {
				return fmt.Errorf("autostart status policy: %w", err)
			}
			state, err := b.Status(opts)
			if err != nil {
				return fmt.Errorf("autostart status: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), state.String())
			if details && policyDetails {
				fmt.Fprintf(cmd.OutOrStdout(), "owner-mode=%s\nstrict-mode=%t\n", opts.OwnerMode, opts.StrictMode)
				if err := writeAutostartPlatformDetails(cmd.OutOrStdout()); err != nil {
					return fmt.Errorf("autostart GUI policy status: %w", err)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&strictMode, "strict-mode", false,
		"check drift against the strict-mode shim shape")
	cmd.Flags().BoolVar(&details, "details", false,
		"print the persisted owner and strict policy after the stable state token")
	return cmd
}
