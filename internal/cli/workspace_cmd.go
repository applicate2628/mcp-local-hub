// Package cli — `mcphub workspace {register, unregister, list, set-default,
// bootstrap}` subcommands for the dynamic-pool serena flow (Phases B.2 +
// B.3 of docs/superpowers/plans/2026-05-20-serena-supervisor-unified.md).
//
// Distinct from the existing `mcphub workspaces` (plural) command, which
// lists every (workspace, language) tuple in the registry across all
// backends. The singular `workspace` command group is the serena-specific
// operator surface for one-workspace-one-daemon dynamic-pool entries
// (Language == api.SerenaLanguageSentinel).
//
// The set-default flag is persisted in a sidecar file
// (`<state-dir>/default-workspace.txt`) carrying one canonical workspace
// path. This is intentionally a separate file rather than a field on
// WorkspaceEntry so the change stays inside the Phase B.2 file boundary
// (`internal/cli/workspace_cmd.go` only) and avoids registry schema
// churn — Phase F is the consumer and can promote it to a registry
// field if needed when the routing seam lands.
package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
)

// defaultWorkspaceFilename is the sidecar file alongside workspaces.yaml
// that records the operator-selected default serena workspace by its
// canonical path. Absent file = no default. Empty file = no default.
// Phase F (no-path-args routing) consumes this.
//
// The marker read/write/clear logic is owned by internal/api
// (api.DefaultWorkspaceFilename + the api.*DefaultWorkspace* helpers) so the
// GUI auto-prune sweeper — which cannot import internal/cli — shares ONE owner.
// This constant aliases the api owner's name so the existing CLI call sites and
// tests keep compiling against the cli-package identifier.
const defaultWorkspaceFilename = api.DefaultWorkspaceFilename

// loadSerenaManifestForCLI is the test-injectable manifest loader. The
// production form goes through the embed-first manifest pipeline
// (`api.NewAPI().ManifestGet`); the override seam below lets tests
// hand-shape a manifest (e.g. the legacy `kind: global` embed shape, or a
// daemon_template.port_pool block). The loaded manifest is the CATALOG input
// to the shared dynamic-pool service (api.EffectiveSerenaPortPool), which
// supplies a built-in default port pool when the embed has no daemon_template
// — so `register` works against the current `kind: global` embed without
// requiring a manifest migration first (Phase 2 cycle-break, finding #3).
var loadSerenaManifestForCLI = loadSerenaManifestFromDisk

// unregisterLSPWorkspaceFn is the test-injectable seam over the paired LSP
// teardown. The production form is (*api.API).Unregister, which removes each
// LSP (workspace_key, language) row TOGETHER WITH its supervisor-intent
// descriptor (removeLSPSupervisorIntent + reconcile + kill-by-port + scheduler
// delete + client-entry removal), so a removed registry row never leaves an
// orphaned intent descriptor behind for the reconciler to spawn-and-quarantine.
// `mcphub workspace unregister` previously removed LSP rows via the bare
// reg.RemoveByBackend, which dropped the registry row WITHOUT the paired intent
// teardown — the source of the orphaned-LSP-daemon quarantine bug. CLI tests
// stub this so they stay hermetic (no real scheduler / netstat / IPC dial).
// The workspace argument is the operator-supplied path, not the resolved
// canonical path, so api.Unregister can compute its own legacy-key fallback for
// pre-symlink-canonicalization registry rows.
var unregisterLSPWorkspaceFn = func(workspacePath string, languages []string) (*api.UnregisterReport, error) {
	return api.NewAPI().Unregister(workspacePath, languages)
}

// removeSerenaSupervisorIntentFn is the test-injectable seam over the serena
// supervisor-descriptor teardown. The production form is
// (*api.API).RemoveSerenaSupervisorIntentForWorkspace, which on a LIVE
// supervisor nudges a reconcile and — on a reconcile failure — RESTORES the
// descriptor and returns a retry-asking error. The unregister flow runs this
// teardown BEFORE committing the registry-row delete (bot r32 P2): the registry
// row is the durable record that drives the paired teardown, so it must outlive
// a failed teardown — otherwise a restored descriptor + a gone registry row
// leaves an orphan that no retry can clean up. CLI tests stub this so they stay
// hermetic and can drive the teardown-failure branch deterministically.
var removeSerenaSupervisorIntentFn = func(workspacePath string) (bool, error) {
	return api.NewAPI().RemoveSerenaSupervisorIntentForWorkspace(workspacePath)
}

// loadSerenaManifestFromDisk is the production manifest loader. It uses
// the same MCPHUB_MANIFEST_DIR_OVERRIDE seam the api package honors, so
// tests that set the override env get hermetic manifests.
func loadSerenaManifestFromDisk() (*config.ServerManifest, error) {
	a := api.NewAPI()
	data, err := a.ManifestGet("serena")
	if err != nil {
		return nil, fmt.Errorf("load serena manifest: %w", err)
	}
	m, err := config.ParseManifest(strings.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse serena manifest: %w", err)
	}
	return m, nil
}

// serenaPortPool resolves the port pool to allocate serena workspace
// daemons from. It delegates to the shared dynamic-pool service
// (api.EffectiveSerenaPortPool — internal/api/serena_dynamic_pool.go), the
// single owner of serena port-pool + template policy (Phase 2, finding #3).
//
// The service prefers the embed's daemon_template.port_pool when present, else
// falls back to a built-in dynamic-pool default. This is the cycle-break: the
// resolver NO LONGER fails closed on the legacy `kind: global` embed (which has
// no daemon_template) — `register` allocates from the service's effective pool
// instead. Migrating the embed to the dynamic-pool shape later automatically
// switches the source to its own declared pool with no change here.
func serenaPortPool(m *config.ServerManifest) (config.PortPool, error) {
	return api.EffectiveSerenaPortPool(m)
}

// newWorkspaceCmd builds the `mcphub workspace` parent command. The
// subcommands wire B.1 registry primitives (`PutSerena` / `SerenaEntries`
// / `RemoveByBackend` / `AllocateSerenaPort`) into the operator surface.
func newWorkspaceCmd(profile func() WorkspaceProfileReads) *cobra.Command {
	c := &cobra.Command{
		Use:   "workspace",
		Short: "Manage workspaces and discover project endpoints",
		Long: `Group of subcommands for the serena dynamic-pool architecture (Phase B
of the v0.5.x serena-supervisor unified plan). Each registered workspace
gets its own long-lived serena daemon bootstrapped on --project <abs-path>
with languages snapshotted from .serena/project.yml at register time.

Distinct from the existing ` + "`mcphub workspaces`" + ` (plural) command, which
enumerates every (workspace, language) tuple across all backends. The
singular ` + "`mcphub workspace`" + ` group manages Serena rows and generates
Codex profiles and endpoint lists for registered LSP workspaces.

Subcommands:
  bootstrap     Initialize .serena/project.yml from a directory survey
  register      Register a workspace + allocate a serena port
  unregister    Remove a workspace from the registry
  list          List registered serena workspaces
  set-default   Mark a workspace as default for no-path-args routing
  prune         Bulk-remove registry rows for orphaned (dead) workspaces
  endpoints     Print ready project-scoped MCP endpoints as JSON
  codex-profile Generate project-scoped Codex MCP configuration
`,
	}
	c.AddCommand(newWorkspaceRegisterCmd())
	c.AddCommand(newWorkspaceUnregisterCmd())
	c.AddCommand(newWorkspaceListCmd())
	c.AddCommand(newWorkspaceSetDefaultCmd())
	c.AddCommand(newWorkspaceBootstrapCmd())
	c.AddCommand(newWorkspacePruneCmd())
	c.AddCommand(newWorkspaceCodexProfileCmd(profile))
	c.AddCommand(newWorkspaceEndpointsCmd(profile))
	return c
}

// newWorkspaceRegisterCmd builds `mcphub workspace register <path>
// [--default] [--languages cpp,typescript,markdown]`.
func newWorkspaceRegisterCmd() *cobra.Command {
	var setDefault bool
	var languagesFlag string
	c := &cobra.Command{
		Use:   "register <path>",
		Short: "Register a workspace for serena dynamic-pool routing",
		Long: `Allocate a serena port from the effective dynamic-pool port range
and persist the workspace as a serena (sentinel) row in workspaces.yaml.
The port range comes from the embedded serena manifest's daemon_template
when it declares one, else from a built-in dynamic-pool default.

Behavior:
  - Reads .serena/project.yml under <path> for the languages snapshot.
  - --languages <list> overrides the .serena/project.yml read.
  - If .serena/project.yml is missing AND --languages is empty, the
    command refuses with an explicit guidance to run
    ` + "`mcphub workspace bootstrap <path>`" + ` first (B.3).
  - --default marks this workspace as the default for no-path-args routing
    (Phase F). Replaces any prior default. The marker lives in a sidecar
    file next to workspaces.yaml.
  - A second register against the same workspace_key is rejected; use
    ` + "`mcphub workspace unregister`" + ` first if you intend to re-register.

	Examples:
	  mcphub workspace register <workspace>
	  mcphub workspace register <workspace> --default
	  mcphub workspace register <workspace> --languages cpp,typescript,markdown
`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceRegister(cmd, args[0], setDefault, languagesFlag)
		},
	}
	c.Flags().BoolVar(&setDefault, "default", false,
		"mark this workspace as the default for no-path-args routing (Phase F)")
	c.Flags().StringVar(&languagesFlag, "languages", "",
		"comma-separated language list (overrides .serena/project.yml)")
	return c
}

