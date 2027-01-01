package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The real spec-bearing intent write needs the Windows prepared-state owner.
// Keep this test in ordinary Windows coverage as well as applicable tagged runs.
func TestMigrateSerena_DrivesSupervisorRestart(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)
	intentPath := setupMigrateSerenaSupervisorRestartScenario(t, stateDir, migrateSerenaPreparedWorkspace(t, stateDir))

	t.Run("reap fires BEFORE the intent write; start fires AFTER", func(t *testing.T) {
		// Reset any intent from a prior subtest run.
		_ = os.Remove(intentPath)

		reapCalled := false
		startCalled := false
		intentAbsentAtReap := false
		intentSpecBearingAtStart := false
		var order []string
		restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
			reapCalled = true
			order = append(order, "reap")
			// REAP-FIRST: the spec-bearing intent must NOT be on disk yet.
			if _, statErr := os.Stat(intentPath); os.IsNotExist(statErr) {
				intentAbsentAtReap = true
			}
			return nil
		})
		defer restoreReap()
		restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
			startCalled = true
			order = append(order, "start")
			// START-AFTER: the spec-bearing intent must already be committed.
			if intent, err := api.ReadSupervisorIntent(intentPath); err == nil && intent.HasRuntimeSpecRow() {
				intentSpecBearingAtStart = true
			}
			return nil
		})
		defer restoreStart()

		var buf bytes.Buffer
		if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
			t.Fatalf("migrate must succeed: %v (out=%s)", err, buf.String())
		}
		if !reapCalled || !startCalled {
			t.Fatalf("a spec-bearing migrate must reap then start (reap=%v start=%v)", reapCalled, startCalled)
		}
		if len(order) != 2 || order[0] != "reap" || order[1] != "start" {
			t.Fatalf("ordering must be reap → (write) → start; got %v", order)
		}
		if !intentAbsentAtReap {
			t.Errorf("reap-first violated: the spec-bearing intent was already on disk when the reap fired")
		}
		if !intentSpecBearingAtStart {
			t.Errorf("the start must fire AFTER the spec-bearing intent write (intent not present/spec-bearing at start time)")
		}
		// Fix 6: a real cutover prints the operator outage NOTE up front.
		if !strings.Contains(buf.String(), "briefly takes serena OFFLINE") {
			t.Errorf("Fix 6: a cutover must print the operator outage warning; got %q", buf.String())
		}
	})
}

// TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds is the
// finding #2 regression guard (and the corrected contract that replaces the
// pre-fix catalog-shape no-op). The no-op decision is RUNTIME-AUTHORITATIVE: a
// dynamic-pool-shaped CATALOG (a future embedded-manifest update, or an operator
// editing only the manifest) does NOT make the migrate a no-op while THIS host's
// committed runtime intent is still legacy/missing. The catalog shape only
// classifies the SOURCE for building the manifest; with the cutover not yet run
// on this host, the migrate must PROCEED so the operator can actually cut over.
//
// (Before the fix, the catalog-shape branch short-circuited to no-op BEFORE the
// runtime check, leaving the legacy clients/supervisor in place with no way to
// run the cutover.)
func TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	// CATALOG is ALREADY dynamic-pool shape (daemon_template present, no
	// daemons[]) → detectSerenaSourceState classifies it serenaSourceAlreadyMigrated.
	seedPreparedSerenaManifestForTest(t, manifestDir, alreadyMigratedManifestYAML)
	// RUNTIME intent is MISSING (no supervisor-intent.json seeded) → the cutover
	// has NOT happened on this host.

	// One registered serena workspace (with a port already, rooted at an existing
	// dir) so the install fan-out materializes a spec-bearing row and the cutover
	// reap-first sequence (reap → install → start) fires — the strongest proof the
	// migrate PROCEEDED rather than no-op'd.
	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, ws)
	// Model a RUNNING supervisor (finding #3): a cutover with a live supervisor
	// reaps it before the spec-bearing write. The no-supervisor cutover is its own
	// test (TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Stub start-support TRUE so this test exercises the install/reconcile/reap/start
	// path on non-Windows CI too (the default binding is false off Windows — bot PR
	// #250 finding #3; without it the run exits at the unsupported-start preflight).
	defer stubStartSupported(t, func() bool { return true })()

	reconcileInvoked := false
	reapInvoked := false
	startInvoked := false
	// REAL install (no stub) so the spec-bearing intent is actually written and we
	// can assert the cutover landed on disk.
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapInvoked = true
		return nil
	})
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
		startInvoked = true
		return nil
	})
	defer restoreStart()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("catalog-dynamic-pool + runtime-missing must PROCEED with the migration; got error: %v", err)
	}

	// The migration must have PROCEEDED: reconcile + reap + start all fired (the
	// full cutover sequence), NOT a no-op.
	if !reconcileInvoked || !reapInvoked || !startInvoked {
		t.Fatalf("catalog-dynamic-pool + runtime-missing must run the cutover (reconcile=%v reap=%v start=%v); a catalog-only no-op is the finding #2 bug",
			reconcileInvoked, reapInvoked, startInvoked)
	}
	// The no-op message must NOT appear.
	if strings.Contains(buf.String(), "nothing to do") {
		t.Errorf("the migrate must not report a no-op when the runtime is still legacy/missing; got %q", buf.String())
	}
	// A spec-bearing supervisor-intent.json must now be on disk (the cutover
	// committed the dynamic-pool intent).
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("cutover must write supervisor-intent.json; read err = %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Errorf("cutover must write a spec-bearing serena intent for the registered workspace; got %+v", intent.Daemons)
	}
}

