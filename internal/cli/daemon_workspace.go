package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
	"mcp-local-hub/servers"

	"github.com/spf13/cobra"
)

// newDaemonWorkspaceProxyCmd returns the `mcphub daemon workspace-proxy`
// subcommand the scheduler task launches per registered (workspace, language).
//
// Not intended for interactive use — the user runs `mcphub register` which
// creates the Task Scheduler entry that invokes this command at login. Kept
// `Hidden: true` to stay out of the default help output.
//
// Flow:
//  1. Validate flags (--port, --workspace, --language).
//  2. Canonicalize the workspace path and compute its 8-char key.
//  3. Load the registry and confirm (key, language) is registered.
//  4. Load the mcp-language-server manifest from the embedded FS and find
//     the matching LanguageSpec.
//  5. Construct a BackendLifecycle matching the language's backend kind.
//  6. Build LazyProxyConfig and hand it to daemon.LazyProxy.
//  7. Install SIGINT/SIGTERM handler that triggers graceful shutdown.
//  8. ListenAndServe; on shutdown, Stop the proxy within 5s.
func newDaemonWorkspaceProxyCmd() *cobra.Command {
	var (
		portFlag         int
		workspaceFlag    string
		languageFlag     string
		serverFlag       string
		registryOverride string
		hardCapFlag      int
		idleTTLFlag      time.Duration
	)
	c := &cobra.Command{
		Use:   "workspace-proxy",
		Short: "Launch the lazy proxy for one (workspace, language) tuple",
		Long: `Internal subcommand invoked by the scheduler task created by
'mcphub register'. Answers initialize/tools/list synthetically from the
embedded catalog and materializes the heavy backend on the first tools/call.

The scheduler task passes --workspace, --language, and --port; the proxy
reads the registry to confirm the tuple is registered and the manifest to
construct the backend lifecycle. Human invocation is not supported.`,
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			ordinaryLaunch, ordinaryErr := takeOrdinaryLSPRuntimeLaunch()
			projectLaunch, err := takeWorkspaceProxyLaunch(cmd.Flags().Changed("registry"))
			if err := errors.Join(ordinaryErr, err); err != nil {
				return err
			}
			if ordinaryLaunch != nil && projectLaunch != nil {
				return errors.New("workspace proxy cannot combine ordinary and automatic creator bindings")
			}
			if portFlag <= 0 {
				return fmt.Errorf("--port is required and must be > 0")
			}
			if workspaceFlag == "" || languageFlag == "" {
				return fmt.Errorf("--workspace and --language are required")
			}
			var ordinaryRuntime *ordinaryLSPRuntimeLaunch
			var ordinaryStartedAt time.Time
			if ordinaryLaunch != nil {
				proof, err := api.ConfirmOrdinaryLSPProxyLaunch(cmd.Context(), *ordinaryLaunch)
				if err != nil {
					return err
				}
				pid := os.Getpid()
				startedAt, ok := process.ProcessStartTime(pid)
				if !ok || proof.ProxyPID != pid || proof.ProxyStartedAt != startedAt.UTC().Format(time.RFC3339Nano) ||
					proof.Language != languageFlag || proof.Port != portFlag {
					return errOrdinaryLSPRuntimeLaunch
				}
				ordinaryStartedAt = startedAt
				ordinaryRuntime = &ordinaryLSPRuntimeLaunch{
					RegistryPath: proof.RegistryPath, Workspace: proof.Workspace, Selector: proof.Selector,
					Registration: api.LSPRuntimeRegistration{
						WorkspaceKey: proof.WorkspaceKey, Language: proof.Language,
						RegistrationID: proof.RegistrationID, Port: proof.Port,
					},
				}
			}
			if serverFlag == "" {
				serverFlag = "mcp-language-server"
			}
			// DM-3 mirror: capture launch failure into the lazy-proxy log
			// file. Same reasoning as newDaemonCmdReal — Task Scheduler
			// records last_result=1 but loses mcphub's stderr, so without
			// this wrap registry/manifest/bind errors leave no diagnostic
			// trail.
			//
			// Codex r1 P2 fix: install the defer BEFORE
			// CanonicalWorkspacePath so stale workspace registrations
			// (path moved/deleted) also produce a diagnostic line — that
			// is the most common scheduler-failure path and the one with
			// the worst observability gap. logPath starts as a
			// pre-canonicalization fallback (`lazy-proxy-<lang>-pre.log`)
			// and gets refined to `lsp-<wsKey>-<lang>.log` once wsKey is
			// known. The deferred closure captures `logPath` by reference
			// so the refinement is visible at fire time.
			logPath := filepath.Join(logBaseDir(),
				fmt.Sprintf("lazy-proxy-%s-pre.log", languageFlag))
			daemonLabel := "lazy-proxy-" + languageFlag
			defer func() {
				if err != nil {
					writeLaunchFailure(logPath,
						"mcp-language-server",
						daemonLabel,
						err)
				}
			}()
			// Pre-existing orphan class (deep-sec P3-b, note-only — NOT fixed
			// here). This uses the STRICT canonicalizer, which fails when the
			// workspace dir was DELETED after registration; the proxy then exits
			// non-zero ("canonical workspace path") and the supervisor churns it
			// toward quarantine. The reconcile orphan-exclusion guard does NOT
			// suppress this case: that guard keys on api.LSPRegistryRowBacksDescriptor,
			// which uses the TOLERANT CanonicalWorkspacePathForCleanup (best-effort
			// on a missing dir) and therefore still FINDS the backing row, so the
			// descriptor is NOT classified as an orphan and is still spawned. The
			// strict/tolerant asymmetry (this spawn path vs. the predicate) is the
			// gap. Closing it (e.g. excluding descriptors whose workspace dir is
			// gone, or auto-unregistering on deleted-dir) is a separate tracked
			// follow-up, intentionally out of scope for this PR.
			canonical, err := api.CanonicalWorkspacePath(workspaceFlag)
			if err != nil {
				return fmt.Errorf("canonical workspace path: %w", err)
			}
			if ordinaryRuntime != nil && !samePath(ordinaryRuntime.Workspace, canonical) {
				return errOrdinaryLSPRuntimeLaunch
			}
			wsKey := api.WorkspaceKey(canonical)
			// Legacy key for one-shot migration of registry rows
			// created before EvalSymlinks-based canonicalization
			// landed. Computed up-front so the registry-load fallback
			// below has it without re-reading the filesystem.
			var legacyWSKey string
			if projectLaunch == nil {
				legacyCanonical, err := api.CanonicalWorkspacePathLegacyCompat(workspaceFlag)
				if err != nil {
					return fmt.Errorf("legacy canonical workspace path: %w", err)
				}
				legacyWSKey = api.WorkspaceKey(legacyCanonical)
			}
			// Refine to the canonical lsp-<wsKey>-<lang>.log path now
			// that wsKey is known; subsequent failures (registry, bind,
			// manifest, …) land in the same file the proxy itself
			// writes, so the GUI Logs picker can surface them too.
			// We intentionally use the PRIMARY wsKey here for the
			// initial bootstrap path so a fresh install always lands
			// in the new-style filename. If we fall back to the legacy
			// key below, logPath is re-refined post-fallback so the
			// proxy and the cli agree on the file.
			logPath = filepath.Join(logBaseDir(),
				fmt.Sprintf("lsp-%s-%s.log", wsKey, languageFlag))
			daemonLabel = "lsp-" + wsKey + "-" + languageFlag
			sigCh := make(chan os.Signal, 1)
			defer signal.Stop(sigCh)
			var proxy *daemon.LazyProxy
			defer func() {
				if proxy != nil {
					err = finishWorkspaceProxy(proxy.Stop, err, logPath, daemonLabel)
				}
			}()

			var entry api.WorkspaceEntry
			var releaseUnlock func() error
			regPath := registryOverride
			if projectLaunch == nil {
				if regPath == "" {
					regPath, err = api.DefaultRegistryPath()
					if err != nil {
						return fmt.Errorf("registry path: %w", err)
					}
				}
				if ordinaryRuntime != nil && !samePath(ordinaryRuntime.RegistryPath, regPath) {
					return errOrdinaryLSPRuntimeLaunch
				}
				reg := api.NewRegistry(regPath)
				// Acquire the registry flock BEFORE the existence check and hold
				// it through Bind so `mcphub unregister` can't race us out of
				// the registry between check and listener.Bind. Once Bind returns
				// the port is actually listening, so a post-unlock unregister's
				// kill-by-port will find and terminate the proxy.
				unlock, err := reg.Lock()
				if err != nil {
					return fmt.Errorf("registry lock: %w", err)
				}
				var releaseErr error
				releaseUnlock = func() error {
					if unlock != nil {
						if unlockErr := unlock(); unlockErr != nil {
							releaseErr = errors.Join(releaseErr, unlockErr)
						}
						unlock = nil
					}
					return releaseErr
				}
				defer func() {
					if unlock != nil {
						if deferredReleaseErr := releaseUnlock(); deferredReleaseErr != nil {
							err = errors.Join(err, fmt.Errorf("workspace proxy %s/%s: could not release the registry lock: %w", wsKey, languageFlag, deferredReleaseErr))
						}
					}
				}()
				if err := reg.Load(); err != nil {
					return fmt.Errorf("load registry: %w", err)
				}
				var ok bool
				entry, ok = reg.Get(wsKey, languageFlag)
				activeWSKey := wsKey
				if !ok && legacyWSKey != wsKey {
					entry, ok = reg.Get(legacyWSKey, languageFlag)
					if ok {
						activeWSKey = legacyWSKey
						// Re-refine logPath/daemonLabel so the proxy
						// and the cli agree on the same log file. A
						// proxy launched by a scheduler task created
						// under the legacy key writes to the legacy
						// filename; without this re-refine, our own
						// error logging would split into the new-key
						// filename and the operator would miss them.
						logPath = filepath.Join(logBaseDir(),
							fmt.Sprintf("lsp-%s-%s.log", activeWSKey, languageFlag))
						daemonLabel = "lsp-" + activeWSKey + "-" + languageFlag
					}
				}
				if !ok {
					return fmt.Errorf("not registered: workspace %s language %s (key %s)",
						canonical, languageFlag, wsKey)
				}
				if ordinaryRuntime != nil {
					if err := ordinaryRuntime.matches(regPath, canonical, entry); err != nil {
						return err
					}
				}
				// Scheduler task args and the registry are two sources of truth
				// that can drift (stale task XML, manual edits, partial recovery).
				// If --port mismatches entry.Port, coming up anyway would bind a
				// port clients and status-metadata don't expect, producing a
				// silently-broken registration that still looks healthy in
				// `mcphub workspaces`.
				//
				// FIX-3 (P1-2 root): distinguish a STALE REGISTRY ROW from a genuine
				// mis-registration. When supervisor-intent (the authority the supervisor
				// spawns this proxy FROM) agrees with our --port and ONLY the registry row
				// disagrees, the divergence is the ephemeral-collision self-heal's
				// crash/double-fault residue (registry=newPort / intent=oldPort, or the
				// inverse). Returning a plain exit-1 there BRICKS the LSP daemon forever —
				// the self-heal keys on exit-3, so it never re-drives, and the crash loop
				// marches to quarantine → parole → same exit-1 → re-quarantine. Classify it
				// as bind-refused-equivalent (exit-3) so the supervisor reallocates a fresh
				// pool port and rewrites BOTH stores consistently. A genuine mis-registration
				// (our --port itself is stale relative to intent, or intent has no matching
				// descriptor) keeps the original fail-closed exit-1 ("run mcphub register")
				// so it is never swept into a self-heal loop.
				if entry.Port != portFlag {
					if err := reg.CheckLSPProxyStartupLocked(entry); err != nil {
						return fmt.Errorf("admit workspace proxy startup: %w", err)
					}
					var intent *api.SupervisorIntentFile
					if ip, perr := api.ResolveSupervisorIntentPathForProxy(); perr == nil {
						// nil on any read error → classify falls back to exit-1 (fail-closed).
						intent, _ = api.ReadSupervisorIntent(ip)
					}
					return classifyLSPPortMismatch(intent, workspaceFlag, languageFlag, portFlag, entry.Port, activeWSKey)
				}
				entry, err = reg.AdmitLSPProxyStartupLocked(entry)
				if err != nil {
					return fmt.Errorf("admit workspace proxy startup: %w", err)
				}
			}

			// Load the manifest from the embedded FS and locate the language spec.
			f, err := servers.Manifests.Open(serverFlag + "/manifest.yaml")
			if err != nil {
				return fmt.Errorf("open embedded manifest %s: %w", serverFlag, err)
			}
			defer f.Close()
			m, err := config.ParseManifest(f)
			if err != nil {
				return fmt.Errorf("parse manifest: %w", err)
			}
			var spec config.LanguageSpec
			for _, l := range m.Languages {
				if l.Name == languageFlag {
					spec = l
					break
				}
			}
			if spec.Name == "" {
				return fmt.Errorf("manifest %s lacks language %q", serverFlag, languageFlag)
			}

			readinessFatalCh := make(chan error, 1)

			// Both registry owners hold their admission lock through Bind.
			bind := func(row api.WorkspaceEntry, path string, project *api.ProjectProxyBootstrapV1) error {
				cfg := daemon.LazyProxyConfig{
					WorkspaceKey:        row.WorkspaceKey,
					WorkspacePath:       canonical,
					ProjectSelector:     row.ProjectSelector,
					LSPRegistrationID:   row.LSPRegistrationID,
					Language:            languageFlag,
					BackendKind:         spec.Backend,
					Port:                portFlag,
					RegistryPath:        path,
					MaterializedHardCap: hardCapFlag,
					IdleBackendTTL:      idleTTLFlag,
					ProjectProxy:        project,
				}
				if project != nil {
					launch := *projectLaunch
					cfg.RedeemProjectOperation = func(ctx context.Context, grant api.ProjectOperationGrant) error {
						return api.RedeemProjectOperation(ctx, launch, grant)
					}
					cfg.CheckProjectOperationCreate = func(ctx context.Context) error {
						return api.CheckProjectOperationCreate(ctx, launch)
					}
					cfg.AdmitProjectOperationSend = func(ctx context.Context, grant api.ProjectOperationGrant) error {
						return api.AdmitProjectOperationSend(ctx, launch, grant)
					}
				}
				cfg.Lifecycle = buildWorkspaceBackendLifecycle(spec, canonical, languageFlag, logPath)
				if cfg.Lifecycle == nil {
					return fmt.Errorf("unsupported backend %q for language %q", spec.Backend, languageFlag)
				}
				wrapperPID := os.Getpid()
				wrapperStartedAt := ordinaryStartedAt
				if ordinaryRuntime != nil {
					writer := ordinaryRuntime.writer(wrapperPID, wrapperStartedAt)
					cfg.OrdinaryRuntimeWriter = &writer
				} else {
					var ok bool
					wrapperStartedAt, ok = process.ProcessStartTime(wrapperPID)
					if !ok {
						return fmt.Errorf("resolve workspace proxy kernel start time for readiness")
					}
				}
				cfg.Readiness = daemon.LazyProxyReadinessConfig{
					TaskName: row.TaskName, WrapperPID: wrapperPID, WrapperStartedAt: wrapperStartedAt,
					Commit: api.DialSupervisorIPCCommitLazyProxyReadiness, Fatal: readinessFatalCh,
				}
				proxy = daemon.NewLazyProxy(cfg)
				signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
				if err := proxy.Bind(); err != nil {
					err = fmt.Errorf("bind proxy: %w", err)
					if project == nil {
						return bindRefusedExit(err)
					}
					return err
				}
				return nil
			}
			if projectLaunch != nil {
				if err := bindAutomaticWorkspaceProxy(cmd.Context(), *projectLaunch, canonical, languageFlag, spec.Backend, portFlag, bind); err != nil {
					return err
				}
				if err := cmd.Context().Err(); err != nil {
					return err
				}
			} else {
				if err := bind(entry, regPath, nil); err != nil {
					return err
				}
				if releaseErr := releaseUnlock(); releaseErr != nil {
					return fmt.Errorf("workspace proxy %s/%s: listener bound but could not release the registry lock before serving: %w", wsKey, languageFlag, releaseErr)
				}
			}
			if proxy == nil {
				return errors.New("workspace proxy bind did not return a listener owner")
			}

			errCh := make(chan error, 1)
			go func() { errCh <- proxy.Serve() }()

			var failure error
			select {
			case <-sigCh:
			case <-cmd.Context().Done():
			case err := <-errCh:
				if errors.Is(err, http.ErrServerClosed) {
					return nil
				}
				failure = fmt.Errorf("lazy proxy: %w", err)
			case readinessErr := <-readinessFatalCh:
				failure = fmt.Errorf("lazy proxy readiness settlement: %w", readinessErr)
			}
			return failure
		},
	}
	c.Flags().IntVar(&portFlag, "port", 0, "TCP port to bind (required; allocated by `mcphub register`)")
	c.Flags().StringVar(&workspaceFlag, "workspace", "", "absolute workspace path (required)")
	c.Flags().StringVar(&languageFlag, "language", "", "language name matching a manifest entry (required)")
	c.Flags().StringVar(&serverFlag, "server", "mcp-language-server", "embedded manifest to read LanguageSpec from")
	c.Flags().IntVar(&hardCapFlag, "materialized-hard-cap", daemon.DefaultLSPMaterializedHardCap, "maximum concurrently materialized LSP backends; 0 disables the cap")
	c.Flags().DurationVar(&idleTTLFlag, "idle-backend-ttl", daemon.DefaultLSPIdleBackendTTL, "stop materialized LSP backend after this idle duration; 0 disables idle reaping (the cold-start probation watchdog stays active)")
	// Hidden override for tests and for operators repointing at a non-default
	// registry layout. Users should never touch this.
	c.Flags().StringVar(&registryOverride, "registry", "", "override registry YAML path (test/ops)")
	_ = c.Flags().MarkHidden("materialized-hard-cap")
	_ = c.Flags().MarkHidden("idle-backend-ttl")
	_ = c.Flags().MarkHidden("registry")
	return c
}