func runWorkspaceRegister(cmd *cobra.Command, rawPath string, setDefault bool, languagesFlag string) (err error) {
	canonical, err := api.CanonicalWorkspacePath(rawPath)
	if err != nil {
		return err
	}
	wsKey := api.WorkspaceKey(canonical)

	// 1. Resolve languages: flag overrides, otherwise read .serena/project.yml.
	var languages []string
	if languagesFlag != "" {
		languages = splitAndTrim(languagesFlag, ",")
	} else {
		parsed, err := readSerenaProjectSchema(canonical)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf(".serena/project.yml not found in %s — "+
					"run `mcphub workspace bootstrap %s` first, "+
					"or pass --languages explicitly", canonical, canonical)
			}
			return fmt.Errorf("read .serena/project.yml: %w", err)
		}
		languages = parsed.Languages
		if parsed.Compatibility {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning [SERENA_PROJECT_SCHEMA_COMPAT]: %s uses `%s`; Serena 1.7.0 accepts it for compatibility, but current generated schema uses `language_servers`.\n  migrate without replacing other project settings: mcphub workspace bootstrap \"%s\" --migrate-serena-schema\n", canonical, parsed.Form, canonical)
		}
	}
	if len(languages) == 0 {
		return fmt.Errorf("no languages resolved for workspace %s "+
			"(empty .serena/project.yml or --languages= flag)", canonical)
	}
	sort.Strings(languages)

	// 2. Resolve serena's EFFECTIVE port pool via the shared dynamic-pool
	// service (Phase 2). The embed is the catalog input; the service supplies
	// a built-in default pool when the embed has no daemon_template, so this
	// no longer fails closed on the legacy `kind: global` embed.
	m, err := loadSerenaManifestForCLI()
	if err != nil {
		return err
	}
	pool, err := serenaPortPool(m)
	if err != nil {
		return err
	}

	// 3. Acquire registry flock and load.
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		return err
	}
	reg := api.NewRegistry(regPath)
	unlock, err := reg.Lock()
	if err != nil {
		return err
	}
	// The release callback is called explicitly after reg.Save() and the --default
	// marker write below (steps 6 + 6a), BEFORE the supervisor-materialization
	// step (8) — never held across it. The marker write is deliberately INSIDE
	// the hold so it is ordered against a concurrent unregister's row delete
	// (see step 6a); the hold still ends before step 8, which is the part that
	// matters. RepairSerenaIntentFromRegistry (invoked server-side, inside the
	// running supervisor's handleReconcile, by the reconcile-apply call at
	// step 8) takes its OWN registry flock with only a brief bounded retry
	// (~250ms total, tryLockRegistryBrief); holding THIS command's lock
	// across that call would starve it into a silent no-op on every single
	// register — which was the concrete mechanism behind the P1 this fixes
	// (see the commit message). Clearing unlock after the explicit one-shot
	// release disarms the deferred early-return guard.
	defer func() {
		api.ReleaseAndJoin(&err, unlock, "workspace register: registration outcome above stands, but could not release the registry lock")
	}()
	if err := reg.Load(); err != nil {
		return err
	}

	// 4. Reject duplicate registration. B.1 default-unregister-LSP-only
	// semantics make it ambiguous to silently re-register a serena row
	// (it would clobber the Languages snapshot + RegisteredAt timestamp
	// from a prior `register --default` invocation).
	if _, exists := reg.GetSerena(wsKey); exists {
		return fmt.Errorf("workspace %s (key %s) is already registered for serena — "+
			"run `mcphub workspace unregister %s --backend serena` first if you intend to re-register",
			canonical, wsKey, canonical)
	}

	// 5. Allocate port from the serena pool.
	port, err := reg.AllocateSerenaPort(pool)
	if err != nil {
		return err
	}

	// 6. Build entry and PutSerena. Task name follows the serena-per-
	// workspace convention used by Phase D.2 (`mcp-local-hub-serena-<key>`).
	entry := api.WorkspaceEntry{
		WorkspaceKey:  wsKey,
		WorkspacePath: canonical,
		Language:      api.SerenaLanguageSentinel,
		Backend:       "serena",
		Port:          port,
		TaskName:      fmt.Sprintf("mcp-local-hub-serena-%s", wsKey),
		RegisteredAt:  time.Now().UTC(),
		RegisteredVia: "manual",
		Languages:     languages,
	}
	if err := reg.PutSerena(entry); err != nil {
		return err
	}
	if err := reg.Save(); err != nil {
		return err
	}

	// 6a. Write the --default marker while STILL HOLDING the registry lock, so
	//     the marker is ordered with respect to this row's creation rather than
	//     racing its removal.
	//
	//     Outside the lock this was a real corruption window: `mcphub workspace
	//     unregister` deletes the serena row (DeleteSerenaRow, under this same
	//     lock) and only THEN clears a matching default marker. A concurrent
	//     unregister could therefore complete BOTH steps in the gap between the
	//     release above and the marker write — its clear finding no marker to
	//     clear — after which this command created one pointing at a row that no
	//     longer exists. The settled check at step 8 reports the row gone but
	//     writing a marker is not something it can un-do, so the persisted
	//     default stayed dangling and no-path routing broke.
	//
	//     Under the lock, an unregister's row delete can only be sequenced
	//     BEFORE this whole hold (then step 4's duplicate check runs against a
	//     registry without the row, and this register legitimately recreates
	//     both) or AFTER it (then its own clear runs after this write and
	//     removes the marker with the row). No interleaving leaves a marker
	//     without its row.
	//
	//     This does NOT re-widen the hold across step 8 — the P1 defect this
	//     branch fixes. The marker write is a small local state-file write with
	//     no registry-lock dependency of its own (api.WriteDefaultWorkspace),
	//     and the release still happens before the supervisor materialization.
	//     Lock order stays registry -> marker everywhere (`workspace
	//     set-default` already does exactly this); nothing takes them the other
	//     way round, so there is no cycle.
	//
	//     Errors are non-fatal — registration already succeeded and the default
	//     is a UX nicety.
	defaultMarkerWritten := false
	if setDefault {
		if err := writeDefaultWorkspaceFn(filepath.Dir(regPath), canonical); err != nil {
			fmt.Fprintf(cmd.OutOrStderr(),
				"warning: workspace registered but failed to write default marker: %v\n", err)
		} else {
			defaultMarkerWritten = true
		}
	}

	// Release the registry lock NOW — see the acquisition comment at
	// acquisition time (step 3) for why this must happen before step 8 below.
	releaseErr := unlock()
	unlock = nil
	if releaseErr != nil {
		releaseErr = fmt.Errorf("release registry after workspace registration: %w", releaseErr)
	}

	// 6b. EXPLICIT serena register → bless this workspace's canonical root as a
	//     trusted root (area-5 co-design — REGRESSION-SAFETY). This is the serena
	//     counterpart of the LSP explicit-register bless (internal/api/register.go
	//     registerBlessTrustedRootFn). Without it the area-5 serena trust gate
	//     (AutoRegisterSerenaWorkspace step 2.5) would block the out-of-box serena
	//     auto-introduce that the install-and-it-works epic shipped: an explicit
	//     register would NOT seed trust for the tree, so a sibling `.serena`
	//     project under the same root could never auto-introduce. Blessing the
	//     canonical root here seeds the tree exactly as the LSP path does.
	//
	//     CRITICAL INVARIANT: this bless is reachable ONLY from EXPLICIT operator
	//     actions (this register command + `mcphub trust` + `mcphub setup
	//     --trusted-root` + the GUI Trusted-Roots panel), NEVER from the router's
	//     AutoRegisterSerenaWorkspace path — a self-blessing router would let an
	//     untrusted tool-call path bless itself and pass the gate on the very next
	//     request, re-opening the vulnerability (area-5 claim 10).
	//
	//     Bless the CANONICAL root the row stores (the same value the trust gate
	//     canonicalizes + compares). Best-effort / warn-only: a bless failure does
	//     NOT fail the register (the workspace IS registered); the worst case is a
	//     sibling needing its own explicit register/trust.
	if err := serenaRegisterBlessTrustedRootFn(canonical); err != nil {
		fmt.Fprintf(cmd.OutOrStderr(),
			"warning: workspace registered but could not record %s as a trusted root "+
				"(serena auto-introduce of sibling projects under this tree may require "+
				"`mcphub trust %s` or explicit register): %v\n", canonical, canonical, err)
	}

	// 7. (The --default marker is written at step 6a, under the registry lock.)

	// 8. Materialize the registration through the supervisor. Nudge an
	//    apply-mode reconcile: the running supervisor's handleReconcile
	//    self-heals any registry/intent split (RepairSerenaIntentFromRegistry,
	//    called server-side) BEFORE computing drift — so THIS workspace's
	//    just-committed registry row is appended to supervisor-intent.json
	//    and reconciled in the same round trip.
	//
	//    This is the fix for the register/unregister asymmetry: unregister
	//    already has a supervisor-materialization counterpart
	//    (removeSerenaSupervisorIntentFn ->
	//    RemoveSerenaSupervisorIntentForWorkspace), but register had none —
	//    it only ever wrote workspaces.yaml and printed an unconditional
	//    success, regardless of whether any daemon would ever spawn.
	//
	//    Gate the final success message on the COMPLETE SETTLED TUPLE (BLOCKING
	//    2 fix, mcphub-register-intent REVISE round 2): the reconcile request
	//    acknowledged (no error) AND, re-read FRESH from disk, the registry row
	//    STILL exists AND a spec-bearing supervisor-intent row exists for the
	//    SAME workspace key AND the two AGREE on port. A bare intent-presence
	//    boolean is not enough — it cannot tell a healthy registration apart
	//    from one whose registry row a concurrent unregister deleted in the
	//    same window, nor detect a stale captured port (a port reallocation
	//    after entry.Port was captured at step 5, or two descriptors converging
	//    on one port). Printing an unqualified success without the full tuple
	//    would reproduce the exact defect this fixes. On anything short of
	//    settled, KEEP the registry row (unless the settled check itself
	//    confirms it is already gone) and report an explicit, actionable
	//    partial-state error instead of rolling back.
	reconcileCtx, cancel := context.WithTimeout(cmd.Context(), api.DefaultTargetedReconcileTimeout)
	defer cancel()
	reconcileTarget := api.ReconcileTarget{
		WorkspaceKey:  entry.WorkspaceKey,
		WorkspacePath: entry.WorkspacePath,
		TaskName:      entry.TaskName,
		RegisteredAt:  entry.RegisteredAt.UTC().Format(time.RFC3339Nano),
		ExpectedPort:  entry.Port,
	}
	reconcileResp, reconcileErr := serenaRegisterReconcileFn(reconcileCtx, true, reconcileTarget)
	var settlementErr error
	if reconcileErr == nil {
		settlementErr = validateWorkspaceRegisterTargetSettlement(reconcileTarget, reconcileResp.TargetSettlement)
	}
	// Re-read the persisted generation after the server's settlement response.
	// On ready this closes the replacement window between the controller's
	// positive runtime proof and terminal output. On a non-ready/transport path
	// the same read remains diagnostic-only and cannot turn that path into
	// success.
	settled, checkErr := serenaRegisterSettledCheckFn(entry)
	if reconcileErr != nil || settlementErr != nil || checkErr != nil || !settled.Settled {
		// Compensate our own step-6a marker write when the check CONFIRMS the
		// row is gone. The step-6a ordering keeps a concurrent `workspace
		// unregister` from stranding it, but that is not the only way a row can
		// disappear under us (the GUI auto-prune sweeper's PruneWorkspace, a
		// hand-edited workspaces.yaml, an unregister whose own best-effort clear
		// failed). This command wrote the marker, so it owns undoing it once it
		// learns the row it named is not there — rather than leaving no-path
		// routing aimed at an unregistered workspace.
		//
		// Gated on checkErr == nil: a check that ERRORED proves nothing about
		// the row, and clearing a legitimately-set default on an I/O blip would
		// be its own defect. clearDefaultIfMatches is itself a no-op unless the
		// marker still names THIS canonical path, so a default someone else has
		// since claimed is never clobbered.
		markerCompensation := api.DefaultMarkerCompensationOutcome("")
		if defaultMarkerWritten && checkErr == nil && !settled.RegistryRowPresent {
			outcome, clearErr := clearDefaultWorkspaceForAbsentSerenaRegistrationFn(regPath, wsKey, canonical)
			if clearErr != nil {
				fmt.Fprintf(cmd.OutOrStderr(),
					"warning: could not clear the default-workspace marker for the vanished registration %s: %v\n",
					canonical, clearErr)
			} else {
				markerCompensation = outcome
			}
		}
		outputErr := printPartialReconcileRepair(cmd.OutOrStderr(), reconcileResp)
		partialErr := workspaceRegisterPartialStateError(canonical, wsKey, entry, settled, reconcileErr, settlementErr, checkErr, reconcileResp.SerenaRepairOutcome, reconcileResp.SerenaRepairError, markerCompensation)
		return errors.Join(releaseErr, &reconcileResultError{cause: errors.Join(reconcileErr, settlementErr, checkErr, partialErr, outputErr), response: reconcileResp})
	}

	// Re-read the settled registry row, then render only the API-owned batch
	// projection. This intentionally replaces the older endpoint-only check:
	// a successful reconcile is not authority to compare registry, intent,
	// status, readiness, or routing values in this presenter.
	freshRegistry := api.NewRegistry(regPath)
	if loadErr := freshRegistry.Load(); loadErr != nil {
		return errors.Join(releaseErr, loadErr)
	}
	freshEntry, present := freshRegistry.GetSerena(wsKey)
	if !present {
		return errors.Join(releaseErr, fmt.Errorf("SERENA_WORKSPACE_STATE_MISMATCH/intent_missing: settled workspace %s disappeared before projection", wsKey))
	}
	endpointCtx, endpointCancel := context.WithTimeout(cmd.Context(), api.DefaultTargetedReconcileTimeout)
	defer endpointCancel()
	projected, endpointErr := projectSerenaWorkspaceSnapshotForCLI(endpointCtx, []api.WorkspaceEntry{freshEntry}, api.SerenaWorkspaceProjectionModeRequireSettled)
	if endpointErr != nil || len(projected.Workspaces) != 1 {
		return errors.Join(releaseErr, fmt.Errorf(
			"SERENA_CLIENT_ENDPOINT_UNREADY: workspace %s (key %s) remains registered (workspace proxy port %d, task %s), but the client endpoint was not ready: %w\n  next step: confirm the supervisor/router is healthy, then run `mcphub reconcile --apply` and retry `mcphub workspace register %q`",
			canonical, wsKey, settled.Port, freshEntry.TaskName, endpointErr, canonical))
	}
	projection := projected.Workspaces[0]

	// A --default result is a terminal snapshot, not a promise derived from the
	// successful step-6a write. Another set-default may have won while reconcile
	// and the persisted-generation check ran. Re-read through the marker owner
	// immediately before any success output and project that fresh observation;
	// never compensate or overwrite a newer decision here.
	defaultProjection := workspaceRegisterDefaultNotRequested
	var defaultReadErr error
	if setDefault {
		defaultProjection, defaultReadErr = observeWorkspaceRegisterDefault(
			filepath.Dir(regPath), canonical)
	}

	// Print what is ACTUALLY committed (settled.Port, re-read fresh from the
	// registry by the settled check), never the entry.Port captured at
	// allocation time — the two agree here by construction (settled.Settled is
	// only true when they do), but settled.Port is the value the check itself
	// verified, so it is the honest one to print.
	fmt.Fprintf(cmd.OutOrStdout(),
		"Registered serena workspace %s (key %s)\n  client_endpoint: %s\n  endpoint_mode: %s\n  workspace_proxy: http://127.0.0.1:%d/mcp (internal; do not configure clients)\n  task: %s\n  language_servers: %s\n",
		canonical, wsKey, projection.ClientEndpoint, projection.EndpointMode, projection.WorkspaceProxyPort, projection.TaskName, strings.Join(projection.Languages, ", "))
	switch defaultProjection {
	case workspaceRegisterDefaultConfirmed:
		fmt.Fprintln(cmd.OutOrStdout(), "  default: yes")
	case workspaceRegisterDefaultChanged:
		fmt.Fprintln(cmd.OutOrStdout(), "  default: changed")
	case workspaceRegisterDefaultUnknown:
		fmt.Fprintln(cmd.OutOrStdout(), "  default: unknown")
		fmt.Fprintf(cmd.OutOrStderr(),
			"warning: workspace registered but the terminal default-workspace marker could not be read: %v\n",
			defaultReadErr)
	}
	return releaseErr
}

