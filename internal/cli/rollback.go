package cli

import (
	"fmt"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"

	"github.com/spf13/cobra"
)

func newRollbackCmdReal() *cobra.Command {
	var original bool
	c := &cobra.Command{
		Use:   "rollback",
		Short: "Restore the latest mcp-local-hub backup for each client",
		Long: `Restore managed client config files from their most recent
'.bak-mcp-local-hub-<timestamp>' sibling. Useful for 'I just installed and it
broke something, revert everything' workflows.

Two modes:
  Default:    restore the LATEST timestamped backup (pre-last-install state)
  --original: restore the PRISTINE '-original' sentinel (pre-any-install-ever
              state — the config as it was the very first time mcphub
              touched it). The sentinel is written exactly once per client,
              on the first-ever backup, and never overwritten.

Examples:
  mcphub rollback              # undo the most recent install/uninstall
  mcphub rollback --original   # nuclear option: go back to day 0

What rollback does NOT do:
  - Delete backup files (they remain on disk — inspect with 'backups list')
  - Stop running daemons (use 'stop --all' separately if needed)
  - Remove scheduler tasks (use 'uninstall' for that)

After rollback, 'claude mcp list' / equivalent should show the pre-install
state. Most MCP clients cache the config at startup, so restart the client
session to see the restored config.

See also: backups list, backups show, uninstall.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if original {
				a := api.NewAPI()
				results, err := a.RollbackOriginal()
				if err != nil {
					return err
				}
				for _, r := range results {
					if r.Err != "" && r.Restored != "" {
						fmt.Fprintf(cmd.OutOrStderr(), "\u26a0 Restored %s \u2192 %s, but lock release could not be confirmed: %s\n", r.Client, r.Restored, r.Err)
					} else if r.Err != "" {
						fmt.Fprintf(cmd.OutOrStderr(), "\u2717 %s: %s\n", r.Client, r.Err)
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "\u2713 Restored %s \u2192 %s\n", r.Client, r.Restored)
					}
				}
				return nil
			}
			restored := 0
			for _, name := range clients.SupportedClientNames() {
				c, err := clients.ClientForName(name)
				if err != nil {
					cmd.Printf("\u26a0 %s: resolve client config: %v\n", name, err)
					continue
				}
				if !c.Exists() {
					continue
				}
				result, err := clients.RestoreConfigBackup(c, clients.BackupRestoreRequest{Source: clients.RestoreLatestBackup})
				if err != nil {
					if result.Applied {
						fmt.Fprintf(cmd.OutOrStderr(), "\u26a0 %s restored from %s, but lock release could not be confirmed: %v\n", name, result.BackupPath, err)
						restored++
					} else if result.BackupPath == "" {
						cmd.Printf("\u26a0 %s: %v\n", name, err)
					} else {
						cmd.Printf("\u26a0 %s restore: %v\n", name, err)
					}
					continue
				}
				if result.BackupPath == "" {
					cmd.Printf("  %s: no backup found, skipping\n", name)
					continue
				}
				cmd.Printf("\u2713 %s restored from %s\n", name, result.BackupPath)
				restored++
			}
			cmd.Printf("\nRolled back %d clients. Scheduler tasks untouched \u2014 run `mcp uninstall --server <name>` for each to remove tasks.\n", restored)
			return nil
		},
	}
	c.Flags().BoolVar(&original, "original", false, "restore from the pristine (first-ever) backup rather than the most recent")
	return c
}