// ---------------------------------------------------------------------------
// 4. Does NOT rewrite the disk manifest (the verified-defect regression guard).
//    Uses the REAL install; asserts the on-disk manifest bytes are unchanged.
// ---------------------------------------------------------------------------

func TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	// Keep the exact shipped bytes in the isolated legacy catalog so a
	// fresh daemon can verify the original hash without a test override.
	catalog, err := api.NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := seedSerenaManifest(t, manifestDir, catalog)
	before, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read seeded manifest: %v", err)
	}

	// Register one serena workspace so the install fans out a real
	// runtime_spec row (proving the install path ran end-to-end).
	canonical, err := api.CanonicalWorkspacePath(migrateSerenaPreparedWorkspace(t, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	seedSerenaWorkspaceNoPort(t, canonical)
	// Model a running supervisor so the cutover reaps it (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install/reap/start path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	reapInvoked := false
	startInvoked := false
	intentAbsentAtReap := false
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapInvoked = true
		// REAP-FIRST: the spec-bearing intent must NOT be written yet when the
		// reap fires (reap precedes the write).
		if _, statErr := os.Stat(intentPath); os.IsNotExist(statErr) {
			intentAbsentAtReap = true
		}
		return nil
	})
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
		startInvoked = true
		return nil
	})
	defer restoreStart()

	var buf bytes.Buffer
	// This publisher is still alive. Reuse its actual preparation owner,
	// but require a fresh observation of the committed launch from disk.
	deps := defaultMigrateSerenaRunDeps()
	installer := deps.newInstallAPI()
	deps.newInstallAPI = func() *api.API { return installer }
	if err := runMigrateSerenaDynamicPoolWithDeps(ctx, &buf, deps); err != nil {
		t.Fatalf("migrate must succeed; got error: %v (out=%s)", err, buf.String())
	}

	// THE core regression guard: the on-disk manifest bytes are UNCHANGED.
	after, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("re-read manifest: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("migrate must NOT rewrite the disk manifest\nBEFORE:\n%s\nAFTER:\n%s", before, after)
	}

	// And the install actually materialized a runtime_spec row in the intent.
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("read intent: %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Fatalf("install should have materialized a runtime_spec row for the registered workspace")
	}
	if !reapInvoked {
		t.Errorf("a spec-bearing migrate must drive the §7.1 reap")
	}
	if !intentAbsentAtReap {
		t.Errorf("reap-first ordering violated: the spec-bearing intent was already on disk when the reap fired")
	}
	if !startInvoked {
		t.Errorf("a spec-bearing migrate must start the successor supervisor after the intent write")
	}
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", "")
	if err := exercisePreparedMigrationConsumer(ctx, installer, canonical, stateDir); err != nil {
		t.Fatalf("post-migration workspace consumer: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 7. Pre-existing nil-spec serena rows healed before spawn.
//    Seed a nil-spec serena descriptor in supervisor-intent.json; after the
//    REAL install (wholesale row replacement) the row carries a fresh
//    RuntimeSpec.
// ---------------------------------------------------------------------------

func TestMigrateSerena_NilSpecRowsHealedBeforeSpawn(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, ws)
	// Model a running supervisor so the cutover reaps it (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install/reap/start path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	// Seed a PRE-EXISTING supervisor-intent.json carrying a nil-spec serena
	// row for the same workspace (the pre-RuntimeSpec on-disk state §7).
	taskName := api.SerenaTaskNameForWorkspace(ws)
	preIntent := &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName:    taskName,
			Server:      "serena",
			Workspace:   ws,
			Command:     "mcphub",
			Args:        []string{"daemon-serena", "--workspace", ws},
			Port:        9150,
			RuntimeSpec: nil, // the nil-spec row the migrate must heal
		}},
	}
	if err := api.WriteStateFileAtomic(filepath.Join(stateDir, "supervisor-intent.json"), preIntent); err != nil {
		t.Fatalf("seed pre-existing nil-spec intent: %v", err)
	}

	specBearingAtStart := false
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
		// Assert the row is HEALED (spec materialized) BEFORE the start
		// seam fires — i.e. before any spawn would happen.
		intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
		if err == nil {
			for _, d := range intent.Daemons {
				if d.Server == "serena" && d.RuntimeSpec != nil {
					specBearingAtStart = true
				}
			}
		}
		return nil
	})
	defer restoreStart()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("migrate must succeed: %v (out=%s)", err, buf.String())
	}

	// After the migrate, the serena row carries a fresh RuntimeSpec (the
	// nil-spec row was replaced wholesale by InstallParsedManifest).
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read healed intent: %v", err)
	}
	healed := false
	for _, d := range intent.Daemons {
		if d.Server == "serena" {
			if d.RuntimeSpec == nil {
				t.Errorf("serena row still has nil RuntimeSpec after migrate: %+v", d)
			} else {
				healed = true
			}
		}
	}
	if !healed {
		t.Fatal("expected at least one healed serena row with a fresh RuntimeSpec")
	}
	if !specBearingAtStart {
		t.Errorf("the row must be healed BEFORE the supervisor start/spawn (was nil-spec at start time)")
	}
}

// ---------------------------------------------------------------------------
// (finding #1, the GAP that let the production-breaking flaw through) Models a
// LIVE supervisor at migrate time by holding the real supervisor.lock flock —
// the same signal SupervisorRunningUnderStateDir (and thus the §7.1
// InstallParsedManifest write gate) reads. With the REAL install, the
// spec-bearing write would be REFUSED while the supervisor lock is held. The
// reap-first ordering must reap (here: stubbed to RELEASE the flock, modeling
// the real reap killing the supervisor) BEFORE the write, so the gate passes
// naturally. The prior write-first ordering FAILED here because the gate refused
// the write while the supervisor ran; this test is the regression guard.
// ---------------------------------------------------------------------------