// finishWorkspaceProxy preserves the daemon's exit contract and reports the
// shutdown error through the same diagnostic path as the original failure.
func finishWorkspaceProxy(stop func(context.Context) error, failure error, logPath, daemonLabel string) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := stop(shutdownCtx); err != nil {
		stopErr := fmt.Errorf("proxy stop: %w", err)
		if failure != nil {
			return errors.Join(failure, stopErr)
		}
		fmt.Fprintf(daemon.DaemonDiagWriter(), "warn: %v\n", stopErr)
		// Scheduled daemons suppress stderr, so save the graceful-stop
		// diagnostic even though there is no command error for RunE to log.
		writeLaunchFailure(logPath, "lazy-proxy", daemonLabel, stopErr)
	}
	return failure
}

// buildWorkspaceBackendLifecycle returns the matching BackendLifecycle for
// a LanguageSpec. Returns nil for unknown backend kinds — the caller emits
// a clear error.
func buildWorkspaceBackendLifecycle(spec config.LanguageSpec, canonicalWorkspace, language, logPath string) daemon.BackendLifecycle {
	switch spec.Backend {
	case "gopls-mcp":
		extra := append([]string(nil), spec.ExtraFlags...)
		if len(extra) == 0 {
			extra = []string{"mcp"}
		}
		return daemon.NewGoplsMCPStdio(daemon.GoplsMCPStdioConfig{
			WrapperCommand: spec.LspCommand,
			ExtraArgs:      extra,
			Workspace:      canonicalWorkspace,
			LogPath:        logPath,
		})
	case "mcp-language-server":
		args := []string{"-workspace", canonicalWorkspace, "-lsp", spec.LspCommand}
		if len(spec.ExtraFlags) > 0 {
			args = append(args, "--")
			args = append(args, spec.ExtraFlags...)
		}
		return daemon.NewMcpLanguageServerStdio(daemon.McpLanguageServerStdioConfig{
			WrapperCommand: "mcp-language-server",
			WrapperArgs:    args,
			Workspace:      canonicalWorkspace,
			Language:       language,
			LogPath:        logPath,
			LSPCommand:     spec.LspCommand, // enables pre-flight for LSP-missing → LifecycleMissing
		})
	default:
		return nil
	}
}

