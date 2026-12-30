package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/daemon_env_overlay"
	appinstall "mcp-local-hub/internal/app/install"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/gui"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// A test-only complete-outcome override; production uses the operation's API.
var installAllWithOpts func(opts api.InstallAllOpts) []api.InstallResult

// renderCommandSettlement emits the canonical command-settlement-v1 payload.
// It is colocated with the admitted install consumer so this transfer does not
// pull in the unadmitted restart consumer or its source file.
func renderCommandSettlement(w io.Writer, settlement api.CommandSettlementV1) error {
	raw, err := json.Marshal(settlement)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}

func renderClientConfigSettlementRows(w io.Writer, rows []api.ClientConfigSettlementV1) error {
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// newInstallCmdReal is the concrete cobra.Command wired by root.go's stub
// newInstallCmd. It is a thin wrapper over api.Install — all behavior lives
// in internal/api so CLI and future GUI share one code path.
func newInstallCmdReal() *cobra.Command {
	return newInstallCmdRealWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{})
}

func newInstallCmdRealWithWindowsCanonicalEntryInput(input windowsCanonicalEntryCommandInput) *cobra.Command {
	var server string
	var daemonFilter string
	var clientsFlag string
	var dryRun bool
	var all bool
	var allClients bool
	var reconcileHubMode bool
	var reconcileMCPFront bool
	var rollbackMCPFront bool
	var upgrade bool
	var terminateGUIForUpgrade bool
	var stopGUIOwnedFleetForUpgrade bool
	var check bool
	var noClientConfig bool
	var attemptGeneration, attemptKey, expectedManifestHash string
	var jsonReceipt bool
	var projectClientRoot, projectClientEntry, projectClientPolicy, projectClientDigest string
	var createProjectClient bool
	var rollbackProjectClient string
	var applyProjectClientRollback bool
	c := &cobra.Command{
		Use:   "install",
		Short: "Install an MCP server as shared daemon(s)",
		Long: `Install an MCP server from a manifest under servers/<name>/manifest.yaml.

What install does:
  1. Verifies mcphub is on PATH (prompts to 'setup' if not, in a terminal)
  2. Creates Windows Task Scheduler tasks — one per daemon, plus an
     optional weekly-refresh task if the manifest declares one
  3. Starts the scheduler tasks immediately (won't wait for next logon)
  4. Writes a timestamped backup for each client config it touches
  5. Patches each client's config per the manifest's client_bindings list:
     default clients are Claude Code and Codex CLI; Cursor, Gemini CLI,
     Qwen CLI, VS Code, Antigravity, Zed, Kiro, Windsurf, Cline, Kilo Code,
     OpenCode, Hermes, and OpenClaw are opt-in via --clients or --all-clients

Examples:
  mcphub install --server serena               # default clients: claude-code,codex-cli
  mcphub install --server serena --clients qwen-cli,vscode
  mcphub install --server serena --all-clients # every manifest client binding
  mcphub install --server serena --daemon codex # install only one daemon
  mcphub install --server serena --dry-run     # preview actions, change nothing
  mcphub install --server fetch --no-client-config # materialize daemon only
  mcphub install --all                         # install every shipped manifest
  mcphub install --upgrade                     # admitted transactional upgrade + durable receipt
  mcphub install attempt status --server serena # read the headless attempt state
  mcphub install attempt ack --server serena    # read the acknowledgment JSON from stdin

Prerequisites:
  - First-time users: run 'mcphub setup' once to canonicalize the binary
    at ~/.local/bin and register it on user PATH
  - Secrets (wolfram, paper-search-mcp): 'mcphub secrets set <key>' first
  - Windows: Task Scheduler backend only. Linux/macOS manifest installs ship
    compile-only scheduler stubs.
  - Workspace LSP registration uses 'mcphub register <workspace> [language...]';
    on schedulerless Linux/macOS builds, that path automatically uses the
    supervised proxy instead of legacy scheduled tasks.

See also: status, restart, uninstall, rollback, scheduler upgrade.`,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			var attempt *api.InstallAttemptRequest
			var receipt *api.InstallAttemptReceipt
			installOut := cmd.OutOrStdout()
			if cmd.Flags().Changed("json") || cmd.Flags().Changed("attempt-generation") ||
				cmd.Flags().Changed("attempt-key") || cmd.Flags().Changed("expected-hash") {
				if !jsonReceipt || server == "" || attemptGeneration == "" || attemptKey == "" || expectedManifestHash == "" {
					return errors.New("keyed install requires --json, --server, --attempt-generation, --attempt-key and --expected-hash")
				}
				if all || dryRun || reconcileHubMode || reconcileMCPFront || rollbackMCPFront || upgrade || check ||
					cmd.Flags().Changed("rollback-project-client") || cmd.Flags().Changed("apply-project-client-rollback") ||
					projectClientRoot != "" || projectClientEntry != "" || projectClientPolicy != "" || createProjectClient || projectClientDigest != "" {
					return errors.New("keyed install applies only to a single server install")
				}
				attempt = &api.InstallAttemptRequest{Generation: attemptGeneration, Key: attemptKey}
				installOut = cmd.OutOrStderr()
			}
			var projectClient *api.InstallProjectClientCreate
			var projectRollback *api.InstallProjectClientRollback
			if cmd.Flags().Changed("rollback-project-client") || cmd.Flags().Changed("apply-project-client-rollback") {
				projectRollback, err = parseInstallProjectClientRollbackControls(cmd, dryRun, all, allClients, reconcileHubMode, reconcileMCPFront, rollbackMCPFront, upgrade, check, noClientConfig, projectClientRoot, projectClientEntry, rollbackProjectClient, applyProjectClientRollback)
			} else {
				projectClient, err = parseInstallProjectClientControls(cmd, server, daemonFilter, clientsFlag, dryRun, all, allClients, reconcileHubMode, reconcileMCPFront, rollbackMCPFront, upgrade, check, noClientConfig, projectClientRoot, projectClientEntry, projectClientPolicy, createProjectClient, projectClientDigest)
			}
			if err != nil {
				return err
			}
			a := api.NewAPIWithSerenaPreparation(newSerenaPreparationAssembly())
			defer func() {
				if closeErr := a.CloseStdioBridgeAdmissions(context.Background()); closeErr != nil {
					err = errors.Join(err, closeErr)
				}
				if err == nil && receipt != nil {
					if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(receipt); writeErr != nil {
						err = errors.New("could not write the install receipt; read the attempt status before trying again")
					}
				}
			}()
			if projectRollback != nil {
				settled, rollbackErr := api.NewCommandCoordinator(a).Install(cmd.Context(), api.InstallOpts{ProjectClientRollback: projectRollback, DryRun: dryRun, Writer: cmd.OutOrStdout()})
				if err := renderCommandSettlement(cmd.OutOrStdout(), settled); err != nil {
					return err
				}
				return rollbackErr
			}
			if terminateGUIForUpgrade && !upgrade {
				return fmt.Errorf("--terminate-gui-for-upgrade requires --upgrade")
			}
			if stopGUIOwnedFleetForUpgrade && (!upgrade || !terminateGUIForUpgrade) {
				return fmt.Errorf("--stop-gui-owned-fleet-for-upgrade requires --upgrade and --terminate-gui-for-upgrade")
			}
			// A3 PR-2: in an INTERACTIVE terminal, a client-config write that
			// hits a SYMLINKED destination prompts the operator [y/N] (default
			// N) before following the symlink to its resolved target. The port
			// is consulted at the single client-config write choke point inside
			// package api and covers BOTH the install write branches below and
			// the --reconcile-hub-mode reconciler. Non-interactive runs install
			// nothing → the existing refusal stands (automation never
			// redirected). The restore defer clears the process-level port.
			defer installInteractiveSymlinkConsent(installOut, os.Stdin)()

			// codex bot PR #588 P2 closure: --rollback is a MODIFIER of
			// --reconcile-mcp-front, not a mode of its own. Its dependency
			// must be validated BEFORE any mode dispatch, not after — the
			// per-mode exclusivity lists below each enumerate the OTHER
			// mode flags, and adding `rollbackMCPFront` to each of them is
			// the shape that already failed: `--upgrade --rollback` and
			// `--reconcile-hub-mode --rollback` both fell through to a real,
			// mutating upgrade/reconcile with `--rollback` silently ignored.
			// One gate at the top is the single owner: every present and
			// future mode is covered by construction, so an invalid rollback
			// combination can never execute an unrelated mutating operation.
			if rollbackMCPFront && !reconcileMCPFront {
				return fmt.Errorf("--rollback requires --reconcile-mcp-front")
			}

			// codex bot PR #588 P1 closure, same shape and same reason as the
			// --rollback gate above. --check promises a READ-ONLY readiness
			// report ("print the report and exit 0 WITHOUT installing,
			// bootstrapping, or mutating anything"), but its own handler sits
			// BELOW the mode dispatches — so --check combined with --upgrade,
			// --reconcile-hub-mode, or --reconcile-mcp-front never reached it
			// and performed the real, mutating operation instead. A flag whose
			// contract is "change nothing" silently rewriting client configs is
			// the worst form of this defect, so the gate is hoisted to the top
			// where it covers every mode by construction rather than being
			// re-enumerated in each mode's exclusivity list (the shape that
			// already failed once here).
			if check && (upgrade || reconcileHubMode || reconcileMCPFront) {
				return fmt.Errorf("--check is mutually exclusive with --upgrade/--reconcile-hub-mode/--reconcile-mcp-front; --check is a read-only readiness probe and those modes mutate")
			}

			// Upgrade is one admitted managed transaction, not a composition of
			// setup, stop, and restart commands.
			if upgrade {
				// Upgrade has no dry-run contract: admission, shutdown, promotion,
				// readiness, rollback, and receipt are one indivisible transaction.
				if server != "" || daemonFilter != "" || all || strings.TrimSpace(clientsFlag) != "" || allClients || noClientConfig || reconcileHubMode || reconcileMCPFront || dryRun {
					return fmt.Errorf("--upgrade is mutually exclusive with --server/--daemon/--all/--clients/--all-clients/--no-client-config/--reconcile-hub-mode/--reconcile-mcp-front/--dry-run")
				}
				// dispatchUpgrade admits exactly the managed supervisor transaction;
				// fresh, legacy-scheduler, and unsupported-platform states fail closed.
				return dispatchUpgradeWithWindowsCanonicalEntryInput(cmd, input)
			}
			if noClientConfig {
				if server == "" {
					return fmt.Errorf("--no-client-config requires --server")
				}
				if strings.TrimSpace(clientsFlag) != "" || allClients {
					return fmt.Errorf("--no-client-config is mutually exclusive with --clients/--all-clients")
				}
				if all {
					return fmt.Errorf("--no-client-config is mutually exclusive with --all")
				}
				if reconcileHubMode {
					return fmt.Errorf("--no-client-config is mutually exclusive with --reconcile-hub-mode")
				}
			}
			// codex bot phase5 r3 P1 closure on PR #160:
			// --reconcile-hub-mode runs the bidirectional install
			// reconciler (BuildHubReconcilePlan +
			// ApplyHubReconcileInOrder) for the current gate state.
			// Operator-explicit entry point per spec §"Bidirectional
			// install reconciler" — flip the gate in Settings,
			// restart the hub, then run this command to migrate
			// every client config to the chosen mode.
			if reconcileHubMode {
				if server != "" || daemonFilter != "" || all {
					return fmt.Errorf("--reconcile-hub-mode is mutually exclusive with --server/--daemon/--all")
				}
				// codex bot phase5 r6 P2 closure on PR #160:
				// --reconcile-hub-mode does NOT honor --clients /
				// --all-clients. The reconcile walks every (manifest,
				// client) tuple from disk; subsetting the reconcile
				// would be a destructive partial migration that leaves
				// the gate in an inconsistent state (e.g. only some
				// clients pointed at the hub aggregate, others still
				// on per-daemon URLs after a gate-ON toggle). Reject
				// the flags loudly rather than silently ignoring them.
				if strings.TrimSpace(clientsFlag) != "" || allClients {
					return fmt.Errorf("--reconcile-hub-mode is mutually exclusive with --clients/--all-clients; reconcile walks every (manifest, client) tuple from disk")
				}
				if reconcileMCPFront {
					return fmt.Errorf("--reconcile-hub-mode is mutually exclusive with --reconcile-mcp-front")
				}
				return runReconcileHubMode(cmd, dryRun)
			}
			// Sub-increment 2a (work-items/decisions/2026-07-25-increment2-mcp-
			// front-port-ownership.md): --reconcile-mcp-front is the ONE
			// operator-gated write path that rewrites in-scope client
			// serena/LSP entries from the GUI port to the settings-owned
			// mcp_front.port (the supervisor-managed `mcphub route` front
			// daemon's port) — nothing else in this codebase runs this
			// automatically. --rollback reverses the most recent such run.
			if reconcileMCPFront {
				if server != "" || daemonFilter != "" || all || strings.TrimSpace(clientsFlag) != "" || allClients {
					return fmt.Errorf("--reconcile-mcp-front is mutually exclusive with --server/--daemon/--all/--clients/--all-clients")
				}
				if dryRun {
					return fmt.Errorf("--reconcile-mcp-front does not support --dry-run yet (it always proves route liveness before writing; use --rollback to reverse a run)")
				}
				return runReconcileMCPFront(cmd, rollbackMCPFront)
			}
			// NOTE: the `--rollback requires --reconcile-mcp-front` gate is
			// NOT repeated here — it now runs at the TOP of RunE, before any
			// mode dispatch (see the codex bot PR #588 P2 comment there). A
			// second copy at this depth is unreachable and would re-create
			// the impression that late validation is sufficient.
			// --check: read-only readiness probe. Print the report (blockers +
			// optional advisories) for --server and exit 0 WITHOUT installing,
			// bootstrapping, or mutating anything. Handled BEFORE the bootstrap
			// block so a pure diagnostic never copies the binary or prompts.
			if check {
				if server == "" {
					return fmt.Errorf("--check requires --server")
				}
				if all || (daemonFilter != "" && !noClientConfig) {
					return fmt.Errorf("--check is mutually exclusive with --all/--daemon")
				}
				// --check must report on the SAME client scope the install it
				// previews would use, so an explicitly targeted opt-in client's
				// broken binding is surfaced here instead of only at install time.
				include, err := parseInstallClientsFlag(clientsFlag, allClients)
				if err != nil {
					return err
				}
				rep, rerr := api.CheckServerReadinessByNameWithScope(server, api.AdmissionScope{
					DaemonFilter:           daemonFilter,
					ClientsInclude:         include,
					IncludeAllClients:      allClients,
					SkipClientConfigWrites: noClientConfig,
				})
				if rerr != nil {
					return rerr
				}
				renderReadinessReport(cmd.OutOrStdout(), rep)
				return nil
			}
			// Only ordinary installs bootstrap when mcphub is not on PATH, before
			// API preflight. Project attachments leave native/runtime and existing
			// backend admission to the API and never bootstrap. Ordinary fallback:
			//   1. ~/.local/bin already on PATH — silently copy there
			//      (no registry write, no prompt, non-interactive safe).
			//   2. Interactive terminal — prompt "bootstrap? [Y/n]".
			//   3. Non-interactive without canonical dir on PATH —
			//      return the guidance error (preflight would produce
			//      the same message).
			// Bootstrap can write outside the attempt fence. A keyed install
			// uses the readiness check below to require an existing setup.
			if attempt == nil && !dryRun && projectClient == nil {
				if _, err := exec.LookPath(mcphubShortName); err != nil {
					switch {
					case targetDirOnPath():
						if err := bootstrapWithWindowsCanonicalEntryInput(cmd.Context(), cmd.OutOrStdout(), input); err != nil {
							return err
						}
					default:
						if err := maybeBootstrapInteractivelyWithWindowsCanonicalEntryInput(cmd.Context(), cmd.OutOrStdout(), os.Stdin, input); err != nil {
							return err
						}
					}
				}
			}
			if all {
				if server != "" || daemonFilter != "" {
					return fmt.Errorf("--all is mutually exclusive with --server/--daemon")
				}
				include, err := parseInstallClientsFlag(clientsFlag, allClients)
				if err != nil {
					return err
				}
				bulkOpts := api.InstallAllOpts{
					SeedOverlay:       daemon_env_overlay.SeedInstalledOverlay,
					ClientsInclude:    include,
					IncludeAllClients: allClients,
					DryRun:            dryRun,
					Writer:            cmd.OutOrStdout(),
				}
				var results []api.InstallResult
				if installAllWithOpts != nil {
					results = installAllWithOpts(bulkOpts)
				} else {
					results = a.InstallAllWithOpts(bulkOpts)
				}
				failed := 0
				for _, r := range results {
					if r.Err != nil {
						if err := renderClientConfigSettlementRows(cmd.OutOrStderr(), r.ClientConfigSettlements); err != nil {
							return err
						}
						failed++
						fmt.Fprintf(cmd.OutOrStderr(), "\u2717 %s: %v\n", r.Server, r.Err)
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "\u2713 %s\n", r.Server)
					}
				}
				if failed > 0 {
					return fmt.Errorf("%d of %d install(s) failed", failed, len(results))
				}
				return nil
			}
			if server == "" {
				return fmt.Errorf("--server is required")
			}
			// Readiness report — surface the already-built actionable findings
			// BEFORE the install mutates anything (the --check-only branch ran
			// earlier, pre-bootstrap). This runs AFTER bootstrap so the
			// `mcphub binary` requirement reflects the just-bootstrapped state.
			// Print blockers (with guided fixes) and STOP if any; print
			// unset-optional-secret advisories and PROCEED to install.
			// Parse the client selection BEFORE readiness: readiness must
			// validate the bindings this very install will apply, not the
			// default-install set. An explicitly targeted opt-in client (e.g.
			// `--clients cursor`) whose binding the planner rejects has to show
			// up as a readiness blocker, not as a surprise install failure.
			include, err := parseInstallClientsFlag(clientsFlag, allClients)
			if err != nil {
				return err
			}
			rep, rerr := api.CheckServerReadinessByNameWithScope(server, api.AdmissionScope{
				DaemonFilter:           daemonFilter,
				ClientsInclude:         include,
				IncludeAllClients:      allClients,
				SkipClientConfigWrites: noClientConfig,
			})
			if rerr != nil {
				return rerr
			}
			if blocked := renderReadinessReport(installOut, rep); blocked {
				return fmt.Errorf("%s is not ready to install — fix the blocker(s) above (or run `mcphub install --server %s --check` to re-print them)", server, server)
			}
			opts := api.InstallOpts{
				Server:                 server,
				ExpectedManifestHash:   expectedManifestHash,
				SeedOverlay:            daemon_env_overlay.SeedInstalledOverlay,
				DaemonFilter:           daemonFilter,
				ClientsInclude:         include,
				IncludeAllClients:      allClients,
				SkipClientConfigWrites: noClientConfig,
				DryRun:                 dryRun,
				Writer:                 cmd.OutOrStdout(),
				GUIPort:                resolveInstallGUIPort(),
				ProjectClientCreate:    projectClient,
			}
			if attempt != nil {
				opts.Writer = io.Discard
				settlement, _, directReceipt, installErr := appinstall.ServerWithAttempt(cmd.Context(), a, opts, attempt)
				receipt, err = cliInstallAttemptReceipt(settlement, directReceipt, installErr)
				return err
			}
			settlement, installErr := api.NewCommandCoordinator(a).Install(cmd.Context(), opts)
			if renderErr := renderCommandSettlement(cmd.OutOrStdout(), settlement); renderErr != nil {
				return renderErr
			}
			return installErr
		},
	}
	c.Flags().StringVar(&server, "server", "", "server name (matches servers/<name>/manifest.yaml)")
	c.Flags().StringVar(&attemptGeneration, "attempt-generation", "", "free generation read by install attempt status")
	c.Flags().StringVar(&attemptKey, "attempt-key", "", "new 32-character lowercase hex key for a single install attempt")
	c.Flags().StringVar(&expectedManifestHash, "expected-hash", "", "exact manifest SHA-256 required for a keyed install")
	c.Flags().BoolVar(&jsonReceipt, "json", false, "write the original keyed install receipt as JSON")
	c.Flags().StringVar(&daemonFilter, "daemon", "", "install only this daemon (+ its client bindings); omit to install all")
	c.Flags().StringVar(&clientsFlag, "clients", "", "comma-separated subset of clients (default: claude-code,codex-cli)")
	c.Flags().StringVar(&projectClientRoot, "project-client-root", "", "existing project root for a prospective Codex attachment")
	c.Flags().StringVar(&projectClientEntry, "project-client-entry", "", "logical project MCP entry")
	c.Flags().StringVar(&projectClientPolicy, "project-client-policy-source", "", "inherited-global or native-defaults")
	c.Flags().BoolVar(&createProjectClient, "create-project-client", false, "positively apply the exact previewed project attachment")
	c.Flags().StringVar(&projectClientDigest, "project-client-plan-sha256", "", "exact preview plan digest required for apply")
	c.Flags().StringVar(&rollbackProjectClient, "rollback-project-client", "", "exact project attachment generation to receive or restore")
	c.Flags().BoolVar(&applyProjectClientRollback, "apply-project-client-rollback", false, "positively apply the exact received project attachment inverse")
	c.Flags().BoolVar(&allClients, "all-clients", false, "install into every client binding declared by the manifest")
	c.Flags().BoolVar(&noClientConfig, "no-client-config", false, "materialize the selected server daemon(s) without reading or writing MCP client configs")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "print planned actions without making changes")
	c.Flags().BoolVar(&all, "all", false, "install every manifest under servers/")
	c.Flags().BoolVar(&reconcileHubMode, "reconcile-hub-mode", false,
		"run the bidirectional hub-endpoint reconciler against the current gui_server.hub_endpoint_enabled setting; "+
			"rewrites every client config to/from the mcphub-hub aggregate entry. "+
			"Run AFTER flipping the Settings toggle and restarting the hub.")
	c.Flags().BoolVar(&reconcileMCPFront, "reconcile-mcp-front", false,
		"rewrite in-scope client serena/LSP entries to the settings-owned mcp_front.port "+
			"(the supervisor-managed `mcphub route` front daemon), instead of the GUI's own port. "+
			"Fails closed unless a LIVE SUPERVISOR is serving mcp_front.port through its built-in "+
			"route daemon: a hand-started `mcphub route` answers the readiness probe but nothing "+
			"restarts it, so start `mcphub supervise` (or enable autostart) first. "+
			"Combine with --rollback to reverse the most recent run.")
	c.Flags().BoolVar(&rollbackMCPFront, "rollback", false,
		"with --reconcile-mcp-front: reverse the most recent reconcile-mcp-front run "+
			"(restores serena entries from their captured backups; removes/restores LSP router entries).")
	c.Flags().BoolVar(&upgrade, "upgrade", false,
		"apply the currently-running admitted Windows Product through the managed supervisor transaction: "+
			"stage/admit its sole VERSIONINFO and SHA-256 identity, persist pre-settlement recovery, release the prior fleet, promote the canonical product then exact-owned tasks, retire an admitted legacy adapter, prove successor readiness and cleanup, and read back upgrade-receipt-v3 before the committed event. "+
			"Requires daemon-bearing supervisor intent and refuses fresh/legacy/unwired states before mutation. "+
			"Run from a build.ps1 product binary, never from the canonical path.")
	c.Flags().BoolVar(&terminateGUIForUpgrade, "terminate-gui-for-upgrade", false,
		"with --upgrade only: after a held upgrade fence and exact identity checks, force-exit the incumbent GUI/tray; this may lose unsaved GUI-only work")
	c.Flags().BoolVar(&stopGUIOwnedFleetForUpgrade, "stop-gui-owned-fleet-for-upgrade", false,
		"with --upgrade and --terminate-gui-for-upgrade only: permit a verified GUI-child Job-bound supervisor fleet stop after V3 recovery preimage readback")
	c.Flags().BoolVar(&check, "check", false,
		"print the readiness report for --server (missing dependencies/launchers as blockers, "+
			"unset optional secrets as advisories) and exit WITHOUT installing or mutating anything")
	c.AddCommand(newInstallAttemptCmd())
	return c
}

func newInstallAttemptCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "attempt", Short: "Read or acknowledge a recorded install attempt"}
	var statusServer, ackServer string
	status := &cobra.Command{
		Use:   "status",
		Short: "Read the current install attempt as JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name := strings.TrimSpace(statusServer)
			if name == "" {
				return errors.New("--server is required")
			}
			state, err := api.ReadInstallAttempt(cmd.Context(), name)
			if err != nil {
				return cliInstallAttemptError(err)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(state)
		},
	}
	status.Flags().StringVar(&statusServer, "server", "", "server name")
	ack := &cobra.Command{
		Use:   "ack",
		Short: "Acknowledge the exact install outcome using JSON from stdin",
		Long:  "Pass the verified receipt JSON or the exact observed identity and result with review set to true. The server name is supplied via --server.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name := strings.TrimSpace(ackServer)
			if name == "" {
				return errors.New("--server is required")
			}
			// The acknowledgment has only fixed-size identifiers, enums and a
			// boolean, with room for a formatted JSON document.
			const maxAcknowledgmentBytes = 4096
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxAcknowledgmentBytes+1))
			var acknowledgment api.InstallAttemptAcknowledgment
			if err != nil || len(raw) > maxAcknowledgmentBytes || json.Unmarshal(raw, &acknowledgment) != nil {
				return errors.New("invalid acknowledgment JSON on stdin")
			}
			state, err := api.AcknowledgeInstallAttempt(cmd.Context(), name, acknowledgment)
			if err != nil {
				return cliInstallAttemptError(err)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(state)
		},
	}
	ack.Flags().StringVar(&ackServer, "server", "", "server name")
	cmd.AddCommand(status, ack)
	return cmd
}

