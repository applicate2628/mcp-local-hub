package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"mcp-local-hub/internal/binaryadmission"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/scheduler"
)

// ---------------------------------------------------------------------------
// Task 11 watchdog wiring — exit codes (plan §16, §61).
// ---------------------------------------------------------------------------

// exitSetupStatePathRejected is returned when DaemonStateDir() fails
// during `mcphub setup` per plan §16. The watchdog can never run
// without a valid per-user state dir; aborting before any scheduler
// call leaves a clean rollback.
const exitSetupStatePathRejected = 8

// exitSetupAuditRequiredButFailed is returned when the
// --allow-elevated audit entry write fails per plan §61. The audit
// trail is a HARD requirement for the override; if we cannot record
// the override, the install is rejected.
const exitSetupAuditRequiredButFailed = 11

// exitSetupLivenessInstallFailed is returned when setup cannot install the
// required supervisor-liveness recovery task.
const exitSetupLivenessInstallFailed = 12

// ---------------------------------------------------------------------------
// Test seams (package-level fn vars).
//
// Production: nil → fall back to the real OS-bound implementation.
// Tests in setup_watchdog_test.go set these to deterministic fakes
// inside setupWatchdogTestHelper.
// ---------------------------------------------------------------------------

// setupIsElevatedFn, when non-nil, replaces the real
// isElevatedReal() helper. Tests inject deterministic returns to
// drive the §42 elevation refusal + §61 audit fail-closed paths
// without needing to spawn a real elevated process.
var setupIsElevatedFn func() (bool, error)

// setupRegisterEventLogFn, when non-nil, replaces
// registerEventLogSourceReal() during runSetupWatchdog. Tests
// inject failures to verify the §60 non-fatal cascade.
var setupRegisterEventLogFn func() error

// setupRemoveEventLogFn, when non-nil, replaces
// removeEventLogSourceReal() during runUninstallWatchdog. Tests
// assert the call count to verify the §60 uninstall path runs.
var setupRemoveEventLogFn func() error

// setupStateDirSanityFn, when non-nil, replaces the api.DaemonStateDir
// resolver call inside runSetupWatchdog. Tests inject the synthetic
// rejection that the production resolver would emit on a hostile
// environment (KnownFolderUnavailable / posixDirSanityCheck).
var setupStateDirSanityFn func() (string, error)

// setupLSPClientRouterFn is the test seam for the Phase 3 client-config
// reconcile. Production routes through api.NewAPI(); tests replace it so
// setup coverage does not copy binaries, install watchdogs, or touch real
// client configs.
var setupLSPClientRouterFn = func(rollback bool) (*api.LSPClientRouterReport, error) {
	if rollback {
		return api.NewAPI().RollbackLSPRouterClientEntries(api.LSPClientRouterOpts{})
	}
	return api.NewAPI().EnsureLSPRouterClientEntries(api.LSPClientRouterOpts{})
}

// setupBootstrapFn and setupWatchdogFn let command-level setup tests assert
// orchestration without copying the current binary or mutating Task Scheduler.
// Production leaves them nil and routes through Bootstrap/runSetupWatchdog.
var (
	setupBootstrapFn func(io.Writer) error
	setupWatchdogFn  func(io.Writer, bool) error
)

// mcphubShortName is the bare executable name that scheduler tasks and relay
// entries reference. PATH resolution picks the correct binary from whatever
// directory the user has on PATH (usually ~/.local/bin after `mcphub setup`).
var mcphubShortName = func() string {
	if runtime.GOOS == "windows" {
		return "mcphub.exe"
	}
	return "mcphub"
}()

// setupTargetDir returns the canonical install directory for the current
// user: <home>/.local/bin on all platforms.
func setupTargetDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// setupTargetPath returns the canonical install path for the mcphub binary.
func setupTargetPath() (string, error) {
	dir, err := setupTargetDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, mcphubShortName), nil
}

// samePath returns true when a and b refer to the same absolute filesystem
// location. Case-insensitive on Windows (NTFS/ReFS are case-preserving but
// case-insensitive by default); case-sensitive elsewhere.
func samePath(a, b string) bool {
	ac, err := filepath.Abs(filepath.Clean(a))
	if err != nil {
		return false
	}
	bc, err := filepath.Abs(filepath.Clean(b))
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ac, bc)
	}
	return ac == bc
}

// copySingleBinaryPlatformArtifact is the non-Windows product-copy helper and
// the historical Windows single-GUI compatibility helper. New Windows setup,
// canonicalize, and upgrade product paths must use WindowsProductTxn.
func copySingleBinaryPlatformArtifact(src, dst string) error {
	return copyExeWithWindowsAdmission(src, dst, binaryadmission.AdmitWindowsGUI)
}

func copyExeWithWindowsAdmission(src, dst string, admit func(string) error) error {
	if runtime.GOOS == "windows" {
		if admit == nil {
			return errors.New("admit Windows executable candidate: nil admission policy")
		}
		if err := admit(src); err != nil {
			return fmt.Errorf("admit Windows executable candidate: %w", err)
		}
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source %s: %w", src, err)
	}
	defer in.Close()
	tmp, err := os.CreateTemp(dir, filepath.Base(dst)+".*.tmp")
	if err != nil {
		return fmt.Errorf("tempfile in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	// Copy + close; on any failure make sure the tempfile does not survive.
	_, copyErr := io.Copy(tmp, in)
	closeErr := tmp.Close()
	if copyErr != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("copy to tempfile: %w", copyErr)
	}
	if closeErr != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close tempfile: %w", closeErr)
	}
	// Preserve executable bit on non-Windows; Windows ignores mode bits here.
	if err := os.Chmod(tmpPath, 0755); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("chmod tempfile: %w", err)
	}
	// Windows: os.Rename over an existing file fails. Remove first; if that
	// fails because the target is held open by a running daemon, give a clear
	// hint instead of the raw sharing-violation error.
	if _, err := os.Stat(dst); err == nil {
		if err := os.Remove(dst); err != nil {
			os.Remove(tmpPath)
			return fmt.Errorf(
				"target %s is in use — stop running daemons first with `mcphub stop --all`, then re-run setup: %w",
				dst, err)
		}
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("rename tempfile to %s: %w", dst, err)
	}
	return nil
}