func TestMigrateSerena_LiveSupervisor_ReapClearsTheGateBeforeWrite(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, ws)
	// Start-support TRUE so the install/reap/start path runs on non-Windows CI too
	// (default false off Windows — finding #3). Supervisor liveness comes from the
	// REAL lock (held below), not a stub, so leave migrateSerenaSupervisorRunningFn.
	defer stubStartSupported(t, func() bool { return true })()

	// Hold the supervisor.lock flock → SupervisorRunningUnderStateDir reports a
	// LIVE supervisor → the REAL InstallParsedManifest §7.1 gate refuses a
	// spec-bearing write while it is held.
	lock, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatalf("acquire supervisor lock (model live supervisor): %v", err)
	}
	lockReleased := false
	defer func() {
		if !lockReleased {
			lock.Release()
		}
	}()

	// Sanity: with the lock held, the gate sees a running supervisor.
	if running, _, perr := api.SupervisorRunningUnderStateDir(stateDir); perr != nil || !running {
		t.Fatalf("precondition: supervisor must read as running while the lock is held (running=%v err=%v)", running, perr)
	}

	reapFiredBeforeWrite := false
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	// The reap RELEASES the flock — modeling the real reap (quiesce → exit →
	// force-kill) reaping the live supervisor so the lock frees. This is the ONLY
	// thing that lets the subsequent REAL InstallParsedManifest write pass the gate.
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapFiredBeforeWrite = true
		lock.Release()
		lockReleased = true
		return nil
	})
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })
	defer restoreStart()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("reap-first migrate must succeed (the reap clears the gate before the write); got error: %v (out=%s)", err, buf.String())
	}
	if !reapFiredBeforeWrite {
		t.Fatal("the reap must have fired (it is what releases the supervisor lock so the write gate passes)")
	}
	// The spec-bearing intent was written — proving the gate passed because the
	// reap ran first. Under the OLD write-first ordering this write would have
	// been REFUSED by the §7.1 gate while the supervisor lock was held.
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read intent after reap-first migrate: %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Fatal("the spec-bearing intent must be committed after the reap cleared the gate")
	}
}

// ---------------------------------------------------------------------------
// 10. (finding #2) Start failure AFTER the intent commit → the migrate fails
//     loud BUT the registry is NOT rolled back (the intent is the commit point;
//     rolling the registry back would create split-state: committed intent rows
//     with ports vs registry reverted to port 0).
// ---------------------------------------------------------------------------

func TestMigrateSerena_StartFailureAfterIntentCommit_DoesNotRollBackRegistry(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a serena workspace WITHOUT a port so the driver allocates one; after
	// the committed install the registry must RETAIN that allocation.
	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspaceNoPort(t, ws)
	// Model a running supervisor so the cutover reaps it (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install commits (and the start then fails) on
	// non-Windows CI too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	restoreReconcileCalled := false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubRestoreReconcile(t, func(report *api.MigrateReport) error {
		restoreReconcileCalled = true
		return nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	// REAL install commits the spec-bearing intent; the START then fails.
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		return errors.New("schtasks /Run failed: the supervisor scheduled task is missing")
	})()

	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPool(ctx, &buf)
	if err == nil {
		t.Fatal("a post-commit start failure must surface as a migrate error")
	}
	if !strings.Contains(err.Error(), "supervisor start (§7.1) failed after the runtime_spec intent was committed") {
		t.Errorf("error should name the post-commit start failure; got %v", err)
	}
	if !strings.Contains(err.Error(), "registry is intentionally NOT rolled back") {
		t.Errorf("error should state the registry is NOT rolled back; got %v", err)
	}
	// FINDING #2: the registry allocation is RETAINED (no rollback → no split-state).
	afterReg := loadRegistrySerenaPorts(t, regPath)
	gotPort := afterReg[api.WorkspaceKey(ws)]
	if gotPort == 0 {
		t.Errorf("registry must RETAIN the allocated serena port after a post-commit start failure (got 0 → rolled back → split-state); rows=%+v", afterReg)
	}
	// And the committed intent is on disk with the matching daemon row.
	intent, ierr := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if ierr != nil {
		t.Fatalf("read committed intent: %v", ierr)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Errorf("the spec-bearing intent must remain committed after a post-commit start failure")
	}
	// The reconcile-restore must NOT fire (the rollback stack was disarmed at the
	// commit point — disarming is what prevents the split-state).
	if restoreReconcileCalled {
		t.Errorf("the reconcile-restore must NOT fire after the intent commit (the outer rollback is disarmed)")
	}
}