func cliInstallAttemptReceipt(settlement api.CommandSettlementV1, receipt *api.InstallAttemptReceipt, err error) (*api.InstallAttemptReceipt, error) {
	if finalizationErr := appinstall.VerifiedAttemptFinalizationError(settlement, err); finalizationErr != nil {
		return nil, finalizationErr
	}
	if settlement.CommitState == api.CommandCommitStateCommittedUnverified {
		return nil, errors.New("installation changes were applied but verification is incomplete; read the attempt status before trying again")
	}
	if err != nil || receipt == nil {
		return nil, cliInstallAttemptError(err)
	}
	return receipt, nil
}

func cliInstallAttemptError(err error) error {
	for _, safe := range []error{
		api.ErrInstallAttemptInvalid, api.ErrInstallAttemptStale, api.ErrInstallAttemptProtected,
		api.ErrInstallAttemptBusy, api.ErrInstallAttemptUnavailable, api.ErrInstallAttemptUnsettled,
		api.ErrManifestHashMismatch, context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, safe) {
			return fmt.Errorf("%w; read the attempt status before trying again", safe)
		}
	}
	return errors.New("install attempt did not return a confirmed result; read the attempt status before trying again")
}

// renderReadinessReport prints a server's readiness report to w and reports
// whether any BLOCKING requirement (non-optional + not OK) is present.
//
// Surfacing contract (install-and-it-works Area 2, Phase 1):
//   - BLOCKERS (non-optional unmet) print with their guided Fix; the caller
//     hard-stops the install when blocked is true.
//   - OPTIONAL unmet (e.g. an unset `secret:` ref) print as a NON-BLOCKING
//     advisory and the install PROCEEDS. The Optional flag is the single owner
//     of "does this block" — this render never flips an optional requirement
//     into a blocker (the SECRETS-OPTIONAL invariant).
//
// Security: Reason/Fix are rendered VERBATIM. They are already path-redacted at
// the source (CheckServerReadiness builds them via redactErrorDetail / basename
// normalization), and a `secret:` requirement names only the KEY, never a value
// — so the render must not re-derive or reformat them in a way that bypasses
// that redaction.
func renderReadinessReport(w io.Writer, rep *api.ReadinessReport) (blocked bool) {
	if rep == nil {
		return false
	}
	var blockers, advisories []api.ReadinessRequirement
	for _, r := range rep.Requirements {
		if r.OK {
			continue
		}
		if r.Optional {
			advisories = append(advisories, r)
		} else {
			blockers = append(blockers, r)
		}
	}

	if len(blockers) > 0 {
		fmt.Fprintf(w, "%s is not ready to install — %d blocker(s):\n", rep.Server, len(blockers))
		for _, r := range blockers {
			fmt.Fprintf(w, "  ✗ %s", r.Name)
			if r.Reason != "" {
				fmt.Fprintf(w, ": %s", r.Reason)
			}
			fmt.Fprintln(w)
			if r.Fix != "" {
				fmt.Fprintf(w, "      Fix: %s\n", r.Fix)
			}
		}
	}

	if len(advisories) > 0 {
		fmt.Fprintf(w, "%s — %d optional item(s) not set (install will proceed without them):\n", rep.Server, len(advisories))
		for _, r := range advisories {
			fmt.Fprintf(w, "  ℹ %s", r.Name)
			if r.Reason != "" {
				fmt.Fprintf(w, ": %s", r.Reason)
			}
			fmt.Fprintln(w)
			if r.Fix != "" {
				fmt.Fprintf(w, "      %s\n", r.Fix)
			}
		}
	}

	if len(blockers) == 0 && len(advisories) == 0 {
		fmt.Fprintf(w, "%s is ready to install.\n", rep.Server)
	}

	return len(blockers) > 0
}

