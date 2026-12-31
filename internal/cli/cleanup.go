package cli

import (
	"errors"
	"fmt"
	"strings"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

func newCleanupCmdReal() *cobra.Command {
	var dryRun, confirm, scanClients bool
	var server string
	var minAge int64
	c := &cobra.Command{
		Use:   "cleanup",
		Short: "Find and kill orphan MCP server processes (dry-run by default)",
		Long: `Find MCP-server processes that match a manifest pattern, are old enough
(>60s by default), and have NO live mcphub daemon in their parent chain.
These are typically leftover from dead client sessions (IDE restarts,
Ctrl-C not propagating to children, stale uvx/npx after daemon crash).

Default is dry-run (reports only). Pass --confirm to actually kill.

Safety guards (to avoid false-positives like killing Dropbox):
  - Our own binaries (mcphub/godbolt/lldb-bridge/perftools) are always excluded
  - Processes whose ancestor chain contains 'mcphub.exe daemon' are excluded
    (walks up to 16 levels, catches uv/npx/python sub-processes)
  - With --scan-clients (A6): processes whose ancestor chain contains a known
    MCP client launcher (claude / codex / gemini / cursor / code /
    antigravity / cascade / qwen) are ALSO excluded — those are LIVE-managed
    stdio children of currently-running clients, not orphans.
  - Generic interpreter substrings (python, node, npx) are NOT used as match
    patterns — they'd false-match Dropbox/VS Code/MSYS2 shell processes
  - Min-age filter skips processes younger than 60s (they may be legitimate
    in-flight installs)

--scan-clients (A6):
  Extracts additional cmdline patterns from every installed MCP client's
  live stdio entries (codex / claude / cursor / vscode / gemini / qwen /
  antigravity). Reverse-lookup detects orphan stdio MCP servers whose
  spawning client has died — typical after 'mcphub language-server cleanup'
  or 'mcphub migrate' followed by an IDE restart. The child node.exe /
  python.exe / mcp-language-server.exe lives on, re-parented to
  explorer.exe or svchost, until manually killed.

  Entries marked '"disabled": true' in a client config are skipped: a
  disabled entry is not running, so deriving a kill-pattern from it
  could match unrelated processes.

  --scan-clients is INCOMPATIBLE with --server: client stdio entries
  carry no manifest-server-name key, so there is no useful narrowing.
  Pick one mode.

Examples:
  mcphub cleanup --dry-run              # safe preview (default)
  mcphub cleanup --confirm              # actually kill
  mcphub cleanup --server serena        # limit to one server's patterns
  mcphub cleanup --min-age-sec 300      # stricter: ignore <5min processes
  mcphub cleanup --scan-clients         # include client-config-derived patterns
  mcphub cleanup --scan-clients --confirm   # actually kill A6 orphans

Pair with 'stop --all' for a nuclear reset:
  mcphub stop --all && mcphub cleanup --confirm

See also: stop, restart, status, language-server cleanup.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm && !dryRun {
				return errors.New("refusing to kill without --confirm (remove --dry-run=false or pass --confirm)")
			}
			if confirm {
				dryRun = false
			}
			a := api.NewAPI()
			orphans, err := a.CleanupOrphans(api.CleanupOpts{
				ManifestDir:       scanManifestDir(),
				Server:            server,
				DryRun:            dryRun,
				MinAgeSec:         minAge,
				ScanClientConfigs: scanClients,
			})
			if err != nil {
				return err
			}
			if len(orphans) == 0 {
				message := "No orphan processes found."
				if dryRun && !api.CleanupOrphansSupported() {
					message = "Orphan preview is not available on this platform. Nothing changed."
				}
				fmt.Fprintln(cmd.OutOrStdout(), message)
				return nil
			}
			totalRAM := uint64(0)
			eligible := 0
			for _, o := range orphans {
				totalRAM += o.RAMBytes
				if api.ReapVerdictIsEligible(o.ReapVerdict) {
					eligible++
				}
				// Show the per-row verdict so a dry-run reveals which candidates are
				// already SPARED (config-referenced, too new, degraded scan) and WHY,
				// instead of implying every listed row will be killed (bot PR #520 P2).
				verdictCol := ""
				if label := api.ReapVerdictLabel(o.ReapVerdict); label != "" {
					verdictCol = "  [" + label + "]"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "  PID %-6d  server=%-18s  RAM=%-6.0f MB  age=%-6ds  %s%s\n",
					o.PID, o.Server, float64(o.RAMBytes)/(1024*1024), o.AgeSec,
					truncate(o.Cmdline, 80), verdictCol)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\n%d orphans (%d will clean) · %.0f MB total\n",
				len(orphans), eligible, float64(totalRAM)/(1024*1024))
			if dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "(dry-run — no processes killed. Re-run with --confirm to kill the 'will clean' rows.)")
				return nil
			}
			summary := api.SummarizeCleanup(orphans)
			fmt.Fprintf(cmd.OutOrStdout(), "killed: %d · skipped: %d · unconfirmed: %d · total: %d · settlement complete: %t\n",
				summary.Killed, summary.Skipped, summary.Unconfirmed, len(orphans), summary.SettlementComplete)
			for _, o := range orphans {
				if o.KillErr != "" {
					fmt.Fprintf(cmd.OutOrStderr(), "  ✗ PID %d: %s\n", o.PID, o.KillErr)
				}
			}
			return nil
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", true, "report only, do not kill (default)")
	c.Flags().BoolVar(&confirm, "confirm", false, "actually kill the orphans (required for kill mode)")
	c.Flags().StringVar(&server, "server", "", "limit scan to this server's pattern (default: all manifests)")
	c.Flags().Int64Var(&minAge, "min-age-sec", 60, "ignore processes younger than this (seconds)")
	c.Flags().BoolVar(&scanClients, "scan-clients", false,
		"A6: extract additional cmdline patterns from every installed client's stdio entries (reverse-lookup orphan detection)")
	c.AddCommand(newCleanupAggressiveCmdReal())
	c.AddCommand(newCleanupTestLeftoversCmdReal())
	return c
}

// truncate shortens a string to at most n characters, appending "..." if truncated.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// truncateWorkspacePath shortens a path for fixed-width human tables while
// preserving the right-hand identity component operators use to distinguish
// long workspace roots.
func truncateWorkspacePath(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= len("...") {
		if n <= 0 {
			return ""
		}
		return s[:n]
	}

	suffixBudget := n - len("...")
	suffix := s
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 && idx < len(s)-1 {
		suffix = s[idx:]
	}
	if len(suffix) > suffixBudget {
		suffix = suffix[len(suffix)-suffixBudget:]
	}

	prefixBudget := n - len("...") - len(suffix)
	if prefixBudget <= 0 {
		return "..." + suffix
	}
	return s[:prefixBudget] + "..." + suffix
}