// TestMigrateSerena_PostCommitReconcileReadyTimeout_ExitsZeroWithWarning is the
// Bug 2 fix. After the dynamic-pool intent commits, the post-commit start's
// reconcile-ready poll can time out on the benign release→child-acquire
// supervisor.lock hand-off (DialPipe finds no pipe yet). That timeout cannot
// corrupt (intent committed, registry NOT rolled back, supervisor reconciles
// eventually), so step 10 must downgrade a typed ErrMigrateSerenaReconcileReadyTimeout
// to a warning and return nil (exit 0) — NOT the scary exit-1 a hard start
// failure produces.
func TestMigrateSerena_PostCommitReconcileReadyTimeout_ExitsZeroWithWarning(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspaceNoPort(t, ws)
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	defer stubStartSupported(t, func() bool { return true })()
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	restoreReconcileCalled := false
	defer stubRestoreReconcile(t, func(report *api.MigrateReport) error {
		restoreReconcileCalled = true
		return nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	// REAL install commits the spec-bearing intent; the START succeeds at the
	// spawn step but reports the typed reconcile-ready-timeout sentinel (the
	// production defaultMigrateSerenaStart wraps it with %w). Wrap it the same
	// way so errors.Is finds the sentinel.
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		return fmt.Errorf("supervisor started but did not reach reconcile-ready within 60s: %w: dial pipe: file does not exist",
			ErrMigrateSerenaReconcileReadyTimeout)
	})()

	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPool(ctx, &buf)
	if err != nil {
		t.Fatalf("a post-commit reconcile-ready TIMEOUT must NOT fail the migrate (it is committed); got err=%v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "did not report reconcile-ready") {
		t.Errorf("the downgrade must emit the reconcile-ready-timeout warning; got output:\n%s", out)
	}
	if !strings.Contains(out, "the migration is committed") {
		t.Errorf("the warning must state the migration IS committed; got output:\n%s", out)
	}
	// Registry retained (no rollback) and intent committed — same invariants the
	// hard-failure test asserts.
	afterReg := loadRegistrySerenaPorts(t, regPath)
	if afterReg[api.WorkspaceKey(ws)] == 0 {
		t.Errorf("registry must RETAIN the allocated serena port after a committed migrate; rows=%+v", afterReg)
	}
	intent, ierr := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if ierr != nil {
		t.Fatalf("read committed intent: %v", ierr)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Errorf("the spec-bearing intent must remain committed")
	}
	if restoreReconcileCalled {
		t.Errorf("the reconcile-restore must NOT fire after a committed migrate")
	}
}

// TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud guards the
// liveness gate on the Bug 2 downgrade (bot PR #278 P1): the typed
// reconcile-ready-timeout sentinel proves only that the detached SPAWN
// succeeded — the child may have died right after (immediate exit, crash
// before binding IPC). The step-10 downgrade must therefore fire ONLY when
// the spawned supervisor is demonstrably still alive (supervisor.lock
// liveness); a dead child OR an undeterminable probe keeps the timeout fatal,
// because exit-0 would falsely report a working migration with a committed
// intent and no supervisor running.
func TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud(t *testing.T) {
	cases := []struct {
		name       string
		probe      func() (bool, error)
		wantDetail string
	}{
		{
			name:       "dead_supervisor",
			probe:      func() (bool, error) { return false, nil },
			wantDetail: "no process is holding supervisor.lock",
		},
		{
			name:       "undeterminable_probe",
			probe:      func() (bool, error) { return false, errors.New("lock probe failed") },
			wantDetail: "supervisor liveness probe failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
			seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

			ws := migrateSerenaPreparedWorkspace(t, stateDir)
			seedSerenaWorkspaceNoPort(t, ws)
			// The SAME probe serves the pre-reap willReap decision and the
			// downgrade gate. (false, nil) models the no-supervisor cutover
			// whose spawned child then dies (no reap; write + start);
			// (false, err) is treated as RUNNING pre-reap (conservative: never
			// skip a needed reap) and as NOT-ALIVE at the downgrade gate
			// (conservative: never certify success) — the two polarities are
			// deliberately opposite, see the gate comment in migrate_serena.go.
			defer stubSupervisorRunning(t, tc.probe)()
			defer stubStartSupported(t, func() bool { return true })()
			regPath, err := api.DefaultRegistryPath()
			if err != nil {
				t.Fatalf("registry path: %v", err)
			}

			defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
				return &api.MigrateReport{}, nil
			})()
			restoreReconcileCalled := false
			defer stubRestoreReconcile(t, func(report *api.MigrateReport) error {
				restoreReconcileCalled = true
				return nil
			})()
			defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
			// REAL install commits the spec-bearing intent; the START succeeds
			// at the spawn step but reports the typed sentinel — same shape as
			// the exits-zero test; only the liveness verdict differs.
			defer stubStart(t, func(ctx context.Context, w io.Writer) error {
				return fmt.Errorf("supervisor started but did not reach reconcile-ready within 60s: %w: dial pipe: file does not exist",
					ErrMigrateSerenaReconcileReadyTimeout)
			})()

			var buf bytes.Buffer
			err = runMigrateSerenaDynamicPool(ctx, &buf)
			if err == nil {
				t.Fatal("a post-commit reconcile-ready timeout with a NOT-demonstrably-alive supervisor must fail loud, not exit 0")
			}
			if !strings.Contains(err.Error(), "not demonstrably alive") {
				t.Errorf("the failure must name the liveness verdict; got %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("the failure must carry the probe detail %q; got %v", tc.wantDetail, err)
			}
			if strings.Contains(buf.String(), "the migration is committed (registry intentionally NOT rolled back)") {
				t.Errorf("the success-with-warning downgrade text must NOT print on the fail-loud path; got output:\n%s", buf.String())
			}
			// Same commit-point invariants as the exits-zero test: the intent
			// stays committed and the registry is NOT rolled back — fail-loud
			// here means "no supervisor confirmed running", not "migration
			// undone".
			afterReg := loadRegistrySerenaPorts(t, regPath)
			if afterReg[api.WorkspaceKey(ws)] == 0 {
				t.Errorf("registry must RETAIN the allocated serena port; rows=%+v", afterReg)
			}
			intent, ierr := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
			if ierr != nil {
				t.Fatalf("read committed intent: %v", ierr)
			}
			if !intent.HasRuntimeSpecRow() {
				t.Errorf("the spec-bearing intent must remain committed")
			}
			if restoreReconcileCalled {
				t.Errorf("the reconcile-restore must NOT fire after a committed migrate")
			}
		})
	}
}

// TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts is the finding
// #3 regression guard (bot PR #250). willReap was previously len(allocated)>0, so
// the reap fired even when NO supervisor was running (the operator stopped it per
// §7.1 guidance, or a fresh host). On non-Windows the production reap stub always
// fails loud, so an operator who correctly stopped the supervisor could not
// complete the migrate even though the §7.1 install liveness gate was already
// satisfied (nothing to reap). The fix probes supervisor liveness before deciding
// to reap: a registered workspace + NO running supervisor → the reap is SKIPPED,
// the intent IS written (the gate passes — no supervisor), and a supervisor IS
// started afterward (still needed to bring the dynamic-pool intent live).
func TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)
	// One registered serena workspace (rooted at an existing dir, with a port) so
	// the install fans out a spec-bearing row — hasWorkspaces is true.
	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, ws)
	// NO supervisor running: the liveness probe reports not-running, and we do NOT
	// hold the supervisor.lock, so the REAL install's §7.1 gate also sees no
	// supervisor and ALLOWS the spec-bearing write.
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	// Start-support TRUE so the write + start path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	reapInvoked, startInvoked := false, false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	// REAL install (no stub) so the spec-bearing intent is genuinely committed —
	// proving the §7.1 gate passed because no supervisor is running.
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("a no-supervisor cutover must succeed (write + start, no reap); got error: %v (out=%s)", err, buf.String())
	}
	// THE finding #3 guard: the reap is NOT called (no supervisor to reap)…
	if reapInvoked {
		t.Error("the reap must be SKIPPED when no supervisor is running (finding #3)")
	}
	// …the intent IS written (spec-bearing)…
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("the intent must still be written when no supervisor is running; read err = %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Errorf("the no-supervisor cutover must still write a spec-bearing intent; got %+v", intent.Daemons)
	}
	// …and a supervisor IS started (to bring the dynamic-pool intent live).
	if !startInvoked {
		t.Error("a supervisor must be started after the write to bring the dynamic-pool intent live (finding #3)")
	}
	// A no-supervisor cutover does not take an online daemon offline → no outage NOTE.
	if strings.Contains(buf.String(), "briefly takes serena OFFLINE") {
		t.Errorf("a no-supervisor cutover must NOT print the reap outage warning (nothing online to take offline); got %q", buf.String())
	}
}

// TestMigrateSerena_ConcurrentRegisterInWindow_AppearsInCommittedIntent is the
// finding #2 regression guard (bot PR #250). The migrate releases the registry
// lock after its first Save (Fix 3) so the slow reconcile + reap do not block
// concurrent registry ops. A concurrent `mcphub workspace register --backend
// serena` can therefore add a serena row DURING that released-lock window. Before
// the fix the install fanned out from the PRE-release `allocated` snapshot, so the
// new workspace was present in the registry + clients but ABSENT from
// supervisor-intent.json — the router would resolve a workspace whose daemon the
// restarted supervisor never spawns. The fix re-reads the registry under a
// re-acquired lock immediately before the install (and re-runs port allocation
// over the current rows), so the concurrently-registered workspace appears in the
// committed intent's daemon rows.
func TestMigrateSerena_ConcurrentRegisterInWindow_AppearsInCommittedIntent(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	// One workspace registered BEFORE the migrate (the pre-window row).
	wsBefore := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, wsBefore)
	// Model a running supervisor so the cutover reaps it (the reap stub is where we
	// simulate the concurrent register landing in the released-lock window).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install/reap/start path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	// The workspace that gets registered DURING the released-lock window. It is
	// rooted at an existing dir so the install fan-out does not prune it as stale,
	// and registered WITHOUT a port so the finding-#2 re-allocation must assign one.
	wsConcurrent := migrateSerenaPreparedWorkspace(t, stateDir)

	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	// The reap fires AFTER the migrate released the registry lock and BEFORE the
	// finding-#2 re-read. Register the concurrent serena workspace here to model a
	// `mcphub workspace register` committing during the released-lock window.
	defer stubReap(t, func(ctx context.Context, w io.Writer) error {
		seedSerenaWorkspaceNoPort(t, wsConcurrent)
		return nil
	})()
	// REAL install (no stub) so the intent is genuinely committed and we can assert
	// the concurrent workspace's daemon row landed in it.
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("migrate must succeed: %v (out=%s)", err, buf.String())
	}

	// THE finding #2 guard: the committed intent carries a serena daemon row for
	// BOTH the pre-window workspace AND the concurrently-registered one.
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read committed intent: %v", err)
	}
	wantTasks := map[string]bool{
		api.SerenaTaskNameForWorkspace(wsBefore):     false,
		api.SerenaTaskNameForWorkspace(wsConcurrent): false,
	}
	for _, d := range intent.Daemons {
		if d.Server != "serena" {
			continue
		}
		if _, ok := wantTasks[d.TaskName]; ok {
			wantTasks[d.TaskName] = true
		}
	}
	if !wantTasks[api.SerenaTaskNameForWorkspace(wsConcurrent)] {
		t.Errorf("the concurrently-registered workspace %q is MISSING from the committed intent's daemon rows — finding #2 regression (the install must fan out from the re-read registry, not the pre-release snapshot); daemons=%+v", wsConcurrent, intent.Daemons)
	}
	if !wantTasks[api.SerenaTaskNameForWorkspace(wsBefore)] {
		t.Errorf("the pre-window workspace %q is missing from the committed intent's daemon rows; daemons=%+v", wsBefore, intent.Daemons)
	}
	// The concurrently-registered row must have been allocated a pool port by the
	// finding-#2 re-allocation (it was registered port-less).
	regPath, perr := api.DefaultRegistryPath()
	if perr != nil {
		t.Fatalf("registry path: %v", perr)
	}
	ports := loadRegistrySerenaPorts(t, regPath)
	if got := ports[api.WorkspaceKey(wsConcurrent)]; got == 0 {
		t.Errorf("the concurrently-registered port-less workspace must be allocated a pool port by the re-read+re-alloc; got 0 (rows=%+v)", ports)
	}
}