// runReconcileHubMode reads the current gate state from
// gui-preferences.yaml, builds the full-reconcile plan via
// BuildHubReconcilePlan, and applies it via
// ApplyHubReconcileInOrder. On DryRun, prints the plan without
// touching any client config.
//
// codex bot phase5 r3 P1 closure on PR #160 — the install flow
// must invoke the reconciler explicitly; without this entry point
// the Phase 5 Settings toggle would be a no-op.
func runReconcileHubMode(cmd *cobra.Command, dryRun bool) error {
	a := api.NewAPIWithSerenaPreparation(newSerenaPreparationAssembly())
	// 1. Read current gate state. False = OFF (default) → restore
	//    per-daemon entries + remove the aggregate. codex bot phase5
	//    r7 P2 closure on PR #160: a corrupt settings.yaml must NOT
	//    silently degrade to gate-OFF (which would tear down every
	//    mcphub-hub entry). Read errors are fatal here; only a
	//    genuinely missing file is treated as "first-run gate OFF".
	gateOn, gErr := readHubEndpointGateForReconcile()
	if gErr != nil {
		return fmt.Errorf("reconcile: gate state unreadable; refusing to default to OFF (would tear down mcphub-hub entries): %w", gErr)
	}

	// Issue #161 P2 closure (concurrency lane + endpoint/tokens
	// TOCTOU): acquire hub-mcp.lock for the WHOLE snapshot-to-apply
	// transaction. Two effects:
	//
	//   1. Concurrent reconciles serialize. One reconcile in gate-ON
	//      mode applies AddReplace, the next one waits, then applies
	//      its plan against the now-consistent snapshot. Pre-lock,
	//      AddReplace + Remove phases could interleave producing
	//      half-converged client configs that only re-run fixes.
	//   2. Endpoint / tokens cannot be mutated by a sibling
	//      regenerate-token / regenerate-instance-id during the
	//      reconcile transaction. Pre-lock, the snapshot loaded at
	//      step 2 could be stale by step 5 (apply) — clients would
	//      get 401s after a "successful" reconcile.
	//
	// Bot r1 P2 closure (PR #168): acquire the lock ONLY when
	// needed. AcquireHubMcpLock calls DaemonStateDir which creates
	// the state-dir on first run; pre-acquiring on every reconcile
	// invocation regresses the gate-OFF dry-run "no state side
	// effects" property that PR #160 r11 P3 carefully protected.
	//
	// Lock matrix:
	//   - gate-ON (any path): needs lock — endpoint/tokens snapshot
	//     must be consistent with the apply.
	//   - gate-OFF apply: needs lock — apply writes client configs
	//     that must serialize against concurrent reconciles.
	//   - gate-OFF dry-run: NO lock — reads nothing, applies nothing,
	//     so a state-dir creation here would be a behavior regression.
	if gateOn || !dryRun {
		lk, lockErr := api.AcquireHubMcpLock()
		if lockErr != nil {
			return fmt.Errorf("reconcile: acquire hub-mcp.lock: %w", lockErr)
		}
		defer func() { _ = lk.Unlock() }()
	}

	// 2. Load endpoint + tokens for plan header inputs (URL +
	//    Headers in the gate-ON branch). Read tokens from disk via
	//    ReloadHubTokens so a cold CLI process sees the table.
	//
	// codex bot phase5 r4 P1 closure on PR #160: in gate-ON mode,
	// endpoint and tokens are LOAD-BEARING inputs — Port and
	// InstanceID build the URL + X-Mcphub-Instance-Id header,
	// Tokens[client] builds the X-Mcphub-Hub-Token header. If any
	// of these are missing/corrupt, the planner would silently
	// produce `http://127.0.0.1:0/...` URLs and empty auth headers,
	// writing broken configs across every client. Fail fast and
	// tell the operator to start the hub at least once (which
	// generates endpoint.json + tokens.json) before re-running
	// the gate-ON reconcile.
	//
	// Both apply modes require admission before reading tokens or building
	// the plan. Only gate-ON uses the endpoint in its plan, and gate-OFF
	// dry-run neither loads it nor acquires the Hub lock.
	var endpoint api.HubEndpoint
	var epErr, ackErr error
	if !dryRun {
		var missing bool
		endpoint, missing, epErr = api.LoadHubEndpointForLegacyMutationLocked()
		if epErr != nil && !missing {
			var fieldsErr *api.HubEndpointFieldDecodeError
			if gateOn || !errors.As(epErr, &fieldsErr) {
				return fmt.Errorf("reconcile: load endpoint before apply: %w", epErr)
			}
			// Per-daemon restoration has no dependency on these fields.
			// Retain the decode error for the final reconcile report.
			ackErr = fmt.Errorf("clear hub reconcile pending: %w", epErr)
		}
	}

	var tokens api.HubTokenTable
	if gateOn {
		if dryRun {
			endpoint, epErr = api.LoadHubEndpoint()
		}
		if epErr != nil {
			return fmt.Errorf("gate-ON reconcile requires hub-mcp.endpoint.json (start the hub at least once to generate it): %w", epErr)
		}
		var tokErr error
		tokens, tokErr = api.ReloadHubTokens()
		if endpoint.Port == 0 {
			return fmt.Errorf("gate-ON reconcile requires the hub to have bound at least once (endpoint.Port=0); start the hub then rerun")
		}
		if endpoint.InstanceID == "" {
			return fmt.Errorf("gate-ON reconcile requires a populated endpoint.InstanceID (corrupt endpoint state?); restart the hub or run `mcphub hub-mcp regenerate-instance-id`")
		}
		if tokErr != nil {
			return fmt.Errorf("gate-ON reconcile requires hub-mcp-tokens.json: %w", tokErr)
		}
		// codex deep-sec phase5 r11 P1 closure on PR #160 (protocol
		// lane): the state-file fail-fast above does not prove the
		// listener is actually up. A stale endpoint.json from a
		// previous hub run passes every check, and the reconcile
		// rewrites every client config to `http://127.0.0.1:<stale>
		// /clients/<id>/mcp` even though nothing is listening. Probe
		// the hub via the non-mutating HEAD /internal/reload-tokens
		// (added in r10) — only the live hub responds 204 to an
		// authenticated probe, so a stranger service or stale port
		// fails closed.
		if !hubProbeAlive(cmd, endpoint.Port) {
			return fmt.Errorf("gate-ON reconcile requires the hub-mcp listener to be live on port %d; start `mcphub gui` (with hub_endpoint_enabled=true in Settings) before running reconcile", endpoint.Port)
		}
	}

	// 3. Collect manifests for currently-installed servers.
	//
	// codex bot phase5 r6 P1 closure on PR #160 (initial fix):
	// switched from Scan().Entries to ManifestList because Scan
	// returns empty after gate-ON migration (clients hold
	// `mcphub-hub` only). ManifestList enumerates the on-disk +
	// embedded manifest registry.
	//
	// codex bot phase5 r8 P1 closure on PR #160 (refinement):
	// ManifestList alone over-includes — it returns EVERY shipped
	// manifest (including templates the user never installed). In
	// gate-OFF mode, that writes per-daemon AddReplace ops for
	// servers the user never ran, polluting client configs with
	// dead localhost URLs. Intersect ManifestList with install
	// signals from either legacy scheduler rows or v0.6
	// supervisor-intent daemon rows. Fresh supervisor-owned installs
	// deliberately have no per-daemon scheduler tasks, so
	// supervisor-intent `Daemons[].server` is now an equivalent
	// "the user ran `mcphub install --server X`" signal.
	supervisorInstalledServers, siErr := supervisorIntentManagedServerSignals()
	if siErr != nil {
		return fmt.Errorf("read supervisor-intent installed servers: %w", siErr)
	}
	tasks, tErr := a.ListManagedTasks()
	if tErr != nil && !api.SchedulerUnavailableError(tErr) {
		return fmt.Errorf("list managed tasks: %w", tErr)
	}
	// codex bot phase5 r16 P1 closure on PR #160: do NOT derive the
	// installed-server set from `ParseManagedTaskName(task.Name)`.
	// ParseManagedTaskName splits on the LAST hyphen, so a daemon
	// name that contains '-' (e.g. `mcp-language-server` with
	// daemon `vscode-css`) parses as server=`mcp-language-server-vscode`
	// + daemon=`css` — the wrong attribution drops the real server
	// from the installed set, and reconcile skips that manifest
	// entirely.
	//
	// Build a normalized scheduler-task set, then walk every
	// manifest and check whether ANY of its expected task names
	// (`mcp-local-hub-<server>-<daemon>` for each daemon) is
	// registered. This is manifest-aware so hyphenated daemon
	// names work end-to-end.
	//
	// Pre-filter the task set to exclude known non-per-server
	// task families up-front. The most important one is
	// `mcp-local-hub-workspace-weekly-refresh`
	// (api.WeeklyRefreshTaskName): a manifest named "workspace"
	// with any daemon would falsely match against the per-server
	// `<server>-weekly-refresh` lookup in
	// manifestHasScheduledDaemon. Excluding it here keeps the
	// helper purely structural (byte-exact map lookup) without
	// requiring it to know about hub-wide task names.
	scheduledTasks := map[string]bool{}
	for _, t := range tasks {
		normalized := strings.TrimPrefix(t.Name, "\\")
		// v0.6 Phase D: the `\mcp-local-hub-watchdog` skip was dropped with
		// the watchdog engine. A leftover watchdog (or the liveness) task
		// cannot false-match a real manifest's `<server>-<daemon>` lookup in
		// manifestHasScheduledDaemon, so no per-task skip is needed for them.
		if normalized == api.WeeklyRefreshTaskName {
			continue
		}
		if api.IsLazyProxyTaskName(normalized) {
			continue
		}
		scheduledTasks[normalized] = true
	}
	names, mlErr := a.ManifestList()
	if mlErr != nil {
		return fmt.Errorf("list manifests: %w", mlErr)
	}
	var manifests []config.ServerManifest
	for _, name := range names {
		yaml, gErr := a.ManifestGet(name)
		if gErr != nil {
			if errors.Is(gErr, os.ErrNotExist) {
				continue // benign list-window race
			}
			return fmt.Errorf("read manifest %q: %w", name, gErr)
		}
		m, pErr := config.ParseManifest(strings.NewReader(yaml))
		if pErr != nil {
			return fmt.Errorf("parse manifest %q: %w", name, pErr)
		}
		if !manifestHasInstallSignal(m, scheduledTasks, supervisorInstalledServers) {
			continue // not installed on this machine
		}
		manifests = append(manifests, *m)
	}

	plan, pErr := api.BuildHubReconcilePlan(manifests, endpoint, tokens, api.HubReconcileOpts{GateOn: gateOn})
	if pErr != nil {
		return fmt.Errorf("build reconcile plan: %w", pErr)
	}

	mode := "OFF (restore per-daemon URLs)"
	if gateOn {
		mode = "ON (route every client via http://127.0.0.1:<hub-port>/clients/<id>/mcp)"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Reconcile mode: gate %s\nPlan: %d op(s)\n", mode, len(plan))
	for _, op := range plan {
		fmt.Fprintf(cmd.OutOrStdout(), "  %s  client=%s  entry=%s  url=%s\n",
			op.Action, op.Client, op.EntryName, op.URL)
	}
	if dryRun {
		fmt.Fprintln(cmd.OutOrStdout(), "(--dry-run: no client config touched)")
		return nil
	}

	report := api.ApplyHubReconcileInOrder(plan)
	for _, ok := range report.Succeeded {
		fmt.Fprintf(cmd.OutOrStdout(), "✓ %s\n", ok)
	}
	// codex bot phase5 r4 P2 closure on PR #160: surface Skipped
	// clients to the operator. The reconciler skips clients whose
	// adapter requires fields the hub planner does not provide
	// (currently antigravity needs Relay{Server,Daemon,ExePath}).
	// Without this loop the operator gets a silent "success" verdict
	// while those clients remain on stale config. Stderr + a "manual
	// reinstall" hint keeps the operator-facing signal honest.
	for _, sk := range report.Skipped {
		fmt.Fprintf(cmd.OutOrStderr(),
			"⚠ %s: skipped (adapter not supported by hub reconciler — run `mcphub install --server <name> --clients %s` manually)\n",
			sk, sk)
	}
	for _, f := range report.Failed {
		fmt.Fprintf(cmd.OutOrStderr(), "✗ %s (%s): %s\n", f.Client, f.Phase, f.Err)
	}
	if len(report.Failed) > 0 {
		return fmt.Errorf("%d client reconcile failure(s) — see stderr; rerun to converge",
			len(report.Failed))
	}
	// A pending endpoint may need a write. Recheck its current record under
	// hub-mcp.lock after client application so a new witness is preserved.
	if endpoint.ReconcilePending {
		ackErr = api.ClearHubReconcilePendingLocked()
	}
	if ackErr != nil {
		return fmt.Errorf("client configs reconciled, but durable reconcile state could not be cleared: %w", ackErr)
	}
	return nil
}

// manifestHasScheduledDaemon returns true iff at least one daemon
// declared in the manifest has a corresponding scheduler task in the
// supplied set. The expected task-name shape for a daemon is
// `mcp-local-hub-<server>-<daemon>` and (for per-server weekly
// refresh) `mcp-local-hub-<server>-weekly-refresh`. codex bot phase5
// r16 P1 closure on PR #160: use manifest-aware membership instead
// of ParseManagedTaskName, which splits on the last hyphen and
// mis-attributes daemons whose names contain '-' (e.g. `vscode-css`).
//
// `scheduledTasks` keys are the normalized form (leading `\` already
// trimmed by the caller in runReconcileHubMode). The check is byte-
// exact, no parsing, so hyphenated server AND hyphenated daemon
// names compose cleanly.
func manifestHasScheduledDaemon(m *config.ServerManifest, scheduledTasks map[string]bool) bool {
	const prefix = "mcp-local-hub-"
	for _, d := range m.Daemons {
		if scheduledTasks[prefix+m.Name+"-"+d.Name] {
			return true
		}
		// Per-server weekly-refresh task is also a valid signal
		// of installation. The CLI install path creates one
		// `mcp-local-hub-<server>-weekly-refresh` per server.
		if scheduledTasks[prefix+m.Name+"-weekly-refresh"] {
			return true
		}
	}
	return false
}

func manifestHasInstallSignal(m *config.ServerManifest, scheduledTasks map[string]bool, supervisorInstalledServers map[string]struct{}) bool {
	if m == nil {
		return false
	}
	if _, ok := supervisorInstalledServers[m.Name]; ok {
		return true
	}
	return manifestHasScheduledDaemon(m, scheduledTasks)
}

// readHubEndpointGateForReconcile returns the persisted gate state
// for the reconcile path. Distinct semantics from the gui-package
// helper readHubEndpointGateFromSettings (internal/gui/hub_listener.go),
// which silently defaults to false on every read/parse error so the
// hub-listener stays OFF when settings are unhealthy:
//
// codex bot phase5 r7 P2 closure on PR #160: --reconcile-hub-mode
// performs broad destructive rewrites (gate-OFF removes the
// `mcphub-hub` aggregate from every client). Silently defaulting
// to OFF when the settings file is corrupt could trigger that
// tear-down without operator intent. Distinguish:
//
//   - File missing: treat as gate OFF (default for a first-run
//     system that hasn't written settings.yaml yet — the reconcile
//     is a no-op because there's nothing to tear down).
//   - File present but unreadable / unparseable: fail with error.
//     Operator must repair or delete settings.yaml.
//   - File present, parseable, but EMPTY (zero-byte or whitespace-
//     only): fail with error. codex deep-sec phase5 r11 P2 closure
//     on PR #160 (concurrency lane): a zero-byte read could indicate
//     a torn write from a concurrent SettingsSet, and yaml.Unmarshal
//     returns nil for empty input — without this check we'd silently
//     default to gate-OFF and apply a destructive teardown.
//   - File present, parseable, key absent: treat as gate OFF (default
//     when the operator has never toggled the gate). codex bot phase5
//     r15 P2 closure on PR #160 raised the concern that a partial
//     write could parse as "key absent" — that race is now mitigated
//     by SettingsSetIn's tempfile+rename atomic-write path (added in
//     the same r15 commit), so cross-process readers see EITHER the
//     pre-write file (with the prior value) OR the post-write file
//     (with the new value), never a partial-truncate in between.
//   - File present and parseable with content: use the persisted value.
func readHubEndpointGateForReconcile() (bool, error) {
	path := api.SettingsPath()
	data, err := api.ReadStateFileInodeAnchored(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			parent := filepath.Dir(path)
			if info, statErr := os.Lstat(parent); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					return false, nil
				}
				return false, fmt.Errorf("settings parent %s unreadable: %w", parent, statErr)
			} else if !info.IsDir() {
				return false, fmt.Errorf("settings parent %s is not a directory", parent)
			}
			return false, nil
		}
		return false, fmt.Errorf("read settings %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return false, fmt.Errorf("settings %s is empty (concurrent write in progress, or file corrupted); refusing to default to OFF — wait for the writer to finish, or repair the file, then retry", path)
	}
	raw := map[string]string{}
	if uerr := yaml.Unmarshal(data, &raw); uerr != nil {
		return false, fmt.Errorf("parse settings %s (delete or repair before retrying reconcile): %w", path, uerr)
	}
	return raw["gui_server.hub_endpoint_enabled"] == "true", nil
}