// serenaRegisterReconcileFn is the test-injectable seam over the targeted
// post-register supervisor settlement (step 8 above). Production uses the
// additive target-aware client; the old targetless API remains unchanged for
// every legacy caller that does not need a readiness proof.
// Tests stub this to avoid a live supervisor / IPC transport; a stub that
// wants to faithfully model "the supervisor received the request and
// self-healed" calls the real api.RepairSerenaIntentFromRegistry itself
// before returning its canned response — see
// TestWorkspaceRegisterSerena_LiveSupervisorMaterializesBeforeSuccess.
var serenaRegisterReconcileFn = api.DialSupervisorIPCReconcileTarget

// projectSerenaWorkspaceSnapshotForCLI is the single CLI adapter to the API
// authority projection. It owns no readiness or endpoint policy; all CLI
// surfaces render the returned batch and never compare its inputs locally.
var projectSerenaWorkspaceSnapshotForCLI = func(ctx context.Context, rows []api.WorkspaceEntry, mode api.SerenaWorkspaceProjectionMode) (api.SerenaWorkspaceProjectionOutputV1, error) {
	return api.NewAPI().ProjectSerenaWorkspaceSnapshotCurrent(ctx, rows, mode)
}

type workspaceRegisterTargetSettlementError struct {
	State  api.ReconcileTargetSettlementState
	Reason string
	Detail string
}

func (e *workspaceRegisterTargetSettlementError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("target settlement state=%s reason=%s: %s", e.State, e.Reason, e.Detail)
	}
	return fmt.Sprintf("target settlement state=%s reason=%s", e.State, e.Reason)
}

// validateWorkspaceRegisterTargetSettlement enforces only the additive wire
// contract. Runtime readiness remains exclusively controller-owned: the CLI
// accepts the exact echoed target when and only when the controller returns
// ready/ready, and never attempts its own PID, port, or liveness proof.
func validateWorkspaceRegisterTargetSettlement(expected api.ReconcileTarget, got *api.ReconcileTargetSettlement) error {
	if got == nil {
		return &workspaceRegisterTargetSettlementError{
			State:  api.ReconcileTargetSettlementIncomplete,
			Reason: api.ReconcileTargetReasonTargetUnsupported,
			Detail: "supervisor response omitted target_settlement",
		}
	}
	if got.Target != expected {
		return &workspaceRegisterTargetSettlementError{
			State:  api.ReconcileTargetSettlementFailed,
			Reason: api.ReconcileTargetReasonTargetGenerationReplaced,
			Detail: fmt.Sprintf("supervisor echoed a different target: got=%+v want=%+v", got.Target, expected),
		}
	}
	if got.State != api.ReconcileTargetSettlementReady || got.Reason != api.ReconcileTargetReasonReady {
		reason := got.Reason
		if reason == "" {
			reason = api.ReconcileTargetReasonTargetUnsupported
		}
		return &workspaceRegisterTargetSettlementError{
			State:  got.State,
			Reason: reason,
			Detail: got.Error,
		}
	}
	return nil
}

// serenaRegisterSettledResult is the outcome of the post-materialize SETTLED
// check (step 8): the complete tuple workspaceRegisterPartialStateError and
// the success print both need, instead of a bare presence boolean (BLOCKING 2
// fix, mcphub-register-intent REVISE round 2).
type serenaRegisterSettledResult struct {
	// Settled is true ONLY when RegistryRowPresent is true AND the intent
	// carries a matching spec-bearing daemon row AND the two AGREE on port.
	Settled bool
	// RegistryRowPresent reports whether THIS re-read (not the earlier
	// in-memory entry the command allocated) still finds the registry row.
	// Lets the partial-state error say honestly whether the registration is
	// still on disk, instead of unconditionally claiming "the registration
	// was kept" — false under a concurrent unregister.
	RegistryRowPresent bool
	// Port is the registry's currently-committed port when RegistryRowPresent
	// is true (0 otherwise) — what the command should PRINT on success, never
	// the entry.Port captured at allocation time (step 5), which a
	// concurrent port reallocation could have made stale by now.
	Port int
	// PoolIntroduced reports whether supervisor-intent.json carries ANY
	// runtime_spec-bearing daemon row — i.e. whether the serena dynamic pool
	// has been introduced at all on this host.
	//
	// It decides which recovery advice an unreachable supervisor gets. The
	// startup self-heal (RepairSerenaIntentFromRegistry) refuses to introduce
	// the FIRST runtime_spec row while a supervisor may be running (design
	// §7.1) and DEFERS instead, so "start the supervisor and it will pick this
	// up" is simply false on a host whose pool was never introduced — the
	// operator needs `mcphub migrate serena legacy-to-dynamic-pool` first, and
	// a retry of `workspace register` in the meantime is rejected as already
	// registered. Meaningful only when the check returned a nil error; a failed
	// intent read leaves it false without having proven anything, which is why
	// the message builder consults it only alongside checkErr == nil.
	PoolIntroduced bool
}

// serenaRegisterSettledCheckFn is the test-injectable seam that computes the
// settled tuple AFTER the reconcile-apply nudge (step 8 above) to gate the
// final success message. Defaults to the named production function below
// (rather than an inline closure) so a test that stubs it for one scenario
// can restore the REAL check for another by referencing
// realSerenaRegisterSettledCheck directly, instead of duplicating its body.
var serenaRegisterSettledCheckFn = realSerenaRegisterSettledCheck