// ---------------------------------------------------------------------------
// 13. (finding #1 — bot PR #250) willStart is recomputed from the RE-READ install
//     snapshot, not the FIRST snapshot. When the first snapshot is EMPTY (so
//     willStart was fixed false) but a workspace is registered during the unlocked
//     reconcile/reap window, reReadAndAllocateSerenaForInstall picks it up and the
//     spec-bearing intent commits — the start MUST then fire even though the first
//     snapshot was empty. Without the recompute the start is skipped → clients on
//     the router, spec-bearing intent on disk, but no supervisor spawns the
//     newly-registered daemon.
// ---------------------------------------------------------------------------

func TestMigrateSerena_EmptyFirstSnapshot_WorkspaceRegisteredInWindow_RecomputesStart(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	// FIRST snapshot is EMPTY: no serena workspace registered up front → the driver
	// computes hasWorkspaces=false, willStart=false, and (hasWorkspaces=false) never
	// probes supervisor liveness, so willReap=false (no reap fires for an empty
	// first snapshot).

	// The workspace that gets registered DURING the released-lock window. With an
	// empty first snapshot the reap is skipped, so the window injection point is the
	// RECONCILE stub (it fires after the first snapshot, before the finding-#2
	// re-read). Rooted at an existing dir + registered without a port so the re-read
	// re-allocation assigns one and the install fan-out does not prune it as stale.
	wsConcurrent := migrateSerenaPreparedWorkspace(t, stateDir)
	// Start-support TRUE so the post-re-read recompute + start path runs on
	// non-Windows CI too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	reconcileInvoked := false
	startInvoked := false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		// Model a concurrent `mcphub workspace register --backend serena` committing
		// during the released-lock window (after the first snapshot, before re-read).
		seedSerenaWorkspaceNoPort(t, wsConcurrent)
		return &api.MigrateReport{}, nil
	})()
	// REAL install (no stub) so the spec-bearing intent is genuinely committed and
	// we can assert it carries the concurrently-registered workspace's row.
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("migrate must succeed: %v (out=%s)", err, buf.String())
	}
	if !reconcileInvoked {
		t.Fatal("reconcile must have run (the window-injection point)")
	}
	// THE finding #1 guard: the install fanned out a spec-bearing row for the
	// window-registered workspace…
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read committed intent: %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Fatalf("the window-registered workspace must produce a spec-bearing intent; got %+v", intent.Daemons)
	}
	// …AND the start fired even though the FIRST snapshot was empty (willStart
	// recomputed from the re-read install snapshot). Before the fix, willStart was
	// fixed false from the empty first snapshot, so the start was SKIPPED.
	if !startInvoked {
		t.Fatal("finding #1: the supervisor start must fire when the re-read install snapshot is spec-bearing, even though the first snapshot was empty")
	}
}

func TestMigrateSerena_AlreadyMigrated_RegistryDrift_RefansOut(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	// CATALOG is still legacy — only the runtime intent says dynamic-pool.
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	// Two serena workspaces in the CURRENT registry, both rooted at existing dirs.
	wsCovered := migrateSerenaPreparedWorkspace(t, stateDir)
	wsDrifted := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, wsCovered)
	seedSerenaWorkspace(t, wsDrifted)

	// Committed intent covers ONLY wsCovered → wsDrifted is registry drift (a
	// workspace registered after the initial cutover, present in the registry but
	// missing from the intent).
	seedDynamicPoolIntentForWorkspaces(t, stateDir, wsCovered)

	// Model a HEALTHY supervisor: without the finding-#2 drift check this would
	// short-circuit to the genuine no-op (the strongest proof the re-fanout is
	// drift-driven, not health-driven).
	defer stubSupervisorHealthy(t, func() (bool, error) { return true, nil })()
	// A running supervisor → the re-fanout reaps it before the spec-bearing re-write.
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the re-fanout install/reap/start path runs on
	// non-Windows CI too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	reconcileInvoked, reapInvoked, startInvoked := false, false, false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})()
	// REAL install (no stub) so the re-fanout genuinely commits the intent and we
	// can assert the drifted workspace's daemon row landed in it.
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("drift re-fanout must succeed; got error: %v (out=%s)", err, buf.String())
	}
	// THE finding #2 guard: drift drives a re-fanout (install runs), NOT a no-op.
	if !reconcileInvoked || !reapInvoked || !startInvoked {
		t.Fatalf("drift must re-fan-out the install (reconcile=%v reap=%v start=%v); a no-op is the finding #2 bug",
			reconcileInvoked, reapInvoked, startInvoked)
	}
	if strings.Contains(buf.String(), "nothing to do") {
		t.Errorf("a drifted registry must NOT report the no-op; got %q", buf.String())
	}
	if !strings.Contains(buf.String(), "re-fanning out") {
		t.Errorf("output should explain the drift re-fanout; got %q", buf.String())
	}
	// The committed intent now carries a daemon row for BOTH workspaces (the drifted
	// one landed).
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read re-fanned intent: %v", err)
	}
	want := map[string]bool{
		api.SerenaTaskNameForWorkspace(wsCovered): false,
		api.SerenaTaskNameForWorkspace(wsDrifted): false,
	}
	for _, d := range intent.Daemons {
		if d.Server == "serena" {
			if _, ok := want[d.TaskName]; ok {
				want[d.TaskName] = true
			}
		}
	}
	if !want[api.SerenaTaskNameForWorkspace(wsDrifted)] {
		t.Errorf("the drifted workspace %q must land in the re-fanned intent; daemons=%+v", wsDrifted, intent.Daemons)
	}
	if !want[api.SerenaTaskNameForWorkspace(wsCovered)] {
		t.Errorf("the already-covered workspace %q must remain in the re-fanned intent; daemons=%+v", wsCovered, intent.Daemons)
	}
}