func parseInstallClientsFlag(clientsFlag string, allClients bool) ([]string, error) {
	if allClients && strings.TrimSpace(clientsFlag) != "" {
		return nil, fmt.Errorf("--clients is mutually exclusive with --all-clients")
	}
	if strings.TrimSpace(clientsFlag) == "" {
		return nil, nil
	}
	parts := strings.Split(clientsFlag, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

// maybeBootstrapInteractively asks the user whether to bootstrap mcphub to
// ~/.local/bin when it is not yet on PATH. Returns nil if the user says yes
// (and bootstrap succeeds) or no-ops with a guidance error when the user
// declines. In non-terminal contexts it returns nil immediately; the API
// preflight check will then surface the "not on PATH" error with the same
// guidance, so automation never has its PATH mutated out from under it.
func maybeBootstrapInteractively(w io.Writer, in *os.File) error {
	return maybeBootstrapInteractivelyWithWindowsCanonicalEntryInput(context.Background(), w, in, windowsCanonicalEntryCommandInput{})
}

func maybeBootstrapInteractivelyWithWindowsCanonicalEntryInput(ctx context.Context, w io.Writer, in *os.File, input windowsCanonicalEntryCommandInput) error {
	if !term.IsTerminal(int(in.Fd())) {
		return nil
	}
	fmt.Fprintf(w, "%s not found on PATH. Bootstrap to ~/.local/bin? [Y/n] ", mcphubShortName)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return fmt.Errorf("read prompt response: %w", err)
	}
	answer := strings.TrimSpace(line)
	if answer == "" || strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes") {
		return bootstrapWithWindowsCanonicalEntryInput(ctx, w, input)
	}
	return fmt.Errorf("%s not found on PATH — run `mcphub setup` once to install to ~/.local/bin and register in PATH", mcphubShortName)
}