// classifyLSPPortMismatch (FIX-3) decides how a workspace-LSP proxy reacts when its
// registry-row port disagrees with its own --port. It returns a SELF-HEALING exit-3
// error (daemonBindRefusedExitError) when supervisor-intent — the authority the
// supervisor spawns this proxy from — AGREES with our --port (so only the registry
// row is stale, the ephemeral-collision self-heal's crash/double-fault residue), and
// the original fail-closed exit-1 error otherwise (a genuine mis-registration, or any
// case where intent could not confirm our --port). intent may be nil (read failed) →
// exit-1. This is bounded to the dynamic-pool workspace-LSP proxy by construction:
// only `daemon workspace-proxy` reaches this code, and lspIntentDescriptorPort matches
// solely IsWorkspaceLSPProxyDescriptor rows, so a fixed-daemon mis-registration can
// never be swept into the self-heal loop.
func classifyLSPPortMismatch(intent *api.SupervisorIntentFile, workspacePath, language string, portFlag, registryPort int, activeWSKey string) error {
	if p, ok := lspIntentDescriptorPort(intent, workspacePath, language); ok && p == portFlag {
		return &daemonBindRefusedExitError{err: fmt.Errorf(
			"registry row for (%s, %s) has stale port %d while supervisor-intent (the spawn authority) agrees with --port=%d; treating as bind-refused-equivalent (exit %d) so the supervisor reallocates a fresh pool port and reconciles both stores",
			activeWSKey, language, registryPort, portFlag, exitBindRefused)}
	}
	return fmt.Errorf("port mismatch: --port=%d but registry entry for (%s, %s) has port %d; run `mcphub register` to reconcile",
		portFlag, activeWSKey, language, registryPort)
}