// targetDirOnPath reports whether the canonical install directory
// (~/.local/bin) is already in the current process's PATH env var. When
// it is, `mcphub install` can silently copy the binary there without
// prompting the user or touching the PATH registry — a pre-existing PATH
// entry means future invocations and Task Scheduler launches will find
// the newly-copied binary automatically.
func targetDirOnPath() bool {
	targetDir, err := setupTargetDir()
	if err != nil {
		return false
	}
	return dirOnPath(targetDir, os.Getenv("PATH"))
}

// dirOnPath splits a PATH-style string on the OS list separator and reports
// whether any entry references the same directory as dir. Uses samePath so
// comparisons are case-insensitive on Windows and tolerate mixed separators
// (e.g. `C:\Users\x/.local/bin`).
func dirOnPath(dir, pathEnv string) bool {
	sep := string(os.PathListSeparator)
	for entry := range strings.SplitSeq(pathEnv, sep) {
		if entry == "" {
			continue
		}
		if samePath(entry, dir) {
			return true
		}
	}
	return false
}

// Bootstrap installs the currently-running mcphub to ~/.local/bin and ensures
// that directory is on the user's PATH. Idempotent: a second call makes no
// changes if the target already matches the current exe and PATH is set up.
//
// Exported so `mcphub install` can invoke the same flow when it detects that
// mcphub is not yet on PATH and stdin is a terminal.
func Bootstrap(w io.Writer) error {
	return bootstrapWithWindowsCanonicalEntryInput(context.Background(), w, windowsCanonicalEntryCommandInput{})
}

func bootstrapWithWindowsCanonicalEntryInput(ctx context.Context, w io.Writer, input windowsCanonicalEntryCommandInput) error {
	if err := bootstrapCopyOnlyWithWindowsCanonicalEntryInput(ctx, w, input); err != nil {
		return err
	}
	target, err := setupTargetPath()
	if err != nil {
		return fmt.Errorf("resolve target path: %w", err)
	}
	// Platform-specific PATH registration; prints its own success line.
	return ensureOnPath(w, filepath.Dir(target))
}

// bootstrapCopyOnly installs the current executable at the canonical path.
// Bootstrap calls it before the separate PATH-registration step so setup keeps
// file installation and environment registration as explicit owners.
func bootstrapCopyOnly(w io.Writer) error {
	return bootstrapCopyOnlyWithWindowsCanonicalEntryInput(context.Background(), w, windowsCanonicalEntryCommandInput{})
}

func bootstrapCopyOnlyWithWindowsCanonicalEntryInput(ctx context.Context, w io.Writer, input windowsCanonicalEntryCommandInput) error {
	target, err := setupTargetPath()
	if err != nil {
		return fmt.Errorf("resolve target path: %w", err)
	}
	curExe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve current executable: %w", err)
	}
	return bootstrapProductToTargetWithWindowsCanonicalEntryInput(ctx, w, curExe, target, input)
}

// newSetupCmdReal returns the `mcphub setup` command.
func newSetupCmdReal() *cobra.Command {
	return newSetupCmdRealWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{})
}