// realSerenaRegisterSettledCheck is the production body of
// serenaRegisterSettledCheckFn. It re-reads BOTH the registry and
// supervisor-intent.json fresh (no caller-supplied snapshot) so the verdict
// reflects what is ACTUALLY committed at the moment of the call:
//
//  1. The registry row for the captured registration must still exist — a concurrent unregister
//     racing this register would otherwise leave an intent-presence-only
//     check reporting success for a workspace with NO registry row backing
//     it (worse than the original bug: an operator-invisible daemon).
//  2. The intent must carry a spec-bearing daemon row for the SAME key
//     (api.SupervisorIntentFile.SpecBearingSerenaDaemonForWorkspaceKey — the
//     single-owner matching loop shared with the bare presence predicate).
//  3. The registry row must retain the captured registration generation
//     (RegisteredAt) and workspace path. A same-key unregister/re-register can
//     otherwise make an older invocation certify the newer row.
//  4. The registry's Port and the matched daemon's api.EffectiveDaemonPort
//     must AGREE — catching a port reallocation that raced this register, or
//     (pre-BLOCKING-1-fix) a resurrected duplicate descriptor converging on
//     someone else's port.
//
// A missing intent file or a missing daemon row means "not settled" (false,
// nil error) rather than an error — the caller already has an explicit
// reconcileErr to report when the IPC call itself failed; this seam only
// answers the observable after-the-fact question "is this workspace's
// registration fully settled right now".
func realSerenaRegisterSettledCheck(expected api.WorkspaceEntry) (result serenaRegisterSettledResult, err error) {
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		return serenaRegisterSettledResult{}, err
	}
	reg := api.NewRegistry(regPath)
	unlock, err := reg.Lock()
	if err != nil {
		return serenaRegisterSettledResult{}, err
	}
	defer api.ReleaseAndJoin(&err, unlock, "serena register settlement: release registry lock")
	if err := reg.Load(); err != nil {
		return serenaRegisterSettledResult{}, err
	}
	row, ok := reg.GetSerena(expected.WorkspaceKey)
	if !ok {
		// The registry row is gone — a concurrent unregister beat this
		// register to it. Never settled regardless of intent state.
		return serenaRegisterSettledResult{}, nil
	}
	result = serenaRegisterSettledResult{RegistryRowPresent: true, Port: row.Port}
	if row.WorkspacePath != expected.WorkspacePath || !row.RegisteredAt.Equal(expected.RegisteredAt) {
		// A current row with this deterministic key is not enough: a concurrent
		// unregister/re-register owns a distinct invocation generation and must
		// not let this older command print success for it.
		return result, nil
	}

	intentPath, err := api.DefaultSupervisorIntentPath()
	if err != nil {
		return result, err
	}
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// No intent file at all: nothing is settled AND the dynamic pool is
			// definitively not introduced (PoolIntroduced stays false, which is
			// the truth here, not a default).
			return result, nil
		}
		return result, err
	}
	result.PoolIntroduced = intent.HasRuntimeSpecRow()
	daemon := intent.SpecBearingSerenaDaemonForWorkspaceKey(expected.WorkspaceKey)
	if daemon == nil {
		return result, nil
	}
	effPort, ok := api.EffectiveDaemonPort(*daemon)
	if !ok || effPort != row.Port {
		// Present on both sides but DISAGREEING — report the registry's port
		// for diagnostics but do not certify settlement.
		return result, nil
	}
	result.Settled = true
	return result, nil
}

// workspaceRegisterPartialStateError builds the operator-facing error for a
// serena register whose registration is NOT (yet) confirmed settled. Per the
// design this fixes: never print an unqualified success while the workspace
// is unusable — either it converged, or the message says plainly what did
// not happen and what to run next. The FIRST line is gated on
// settled.RegistryRowPresent (medium-item fix): claiming "the registration
// was kept" is only honest when THIS re-read actually confirmed the registry
// row is still there; a concurrent unregister that deleted it gets a
// different, accurate statement instead.
func workspaceRegisterPartialStateError(canonical, wsKey string, entry api.WorkspaceEntry, settled serenaRegisterSettledResult, reconcileErr, settlementErr, checkErr error, serenaRepairOutcome api.SerenaIntentRepairOutcome, serenaRepairErr string, markerCompensation api.DefaultMarkerCompensationOutcome) error {
	var b strings.Builder
	if settlementErr != nil && settled.RegistryRowPresent {
		fmt.Fprintf(&b, "workspace %s (key %s) is registered in workspaces.yaml (port %d, task %s), "+
			"but the supervisor did not confirm runtime readiness for this exact registration generation — "+
			"the registration was kept (this process did not roll it back).\n", canonical, wsKey, settled.Port, entry.TaskName)
	} else if settled.RegistryRowPresent {
		fmt.Fprintf(&b, "workspace %s (key %s) is registered in workspaces.yaml (port %d, task %s), "+
			"but no settled spec-bearing supervisor daemon row is confirmed yet — the registration was "+
			"kept (this process did not roll it back).\n", canonical, wsKey, settled.Port, entry.TaskName)
	} else {
		fmt.Fprintf(&b, "workspace %s (key %s): the registry row could not be confirmed present on "+
			"re-check — a concurrent `mcphub workspace unregister` (or other process) may have removed "+
			"it. This process did NOT delete it and did not create a new one.\n", canonical, wsKey)
	}
	switch markerCompensation {
	case api.DefaultMarkerCompensationCleared:
		b.WriteString("  note: the --default marker this command wrote was cleared again, so the " +
			"persisted default is not left pointing at an unregistered workspace.\n")
	case api.DefaultMarkerCompensationPreservedRegistrationPresent:
		b.WriteString("  note: the --default marker was retained because a current serena registration now owns " +
			"this canonical workspace path.\n")
	case api.DefaultMarkerCompensationPreservedMarkerChanged:
		b.WriteString("  note: the --default marker had already changed, so this process left it untouched.\n")
	}
	switch {
	case reconcileErr != nil && errors.Is(reconcileErr, api.ErrSupervisorIPCUnavailable):
		b.WriteString(workspaceRegisterNoSupervisorAdvice(settled, checkErr))
	case reconcileErr != nil:
		fmt.Fprintf(&b, "  reason: the supervisor reconcile request failed: %v\n", reconcileErr)
		b.WriteString("  next step: once the supervisor is healthy, run `mcphub reconcile --apply` " +
			"to retry materializing this workspace.\n")
	case settlementErr != nil:
		fmt.Fprintf(&b, "  reason: the supervisor did not confirm the requested runtime target: %v\n", settlementErr)
		if checkErr != nil {
			fmt.Fprintf(&b, "  additional diagnostic: the post-response persisted-generation check also failed: %v\n", checkErr)
		}
		if settled.RegistryRowPresent {
			b.WriteString("  next step: run `mcphub workspace list` to inspect the retained registration; " +
				"resolve the reported target-settlement condition; then run `mcphub reconcile --apply` " +
				"to resume materialization. If you intentionally need a replacement, run `mcphub workspace " +
				"unregister <workspace> --backend serena` before registering it again.\n")
		} else {
			b.WriteString("  next step: run `mcphub workspace list` to inspect the current state. Only if " +
				"the workspace is confirmed absent and you still intend to register it may you run `mcphub " +
				"workspace register` again.\n")
		}
	case checkErr != nil:
		fmt.Fprintf(&b, "  reason: could not verify the supervisor intent afterward: %v\n", checkErr)
		b.WriteString("  next step: once the underlying I/O issue is resolved, run `mcphub workspace list` " +
			"to check the current state, then `mcphub reconcile --apply` to retry materializing this " +
			"workspace if it is still unsettled.\n")
	case !settled.RegistryRowPresent:
		b.WriteString("  next step: if you intended to keep this workspace registered, run `mcphub " +
			"workspace register` again; if the unregister was intentional, no action is needed.\n")
	case serenaRepairOutcome == api.SerenaIntentRepairOutcomeSkippedRegistryLock:
		b.WriteString("  reason: the supervisor acknowledged the reconcile request, but Serena classification was " +
			"skipped because the registry lock remained contended.\n")
		b.WriteString("  next step: run `mcphub reconcile --apply` again after the registry writer finishes to retry " +
			"materializing this workspace.\n")
	case serenaRepairOutcome == api.SerenaIntentRepairOutcomeSkippedIntentLock:
		b.WriteString("  reason: the supervisor acknowledged the reconcile request, but Serena classification was " +
			"skipped because the supervisor-intent lock remained contended.\n")
		b.WriteString("  next step: run `mcphub reconcile --apply` again after the intent writer finishes to retry " +
			"materializing this workspace.\n")
	case serenaRepairErr != "":
		fmt.Fprintf(&b, "  reason: the supervisor acknowledged the reconcile request, but its serena "+
			"registry/intent self-heal FAILED: %s\n", serenaRepairErr)
		b.WriteString("  next step: resolve that cause (supervisor-events.log carries the matching " +
			"`serena-intent-repair-*` entry), then run `mcphub reconcile --apply` to retry materializing " +
			"this workspace.\n")
	case serenaRepairOutcome != api.SerenaIntentRepairOutcomeCompleted:
		fmt.Fprintf(&b, "  reason: the supervisor acknowledged the reconcile request, but its Serena repair outcome %q "+
			"is unavailable or unknown, so classification is incomplete.\n", serenaRepairOutcome)
		b.WriteString("  next step: restart or upgrade the supervisor, then run `mcphub reconcile --apply` to retry " +
			"materializing this workspace.\n")
	default:
		b.WriteString("  reason: the supervisor acknowledged the reconcile request but no settled " +
			"spec-bearing daemon row is confirmed for this workspace yet — this happens when this is the " +
			"FIRST serena workspace and the dynamic pool has not been introduced (run `mcphub migrate " +
			"serena legacy-to-dynamic-pool`), or when the registry and intent ports disagree (a concurrent port " +
			"reallocation). Retry with `mcphub reconcile --apply`; check supervisor-events.log for a " +
			"`serena-intent-repair-*` entry naming the exact cause.\n")
	}
	return errors.New(b.String())
}