// ---------------------------------------------------------------------------
// `mcphub install --upgrade` — bug-bash A7 minimal closure (#4).
// ---------------------------------------------------------------------------

var (
	// upgradeExecutableFn / upgradeTargetPathFn carry the canonical-
	// path comparison for the self-replace guard. Tests inject any
	// path pair to drive the refusal branch without filesystem state.
	upgradeExecutableFn func() (string, error)
	upgradeTargetPathFn func() (string, error)
)

func runInstallUpgradePreflightGuards(cmd *cobra.Command) (curExe, target string, err error) {
	errOut := cmd.ErrOrStderr()
	a := api.NewAPIWithSerenaPreparation(newSerenaPreparationAssembly())

	curExe, target, err = resolveUpgradeSelfPaths()
	if err != nil {
		return "", "", fmt.Errorf("resolve self-replace guard paths: %w", err)
	}
	if upgradeIsSelfReplace(curExe, target) {
		return "", "", fmt.Errorf(
			"refusing to --upgrade from the canonical binary at %s "+
				"(current executable %s resolves to the same file via path or symlink/junction/short-name alias): "+
				"the running image cannot replace itself on Windows. "+
				"Build a new Windows product binary with `pwsh ./build.ps1` and run "+
				"`.\\bin\\mcphub.exe install --upgrade` "+
				"from the build directory instead.",
			target, curExe)
	}

	if runtime.GOOS == "windows" {
		version := upgradeBuildVersion()
		if version == "dev" || version == "" {
			return "", "", fmt.Errorf(
				"refusing to --upgrade from a dev-build binary at %s: "+
					"current executable was built without the build scripts' ldflags "+
					"(version=%q, expected a semver like \"0.4.0\"). "+
					"Windows product binaries must also pass the PE subsystem admission gate. "+
					"Recovery: rebuild via `pwsh ./build.ps1`, then "+
					"run `./bin/mcphub.exe install --upgrade` from the build directory.",
				curExe, version)
		}
	}
	if upgradeGUIRequested(cmd) {
		// The Windows fenced adapter proves and settles the exact GUI generation.
		// All other preflight gates above remain unchanged.
		return curExe, target, nil
	}

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	defer func() {
		if ctxErr := ctx.Err(); ctxErr != nil {
			curExe, target = "", ""
			if !errors.Is(err, ctxErr) {
				err = errors.Join(err, ctxErr)
			}
		}
	}()

	guiTargets := []string{target}
	if runtime.GOOS == "windows" {
		// Both admitted layouts use the V1 executable paths. Keep checking
		// the launcher when the transaction owner must rule on the target.
		targets, projectionErr := binaryadmission.CanonicalEntryTargetsV1(target)
		if projectionErr != nil {
			fmt.Fprintf(errOut, "⚠ GUI Product path detection failed (best-effort): %v\n", projectionErr)
		} else {
			guiTargets = append(guiTargets, targets.ProductPath)
		}
	}
	guiProcs, guiErr := findRunningGUIsOnTargetContext(ctx, a, guiTargets...)
	if ctxErr := ctx.Err(); ctxErr != nil {
		if guiErr == nil {
			guiErr = ctxErr
		}
		return "", "", guiErr
	}
	if guiErr != nil {
		// Best-effort: the promotion owner still detects a held canonical image
		// lock if process enumeration is unavailable.
		fmt.Fprintf(errOut, "⚠ GUI detection failed (best-effort): %v\n", guiErr)
	} else if len(guiProcs) > 0 {
		pids := make([]string, 0, len(guiProcs))
		for _, p := range guiProcs {
			pids = append(pids, fmt.Sprintf("%d", p.PID))
		}
		return "", "", fmt.Errorf(
			"refusing to --upgrade with a running mcphub GUI (checked paths: %s; "+
				"PIDs: %s). The GUI process holds the binary file lock; "+
				"the transactional promotion cannot proceed while that lock is held. "+
				"This preflight runs before fleet or canonical mutation. "+
				"Recovery: use Quit in the tray menu or run `mcphub quit`, then "+
				"rerun `./mcphub install --upgrade`",
			strings.Join(guiTargets, ", "), strings.Join(pids, ", "))
	}
	return curExe, target, nil
}

func upgradeGUIRequested(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Flags().Lookup("terminate-gui-for-upgrade") == nil {
		return false
	}
	requested, err := cmd.Flags().GetBool("terminate-gui-for-upgrade")
	return err == nil && requested
}

func upgradeGUIOwnedFleetStopRequested(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Flags().Lookup("stop-gui-owned-fleet-for-upgrade") == nil {
		return false
	}
	requested, err := cmd.Flags().GetBool("stop-gui-owned-fleet-for-upgrade")
	return err == nil && requested
}

// findRunningGUIsOnTargetFn lets tests return process rows without probing
// the live OS. The default is api.ListMatchingProcessesContext.
var findRunningGUIsOnTargetFn func(target string) ([]api.ProcessInfo, error)

// upgradeBuildVersionFn is the production seam for the dev-build
// guard. Tests stub it to return a valid semver so the guard does
// NOT fire from `go test` (which inherits version="dev" from the
// non-ldflag'd test build). nil = consult buildinfo.Get().
var upgradeBuildVersionFn func() string

// upgradeBuildVersion routes through the test seam if set, else
// returns the buildinfo-store version. Centralized here so the guard
// in the upgrade preflight has a single call site to mock.
func upgradeBuildVersion() string {
	if upgradeBuildVersionFn != nil {
		return upgradeBuildVersionFn()
	}
	v, _, _ := buildinfo.Get()
	return v
}

// findRunningGUIsOnTargetContext enumerates running mcphub.exe processes
// whose image matches one of the target paths AND whose first non-image argv
// element is "gui" (or no args at all — the no-arg launch, i.e. an
// Explorer double-click OR a bare `mcphub` typed at a terminal, both
// of which cmd/mcphub/main.go shouldAutoLaunchGUI routes to gui).
//
// Returns ([], nil) on POSIX (the GUI lives only on Windows
// builds; the install --upgrade flow on POSIX is mostly a
// developer path).
//
// Tests can stub findRunningGUIsOnTargetFn to bypass wmic.
func findRunningGUIsOnTargetContext(ctx context.Context, a *api.API, targets ...string) ([]api.ProcessInfo, error) {
	if ctx == nil {
		return nil, errors.New("GUI process inventory context required")
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(api.ErrProbeTimeout, err)
	}
	var matched []api.ProcessInfo
	if findRunningGUIsOnTargetFn != nil {
		for _, target := range targets {
			procs, err := findRunningGUIsOnTargetFn(target)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, errors.Join(api.ErrProbeTimeout, ctxErr, err)
			}
			if err != nil {
				return nil, err
			}
			matched = append(matched, procs...)
		}
		return matched, nil
	}
	procs, err := a.ListMatchingProcessesContext(ctx, []string{"mcphub.exe"})
	if err != nil {
		return nil, err
	}
	for _, p := range procs {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(api.ErrProbeTimeout, err)
		}
		for _, target := range targets {
			if cmdlineIsGUIOnTarget(p.Cmdline, target) {
				matched = append(matched, p)
				break
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(api.ErrProbeTimeout, err)
	}
	return matched, nil
}