// ---------------------------------------------------------------------------
// 15. (finding #1 — bot PR #250, round-6) LATE REAP on the empty-first-snapshot +
//     window-register path. When the FIRST snapshot is EMPTY, hasWorkspaces is
//     false so the step-5 willReap probe is SKIPPED — even if a supervisor is
//     genuinely running. A workspace then registers during the released-lock
//     window, the 7c recompute flips willStart true, and the re-read install
//     snapshot becomes spec-bearing. InstallParsedManifest's §7.1 gate REFUSES a
//     spec-bearing write while a supervisor is running, so WITHOUT a late reap the
//     cutover would FAIL at that gate even on Windows. The fix re-probes liveness
//     after the recompute and reaps EXACTLY ONCE before the install, so the gate
//     then passes naturally.
//
// This is modeled exactly like TestMigrateSerena_LiveSupervisor_ReapClearsTheGate-
// BeforeWrite (a REAL install + a held real supervisor.lock so the §7.1 gate would
// refuse) but with an EMPTY first snapshot, so the reap that clears the gate is the
// LATE one (step 7d), not the step-7 cutover reap.
// ---------------------------------------------------------------------------

func TestMigrateSerena_EmptyFirstSnapshot_SupervisorRunning_LateReapClearsGate(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)

	// FIRST snapshot is EMPTY: no serena workspace registered up front → the driver
	// computes hasWorkspaces=false, so it never probes supervisor liveness at step 5
	// and willReap is false — even though a supervisor IS running (the held lock
	// below).

	// Hold the REAL supervisor.lock so SupervisorRunningUnderStateDir reports a LIVE
	// supervisor → the REAL InstallParsedManifest §7.1 gate would REFUSE a
	// spec-bearing write while it is held. The same probe backs the default
	// migrateSerenaSupervisorRunningFn the late reap re-reads.
	lock, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatalf("acquire supervisor lock (model live supervisor): %v", err)
	}
	lockReleased := false
	defer func() {
		if !lockReleased {
			lock.Release()
		}
	}()
	// Sanity: with the lock held, the gate sees a running supervisor.
	if running, _, perr := api.SupervisorRunningUnderStateDir(stateDir); perr != nil || !running {
		t.Fatalf("precondition: supervisor must read as running while the lock is held (running=%v err=%v)", running, perr)
	}

	// Start-support TRUE so the post-re-read recompute + (late) reap + start path
	// runs on non-Windows CI too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	// The workspace that registers DURING the released-lock window. The first
	// snapshot is empty and willReap is false, so the reconcile stub is the
	// window-injection point (it runs after the first snapshot, before the re-read).
	// Rooted at an existing dir + port-less so the re-read re-allocation assigns one
	// and the install fan-out does not prune it.
	wsConcurrent := migrateSerenaPreparedWorkspace(t, stateDir)
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		seedSerenaWorkspaceNoPort(t, wsConcurrent)
		return &api.MigrateReport{}, nil
	})()

	// The LATE reap stub: it must fire EXACTLY ONCE (no step-7 reap ran — willReap
	// was false), and it RELEASES the supervisor.lock to model the real reap killing
	// the supervisor, so the subsequent REAL install's §7.1 gate passes. It also
	// asserts reap-first ordering: the spec-bearing intent is not on disk yet.
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	reapCount := 0
	intentAbsentAtReap := false
	defer stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapCount++
		if _, statErr := os.Stat(intentPath); os.IsNotExist(statErr) {
			intentAbsentAtReap = true
		}
		// Model the real reap exiting the supervisor: release the lock so the §7.1
		// gate in the REAL install below no longer sees a running supervisor.
		lock.Release()
		lockReleased = true
		return nil
	})()
	// REAL install (no stub) so the spec-bearing write actually exercises the §7.1
	// gate — proving the late reap cleared it.
	startInvoked := false
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("the late-reap cutover must succeed (the §7.1 gate must pass after the late reap); got error: %v (out=%s)", err, buf.String())
	}

	// THE finding #1 (round-6) guards.
	if reapCount != 1 {
		t.Fatalf("the late reap must fire EXACTLY ONCE on the empty-first-snapshot + supervisor-running + window-register path; reapCount=%d", reapCount)
	}
	if !intentAbsentAtReap {
		t.Error("reap-first: the spec-bearing intent must NOT be on disk when the late reap fires")
	}
	// The spec-bearing intent committed (no §7.1-gate failure) and carries the
	// window-registered workspace's row.
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("the spec-bearing intent must be committed: %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Fatalf("the window-registered workspace must produce a spec-bearing intent; got %+v", intent.Daemons)
	}
	foundConcurrent := false
	for _, d := range intent.Daemons {
		if d.Server == "serena" && d.TaskName == api.SerenaTaskNameForWorkspace(wsConcurrent) {
			foundConcurrent = true
		}
	}
	if !foundConcurrent {
		t.Errorf("the window-registered workspace %q must have a daemon row in the committed intent; daemons=%+v", wsConcurrent, intent.Daemons)
	}
	// The start fired (willStart was recomputed true).
	if !startInvoked {
		t.Error("the supervisor start must fire after the late-reap cutover commits the spec-bearing intent")
	}
}