// workspaceRegisterNoSupervisorAdvice returns the reason + next-step lines for a
// register whose reconcile nudge failed because NO supervisor is reachable.
//
// "Start the supervisor and its startup self-heal will pick this up" is true
// only once the serena dynamic pool exists. RepairSerenaIntentFromRegistry's
// introduce guard (design §7.1: a live append must not introduce the FIRST
// runtime_spec row) DEFERS instead of appending when supervisor-intent.json
// carries no runtime_spec row at all — the state of any host where no serena
// workspace has ever been introduced. Promising automatic startup repair there
// sends the operator into a loop: the supervisor starts, defers, the workspace
// stays orphaned, and re-running `workspace register` is rejected as already
// registered. The pool has to be introduced first.
//
// The three outcomes are kept distinct rather than collapsed into a hedge: two
// of them are known facts and deserve a definite instruction.
func workspaceRegisterNoSupervisorAdvice(settled serenaRegisterSettledResult, checkErr error) string {
	if checkErr != nil {
		// The intent read failed, so pool introduction is genuinely unknown —
		// say so instead of asserting either branch.
		return "  reason: no supervisor is running, and this process could not read " +
			"supervisor-intent.json afterward to tell whether the serena dynamic pool has been " +
			"introduced yet.\n" +
			"  next step: start the supervisor with `mcphub supervise` (or wait for autostart), then " +
			"check `mcphub workspace list`. If this workspace still has no daemon, the pool was never " +
			"introduced — run `mcphub migrate serena legacy-to-dynamic-pool`, then `mcphub reconcile " +
			"--apply`.\n"
	}
	if !settled.PoolIntroduced {
		return "  reason: no supervisor is running AND the serena dynamic pool has never been " +
			"introduced on this host (supervisor-intent.json carries no runtime_spec row). Merely " +
			"starting the supervisor will NOT materialize this registration: its startup self-heal " +
			"deliberately defers a first introduction rather than performing it live (design §7.1).\n" +
			"  next step: run `mcphub migrate serena legacy-to-dynamic-pool` to introduce the pool, " +
			"then start the supervisor with `mcphub supervise` (or wait for autostart).\n"
	}
	return "  reason: no supervisor is running. Start it with `mcphub supervise` " +
		"(or wait for autostart) — the serena dynamic pool is already introduced on this host, so the " +
		"supervisor's own startup self-heal will pick up this registration automatically.\n"
}

// writeDefaultWorkspaceFn is the test-injectable seam over the `--default`
// marker write at step 6a. Production is the thin api wrapper below; the seam
// exists because step 6a's whole point is WHEN the write happens (inside the
// registry-lock hold, ordered against a concurrent unregister's row delete),
// and lock-hold state at that instant is not observable from outside the
// critical section — so without a hook there the ordering could only be
// asserted by racing it. Mirrors the seam idiom the rest of this file uses
// (unregisterLSPWorkspaceFn / removeSerenaSupervisorIntentFn /
// serenaRegisterBlessTrustedRootFn).
var writeDefaultWorkspaceFn = writeDefaultWorkspace

// readDefaultWorkspaceFn is the test-injectable seam for the terminal
// --default snapshot. Production delegates to the same API owner as every
// other marker read; tests use the seam to deterministically force an
// indeterminate read without changing process-global filesystem policy.
var readDefaultWorkspaceFn = readDefaultWorkspace

type workspaceRegisterDefaultProjection uint8

const (
	workspaceRegisterDefaultNotRequested workspaceRegisterDefaultProjection = iota
	workspaceRegisterDefaultConfirmed
	workspaceRegisterDefaultChanged
	workspaceRegisterDefaultUnknown
)

// observeWorkspaceRegisterDefault maps the marker owner's fresh read contract
// to the CLI's terminal tri-state. Empty/missing and a different marker are
// both known changed-away observations; an actual read failure is unknown.
func observeWorkspaceRegisterDefault(stateDir, canonical string) (workspaceRegisterDefaultProjection, error) {
	observed, err := readDefaultWorkspaceFn(stateDir)
	if err != nil {
		return workspaceRegisterDefaultUnknown, err
	}
	if observed == canonical {
		return workspaceRegisterDefaultConfirmed, nil
	}
	return workspaceRegisterDefaultChanged, nil
}

// clearDefaultWorkspaceIfMatchesFn is the test-injectable seam over the
// unregister-side default-marker clear. It mirrors writeDefaultWorkspaceFn and
// exists for the same reason: the whole point of that clear is WHEN it happens
// (inside DeleteSerenaRow's registry-lock hold, ordered against the row delete
// it depends on), and lock-hold state at that instant is not observable from
// outside the critical section — so without a hook the ordering could only be
// asserted by racing it.
var clearDefaultWorkspaceIfMatchesFn = clearDefaultIfMatches

// clearDefaultWorkspaceForAbsentSerenaRegistrationFn is the test seam for the
// registry-ordered stale-register compensation. Production delegates the
// compare-and-clear ownership to internal/api; tests use the real helper for
// deterministic interleavings and may replace it only to force an error path.
var clearDefaultWorkspaceForAbsentSerenaRegistrationFn = api.ClearDefaultWorkspaceForAbsentSerenaRegistration

// serenaRegisterBlessTrustedRootFn is the explicit-serena-register bless seam
// (area-5 co-design). Production blesses the workspace's canonical root in the
// shared trusted-roots store via api.BlessDefaultTrustedRoot — the SAME owner
// the LSP register / `mcphub trust` / `mcphub setup --trusted-root` / GUI panel
// use, so the CLI never hand-rolls a store write. Tests override it (to assert
// the bless fired with the canonical root, and to keep register tests off the
// real store). The ROUTER auto-register path (AutoRegisterSerenaWorkspace) does
// NOT use this seam — a self-blessing router would re-open the vulnerability
// (area-5 claim 10).
var serenaRegisterBlessTrustedRootFn = func(canonicalWorkspaceRoot string) error {
	return api.BlessDefaultTrustedRoot(canonicalWorkspaceRoot)
}

// newWorkspaceUnregisterCmd builds `mcphub workspace unregister <path>
// [--backend serena|all|<name>]`.
func newWorkspaceUnregisterCmd() *cobra.Command {
	var backend string
	c := &cobra.Command{
		Use:   "unregister <path>",
		Short: "Remove a workspace from the registry",
		Long: `Drop registry rows for <path> via B.1's RemoveByBackend semantics.

--backend handling:
  (omitted)       remove only LSP rows; the serena (sentinel) row stays.
                  This matches the B.1 v5 default that lets operators
                  disable LSP routing while keeping the long-lived
                  serena daemon registered.
  --backend serena   remove only the serena (sentinel) row; LSP rows stay.
  --backend all      remove every row for <path>.
  --backend NAME     remove only LSP rows whose Backend or Language field
                     equals NAME (e.g. "mcp-language-server" / "go" /
                     "gopls-mcp"). Sentinel rows are NOT included.

The .serena/ directory on disk is never touched — disk state survives
unregister so re-registering later replays the same languages snapshot.

	Examples:
	  mcphub workspace unregister <workspace>
	  mcphub workspace unregister <workspace> --backend serena
	  mcphub workspace unregister <workspace> --backend all
`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceUnregister(cmd, args[0], backend)
		},
	}
	c.Flags().StringVar(&backend, "backend", "",
		"backend filter: empty (LSP-only), serena, all, backend name, or LSP language name")
	return c
}