// cmdlineIsGUIOnTarget reports whether a wmic/PowerShell
// CommandLine string represents a `mcphub.exe gui` invocation
// whose image is the same file as target.
//
// Match strategy (codex bot r2-r4 closures on PR #188):
//
//  1. Try case-insensitive prefix match: cmdline starts with
//     `target` (literal path). Handles the common case and
//     target paths containing spaces (r2/r3 closures).
//  2. If prefix match fails, extract the image path from
//     cmdline (everything up to the first whitespace not
//     inside quotes) and compare via os.SameFile (r4 closure).
//     Catches 8.3 short paths, junctions/symlinks, and other
//     canonicalization aliases that the prefix match misses
//     because the cmdline holds the alias, not the canonical
//     target string.
//
// After the image-path match (either path), the next non-space
// token must be "gui" (or end-of-string for a no-arg launch —
// Explorer double-click OR a bare `mcphub` typed at a terminal —
// per cmd/mcphub/main.go shouldAutoLaunchGUI).
//
// Rejects daemon invocations (`mcphub.exe daemon --server ...`),
// the tray child (`mcphub.exe tray`), watchdog ticks, and
// same-binary-different-path matches.
func cmdlineIsGUIOnTarget(cmdline, target string) bool {
	cmdline = strings.TrimSpace(cmdline)
	if cmdline == "" || target == "" {
		return false
	}
	// splitCSVLine strips quotes, but defensively handle a
	// still-quoted form from non-wmic input paths.
	cmdline = strings.TrimPrefix(cmdline, `"`)

	// Path 1: case-insensitive prefix match.
	if rest, ok := matchTargetPrefix(cmdline, target); ok {
		return firstArgIsGUI(rest)
	}

	// Path 2: file-identity match via os.SameFile. Handles
	// 8.3 short paths, junctions, symlinks, and any other path
	// alias whose string differs from `target` but resolves
	// to the same file.
	//
	// Codex bot r7 P1 closure on PR #188: a fixed "first
	// whitespace = image boundary" extraction fails when the
	// ALIAS path itself contains spaces (Windows profile dirs
	// with spaces, ALIASed through a junction whose source path
	// is unquoted in the wmic-stripped cmdline). The image
	// extraction must try progressively longer prefixes,
	// calling sameFileOrFalse at each whitespace boundary,
	// stopping at the first match.
	//
	// Quoted-image case (rare — splitCSVLine usually strips
	// quotes, but defensive for PS or direct-CLI input where
	// quotes survive): if a closing `"` appears before the
	// first whitespace, treat that as the image boundary
	// explicitly (preserves embedded spaces in a quoted path).
	cmdline = strings.TrimPrefix(cmdline, `"`)
	if quoteIdx := strings.Index(cmdline, `"`); quoteIdx >= 0 {
		if spaceIdx := strings.IndexAny(cmdline, " \t"); spaceIdx < 0 || quoteIdx < spaceIdx {
			image := cmdline[:quoteIdx]
			rest := strings.TrimLeft(cmdline[quoteIdx+1:], " \t")
			if !sameFileOrFalse(image, target) {
				return false
			}
			return firstArgIsGUI(rest)
		}
	}
	return matchByProgressiveImageBoundary(cmdline, target)
}

// matchByProgressiveImageBoundary tries every whitespace
// position in cmdline as a candidate image/args boundary,
// stopping at the first one where sameFileOrFalse(candidate,
// target) returns true. Handles the codex bot r7 P1 case:
// cmdline holds an alias path containing spaces and no quotes
// (wmic strips quotes before passing to ListMatchingProcesses).
//
// Capped at maxImageBoundaryAttempts whitespace positions to
// bound the os.Stat fan-out — real cmdlines almost never have
// 10+ whitespace boundaries even with path-with-spaces, and
// past that horizon the chance of a true match has practically
// dropped to zero.
const maxImageBoundaryAttempts = 10

func matchByProgressiveImageBoundary(cmdline, target string) bool {
	pos := 0
	for attempt := 0; attempt < maxImageBoundaryAttempts; attempt++ {
		spaceIdx := strings.IndexAny(cmdline[pos:], " \t")
		if spaceIdx < 0 {
			// No more whitespace — try whole remaining string
			// (Explorer-launch + alias path with embedded spaces
			// and no args).
			if sameFileOrFalse(cmdline, target) {
				return firstArgIsGUI("")
			}
			return false
		}
		end := pos + spaceIdx
		candidate := cmdline[:end]
		if sameFileOrFalse(candidate, target) {
			rest := strings.TrimLeft(cmdline[end:], " \t")
			return firstArgIsGUI(rest)
		}
		pos = end + 1
	}
	return false
}

// matchTargetPrefix returns (rest, true) when cmdline starts
// with target (case-insensitive, rune-aware), and (rest, false)
// otherwise. rest is the cmdline content after the prefix,
// leading close-quote and whitespace stripped.
//
// Codex bot r6 P2 closure on PR #188: must NOT slice on
// len(target) after a strings.ToLower roundtrip — Unicode
// case-folding can change byte length (Turkish dotless `ı` ↔
// `İ`, Greek `ς` ↔ `σ`, etc.), so the lowered prefix may not
// align with target's UTF-8 byte positions in the original
// cmdline. A Windows profile path containing such a character
// would mis-slice and `firstArgIsGUI` evaluate the wrong tail.
// Walk the strings rune-by-rune via unicode.ToLower instead,
// counting bytes from the ORIGINAL cmdline so the slice
// boundary is correct.
func matchTargetPrefix(cmdline, target string) (string, bool) {
	sLen := 0
	pLen := 0
	for {
		if pLen == len(target) {
			return cmdlineTailAfterImage(cmdline[sLen:]), true
		}
		if sLen == len(cmdline) {
			return "", false
		}
		sr, sw := utf8.DecodeRuneInString(cmdline[sLen:])
		pr, pw := utf8.DecodeRuneInString(target[pLen:])
		if unicode.ToLower(sr) != unicode.ToLower(pr) {
			return "", false
		}
		sLen += sw
		pLen += pw
	}
}

// cmdlineTailAfterImage strips a single optional close-quote and
// leading whitespace from the cmdline content after the image
// boundary, returning the args portion (which firstArgIsGUI
// consumes).
func cmdlineTailAfterImage(after string) string {
	after = strings.TrimPrefix(after, `"`)
	return strings.TrimLeft(after, " \t")
}

// sameFileOrFalse stats both paths and returns true iff they
// resolve to the same file via os.SameFile. Stat failures (file
// missing, permission denied, etc.) yield false — best-effort
// behavior; the caller has already exhausted the prefix-match
// path so a failure here means "cannot prove same identity".
//
// sameFileOrFalseFn is the test seam; tests stub it to return
// a fixed bool without touching the filesystem.
var sameFileOrFalseFn func(path1, path2 string) bool

func sameFileOrFalse(path1, path2 string) bool {
	if sameFileOrFalseFn != nil {
		return sameFileOrFalseFn(path1, path2)
	}
	fi1, err := os.Stat(path1)
	if err != nil {
		return false
	}
	fi2, err := os.Stat(path2)
	if err != nil {
		return false
	}
	return os.SameFile(fi1, fi2)
}

// firstArgIsGUI reports whether the first whitespace-delimited
// token of rest is exactly "gui" (case-sensitive — Cobra
// subcommand routing is case-sensitive). Empty rest counts as
// "gui": a no-arg launch (Explorer double-click OR a bare `mcphub`
// typed at a terminal) lands on gui per cmd/mcphub/main.go
// shouldAutoLaunchGUI.
func firstArgIsGUI(rest string) bool {
	if rest == "" {
		return true
	}
	firstArg := rest
	if spaceIdx := strings.IndexAny(rest, " \t"); spaceIdx >= 0 {
		firstArg = rest[:spaceIdx]
	}
	return firstArg == "gui"
}

// resolveUpgradeSelfPaths returns (current executable, canonical
// target) for the self-replace guard, routing through the test seams
// when set. Errors propagate so the caller can surface a wrapped
// diagnostic; production paths only return error when os.Executable
// or os.UserHomeDir fail (extremely rare).
func resolveUpgradeSelfPaths() (curExe, target string, err error) {
	if upgradeExecutableFn != nil {
		curExe, err = upgradeExecutableFn()
	} else {
		curExe, err = os.Executable()
	}
	if err != nil {
		return "", "", fmt.Errorf("resolve current executable: %w", err)
	}
	if upgradeTargetPathFn != nil {
		target, err = upgradeTargetPathFn()
	} else {
		target, err = setupTargetPath()
	}
	if err != nil {
		return "", "", fmt.Errorf("resolve canonical target: %w", err)
	}
	return curExe, target, nil
}

// upgradeIsSelfReplace reports whether curExe and target reference the
// same underlying file by either:
//
//   - filesystem identity (os.SameFile on inode/FileID, which catches
//     symlinks, NTFS junctions, and 8.3 short-name aliases — bot r3 P2
//     closure on PR #181), OR
//   - cleaned absolute path string match (samePath; the legacy
//     comparison, kept as a fallback for the first-install case where
//     the target file does not exist yet and SameFile can't compare).
//
// The two-layer check is fail-closed: if SameFile is unavailable (e.g.,
// either path Stat fails because the target hasn't been created), the
// string-based check still catches the obvious "user typed the
// canonical path directly" case. The string-only legacy was the path
// the bot's r3 P2 finding flagged as bypassable.
func upgradeIsSelfReplace(curExe, target string) bool {
	if samePath(curExe, target) {
		return true
	}
	curInfo, err := os.Stat(curExe)
	if err != nil {
		return false
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		// Target doesn't exist yet (first install) — no self-replace
		// risk; string comparison already returned false above.
		return false
	}
	return os.SameFile(curInfo, targetInfo)
}

func resolveInstallGUIPort() int {
	pidportPath, err := gui.PidportPathNoCreate()
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	verdict := gui.Probe(ctx, pidportPath)
	if verdict.Class != gui.VerdictHealthy || verdict.Port <= 0 {
		return 0
	}
	return verdict.Port
}

// ---------------------------------------------------------------------------
// `mcphub install --upgrade` routing (v0.6 Phase F).
//
// Phase F deleted the v0.4.x→v0.5.0 forward-migration engine and the
// `--rollback-to-legacy` demotion path (no v0.4.x scheduler model survives to
// migrate from or roll back to). --upgrade has one mutating owner:
//
//   1. v0.5.x present (supervisor-intent.json on disk) → cli.RunInstallUpgrade,
//      which drives the rename-aside + IPC handoff per spec §"Upgrade sequence".
//   2. Fresh / legacy-scheduler / unwired-platform states fail closed before
//      mutation with an actionable setup/package-workflow error.
//
// Production deps wiring lives in install_migration_wiring_windows.go
// (Windows-only) — the rename-aside / IPC / supervisor-spawn surfaces are all
// Windows-specific. POSIX builds leave v5UpgradeFn nil and fail closed.
// ---------------------------------------------------------------------------