func newSetupCmdRealWithWindowsCanonicalEntryInput(input windowsCanonicalEntryCommandInput) *cobra.Command {
	var allowElevated bool
	var rollbackLSPRouter bool
	var trustedRoots []string
	var installServer string
	var fixEphemeralRange bool
	var cleanInstall bool
	c := &cobra.Command{
		Use:   "setup",
		Short: "Install the mcphub product to ~/.local/bin, register PATH, install the supervisor-liveness task",
		Long: `Install the admitted native-GUI mcphub.exe product at ~/.local/bin
on Windows, or canonicalize ~/.local/bin/mcphub on Linux/macOS,
~/.local/bin/mcphub (Linux/macOS), ensure that directory is on user PATH,
and install the supervisor-liveness scheduled task that relaunches the
supervisor/GUI owner if it dies mid-session (cadence ~1 min).

What setup does:
  1. Windows: admits one Product-role mcphub.exe, installs it before changing
     exact-owned task Command nodes, retires only an admitted legacy adapter,
     and commits a read-back V3 receipt. Linux/macOS: copies the running binary
     to ~/.local/bin/.
  2. Windows: ensures %USERPROFILE%\.local\bin is in HKCU\Environment\Path,
     broadcasts WM_SETTINGCHANGE so new shells pick it up
  3. Linux/macOS: prints the 'export PATH=...' line to paste into shell rc
     (does NOT modify rc files automatically)
  4. Verifies the hub state directory is reachable (plan §16);
     fails with exit 8 if not.
  5. Attempts to ensure every eligible present MCP client has mcp-language-server-<lang>
     entries pointing at the GUI LSP router URL
     http://localhost:<gui_server.port>/lsp/<lang>/mcp, migrating old
     per-project LSP proxy URLs after timestamped backups. Failures are
     warned and do not block the liveness-task install.
  6. Installs the \mcp-local-hub-liveness scheduled task (cadence ~1 min),
     which probes the supervisor lock and relaunches the supervisor/GUI
     owner when no live holder exists. Fail-closed: a failed install aborts
     setup (exit 12). Also best-effort removes any leftover
     \mcp-local-hub-watchdog task from a pre-v0.6 host — the v0.4.x
     watchdog was deleted in v0.6 and is no longer installed.
     Refuses if the current process is elevated (plan §42) unless
     --allow-elevated is passed; default Windows setup refuses before any
     canonical, PATH, or client writes. The explicitly requested
     --fix-ephemeral-range can still repair the range before that refusal.
     With --allow-elevated, a high-priority
     audit entry is written first and audit-write failure is fail-
     closed at exit 11 (plan §61).
  7. Registers the Windows EventLog source 'mcp-local-hub' so the
     audit-degraded cascade can use eventlog.Notify (plan §60).
     Failure here is non-fatal — the cascade still has stderr/syslog
     fallbacks.
  8. For each --trusted-root <abs-path> (repeatable), blesses that
     workspace as an LSP trusted root in <state-dir>/lsp-trusted-roots.json
     so the GUI LSP router auto-registers language servers under it without
     a manual GUI bless. Each path must be ABSOLUTE (relative is rejected);
     blessing is idempotent. Runs last, after the state dir is ensured.
     Omitting the flag leaves the default flow unchanged.
  9. 'mcphub setup --server <name>' installs that one server headlessly with
     the built-in default clients claude-code,codex-cli. To add Cursor, run
     this separately:
       mcphub install --server <name> --clients cursor
     No prompts — intended for scripted/CI setup. The server name is validated
     against the shipped manifest set up front, and the whole command fails
     loud (before any side effect)
     if it is unknown. Runs last, after the product is canonicalized and the
     maintenance task is installed. Omitting the flag leaves the default
     flow unchanged (setup installs no server).

Trusted roots (first-run onboarding):
  mcphub setup --trusted-root /abs/path/to/workspace blesses workspaces up
  front so an operator scripting a fresh install does not have to open the
  GUI Settings → Trusted Roots panel to authorize their first project. It
  writes the same store (lsp-trusted-roots.json) the GUI panel and the
  explicit-register auto-bless path write, via the same hardened idempotent
  append.

Rollback:
  mcphub setup --rollback-lsp-router restores the latest pre-router
  client-config backup for each LSP entry when available. If a client has
  no backup, it removes the router entries. It does not touch workspace
  registry rows; existing per-(workspace, language) rows are warm
  preregistrations for the router's auto-register path.

Why this exists:
  Direct terminal commands, supported Scheduler tasks, and Explorer/background
  routes use the same absolute ~/.local/bin/mcphub.exe Product. Task Scheduler
  does not resolve this product contract through PATH. Setup migrates only
  admitted exact-owned task Command nodes inside the same product transaction.

Examples:
  mcphub setup                    # after 'go build', before first 'install'
  mcphub setup                    # after pulling + rebuilding — settles the canonical product
  mcphub setup --rollback-lsp-router
  mcphub setup --allow-elevated   # bypass §42 elevation refusal (audit fail-closed)
  mcphub setup --trusted-root <project-root>    # bless one LSP trusted root
  mcphub setup --trusted-root <project-a> --trusted-root <project-b>  # bless several
  mcphub setup --server serena    # canonicalize binary + install serena headlessly (CI)

Caveats:
  - The shell that ran 'setup' won't see the updated PATH — close and
    reopen it. WM_SETTINGCHANGE only reaches NEW shells.
  - Existing mapped Windows product images are replaced with running-image-safe
    rename-aside; setup does not require a remove-first copy or a fleet stop.
  - Setup retains any legacy watchdog task and reports the observed definition
    snapshot when it can preserve one.
  - --allow-elevated overrides plan §42 administrator-install refusal.
    Use it ONLY when you know the supervisor-liveness task must run as
    the elevated user. The override is recorded in intent-audit.log with
    Priority=high.

Exit codes:
  0   success
  8   state-dir sanity rejected (plan §16: KnownFolder unavailable
      or POSIX parent insecure)
  11  --allow-elevated audit write failed (plan §61)
  12  supervisor-liveness task install failed (fail-closed)
  Other failures use cobra's default non-zero exit.

See also: install, uninstall, autostart, supervise.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cleanInstall {
				if rollbackLSPRouter || allowElevated || len(trustedRoots) != 0 || installServer != "" || fixEphemeralRange {
					return errors.New("--clean cannot be combined with other setup operations")
				}
				selected := input
				selected.cleanInstall = true
				return dispatchUpgradeWithWindowsCanonicalEntryInput(cmd, selected)
			}
			if rollbackLSPRouter {
				return runSetupLSPClientRouter(cmd.OutOrStdout(), true)
			}
			if runtime.GOOS == "windows" && input.bindingErr != nil {
				return input.bindingErr
			}
			// Validate --trusted-root paths BEFORE any mutation so a
			// fat-fingered relative path fails the whole command up front
			// rather than after bootstrap/watchdog side effects have landed.
			if err := validateTrustedRootArgs(trustedRoots); err != nil {
				return err
			}
			// Validate --server <name> against the shipped manifest set
			// BEFORE any mutation too. A typo'd server name (mistyped in a CI
			// script) must fail loud up front, not after the binary has been
			// canonicalized and the maintenance task installed.
			if err := validateSetupServerArg(installServer); err != nil {
				return err
			}
			// Refuse a default elevated Windows setup before canonical, PATH, or client writes.
			if runtime.GOOS == "windows" && !allowElevated && setupElevation(cmd.OutOrStdout()) {
				// Keep the explicit host-range repair available without unrelated setup writes.
				if fixEphemeralRange {
					runSetupEphemeralRangeStep(cmd, true)
				}
				return errSetupRequiresUnelevated
			}
			if err := runSetupBootstrapWithWindowsCanonicalEntryInput(cmd.Context(), cmd.OutOrStdout(), input); err != nil {
				return err
			}
			if err := runSetupLSPClientRouter(cmd.OutOrStdout(), false); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: LSP router wiring failed (continuing to watchdog): %v\n", err)
			}
			// L2 ephemeral-range detect + warn (Windows-only; POSIX no-op). Never
			// mutates the host by default — it only warns when the OS TCP
			// ephemeral (dynamic) range overlaps mcphub's daemon pools (the root
			// cause the L1 runtime self-heal recovers from). --fix-ephemeral-range
			// (admin) MOVES the range off the pool. Non-fatal: a probe/mutation
			// failure warns and continues.
			//
			// Runs BEFORE the watchdog step (F1, round-5 bot). runSetupWatchdogForSetup
			// REFUSES an elevated setup (plan §42) and returns early, but
			// --fix-ephemeral-range needs exactly that elevated ADMIN shell (its netsh
			// `int ipv4 set dynamicport tcp` mutation requires admin). Ordered AFTER the
			// watchdog gate, the advertised host remedy was unreachable in the one
			// context it requires. The step is independent of the watchdog step — it
			// only probes/mutates the OS dynamic range via netsh + resolves the pools
			// from config/manifest, needing NEITHER the state dir the watchdog ensures
			// NOR the liveness task — so moving it earlier is side-effect-free.
			runSetupEphemeralRangeStep(cmd, fixEphemeralRange)
			if err := runSetupWatchdogForSetup(cmd.OutOrStdout(), allowElevated); err != nil {
				return err
			}
			// Bless any operator-supplied LSP trusted roots. Runs AFTER the
			// watchdog step because that step is where the per-user state dir
			// is ensured + sanity-checked (it returns exit 8 if the state dir
			// is unreachable), so the store write below is guaranteed a valid
			// state dir. Reuses the SAME hardened idempotent append the GUI
			// POST /api/lsp/trusted-roots handler calls (api.BlessDefaultTrustedRoot).
			if err := runSetupTrustedRoots(cmd.OutOrStdout(), trustedRoots); err != nil {
				return err
			}
			// Headless single-server install (scripted/CI). Runs LAST so the
			// binary is already canonicalized at ~/.local/bin and the
			// maintenance/liveness task exists before the server's daemons are
			// materialized. Reuses the exact `mcphub install --server` code
			// path (api.Install) so install logic is not reinvented here. A
			// no-op when --server is empty.
			return runSetupInstallServer(cmd.OutOrStdout(), installServer, input)
		},
	}
	if runtime.GOOS == "windows" {
		c.Flags().BoolVar(&cleanInstall, "clean", false,
			"install the current Product with its previous fleet stopped, preserving settings and client data and archiving an exact pending rollback; use plain setup for a fresh profile")
	}
	c.Flags().BoolVar(&allowElevated, "allow-elevated", false,
		"override plan §42 elevation refusal (records a high-priority audit entry; fail-closed if audit fails per §61)")
	c.Flags().BoolVar(&rollbackLSPRouter, "rollback-lsp-router", false,
		"restore/remove Phase 3 LSP router client entries from latest backups; skips bootstrap/watchdog setup")
	c.Flags().StringArrayVar(&trustedRoots, "trusted-root", nil,
		"bless an ABSOLUTE workspace path as an LSP trusted root (repeatable); same store the GUI Settings → Trusted Roots panel writes. Idempotent.")
	c.Flags().StringVar(&installServer, "server", "",
		"after canonicalizing the binary + installing the maintenance task, install this one server headlessly (no prompts) via the same path as `mcphub install --server <name>`. Validated against the shipped manifest set; unknown names fail loud before any side effect.")
	c.Flags().BoolVar(&fixEphemeralRange, "fix-ephemeral-range", false,
		"Windows only: if the OS TCP ephemeral (dynamic) range overlaps mcphub's daemon pools, MOVE the range above the pools via `netsh int ipv4 set dynamicport tcp` (requires an elevated shell; prints before/after). Without this flag, setup only DETECTS + warns and never mutates the host. Never reverted on uninstall.")
	return c
}

// validateTrustedRootArgs mirrors the GUI POST /api/lsp/trusted-roots
// handler validation (internal/gui/lsp_trusted_roots_handler.go): each
// supplied root must be non-empty and absolute. A relative or empty path
// is rejected with the same LSP_TRUSTED_ROOTS_NOT_ABSOLUTE code the API
// surfaces so the CLI and GUI reject identical input identically. Done as a
// pre-flight pass so the command fails before bootstrap/watchdog mutate
// anything.
func validateTrustedRootArgs(roots []string) error {
	for _, raw := range roots {
		root := strings.TrimSpace(raw)
		if root == "" {
			return fmt.Errorf("--trusted-root: root is required (LSP_TRUSTED_ROOTS_INVALID)")
		}
		if !filepath.IsAbs(root) {
			return fmt.Errorf("--trusted-root %q must be an absolute path (LSP_TRUSTED_ROOTS_NOT_ABSOLUTE)", root)
		}
	}
	return nil
}

// runSetupTrustedRoots blesses each operator-supplied trusted root into the
// default LSP trusted-roots store via api.BlessDefaultTrustedRoot — the SAME
// canonical owner the GUI add-root handler uses, so the CLI never hand-rolls
// a store write. Blessing is idempotent (an already-trusted root is a no-op
// success), and one confirmation line is emitted per root. Callers must have
// run validateTrustedRootArgs first; this function trusts its input is
// non-empty + absolute.
func runSetupTrustedRoots(out io.Writer, roots []string) error {
	for _, raw := range roots {
		root := strings.TrimSpace(raw)
		if err := api.BlessDefaultTrustedRoot(root); err != nil {
			return fmt.Errorf("bless trusted root %q: %w", root, err)
		}
		fmt.Fprintf(out, "✓ Blessed LSP trusted root: %s\n", root)
	}
	return nil
}

// validateSetupServerArg checks that a non-empty --server value names a
// server that actually has a shipped manifest, so a typo'd name in a CI
// script fails loud BEFORE setup canonicalizes the binary / installs the
// maintenance task. An empty value is a no-op success (the flag was not
// supplied). The known set is api.ManifestList() — the same authoritative
// embed-first source the install command resolves against, so a name that
// passes here is guaranteed loadable by the downstream api.Install call.
func validateSetupServerArg(server string) error {
	name := strings.TrimSpace(server)
	if name == "" {
		return nil
	}
	names, err := api.NewAPI().ManifestList()
	if err != nil {
		return fmt.Errorf("--server: list available manifests: %w", err)
	}
	for _, known := range names {
		if known == name {
			return nil
		}
	}
	return fmt.Errorf("--server %q: unknown server (no shipped manifest); available: %s",
		name, strings.Join(names, ", "))
}

// setupInstallServerFn is the test seam for the headless single-server
// install step. Production leaves it nil and routes the fully constructed
// options through api.Install (the exact `mcphub install --server` code path).
// Tests set it so setup coverage can inspect those options without touching
// real client configs, the supervisor, or scheduler tasks.
var setupInstallServerFn func(opts api.InstallOpts) error

// runSetupInstallServer installs the named server headlessly via the same
// api.Install path the `mcphub install --server` command uses, with the
// default install clients (claude-code, codex-cli). A no-op when
// server is empty. Callers MUST have run validateSetupServerArg first; this
// function trusts the name is a known manifest.
func runSetupInstallServer(out io.Writer, server string, input windowsCanonicalEntryCommandInput) error {
	name := strings.TrimSpace(server)
	if name == "" {
		return nil
	}
	opts := api.InstallOpts{
		Server:  name,
		Writer:  out,
		GUIPort: resolveInstallGUIPort(),
	}
	if runtime.GOOS == "windows" && input.supplied {
		opts.WindowsAutostart = &api.InstallWindowsAutostartBinding{Binding: input.binding, Err: input.bindingErr}
	}
	if setupInstallServerFn != nil {
		return setupInstallServerFn(opts)
	}
	return api.NewAPI().Install(opts)
}

func runSetupBootstrap(out io.Writer) error {
	return runSetupBootstrapWithWindowsCanonicalEntryInput(context.Background(), out, windowsCanonicalEntryCommandInput{})
}

func runSetupBootstrapWithWindowsCanonicalEntryInput(ctx context.Context, out io.Writer, input windowsCanonicalEntryCommandInput) error {
	if setupBootstrapFn != nil {
		return setupBootstrapFn(out)
	}
	return bootstrapWithWindowsCanonicalEntryInput(ctx, out, input)
}

func runSetupWatchdogForSetup(out io.Writer, allowElevated bool) error {
	if setupWatchdogFn != nil {
		return setupWatchdogFn(out, allowElevated)
	}
	return runSetupWatchdog(out, allowElevated)
}

func runSetupLSPClientRouter(out io.Writer, rollback bool) error {
	report, err := setupLSPClientRouterFn(rollback)
	if report == nil {
		report = &api.LSPClientRouterReport{}
	}
	action := "wiring"
	if rollback {
		action = "rollback"
	}
	printLSPClientRouterReport(out, report, action)
	return err
}

func printLSPClientRouterReport(out io.Writer, report *api.LSPClientRouterReport, action string) {
	if report == nil {
		return
	}
	for _, backup := range report.Backups {
		fmt.Fprintf(out, "✓ %s backup before LSP router %s: %s\n", backup.Client, action, backup.Path)
	}
	for _, applied := range report.Applied {
		fmt.Fprintf(out, "✓ %s → %s (entry %s)\n", applied.Client, applied.URL, applied.EntryName)
	}
	for _, removed := range report.Removed {
		fmt.Fprintf(out, "✓ removed %s entry %s\n", removed.Client, removed.EntryName)
	}
	for _, restored := range report.Restored {
		fmt.Fprintf(out, "✓ restored %s entry %s\n", restored.Client, restored.EntryName)
	}
	for _, skipped := range report.Skipped {
		fmt.Fprintf(out, "skipped foreign LSP-like entry %s for %s\n", skipped.EntryName, skipped.Client)
	}
	for _, failed := range report.Failed {
		fmt.Fprintf(out, "✗ %s %s entry %s failed during %s: %s\n",
			failed.Client, failed.Language, failed.EntryName, failed.Op, failed.Err)
	}
}

// ---------------------------------------------------------------------------
// runSetupWatchdog — Task 11 wiring (plan §16, §42, §60, §61).
// ---------------------------------------------------------------------------

// runSetupWatchdog runs the post-Bootstrap watchdog wiring per Task
// 11. Caller (newSetupCmdReal) is responsible for Bootstrap; this
// function is a pure follow-up that installs the maintenance scheduled
// task (the supervisor-liveness recovery) and observes the legacy watchdog.
//
// v0.6 Phase C (spec §5): the legacy `\mcp-local-hub-watchdog` task is no
// longer installed here — the v0.6 supervisor owns daemon revival and the
// liveness task owns owner-death recovery, so the watchdog only fights the
// supervisor. This entrypoint now:
//
//  1. Verifies DaemonStateDir() resolves cleanly (plan §16). Failure
//     → return forceExit(8) so cmd/mcphub/main.go maps to exit 8.
//  2. Detects elevation (plan §42). If elevated AND --allow-elevated
//     not passed, refuse with a clear error. If elevated AND
//     --allow-elevated set, write the high-priority audit entry per
//     §61; audit-write failure → forceExit(11). (The elevation gate now
//     protects the liveness-task install.)
//  3. Installs the required supervisor-liveness scheduled task (Phase 3a).
//  4. Reports any refusal to remove the legacy `\mcp-local-hub-watchdog`
//     task and retains the observed definition when available. Absence is a
//     silent no-op. Observation and retention errors are non-fatal.
//  5. Registers the Windows EventLog source per §60. Failure is
//     non-fatal: logged + continue.
//  6. Prints the confirmation lines to stdout.
//
// The function is the testable entrypoint for setup_watchdog_test.go.
// All test seams (setupIsElevatedFn, setupRegisterEventLogFn,
// setupStateDirSanityFn) are consulted here.
func runSetupWatchdog(out io.Writer, allowElevated bool) error {
	// 1. State path sanity (§16). Use the seam if set, otherwise the
	//    production api.DaemonStateDir().
	var (
		stateDir string
		err      error
	)
	if setupStateDirSanityFn != nil {
		stateDir, err = setupStateDirSanityFn()
	} else {
		stateDir, err = api.DaemonStateDir()
	}
	if err != nil {
		fmt.Fprintf(out, "✗ watchdog setup aborted: state-dir sanity rejection: %v\n", err)
		fmt.Fprintln(out, "  See plan §16 (KnownFolder unavailable / POSIX parent insecure).")
		return forceExit(exitSetupStatePathRejected)
	}

	// 2. Elevation detection (§42).
	elevated := setupElevation(out)
	if elevated && !allowElevated {
		return errSetupRequiresUnelevated
	}
	if elevated && allowElevated {
		// §61: high-priority audit entry BEFORE any mutation. The elevation
		// gate now protects the liveness-task install (the legacy watchdog
		// install was removed in Phase C); the audit action string is kept
		// stable for log consumers.
		a := api.NewAPI()
		if err := a.AppendIntentAudit(api.NewIntentAuditEntry(
			api.WithAction(api.AuditActionWatchdogInstallElevatedOverride),
			api.WithTask(api.LivenessTaskName),
			api.WithWho(api.AuditWhoMcphubSetup),
			api.WithPriority("high"),
			api.WithReason("--allow-elevated flag explicit override"),
		)); err != nil {
			fmt.Fprintf(out,
				"✗ audit log unwritable; --allow-elevated requires audit trail (plan §61): %v\n", err)
			return forceExit(exitSetupAuditRequiredButFailed)
		}
	}

	a := api.NewAPI()

	// 3. Install the supervisor-liveness scheduled task (v0.6 spec §15 P1-b /
	// §5.x Phase 3a). This is the sole maintenance-task install after Phase C
	// dropped the watchdog: the liveness task relaunches the supervisor/GUI
	// OWNER (`supervise --ensure-alive`, ~1-min) if it dies mid-session.
	//
	// Fail closed when the required liveness task cannot be installed. The
	// next `mcphub setup` re-attempts the idempotent installation.
	//
	// SCOPING NOTE (PR #283 review P3-b): the liveness action's relaunch
	// target is the AUTOSTART task `\mcp-local-hub-supervisor`, which `mcphub
	// setup` does NOT install — it is created only by `mcphub install`
	// (migration shim) or an explicit `mcphub autostart enable`. So in a
	// setup-only state the liveness task exists but its relaunch is inert
	// until autostart is enabled. This is fail-safe (the normal sequence is
	// setup → install, and install enables autostart before any persistent
	// supervisor exists, so there is nothing to recover during the gap), and
	// a relaunch against an absent target lands a durable
	// `liveness-relaunch-failed` warn in supervisor-events.log (carrying the
	// target name + the schtasks error) so the inert state is operator-visible
	// rather than silent.
	if livenessErr := a.InstallLivenessTask(); livenessErr != nil {
		if runtime.GOOS != "windows" && errors.Is(livenessErr, scheduler.ErrNotImplemented) {
			fmt.Fprintf(out, "⚠ supervisor-liveness task skipped: %v (Windows-only capability)\n", livenessErr)
		} else {
			fmt.Fprintf(out, "✗ supervisor-liveness task install failed: %v\n", livenessErr)
			fmt.Fprintf(out, "  Recovery: rerun `mcphub setup`; if Task Scheduler still rejects the task, inspect it with `schtasks /Query /TN %s` and rerun setup after Scheduler is healthy.\n", api.LivenessTaskName)
			return forceExit(exitSetupLivenessInstallFailed)
		}
	} else {
		fmt.Fprintf(out, "✓ Installed scheduled task: %s (supervisor-liveness, cadence 1 min)\n", api.LivenessTaskName)
		fmt.Fprintf(out, "  State directory: %s\n", stateDir)
		fmt.Fprintf(out, "  Note: liveness recovery relaunches via the autostart task %s, which is installed by `mcphub install` / `mcphub autostart enable` — until then the relaunch is inert (no-op; recorded in supervisor-events.log).\n", autostart.WindowsTaskName)
	}

	// 4. Report a legacy watchdog that setup cannot safely remove. This is
	// advisory after settling the liveness task above.
	if watchdogErr := a.RetainLegacyWatchdogTaskForSetup(); watchdogErr != nil {
		fmt.Fprintf(out, "⚠ legacy watchdog task %s left untouched (non-fatal): %v\n", api.LegacyWatchdogTaskName, watchdogErr)
	}

	// 5. EventLog source registration (§60). Non-fatal: print + continue.
	if regErr := setupRegisterEventLog(); regErr != nil {
		fmt.Fprintf(out, "⚠ EventLog source registration failed (non-fatal per §60): %v\n", regErr)
	}
	return nil
}

// ---------------------------------------------------------------------------
// runUninstallWatchdog — Task 11 ordering (plan §60).
// ---------------------------------------------------------------------------

// runUninstallWatchdog runs the watchdog-side teardown invoked by
// `mcphub uninstall`. Per Task 11.1 the canonical ordering is:
//
//  1. Disable/delete the watchdog scheduled task FIRST so it does
//     not race against per-server uninstall mid-teardown.
//  2. Per-server uninstall (existing api.Uninstall flow) — already
//     handles intent-marking + per-server task delete. Invoked by
//     the cobra wrapper in uninstall.go AFTER this helper returns.
//  3. EventLog source removal per §60 (Windows-only; POSIX no-op).
//     Invoked by the cobra wrapper AFTER api.Uninstall returns.
//
// This helper owns step 1 + step 3. Step 2 stays inside the cobra
// wrapper because it depends on the per-server `--server` flag the
// wrapper already parses. Audit + intent failures inside
// `api.Uninstall` are non-fatal per the §65 fail-handling table
// (`mcphub uninstall: log + proceed`).
//
// Codex bot P2 (medium): the watchdog + EventLog cleanup is GATED
// on "no remaining managed servers AFTER this uninstall". Removing
// one server when multiple are installed must NOT silently strip
// the global watchdog from peer servers — that would defeat
// auto-recovery for every non-target daemon.
//
// Gate algorithm:
//
//  1. List all `mcp-local-hub-*` scheduled tasks.
//  2. Filter out maintenance tasks (api.IsMaintenanceTaskName).
//  3. Map each remaining task to its server (api.ServerFromTaskName).
//  4. Subtract the server about to be uninstalled.
//  5. If the resulting set is empty → last managed server →
//     authorize watchdog + EventLog teardown.
//     Otherwise → log "watchdog kept installed" and skip both.
//
// Fail-closed on List error: a transient list failure cannot be
// allowed to silently uninstall the watchdog. Log the error and
// keep the watchdog installed.
//
// Returns nil on the watchdog teardown success path; per-step
// failures are logged via `out` and never propagate so the caller
// can continue with the per-server uninstall regardless.
func runUninstallWatchdog(out io.Writer, serverBeingUninstalled string) error {
	a := api.NewAPI()

	// 1. Partial-uninstall gate (Codex bot P2).
	if !shouldRemoveGlobalWatchdog(out, serverBeingUninstalled) {
		// Watchdog stays installed for the remaining servers; EventLog
		// source registration also stays in place (it is a global
		// resource paired with the watchdog).
		return nil
	}

	// 2. Legacy watchdog scheduled task deletion FIRST. The v0.6 watchdog
	// engine is deleted (spec §5 Phase D); this removes the leftover task on
	// existing hosts. Idempotent + non-fatal: scheduler.Delete returns nil for
	// an absent task, so a clean host is a silent no-op and a transient delete
	// failure must not abort the per-server uninstall / eventlog cleanup below.
	if err := a.RemoveLegacyWatchdogTask(); err != nil {
		fmt.Fprintf(out, "⚠ legacy watchdog removal failed (continuing): %v\n", err)
	} else {
		fmt.Fprintf(out, "✓ Removed scheduled task: %s\n", api.LegacyWatchdogTaskName)
	}

	// 2b. Supervisor-liveness scheduled task deletion (Phase 3a, v0.6 spec
	// §15 P1-b). The `\mcp-local-hub-liveness` task is a hub-wide shared
	// maintenance job exactly like the watchdog, so it is torn down INSIDE the
	// same last-server gate (shouldRemoveGlobalWatchdog above) — it must NOT
	// be removed while peer servers still rely on owner-relaunch recovery.
	// Non-fatal + idempotent: scheduler.Delete returns nil for an absent task,
	// matching the watchdog teardown polarity, so a missing liveness task or a
	// transient delete failure never aborts the uninstall.
	if err := a.UninstallLivenessTask(); err != nil {
		fmt.Fprintf(out, "⚠ supervisor-liveness uninstall failed (continuing): %v\n", err)
	} else {
		fmt.Fprintf(out, "✓ Removed scheduled task: %s\n", api.LivenessTaskName)
	}

	// 3. EventLog source removal (§60). Idempotent / non-fatal.
	// Step 2 (per-server api.Uninstall) is owned by the cobra wrapper
	// since this helper is also called by tests that don't drive
	// per-server uninstall; the EventLog cleanup belongs with the
	// watchdog teardown both topologically and in test coverage.
	if err := setupRemoveEventLog(); err != nil {
		fmt.Fprintf(out, "⚠ EventLog source removal failed (continuing): %v\n", err)
	}
	return nil
}

// shouldRemoveGlobalWatchdog implements the partial-uninstall gate
// (Codex bot P2). Returns true when the post-uninstall remaining
// managed-server set is empty, meaning this is the last server and
// the global watchdog can be removed safely.
//
// Fail-closed: any error from the live scheduler list keeps the
// watchdog installed. Operators get a single informational line on
// `out` either way so the decision is visible.
func shouldRemoveGlobalWatchdog(out io.Writer, serverBeingUninstalled string) bool {
	// Use the live scheduler view (raw List, no status enrichment).
	// api.ListManagedTasks routes through the same scheduler factory
	// seam that RemoveLegacyWatchdogTask / UninstallLivenessTask use, so
	// tests with a fake scheduler (setupWatchdogTestHelper) can drive
	// deterministic list responses for the gate decision.
	a := api.NewAPI()
	rows, err := a.ListManagedTasks()
	if err != nil {
		fmt.Fprintf(out, "⚠ watchdog gate: list failed (keeping watchdog installed): %v\n", err)
		return false
	}
	// Resolve the installed-server catalog once for the longest-installed-prefix
	// disambiguator (r37-1b). Best-effort: a read failure leaves the set empty,
	// which the resolver treats as "no installed prefix" (ok=false) and we fall
	// through to the defensive count below — never a wrong-owner key.
	installed := map[string]struct{}{}
	if names, mErr := a.ManifestList(); mErr == nil {
		for _, n := range names {
			installed[n] = struct{}{}
		}
	}
	remaining := map[string]struct{}{}
	for _, row := range rows {
		if api.IsMaintenanceTaskName(row.Name) {
			continue
		}
		// api.ServerFromTaskName's last-hyphen split mis-attributes a
		// hyphenated daemon name (\mcp-local-hub-demo-alpha-beta, real server
		// "demo", daemon "alpha-beta" → "demo-alpha"). This is the last-server
		// maintenance gate — a DECISION, not display — so resolve the true owner
		// via the longest-installed-prefix rule so the gate keys on the real
		// server. ok=false (no installed prefix — hub-wide / unparseable /
		// orphan task) → the defensive count below keeps the watchdog installed.
		srv, ok := api.ServerOwningTaskByLongestInstalledPrefix(row.Name, installed)
		if !ok {
			// Hub-wide / unparseable mcp-local-hub-* task that is not
			// a maintenance task. Defensively count it as "still
			// present" so we do not strip the watchdog while an
			// unrecognized task is around.
			remaining[row.Name] = struct{}{}
			continue
		}
		if srv == serverBeingUninstalled {
			continue
		}
		remaining[srv] = struct{}{}
	}
	supervisorRemaining, siErr := supervisorIntentManagedServerSignals()
	if siErr != nil {
		fmt.Fprintf(out, "⚠ watchdog gate: supervisor-intent read failed (keeping watchdog installed): %v\n", siErr)
		return false
	}
	for srv := range supervisorRemaining {
		if srv == serverBeingUninstalled {
			continue
		}
		remaining[srv] = struct{}{}
	}
	if len(remaining) == 0 {
		return true
	}
	// Surface the names so an operator can see which servers retained
	// the watchdog. Order is non-deterministic from a map; sort for
	// stable output across calls.
	names := make([]string, 0, len(remaining))
	for k := range remaining {
		names = append(names, k)
	}
	// Cheap stable sort: compare-and-swap for typical small sets.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	fmt.Fprintf(out,
		"ℹ watchdog kept installed; %d other server(s) still managed: %s\n",
		len(names), strings.Join(names, ", "))
	return false
}