func runWorkspaceUnregister(cmd *cobra.Command, rawPath, backend string) error {
	// Use the existence-tolerant variant so an operator can unregister a
	// workspace whose directory has since been deleted or moved.
	canonical, err := api.CanonicalWorkspacePathForCleanup(rawPath)
	if err != nil {
		return err
	}
	wsKey := api.WorkspaceKey(canonical)
	legacyCanonical, err := api.CanonicalWorkspacePathLegacyCompat(rawPath)
	if err != nil {
		return err
	}
	legacyWSKey := api.WorkspaceKey(legacyCanonical)

	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		return err
	}

	// Decide, under a brief registry read, which LSP languages this
	// --backend filter targets and whether the serena (sentinel) row is in
	// scope — WITHOUT mutating yet. The mutation is split into two phases so
	// each owner does its own paired teardown:
	//
	//   - LSP rows go through unregisterLSPWorkspaceFn ((*api.API).Unregister),
	//     which removes each (workspace_key, language) registry row TOGETHER
	//     WITH its supervisor-intent descriptor (removeLSPSupervisorIntent +
	//     reconcile). The bare reg.RemoveByBackend used previously dropped the
	//     row but left the intent descriptor behind, so the supervisor would
	//     later spawn the now-unbacked proxy → "not registered" exit 1 →
	//     restart-backoff → quarantine. (*api.API).Unregister acquires its OWN
	//     registry lock, so we must NOT hold the lock across that call.
	//   - The Serena descriptor is torn down through the shared sequencer while
	//     the removal fence is held and the exact pending tuple is staged. Only
	//     successful descriptor teardown proceeds to RemoveByBackend("serena").
	//     Any staging, teardown, or row-delete error invokes the exact rollback;
	//     fence release is the final action.
	lspLangs, removeSerena, err := classifyWorkspaceUnregister(regPath, wsKey, legacyWSKey, backend)
	if err != nil {
		return err
	}
	if len(lspLangs) == 0 && !removeSerena {
		return fmt.Errorf("no registry rows match workspace %s (key %s) with --backend=%q",
			canonical, wsKey, backend)
	}

	// The two mutation phases run through api.PruneWorkspacePhases — the SHARED
	// two-phase sequencer that also backs the GUI auto-prune sweeper — so the
	// LSP-then-serena ordering + the bot-r32-P2 teardown-before-delete invariant
	// live in ONE owner (no logic duplication). The CLI keeps its own classify
	// (above), output, default-marker clearing (below), and test-injectable seams
	// (unregisterLSPWorkspaceFn / removeSerenaSupervisorIntentFn) by passing them
	// as the teardown closures here.
	//
	// Phase-split atomicity tradeoff (deep-sec P3-a). The classify (above) and
	// the two mutation phases run under SEPARATE registry locks — they have to,
	// because (*api.API).Unregister acquires its own lock and would deadlock
	// against a held one. A concurrent same-user actor (a second `mcphub
	// workspace unregister`, an auto-register, a migrate) that empties the LSP
	// rows BETWEEN classify and Phase 1 can make Phase 1 error; for `--backend
	// all` we then return WITHOUT having removed the serena (Phase 2) row, so the
	// two backends are no longer dropped atomically the way the old
	// single-lock RemoveByBackend("all") did. This is a SAFE, fail-loud,
	// RETRYABLE outcome — not corruption: the serena row simply remains and a
	// re-run of the same command removes it (classify will then see only the
	// serena row in scope). The window is a same-user race only (the registry is
	// a per-user 0600 boundary), so the operator who hit it is the one who can
	// re-run.
	report := &api.PruneReport{Workspace: canonical, WorkspaceKey: wsKey}
	td := api.PruneWorkspaceTeardown{
		// The CLI seam takes the operator-supplied rawPath (not the resolved
		// canonical) so api.Unregister can compute its own legacy-key fallback.
		LSPUnregister: func(_ string, langs []string) (*api.UnregisterReport, error) {
			return unregisterLSPWorkspaceFn(rawPath, langs)
		},
		RemoveSerenaIntent: removeSerenaSupervisorIntentFn,
		BeginSerenaPendingRemoval: func(generation string) (func() error, error) {
			reg := api.NewRegistry(regPath)
			return reg.BeginSerenaPendingRemoval(wsKey, legacyWSKey, generation)
		},
		// Per-workspace unregister LIVENESS FENCE, held by the sequencer across
		// the whole marked window so the supervisor's repair can tell this
		// teardown apart from a crashed one even when it blocks past the
		// pending-removal lease (api/serena_removal_fence.go). Fence every key
		// BeginSerenaPendingRemoval may mark because repair probes the persisted
		// row's actual key before applying its divergence guard.
		AcquireSerenaRemovalFence: func() (func() error, error) {
			return api.AcquireSerenaRemovalFences(filepath.Dir(regPath), wsKey, legacyWSKey)
		},
		PublishSerenaRemovalFenceGeneration: func() (string, error) {
			return api.PublishSerenaRemovalFenceGenerationForKeys(filepath.Dir(regPath), wsKey, legacyWSKey)
		},
		DeleteSerenaRow: func() (result api.PruneSerenaDeleteResult) {
			reg := api.NewRegistry(regPath)
			unlock, err := reg.Lock()
			if err != nil {
				result.MutationErr = err
				return result
			}
			defer func() { result.ReleaseErr = unlock() }()
			if err := reg.Load(); err != nil {
				result.MutationErr = err
				return result
			}
			keys := []string{wsKey}
			if legacyWSKey != wsKey {
				keys = append(keys, legacyWSKey)
			}
			n, committed, saveErr := reg.RemoveSerenaRowsAndSave(keys...)
			if !committed {
				result.MutationErr = saveErr
				return result
			}
			// Clear the default marker HERE — inside this delete's registry-lock
			// hold, and only for a delete that actually removed a row. This is
			// the mirror image of register's step 6a, and it closes the same
			// ordering defect from the other side.
			//
			// Outside the hold (where this used to run, after PruneWorkspacePhases
			// had returned) a concurrent `workspace register --default` could
			// recreate BOTH the row and its marker in the gap, and this older
			// unregister would then clear the NEW marker even though that
			// registration succeeded — leaving the operator registered with no
			// default and nothing to blame it on. Under the lock the two commands
			// can only sequence: a register that lands BEFORE this delete has its
			// row removed here (so clearing its marker is correct), and one that
			// lands AFTER writes its marker at its own step 6a, after this clear.
			//
			// Gating on n > 0 makes the clear an OWNERSHIP statement rather than a
			// blanket cleanup: only the process that actually removed the serena
			// row clears the marker naming it. A racing unregister that finds the
			// row already gone (n == 0) is not the remover and must not touch a
			// marker someone else may have just legitimately written. This does
			// drop the previous opportunistic clear of an ALREADY-dangling marker
			// on a `--backend all` run that had no serena row to remove — that
			// clear was itself the racy one, and the marker it targeted was
			// dangling before the command started.
			//
			// Lock order stays registry -> marker, matching register step 6a and
			// `workspace set-default`; nothing takes them the other way round.
			// Errors are non-fatal: the rows ARE removed, and failing the
			// unregister over marker bookkeeping would misreport a completed
			// teardown.
			if n > 0 {
				if cerr := clearDefaultWorkspaceIfMatchesFn(filepath.Dir(regPath), canonical); cerr != nil {
					fmt.Fprintf(cmd.OutOrStderr(),
						"warning: registry rows removed but failed to clear the default-workspace marker for %s: %v\n",
						canonical, cerr)
				}
			}
			result.Removed = n
			result.PostCommitErr = saveErr
			return result
		},
	}
	if err := api.PruneWorkspacePhases(rawPath, canonical, lspLangs, len(lspLangs) > 0, removeSerena, td, report); err != nil {
		return err
	}
	for _, warn := range report.Warnings {
		fmt.Fprintf(cmd.OutOrStderr(), "warning: %s\n", warn)
	}
	removed := len(report.LSPRemoved) + report.SerenaRemoved

	// (The default marker is cleared inside DeleteSerenaRow above, under the
	// registry-lock hold that commits the row delete it depends on.)

	fmt.Fprintf(cmd.OutOrStdout(),
		"Removed %d registry row(s) for workspace %s (key %s) with --backend=%q\n",
		removed, canonical, wsKey, backend)
	return nil
}

// classifyWorkspaceUnregister reads the registry under a brief lock and returns
// the LSP languages and serena-row scope a `mcphub workspace unregister
// --backend <filter>` invocation targets, WITHOUT mutating. The drop logic
// mirrors (*api.Registry).RemoveByBackend exactly so the unregister surface
// keeps identical --backend semantics while routing LSP rows through the paired
// teardown instead of a bare row delete:
//
//   - ""        → every LSP row (Language != serena sentinel); serena stays.
//   - "all"     → every LSP row + the serena row.
//   - "serena"  → the serena row only.
//   - <name>    → LSP rows whose Backend or Language equals <name>.
func classifyWorkspaceUnregister(regPath, wsKey, legacyWSKey, backend string) (lspLangs []string, removeSerena bool, err error) {
	reg := api.NewRegistry(regPath)
	unlock, lerr := reg.Lock()
	if lerr != nil {
		return nil, false, lerr
	}
	defer api.ReleaseAndJoin(&err, unlock, "classify workspace unregister: classification above stands, but could not release the registry lock")
	if lerr := reg.Load(); lerr != nil {
		return nil, false, lerr
	}
	for _, e := range workspaceRowsForUnregister(reg, wsKey, legacyWSKey) {
		isSerena := e.Language == api.SerenaLanguageSentinel
		switch backend {
		case "":
			if !isSerena {
				lspLangs = appendUniqueString(lspLangs, e.Language)
			}
		case "all":
			if isSerena {
				removeSerena = true
			} else {
				lspLangs = appendUniqueString(lspLangs, e.Language)
			}
		case "serena":
			if isSerena {
				removeSerena = true
			}
		default:
			if !isSerena && (e.Backend == backend || e.Language == backend) {
				lspLangs = appendUniqueString(lspLangs, e.Language)
			}
		}
	}
	return lspLangs, removeSerena, nil
}

func workspaceRowsForUnregister(reg *api.Registry, wsKey, legacyWSKey string) []api.WorkspaceEntry {
	rows := append([]api.WorkspaceEntry{}, reg.ListByWorkspace(wsKey)...)
	if legacyWSKey != "" && legacyWSKey != wsKey {
		rows = append(rows, reg.ListByWorkspace(legacyWSKey)...)
	}
	return rows
}