// upgradeDispatcher is the function-pointer seam tests inject to override the
// production routing. nil → use the real dispatchUpgradeReal helper. Tests set
// it in setup and clear it in teardown to keep production logic out of their
// assertion path.
var upgradeDispatcher func(cmd *cobra.Command) error

const (
	upgradeRequiresManagedSupervisorID  = "UPGRADE_TRANSACTION_REQUIRES_MANAGED_SUPERVISOR"
	upgradeLegacySchedulerUnsupportedID = "UPGRADE_TRANSACTION_LEGACY_SCHEDULER_UNSUPPORTED"
	upgradePlatformUnsupportedID        = "UPGRADE_TRANSACTION_PLATFORM_UNSUPPORTED"
)

// dispatchUpgrade routes the --upgrade command per the machine-state decision
// tree above. The upgradeDispatcher seam lets tests stub it without driving
// the real Windows-only wiring.
func dispatchUpgrade(cmd *cobra.Command) error {
	if upgradeDispatcher != nil {
		return upgradeDispatcher(cmd)
	}
	return dispatchUpgradeReal(cmd)
}

func dispatchUpgradeWithWindowsCanonicalEntryInput(cmd *cobra.Command, input windowsCanonicalEntryCommandInput) error {
	if runtime.GOOS == "windows" && input.bindingErr != nil {
		return input.bindingErr
	}
	if upgradeDispatcher != nil {
		return upgradeDispatcher(cmd)
	}
	return dispatchUpgradeRealWithRunner(cmd, func(cmd *cobra.Command) error { return runV5UpgradeRealWithWindowsCanonicalEntryInput(cmd, input) })
}

// hasSupervisorIntent reports whether the state-dir's supervisor-intent.json
// names an actual v0.5.x supervisor — i.e. carries at least one
// supervisor-owned DAEMON DESCRIPTOR row (len(intent.Daemons) > 0 after the
// existing one-shot/maintenance filtering in api.ReadSupervisorIntent).
//
//   - ≥1 daemon row  → managed transaction is eligible.
//   - absent or descriptor-less intent → no managed fleet; dispatcher refuses
//     upgrade before mutation.
//
// Returns (false, nil) on os.ErrNotExist for both the file and its parent
// directory — both mean "no supervisor intent on disk" and the caller treats
// them identically.
func hasSupervisorIntent() (bool, error) {
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		// Treat "cannot resolve state-dir" as "no supervisor intent" rather
		// than aborting upgrade routing; for the routing decision a missing
		// state-dir means "fresh install".
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("resolve state-dir: %w", err)
	}
	path := filepath.Join(stateDir, "supervisor-intent.json")
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("stat %s: %w", path, err)
	}
	if info.IsDir() {
		// Corrupt state-dir: a directory named supervisor-intent.json.
		// Round-4 fix (codex-r4-a/c-p1): the prior silent (false, nil)
		// A directory cannot be a daemon-bearing intent. Fail closed before
		// routing into the sole managed upgrade transaction.
		return false, fmt.Errorf("hasSupervisorIntent: %s is a directory (corrupt state-dir; rename/delete and re-run)", path)
	}
	if !info.Mode().IsRegular() {
		// Defense-in-depth for symlink / named pipe / socket / device
		// entries that resolved through os.Stat to a non-regular kind.
		// Same fail-closed rationale as the IsDir branch above.
		return false, fmt.Errorf("hasSupervisorIntent: %s is not a regular file (mode %v)", path, info.Mode())
	}
	// Mere regular-file presence is insufficient: a stops-only or descriptor-
	// less file has no managed fleet to transact. Require at least one daemon
	// row; api.ReadSupervisorIntent strips one-shot maintenance rows first.
	//
	// A read error is a hard, wrapped, fail-closed error (NOT a silent false):
	// the file the routing discriminator relied on is unreadable (corrupt
	// JSON, EBUSY race, permission drift). Failing closed makes the dispatcher
	// surface the real cause instead of silently mis-routing.
	intent, err := api.ReadSupervisorIntent(path)
	if err != nil {
		return false, fmt.Errorf("hasSupervisorIntent: read %s: %w", path, err)
	}
	if intent == nil {
		return false, fmt.Errorf("hasSupervisorIntent: %s decoded to nil (corrupt envelope)", path)
	}
	return len(intent.Daemons) > 0, nil
}

// dispatchUpgradeReal implements the production routing branch. It asks
// api.DaemonStateDir + os.Stat about supervisor-intent.json, then dispatches
// to one mutating sink or a no-mutation refusal:
//
//   - cli.RunInstallUpgrade (v0.5.x → v0.5.x cold-restart upgrade)
//   - stable refusal for legacy scheduler, fresh, or unsupported platforms
//
// Any state-probe failure short-circuits with the wrapped error so the
// operator sees the real cause instead of a confused fallback.
func dispatchUpgradeReal(cmd *cobra.Command) error {
	return dispatchUpgradeRealWithRunner(cmd, runV5UpgradeReal)
}

func dispatchUpgradeRealWithRunner(cmd *cobra.Command, run func(*cobra.Command) error) error {
	supervisorPresent, err := hasSupervisorIntent()
	if err != nil {
		return fmt.Errorf("upgrade routing: probe supervisor-intent.json: %w", err)
	}
	if supervisorPresent {
		return run(cmd)
	}
	legacyProbe, err := probeLegacySchedulerUpgradeTasks(api.NewAPI())
	if err != nil {
		return fmt.Errorf("upgrade routing: probe legacy scheduler tasks: %w", err)
	}
	if len(legacyProbe.legacyTasks) > 0 {
		return fmt.Errorf("%s: legacy scheduler tasks cannot use the admitted managed upgrade transaction; no files or processes were changed. Run `mcphub setup`, then `mcphub install --server <server>` for each installed server before retrying upgrade. Legacy tasks: %s",
			upgradeLegacySchedulerUnsupportedID, strings.Join(legacyProbe.legacyTasks, ", "))
	}
	return fmt.Errorf("%s: no daemon-bearing supervisor intent exists, so upgrade has no managed rollback/readiness owner; no files or processes were changed. Run `mcphub setup` for a fresh install, then install at least one server before using `mcphub upgrade`",
		upgradeRequiresManagedSupervisorID)
}

type legacyUpgradeProbe struct {
	legacyTasks []string
}

func probeLegacySchedulerUpgradeTasks(a *api.API) (legacyUpgradeProbe, error) {
	tasks, err := a.ListManagedTasks()
	if err != nil {
		if api.SchedulerUnavailableError(err) {
			return legacyUpgradeProbe{}, nil
		}
		return legacyUpgradeProbe{}, err
	}
	legacyTasks := make([]string, 0, len(tasks))
	for _, task := range tasks {
		name := strings.TrimPrefix(task.Name, "\\")
		if legacyUpgradeTaskLooksDaemon(name) {
			legacyTasks = append(legacyTasks, name)
		}
	}
	sort.Strings(legacyTasks)
	return legacyUpgradeProbe{legacyTasks: legacyTasks}, nil
}

func legacyUpgradeTaskLooksDaemon(name string) bool {
	const prefix = "mcp-local-hub-"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	// Workspace-scoped LSP and Serena tasks also match the generic task-name
	// shape, but they are not legacy global daemons. Exclude them so the
	// unsupported-state diagnostic names only the actual legacy global fleet.
	// Reuse the canonical structural
	// predicates from internal/api (both accept the bare, leading-backslash-
	// stripped form this function receives) rather than re-deriving the
	// task-name shapes here.
	if api.IsLazyProxyTaskName(name) || api.IsSerenaTaskName(name) {
		return false
	}
	rest := strings.TrimPrefix(name, prefix)
	if rest == "" ||
		rest == "liveness" ||
		rest == "watchdog" ||
		rest == "supervisor" ||
		strings.HasSuffix(rest, "-weekly-refresh") {
		return false
	}
	return strings.Contains(rest, "-")
}

// runV5UpgradeReal wires the rename-aside + IPC handoff path through
// cli.RunInstallUpgrade. Production wiring lives in
// install_migration_wiring_windows.go.
func runV5UpgradeReal(cmd *cobra.Command) error {
	if v5UpgradeFn == nil {
		return fmt.Errorf("%s: this platform has no admitted upgrade transaction with durable receipt and exact rollback; no files or processes were changed. Install the new binary through the platform package/setup workflow instead",
			upgradePlatformUnsupportedID)
	}
	if _, _, err := runInstallUpgradePreflightGuards(cmd); err != nil {
		return err
	}
	return v5UpgradeFn(cmd)
}

// v5UpgradeFn is the production-wiring seam set by the init function in
// install_migration_wiring_windows.go (Windows) or left nil on POSIX. Tests
// override the higher-level upgradeDispatcher seam instead.
var v5UpgradeFn func(cmd *cobra.Command) error

// The function selects the platform adapter; the build tuple stays captured in
// the command and is passed per invocation, never stored in a mutable global.
var v5UpgradeWithWindowsCanonicalEntryInputFn func(*cobra.Command, windowsCanonicalEntryCommandInput) error

func runV5UpgradeRealWithWindowsCanonicalEntryInput(cmd *cobra.Command, input windowsCanonicalEntryCommandInput) error {
	if v5UpgradeWithWindowsCanonicalEntryInputFn == nil {
		return runV5UpgradeReal(cmd)
	}
	if _, _, err := runInstallUpgradePreflightGuards(cmd); err != nil {
		return err
	}
	return v5UpgradeWithWindowsCanonicalEntryInputFn(cmd, input)
}