// TestMigrateSerena_Interlock_BlocksConcurrentSupervisorStartInWindow proves the
// interlock's core property: while the migrate HOLDS supervisor.lock across its
// reap→write→start critical section, a concurrent direct
// api.AcquireSupervisorLock on the gate's exact path (Revision 5 — NOT a child)
// FAILS, so no foreign supervisor can start in the window — yet the migrate's OWN
// spec-bearing write still commits (the typed bypass token passes the §7.1 gate
// because the held lock is the migrate's own handle).
func TestMigrateSerena_Interlock_BlocksConcurrentSupervisorStartInWindow(t *testing.T) {
	ctx, stateDir, manifestDir := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := migrateSerenaPreparedWorkspace(t, stateDir)
	seedSerenaWorkspace(t, ws)
	defer stubStartSupported(t, func() bool { return true })()
	// No supervisor running → no reap; the interlock is still acquired (gated on
	// installWorkspaces>0, not willReap) so the window exists around the write.
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	// The migrate's interlock is the REAL lock on the gate path (cross-platform stub).
	defer stubAcquireInterlock(t, realInterlockAcquire)()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()

	// REAL install (no stub) so the §7.1 gate actually runs; INSIDE the install
	// seam — the migrate is provably holding the interlock here (acquired at step
	// 7e, released only just before the start) — a concurrent direct acquire on the
	// gate's exact path MUST fail. Then delegate to the real install (forwarding
	// opts, which carries the bypass token) so the spec-bearing write commits.
	concurrentAcquireBlocked := false
	concurrentProbed := false
	restoreInstall := stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		concurrentProbed = true
		if lk, acqErr := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock")); acqErr != nil {
			concurrentAcquireBlocked = true
		} else {
			lk.Release() // should not happen; release so we don't wedge other tests
		}
		return a.InstallParsedManifest(ctx, m, opts)
	})
	defer restoreInstall()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(ctx, &buf); err != nil {
		t.Fatalf("migrate must succeed (the bypass token clears the §7.1 gate under the caller's own lock); got error: %v (out=%s)", err, buf.String())
	}
	if !concurrentProbed {
		t.Fatal("the install seam must have run (the window-probe point)")
	}
	if !concurrentAcquireBlocked {
		t.Fatal("a concurrent api.AcquireSupervisorLock during the migrate's held-interlock window MUST fail (the interlock blocks every foreign supervisor start)")
	}
	// The spec-bearing intent committed — proving the bypass token let the migrate's
	// OWN write through the §7.1 gate while it held the lock.
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read intent after interlocked migrate: %v", err)
	}
	if !intent.HasRuntimeSpecRow() {
		t.Fatal("the spec-bearing intent must commit under the caller-held interlock (bypass token verified)")
	}
	// The audit log records the verified bypass.
	if log := readInterlockEventsLog(t, stateDir); !strings.Contains(log, "spec-bearing-write-allowed-under-caller-lock") {
		t.Errorf("expected the verified-bypass audit event; log=%s", log)
	}
}

func TestMigrateSerena_MaintenancePreflightRefusesWithoutStateAccess(t *testing.T) {
	ctx := context.Background()
	// Stop at the liveness boundary, before any Known Folder or registry use.
	for _, test := range []struct {
		name      string
		running   bool
		probeErr  error
		errorText string
	}{
		{"live", true, nil, "requires a stopped supervisor"},
		{"unknown", false, errors.New("synthetic liveness failure"), "establish a stopped supervisor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			defer stubSupervisorRunning(t, func() (bool, error) { return test.running, test.probeErr })()
			deps := migrateSerenaRunDeps{newInstallAPI: func() *api.API {
				t.Fatal("refused maintenance reached prepared installation")
				return nil
			}}
			cmd := newMigrateSerenaDynamicPoolCmd(deps)
			cmd.SetArgs([]string{"--no-client-config"})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			if err := cmd.ExecuteContext(ctx); err == nil || !strings.Contains(err.Error(), test.errorText) {
				t.Fatalf("liveness preflight: %v", err)
			}
		})
	}
	listener, err := api.NewListenerWithSOExclusiveContext(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if err := verifySerenaMaintenancePort(ctx, port); err == nil || !strings.Contains(err.Error(), "requires released port") {
		t.Fatalf("owned occupied port was accepted: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := verifySerenaMaintenancePort(ctx, port); err != nil {
		t.Fatalf("released port refused: %v", err)
	}
}

func TestMigrateSerena_MaintenancePublicationClassification(t *testing.T) {
	writerFailure := errors.New("fixture publication failed")
	for _, scenario := range []struct {
		name, path, accepts string
		cause               error
		forbids             string
	}{
		{"known applied", "supervisor-intent.json", "committed while the supervisor was stopped", writerFailure, "rolled back"},
		{"pending", "", "publication outcome pending; verify current intent", errors.Join(api.ErrSerenaMaintenancePublicationPending, writerFailure), "committed"},
		{"preflight refusal", "", "verify or publish", writerFailure, "committed"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			err := serenaMaintenancePublicationError(scenario.path, scenario.cause)
			if !errors.Is(err, writerFailure) || !strings.Contains(err.Error(), scenario.accepts) || strings.Contains(err.Error(), scenario.forbids) {
				t.Fatalf("wrong publication outcome: %v", err)
			}
		})
	}
}