func appendUniqueString(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// newWorkspaceListCmd builds `mcphub workspace list [--json]`.
func newWorkspaceListCmd() *cobra.Command {
	var jsonOut bool
	c := &cobra.Command{
		Use:   "list",
		Short: "List registered serena workspaces",
		Long: `Enumerate every serena (sentinel) row in the registry. Default output
is a human-readable table; --json emits the full WorkspaceEntry array
plus the per-row "default" flag derived from the sidecar marker.

Columns: WORKSPACE | LANGUAGES | DEFAULT | PORT | LAST_SPAWN

LAST_SPAWN is the LastMaterializedAt timestamp (set by Phase D's
supervisor reconciler when the daemon is first spawned). Until Phase D
lands, the column reads "-" for freshly-registered workspaces.
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceList(cmd, jsonOut)
		},
	}
	c.Flags().BoolVar(&jsonOut, "json", false, "machine-readable JSON output")
	return c
}

// workspaceListJSONRow is the JSON shape returned by `workspace list --json`.
// It embeds the full WorkspaceEntry verbatim plus a synthesized "default" flag.
type workspaceListJSONRow struct {
	api.WorkspaceEntry
	Default            bool   `json:"default"`
	WorkspaceProxyPort int    `json:"workspace_proxy_port"`
	ClientEndpoint     string `json:"client_endpoint"`
	EndpointMode       string `json:"endpoint_mode"`
}

func projectWorkspaceListRows(ctx context.Context, entries []api.WorkspaceEntry, defaultPath string) ([]workspaceListJSONRow, error) {
	if len(entries) == 0 {
		return []workspaceListJSONRow{}, nil
	}
	projected, err := projectSerenaWorkspaceSnapshotForCLI(ctx, entries, api.SerenaWorkspaceProjectionModeSnapshot)
	if err != nil {
		return nil, err
	}
	byTask := make(map[string]api.SerenaWorkspaceProjection, len(projected.Workspaces))
	for _, row := range projected.Workspaces {
		byTask[row.TaskName] = row
	}
	rows := make([]workspaceListJSONRow, 0, len(entries))
	for _, entry := range entries {
		projection, ok := byTask[entry.TaskName]
		if !ok {
			return nil, fmt.Errorf("SERENA_WORKSPACE_STATE_MISMATCH/status_missing: projection omitted task %q", entry.TaskName)
		}
		rows = append(rows, workspaceListJSONRow{
			WorkspaceEntry:     entry,
			Default:            entry.WorkspacePath == defaultPath,
			WorkspaceProxyPort: projection.WorkspaceProxyPort,
			ClientEndpoint:     projection.ClientEndpoint,
			EndpointMode:       projection.EndpointMode,
		})
	}
	return rows, nil
}

func runWorkspaceList(cmd *cobra.Command, jsonOut bool) (err error) {
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		return err
	}
	reg := api.NewRegistry(regPath)
	unlock, err := reg.Lock()
	if err != nil {
		return err
	}
	defer api.ReleaseAndJoin(&err, unlock, "workspace list: listing above is valid, but could not release the registry lock")
	if err := reg.Load(); err != nil {
		return err
	}
	defaultPath, _ := readDefaultWorkspace(filepath.Dir(regPath))

	entries := reg.SerenaEntries()
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].WorkspacePath < entries[j].WorkspacePath
	})

	rows, projectionErr := projectWorkspaceListRows(cmd.Context(), entries, defaultPath)
	if projectionErr != nil {
		return fmt.Errorf("SERENA_CLIENT_ENDPOINT_UNREADY: project workspace list: %w", projectionErr)
	}
	if jsonOut {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	return printWorkspaceProjectionTable(cmd.OutOrStdout(), rows)
}

func printWorkspaceProjectionTable(w io.Writer, rows []workspaceListJSONRow) error {
	fmt.Fprintf(w, "%-*s %-30s %-7s %-15s %-32s %-12s %-12s\n",
		workspaceTablePathWidth,
		"WORKSPACE", "LANGUAGE_SERVERS", "DEFAULT", "WORKSPACE_PROXY", "CLIENT_ENDPOINT", "ENDPOINT_MODE", "LAST_SPAWN")
	for _, row := range rows {
		def := ""
		if row.Default {
			def = "*"
		}
		fmt.Fprintf(w, "%-*s %-30s %-7s %-15d %-32s %-12s %-12s\n",
			workspaceTablePathWidth,
			truncateWorkspacePath(row.WorkspacePath, workspaceTablePathWidth),
			strings.Join(row.Languages, ","),
			def,
			row.WorkspaceProxyPort,
			row.ClientEndpoint,
			row.EndpointMode,
			formatLastSpawn(row.LastMaterializedAt))
	}
	return nil
}

// workspaceTablePathWidth is the column width for the WORKSPACE column
// in `mcphub workspace list` output. Wide enough for typical
// project paths (deep nested temp dirs in CI tests can exceed this and
// will be truncated via the shared truncate helper).
const workspaceTablePathWidth = 80

// printWorkspaceTable renders the column-aligned table form. Extracted so
// tests can exercise the layout independently of cobra dispatch.
func printWorkspaceTable(w io.Writer, entries []api.WorkspaceEntry, defaultPath string) error {
	fmt.Fprintf(w, "%-*s %-30s %-7s %-6s %-12s\n",
		workspaceTablePathWidth,
		"WORKSPACE", "LANGUAGE_SERVERS", "DEFAULT", "WORKSPACE_PROXY", "LAST_SPAWN")
	for _, e := range entries {
		def := ""
		if e.WorkspacePath == defaultPath {
			def = "*"
		}
		fmt.Fprintf(w, "%-*s %-30s %-7s %-6d %-12s\n",
			workspaceTablePathWidth,
			truncateWorkspacePath(e.WorkspacePath, workspaceTablePathWidth),
			truncate(strings.Join(e.Languages, ","), 30),
			def,
			e.Port,
			formatLastSpawn(e.LastMaterializedAt))
	}
	return nil
}

// formatLastSpawn renders the LastMaterializedAt timestamp. Zero = "-".
func formatLastSpawn(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

// newWorkspaceSetDefaultCmd builds `mcphub workspace set-default <path>`.
func newWorkspaceSetDefaultCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "set-default <path>",
		Short: "Mark a registered serena workspace as the default for no-path-args routing",
		Long: `Persist the canonical path of <path> as the operator-selected default
for Phase F's no-path-args routing fallback. The marker lives in a
sidecar file (` + defaultWorkspaceFilename + `) next to workspaces.yaml.

The workspace MUST already be registered via ` + "`mcphub workspace register`" + `;
the command refuses an unknown workspace_key with an explicit error.

To clear the default, pass an empty string (` + "`mcphub workspace set-default ''`" + `)
or unregister the workspace via ` + "`mcphub workspace unregister --backend serena|all`" + `,
which clears the marker as a side effect.
`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceSetDefault(cmd, args[0])
		},
	}
	return c
}

func runWorkspaceSetDefault(cmd *cobra.Command, rawPath string) (err error) {
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		return err
	}
	stateDir := filepath.Dir(regPath)
	reg := api.NewRegistry(regPath)
	unlock, err := reg.Lock()
	if err != nil {
		return err
	}
	defer api.ReleaseAndJoin(&err, unlock, "workspace set-default: marker write stands, but could not release the registry lock")

	// Empty string clears the marker.
	if strings.TrimSpace(rawPath) == "" {
		if err := writeDefaultWorkspace(stateDir, ""); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Cleared default workspace.")
		return nil
	}

	canonical, err := api.CanonicalWorkspacePath(rawPath)
	if err != nil {
		return err
	}
	wsKey := api.WorkspaceKey(canonical)

	if err := reg.Load(); err != nil {
		return err
	}
	if _, ok := reg.GetSerena(wsKey); !ok {
		return fmt.Errorf("workspace %s (key %s) is not registered for serena — "+
			"run `mcphub workspace register %s` first",
			canonical, wsKey, canonical)
	}
	if err := writeDefaultWorkspace(stateDir, canonical); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Set default serena workspace: %s\n", canonical)
	return nil
}

// newWorkspaceBootstrapCmd builds `mcphub workspace bootstrap <path>
// [--force]` per Phase B.3.
func newWorkspaceBootstrapCmd() *cobra.Command {
	var force, migrateSchema bool
	c := &cobra.Command{
		Use:   "bootstrap <path>",
		Short: "Initialize .serena/project.yml from a file-extension survey",
		Long: `Survey <path> (depth-bounded at 5, gitignore-aware, hardcoded skip
list for node_modules/target/dist/.git) and write a .serena/project.yml
with a detected languages list, read_only=false, and excluded_dirs.

Detection map (mcphub LSP identifiers projected to Serena on write):
  .cpp .hpp .cc .cxx .h     -> cpp
  .go                       -> go
  .ts .tsx                  -> typescript
  .js .jsx                  -> javascript -> typescript
  .py                       -> python
  .rs                       -> rust
  .md                       -> markdown
  .css                      -> vscode-css (omitted: no Serena equivalent)
  .html .htm                -> vscode-html (omitted: no Serena equivalent)
  .f90 .f95 .f03 .f         -> fortran

--force overwrites an existing .serena/project.yml. Without --force, the
command refuses to clobber.
`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorkspaceBootstrapWithMigration(cmd, args[0], force, migrateSchema)
		},
	}
	c.Flags().BoolVar(&force, "force", false, "overwrite an existing .serena/project.yml")
	c.Flags().BoolVar(&migrateSchema, "migrate-serena-schema", false, "migrate only Serena compatibility keys to language_servers without replacing other settings")
	return c
}

func runWorkspaceBootstrap(cmd *cobra.Command, rawPath string, force bool) error {
	return runWorkspaceBootstrapWithMigration(cmd, rawPath, force, false)
}

func runWorkspaceBootstrapWithMigration(cmd *cobra.Command, rawPath string, force, migrateSchema bool) error {
	canonical, err := api.CanonicalWorkspacePath(rawPath)
	if err != nil {
		return err
	}
	projectYmlPath := filepath.Join(canonical, ".serena", "project.yml")
	if migrateSchema {
		if force {
			return fmt.Errorf("--force and --migrate-serena-schema cannot be combined")
		}
		receipt, err := migrateSerenaProjectSchema(projectYmlPath, filepath.Base(canonical))
		if err != nil {
			return err
		}
		if !receipt.Changed {
			fmt.Fprintf(cmd.OutOrStdout(), "SERENA_PROJECT_SCHEMA_ALREADY_CURRENT %s\n", projectYmlPath)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "SERENA_PROJECT_SCHEMA_MIGRATED %s\n  backup: %s\n  preimage_sha256: %x\n  postimage_sha256: %x\n", projectYmlPath, receipt.BackupPath, receipt.Preimage, receipt.Postimage)
		return nil
	}
	if !force {
		if _, err := os.Stat(projectYmlPath); err == nil {
			return fmt.Errorf("%s already exists; pass --force to overwrite", projectYmlPath)
		}
	}

	mcphubLanguages, err := surveyLanguages(canonical, 5)
	if err != nil {
		return fmt.Errorf("survey languages: %w", err)
	}
	sort.Strings(mcphubLanguages)
	languages := projectSerenaLanguages(mcphubLanguages, cmd.ErrOrStderr())

	// Generate only the current Serena v1.7 schema. Compatibility forms are
	// accepted by the shared parser but are never emitted by the hub.
	doc := map[string]any{
		"project_name":     filepath.Base(canonical),
		"language_servers": languages,
		"read_only":        false,
		"ignored_paths":    []string{"node_modules/**", "target/**", "dist/**", ".git/**"},
	}
	body, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("marshal project.yml: %w", err)
	}
	if err := api.WriteStateFileBytesAtomic(projectYmlPath, body); err != nil {
		return fmt.Errorf("write project.yml: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s\n  language_servers: %s\n",
		projectYmlPath, strings.Join(languages, ", "))
	return nil
}

// ------------------------------------------------------------------
// File-extension survey for Phase B.3 bootstrap
// ------------------------------------------------------------------

// alwaysSkipDirs is the hardcoded skip list applied regardless of
// .gitignore content. Plan §B.3 acceptance criterion.
var alwaysSkipDirs = map[string]bool{
	"node_modules": true,
	"target":       true,
	"dist":         true,
	".git":         true,
}

// extensionToLanguage maps file extensions (lower-case, with leading dot) to
// mcphub's own LSP/backend language identifiers. These identifiers are not a
// Serena contract and must pass through projectSerenaLanguages before they are
// written to .serena/project.yml.
var extensionToLanguage = map[string]string{
	".cpp": "cpp", ".hpp": "cpp", ".cc": "cpp", ".cxx": "cpp", ".h": "cpp",
	".go": "go",
	".ts": "typescript", ".tsx": "typescript",
	".js": "javascript", ".jsx": "javascript",
	".py":   "python",
	".rs":   "rust",
	".md":   "markdown",
	".css":  "vscode-css",
	".html": "vscode-html", ".htm": "vscode-html",
	".f90": "fortran", ".f95": "fortran", ".f03": "fortran", ".f": "fortran",
}

// mcphubToSerenaLanguage is the single owner of the cross-tool language
// taxonomy boundary. Values must be members of Serena's Language enum. An
// absent key means Serena has no safe equivalent and is omitted fail-closed.
//
// clangd is not emitted by the extension survey today (C/C++ maps directly to
// cpp), but it is a shipped mcphub LSP language and belongs in this complete
// boundary mapping alongside javascript.
var mcphubToSerenaLanguage = map[string]string{
	"clangd":     "cpp",
	"cpp":        "cpp",
	"fortran":    "fortran",
	"go":         "go",
	"javascript": "typescript",
	"markdown":   "markdown",
	"python":     "python",
	"rust":       "rust",
	"typescript": "typescript",
}

// projectSerenaLanguages maps mcphub language identifiers onto Serena's enum,
// de-duplicates converging mappings (notably javascript + typescript), and
// omits unknown identifiers so a future mcphub backend cannot crash Serena.
func projectSerenaLanguages(mcphubLanguages []string, debug io.Writer) []string {
	seen := make(map[string]struct{}, len(mcphubLanguages))
	projected := make([]string, 0, len(mcphubLanguages))
	for _, mcphubLanguage := range mcphubLanguages {
		serenaLanguage, ok := mcphubToSerenaLanguage[mcphubLanguage]
		if !ok {
			if debug != nil {
				fmt.Fprintf(debug, "mcphub: debug: Serena bootstrap omitted unsupported mcphub language %q\n", mcphubLanguage)
			}
			continue
		}
		if _, duplicate := seen[serenaLanguage]; duplicate {
			continue
		}
		seen[serenaLanguage] = struct{}{}
		projected = append(projected, serenaLanguage)
	}
	sort.Strings(projected)
	return projected
}

// surveyLanguages walks <root> bounded at maxDepth, gitignore-aware,
// and returns a deterministic-order list of unique languages it found.
// Returns an empty slice if no recognized extensions found.
func surveyLanguages(root string, maxDepth int) ([]string, error) {
	if maxDepth <= 0 {
		maxDepth = 5
	}
	rootIgnore := readGitignoreDirs(filepath.Join(root, ".gitignore"))
	ignoreByDir := map[string]map[string]bool{
		root: rootIgnore,
	}

	seen := map[string]bool{}
	rootDepth := strings.Count(filepath.ToSlash(root), "/")

	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			// Tolerate per-entry permission errors so a single unreadable
			// subdir does not abort the entire survey.
			return nil
		}
		// Depth calculation: count the number of separators relative to
		// root. filepath.Walk gives us absolute-ish paths; converting to
		// slash form makes this OS-portable.
		curDepth := strings.Count(filepath.ToSlash(path), "/") - rootDepth
		if info.IsDir() {
			name := info.Name()
			if path != root {
				if alwaysSkipDirs[name] {
					return filepath.SkipDir
				}
				parentIgnore := ignoreByDir[filepath.Dir(path)]
				if parentIgnore[name] {
					return filepath.SkipDir
				}
				subIgnore := cloneGitignoreDirs(parentIgnore)
				for k := range readGitignoreDirs(filepath.Join(path, ".gitignore")) {
					subIgnore[k] = true
				}
				ignoreByDir[path] = subIgnore
			}
			if path == root {
				// Root rules are seeded before the walk so they apply to
				// immediate child directories without affecting siblings
				// of nested .gitignore files.
				ignoreByDir[path] = cloneGitignoreDirs(rootIgnore)
			}
			if curDepth >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		// File: classify by extension.
		ext := strings.ToLower(filepath.Ext(info.Name()))
		if lang, ok := extensionToLanguage[ext]; ok {
			seen[lang] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	langs := make([]string, 0, len(seen))
	for l := range seen {
		langs = append(langs, l)
	}
	return langs, nil
}

func cloneGitignoreDirs(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// readGitignoreDirs reads a .gitignore file and returns the set of
// directory-name patterns it lists. Empty lines, comments, negation
// (`!`) entries, root-anchored entries, path entries, and glob entries
// are ignored. This is a deliberate simplification: Phase B.3 only needs
// "skip this directory name" behavior, not full gitignore parsing.
func readGitignoreDirs(path string) map[string]bool {
	out := map[string]bool{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		if strings.HasPrefix(line, "/") {
			continue
		}
		line = strings.TrimRight(line, "/")
		if line == "" {
			continue
		}
		if strings.ContainsAny(line, "/\\") {
			continue
		}
		if strings.ContainsAny(line, "*?[") {
			continue
		}
		out[line] = true
	}
	// A scan error (e.g. bufio.ErrTooLong on a pathologically long .gitignore
	// line) ends the loop early and silently truncates the ignore-dir set.
	// Surface it rather than swallow it; the entries parsed so far are still
	// returned best-effort.
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "mcphub: warning: .gitignore scan ended early (%s): %v\n", path, err)
	}
	return out
}

// ------------------------------------------------------------------
// .serena/project.yml read helper for `workspace register`
// ------------------------------------------------------------------

func readSerenaProjectLanguages(canonical string) ([]string, error) {
	parsed, err := readSerenaProjectSchema(canonical)
	if err != nil {
		return nil, err
	}
	return parsed.Languages, nil
}

func readSerenaProjectSchema(canonical string) (api.SerenaProjectSchema, error) {
	path := filepath.Join(canonical, ".serena", "project.yml")
	// The marker is untrusted clone input — read it through the SAME single
	// hardened reader the auto-register path uses (api.ReadUntrustedSerenaProjectYML:
	// regular-file-only, 64 KiB size cap, TOCTOU-safe open). This call is a
	// synchronous CLI command with no cancellation source, so a background ctx
	// is correct. The reader returns the bare not-found error (unwrapped), so the
	// caller's os.IsNotExist(err) "run bootstrap first" branch keeps working.
	return api.ReadSerenaProjectSchema(context.Background(), path)
}

type serenaSchemaMigrationReceipt struct {
	Changed             bool
	BackupPath          string
	Preimage, Postimage [sha256.Size]byte
}

var (
	writeSerenaProjectSchemaBytesAtomic = api.WriteStateFileBytesAtomic
	readSerenaProjectSchemaForMigration = api.ReadSerenaProjectSchema
)

func migrateSerenaProjectSchema(path, projectName string) (serenaSchemaMigrationReceipt, error) {
	before, err := api.ReadUntrustedSerenaProjectYML(context.Background(), path)
	if err != nil {
		return serenaSchemaMigrationReceipt{}, err
	}
	parsed, err := readSerenaProjectSchemaForMigration(context.Background(), path)
	if err != nil {
		return serenaSchemaMigrationReceipt{}, err
	}
	receipt := serenaSchemaMigrationReceipt{Preimage: sha256.Sum256(before)}
	if parsed.Form == api.SerenaProjectSchemaFormLanguageServers {
		return receipt, nil
	}
	var document yaml.Node
	if err := yaml.Unmarshal(before, &document); err != nil || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return serenaSchemaMigrationReceipt{}, fmt.Errorf("%w: project YAML document is not a mapping", api.ErrSerenaProjectSchemaParseFailed)
	}
	mapping := document.Content[0]
	compatibilityKey := "languages"
	if parsed.Form == api.SerenaProjectSchemaFormLanguage {
		compatibilityKey = "language"
	}
	setSerenaYAMLMappingFromCompatibilityKey(mapping, "language_servers", languageSequenceNode(parsed.Languages), compatibilityKey)
	removeSerenaYAMLMapping(mapping, "languages")
	removeSerenaYAMLMapping(mapping, "language")
	if excluded, ok := getSerenaYAMLMapping(mapping, "excluded_dirs"); ok {
		if _, hasIgnored := getSerenaYAMLMapping(mapping, "ignored_paths"); !hasIgnored {
			setSerenaYAMLMapping(mapping, "ignored_paths", ignoredPathNode(excluded))
		}
		removeSerenaYAMLMapping(mapping, "excluded_dirs")
	}
	if _, hasName := getSerenaYAMLMapping(mapping, "project_name"); !hasName && strings.TrimSpace(projectName) != "" {
		setSerenaYAMLMapping(mapping, "project_name", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: projectName})
	}
	after, err := yaml.Marshal(&document)
	if err != nil {
		return serenaSchemaMigrationReceipt{}, fmt.Errorf("marshal migrated project.yml: %w", err)
	}
	receipt.BackupPath = path + ".pre-serena-schema.bak"
	if err := writeSerenaProjectSchemaBytesAtomic(receipt.BackupPath, before); err != nil {
		return serenaSchemaMigrationReceipt{}, fmt.Errorf("write migration backup: %w", err)
	}
	if err := writeSerenaProjectSchemaBytesAtomic(path, after); err != nil {
		return serenaSchemaMigrationReceipt{}, fmt.Errorf("write migrated project.yml: %w", err)
	}
	receipt.Changed = true
	receipt.Postimage = sha256.Sum256(after)
	if _, err := readSerenaProjectSchemaForMigration(context.Background(), path); err != nil {
		return receipt, fmt.Errorf("read back migrated project.yml after committed replacement: %w", err)
	}
	return receipt, nil
}