// ---------------------------------------------------------------------------
// Seam routers.
// ---------------------------------------------------------------------------

var errSetupRequiresUnelevated = errors.New("mcphub setup must run un-elevated (plan §42); use --allow-elevated to override (audit fail-closed per §61)")

func setupElevation(out io.Writer) bool {
	elevated, err := setupIsElevated()
	if err != nil {
		fmt.Fprintf(out, "warning: elevation detector failed: %v (treating as elevated)\n", err)
		return true
	}
	return elevated
}

// setupIsElevated routes through the setupIsElevatedFn seam if set,
// otherwise the production OS-bound isElevatedReal helper.
func setupIsElevated() (bool, error) {
	if setupIsElevatedFn != nil {
		return setupIsElevatedFn()
	}
	return isElevatedReal()
}

// setupRegisterEventLog routes through the setupRegisterEventLogFn
// seam if set, otherwise the production helper.
func setupRegisterEventLog() error {
	if setupRegisterEventLogFn != nil {
		return setupRegisterEventLogFn()
	}
	return registerEventLogSourceReal()
}

// setupRemoveEventLog routes through the setupRemoveEventLogFn seam
// if set, otherwise the production helper.
func setupRemoveEventLog() error {
	if setupRemoveEventLogFn != nil {
		return setupRemoveEventLogFn()
	}
	return removeEventLogSourceReal()
}

// errSetupStubElevated is reserved for future tests that want a
// typed sentinel for "stub returned elevated". Currently unused.
//
//nolint:unused // referenced by future setup tests per plan v13.
var errSetupStubElevated = errors.New("cli: setup elevation stub returned elevated")