// lspIntentDescriptorPort returns the --port of the supervisor-intent workspace-LSP
// descriptor matching (workspacePath, language), or (0,false) when absent/unparseable.
// The match is exact on the descriptor's --workspace / --language argv tokens: for a
// supervisor-spawned proxy our own flags ARE that descriptor's argv verbatim, so an
// exact string match uniquely finds our own row. A missing intent, a missing matching
// row, or a non-integer --port all yield (0,false) → the caller keeps exit-1.
func lspIntentDescriptorPort(intent *api.SupervisorIntentFile, workspacePath, language string) (int, bool) {
	if intent == nil {
		return 0, false
	}
	for i := range intent.Daemons {
		d := intent.Daemons[i]
		if !api.IsWorkspaceLSPProxyDescriptor(d) {
			continue
		}
		if descriptorArgValue(d.Args, "--workspace") != workspacePath ||
			descriptorArgValue(d.Args, "--language") != language {
			continue
		}
		if raw := descriptorArgValue(d.Args, "--port"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				return n, true
			}
		}
		return 0, false
	}
	return 0, false
}

// descriptorArgValue returns the value token following the FIRST occurrence of flag
// in a `daemon <kind> …` descriptor's args, or "" when absent. Scoped to i>=2 (past
// the "daemon <kind>" prefix) to mirror api.descriptorArgPort's scan discipline, so a
// stray leading token can never be mistaken for a flag.
func descriptorArgValue(args []string, flag string) string {
	for i := 2; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}