func getSerenaYAMLMapping(mapping *yaml.Node, key string) (*yaml.Node, bool) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1], true
		}
	}
	return nil, false
}

func setSerenaYAMLMapping(mapping *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

// setSerenaYAMLMappingFromCompatibilityKey carries comments attached to the
// retired compatibility key onto the canonical replacement. In YAML a comment
// immediately before `languages:` belongs to that key node, so removing the
// key without this transfer silently erases an operator's unrelated note.
func setSerenaYAMLMappingFromCompatibilityKey(mapping *yaml.Node, key string, value *yaml.Node, compatibilityKey string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = value
			return
		}
	}
	newKey := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != compatibilityKey {
			continue
		}
		newKey.HeadComment = mapping.Content[i].HeadComment
		newKey.LineComment = mapping.Content[i].LineComment
		newKey.FootComment = mapping.Content[i].FootComment
		value.HeadComment = mapping.Content[i+1].HeadComment
		value.LineComment = mapping.Content[i+1].LineComment
		value.FootComment = mapping.Content[i+1].FootComment
		break
	}
	mapping.Content = append(mapping.Content, newKey, value)
}

func removeSerenaYAMLMapping(mapping *yaml.Node, key string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return
		}
	}
}

func languageSequenceNode(values []string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, value := range values {
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
	}
	return node
}

func ignoredPathNode(excluded *yaml.Node) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if excluded == nil || excluded.Kind != yaml.SequenceNode {
		return node
	}
	for _, item := range excluded.Content {
		if item.Kind == yaml.ScalarNode && strings.TrimSpace(item.Value) != "" {
			value := strings.TrimSuffix(strings.TrimSpace(item.Value), "/") + "/**"
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
		}
	}
	return node
}

// ------------------------------------------------------------------
// default-workspace.txt sidecar marker
// ------------------------------------------------------------------

// writeDefaultWorkspace / readDefaultWorkspace / clearDefaultIfMatches are thin
// CLI-package wrappers over the single api owner (api.*DefaultWorkspace*). They
// exist only so the existing CLI call sites and tests keep their
// cli-package-local identifiers; the implementation lives in
// internal/api/default_workspace_marker.go (shared with the GUI sweeper).
func writeDefaultWorkspace(stateDir, canonical string) error {
	return api.WriteDefaultWorkspace(stateDir, canonical)
}

func readDefaultWorkspace(stateDir string) (string, error) {
	return api.ReadDefaultWorkspace(stateDir)
}

func clearDefaultIfMatches(stateDir, canonical string) error {
	return api.ClearDefaultWorkspaceIfMatches(stateDir, canonical)
}

// ------------------------------------------------------------------
// small helpers
// ------------------------------------------------------------------

func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// (truncate lives in cleanup.go; same package, reused here.)
