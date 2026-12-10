//go:build windows

package cli

import (
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/process"
)

// This regression receives the actual Product and native supervisor generation.
// Only the GUI boundary is headless: it proves continuation to GUI start, not a
// running GUI, its health endpoint, or Windows Task Scheduler integration.
func TestCanonicalGUIRuntimeRecoveryNativeIndependentReplay(t *testing.T) {
	deadline, _ := t.Deadline()
	ctx, cancel := canonicalNativeWorkContext(t.Context(), deadline, 90*time.Second)
	defer cancel()
	fixture := loadWindowsCanonicalEntryFixtureWithContext(t, ctx, "MCPHUB_CANONICAL_NATIVE_ENTRY_FIXTURE", "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED")
	requireCanonicalGUIReplayStateIsolation(t, ctx, fixture.Targets.ProductPath)

	root := apitest.HardenedTempDir(t)
	home := apitest.HardenedDir(t, filepath.Join(root, "home"))
	neutralizeClientConfigPathEnv(t, home)
	for _, assignment := range childStateEnv(root) {
		key, value, _ := strings.Cut(assignment, "=")
		t.Setenv(key, value)
	}
	t.Setenv("MCPHUB_E2E_SCHEDULER", "none")
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", apitest.HardenedDir(t, filepath.Join(root, "manifests")))
	stateDir := apitest.HardenedDir(t, childStateDirOverrideLeaf(root))
	apitest.HardenedDir(t, filepath.Join(root, "mcp-local-hub"))
	apitest.HardenedDir(t, filepath.Dir(api.SettingsPath()))
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	api.EnableSupervisorIPCTestPipeIsolation()
	if !strings.Contains(api.SupervisorIPCAddress(stateDir), "-test-") {
		t.Fatal("native replay requires an isolated supervisor pipe")
	}

	targets, err := binaryadmission.CanonicalEntryTargetsV1(filepath.Join(root, "product", "mcphub.exe"))
	if err != nil {
		t.Fatal(err)
	}
	apitest.HardenedDir(t, filepath.Dir(targets.CanonicalEntryPath))
	apitest.HardenedDir(t, filepath.Dir(targets.ProductPath))
	for _, pair := range [][2]string{
		{fixture.Targets.CanonicalEntryPath, targets.CanonicalEntryPath},
		{fixture.Targets.ProductPath, targets.ProductPath},
		{fixture.Targets.IdentityPath, targets.IdentityPath},
	} {
		if err := ctx.Err(); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[1], body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Staging acquires the existing complete set as a native original prior.
	// The borrowed runtime remains backed by those handles throughout replay.
	stage, err := fixture.Original.Stage(ctx, targets.CanonicalEntryPath)
	if stage != nil {
		t.Cleanup(func() {
			if err := stage.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil || stage == nil {
		t.Fatalf("stage native replay fixture: %v", err)
	}
	prior, err := stage.AcquireOriginalPriorSet(ctx)
	if prior != nil {
		t.Cleanup(func() {
			if err := prior.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil || prior == nil {
		t.Fatalf("acquire native replay prior: %v", err)
	}
	original, err := prior.RuntimeProduct(ctx)
	if err != nil || original == nil {
		t.Fatalf("receive native replay Product: %v", err)
	}
	artifact := original.Artifact()
	if !samePath(artifact.Path, targets.ProductPath) || artifact.SHA256 != fixture.Input.ProductSHA256 {
		t.Fatal("native prior runtime differs from the qualified Product")
	}

	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	// A real stopped descriptor makes production fleet observation meaningful
	// without starting a backend. The built-in startup seeder observes the same
	// Product/port and retains this durable stop before its first reconcile.
	daemon := api.BuildBuiltinRouteDaemon(targets.ProductPath, port)
	if err := api.WriteStateFileAtomic(api.SettingsPath(), map[string]string{
		api.GUIRunDesiredKey:                api.GUIRunRunning,
		api.MCPFrontPortSettingKey:          strconv.Itoa(port),
		api.MCPFrontRoutingTargetSettingKey: string(api.MCPFrontRoutingTargetGUI),
	}); err != nil {
		t.Fatal(err)
	}
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	if err := api.WriteSupervisorIntent(intentPath, &api.SupervisorIntentFile{
		Version: 1, IntentGeneration: 1, OwnerMode: api.OwnerModeGUI,
		Daemons: []api.SupervisorDaemon{daemon},
		Stops: map[string]api.DaemonIntent{daemon.TaskName: {
			Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: time.Now().UTC(),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	deps := buildV5UpgradeDeps(targets.ProductPath, stateDir)
	deps.originalRuntime, deps.originalContext = original, ctx
	expected := supervisorExpectation(stateDir, targets.ProductPath, artifact.SHA256)
	start := func() (*ownedSupervisorLaunch, SupervisorControlBinding) {
		t.Helper()
		launch, err := deps.StartSupervisor(targets.ProductPath)
		retainCanonicalGUIReplayCleanup(t, launch)
		if err != nil || launch == nil {
			t.Fatalf("start native replay supervisor: %v", err)
		}
		owned, ok := launch.(*ownedSupervisorLaunch)
		if !ok {
			t.Fatalf("native creator capability has unexpected type %T", launch)
		}
		binding, err := launch.BindControl(ctx, expected)
		if err != nil || binding.proof == nil {
			t.Fatalf("bind native replay supervisor: %v", err)
		}
		if err := deps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, targets.ProductPath, UpgradeCandidateV1{SHA256: artifact.SHA256}); err != nil {
			t.Fatalf("native replay supervisor readiness: %v", err)
		}
		return owned, binding
	}
	// Record an actual earlier generation, settle it through its creator, then
	// retain a separately created independent generation solely for test cleanup.
	first, firstBinding := start()
	firstOwner := firstBinding.proof.owner
	if err := abortCanonicalNativeFixtureSupervisor(t, first); err != nil {
		t.Fatalf("settle earlier test-owned generation: %v", err)
	}
	creator, binding := start()
	owner := binding.proof.owner
	if owner == firstOwner {
		t.Fatal("native replay fixture did not create a distinct generation")
	}
	t.Run("original-control-rejects-different-hash", func(t *testing.T) {
		wrong := expected
		wrong.ProductSHA256 = strings.Repeat("0", 64)
		if wrong.ProductSHA256 == artifact.SHA256 {
			wrong.ProductSHA256 = strings.Repeat("1", 64)
		}
		creator.mu.Lock()
		_, err := creator.observeControl(ctx, wrong)
		creator.mu.Unlock()
		if err == nil || !strings.Contains(err.Error(), "original supervisor runtime path/SHA-256 mismatch") {
			t.Fatalf("creator accepted a different Product digest: %v", err)
		}
		ready, err := deps.probeUpgradeReadyOnce(ctx, targets.ProductPath, UpgradeCandidateV1{SHA256: wrong.ProductSHA256})
		if ready || err == nil || !strings.Contains(err.Error(), "original supervisor runtime path/SHA-256 mismatch") {
			t.Fatalf("prior runtime confirmed a successor digest at the same path: ready=%t err=%v", ready, err)
		}
	})
	t.Run("original-control-rejects-foreign-path-and-generation", func(t *testing.T) {
		if _, err := observeOriginalSupervisorRuntime(ctx, filepath.Join(root, "foreign", "mcphub.exe"), artifact.SHA256, owner, original); err == nil || !strings.Contains(err.Error(), "path/SHA-256 mismatch") {
			t.Fatalf("original runtime accepted a foreign Product path: %v", err)
		}
		changed := owner
		started, err := time.Parse(time.RFC3339Nano, owner.StartedAt)
		if err != nil {
			t.Fatal(err)
		}
		changed.StartedAt = started.Add(time.Second).Format(time.RFC3339Nano)
		if _, err := observeOriginalSupervisorRuntime(ctx, targets.ProductPath, artifact.SHA256, changed, original); err == nil || !strings.Contains(err.Error(), "verify original supervisor generation") {
			t.Fatalf("original runtime accepted a different process generation: %v", err)
		}
	})
	journal := windowsProductRecoveryJournalV3{
		Mode:    WindowsProductPairModeUpgrade,
		Product: windowsProductRecoveryArtifactV3{Target: targets.ProductPath, PriorPresent: true, PriorSHA256: artifact.SHA256},
		EntrySet: &windowsCanonicalEntrySetJournalV1{
			CanonicalEntry: windowsProductRecoveryArtifactV3{Target: targets.CanonicalEntryPath, PriorPresent: true, PriorSHA256: fixture.Input.CanonicalEntrySHA256},
			Identity:       windowsProductRecoveryArtifactV3{Target: targets.IdentityPath, PriorPresent: true, PriorSHA256: fixture.Input.IdentitySHA256},
			PriorRuntime:   &windowsCanonicalEntryRuntimePreimageV1{Path: targets.ProductPath, Present: true, SHA256: artifact.SHA256},
		},
		LegacyWindowless: windowsProductRecoveryLegacyWindowlessV3{Target: filepath.Join(root, "product", "mcphub-windowless.exe")},
		Receipts: windowsProductRecoveryReceiptsV3{
			V3: windowsProductPairRecoveryReceipt{Path: filepath.Join(stateDir, UpgradeReceiptSchemaV3+".json")},
			V2: windowsProductPairRecoveryReceipt{Path: filepath.Join(stateDir, UpgradeReceiptSchemaV2+".json")},
		},
		FrozenPorts: []api.SupervisorFrozenPort{{TaskName: daemon.TaskName, Port: port, ArgvSHA256: windowsProductArgvSHA256(append([]string{daemon.Command}, daemon.Args...))}},
		PreSettlement: &windowsProductPreSettlementV3{
			GUIOwner: windowsProductGUIOwnerConfirmedPresent,
			Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled,
				Generation: &windowsProductSupervisorGenerationV1{PID: firstOwner.PID, StartedAt: firstOwner.StartedAt}},
			Ports: []windowsProductPortSettlementV1{{TaskName: daemon.TaskName, Port: port, PreState: windowsProductPortUnbound}},
		},
	}
	recorded := *journal.PreSettlement.Supervisor.Generation
	guiPath := filepath.Join(apitest.HardenedDir(t, filepath.Join(root, "headless-gui")), "gui.pidport")
	for _, failGUIStart := range []bool{true, false} {
		name := "continues-to-headless-start"
		if failGUIStart {
			name = "failed-headless-start-preserves-generation"
		}
		t.Run(name, func(t *testing.T) {
			ops, err := buildGUIOwnedPriorRecoveryOps(ctx, stateDir, targets.ProductPath, journal, nil, nil, original)
			if err != nil {
				t.Fatal(err)
			}
			var readbacks, classifications, fleetProofs, reservations, guiStarts, forbidden int
			readback, classify, proveFleet := ops.Readback, ops.SupervisorState, ops.ProveIndependent
			ops.Readback = func(j windowsProductRecoveryJournalV3) error { readbacks++; return readback(j) }
			ops.SupervisorState = func(ctx context.Context, j windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error) {
				classifications++
				state, err := classify(ctx, j)
				if err == nil && state != guiOwnedPriorSupervisorRecoveredIndependent {
					t.Fatalf("native classifier returned %q, want recovered-independent", state)
				}
				return state, err
			}
			ops.ProveIndependent = func(ctx context.Context, j windowsProductRecoveryJournalV3) error {
				fleetProofs++
				return proveFleet(ctx, j)
			}
			settle, absent, startSupervisor, waitReady := ops.SettleSame, ops.ProveAbsent, ops.StartSupervisor, ops.WaitSupervisorReady
			ops.SettleSame = func(ctx context.Context, j windowsProductRecoveryJournalV3) error { forbidden++; return settle(ctx, j) }
			ops.ProveAbsent = func(ctx context.Context, j windowsProductRecoveryJournalV3) error { forbidden++; return absent(ctx, j) }
			ops.StartSupervisor = func() (SupervisorLaunch, error) {
				forbidden++
				launch, err := startSupervisor()
				retainCanonicalGUIReplayCleanup(t, launch)
				return launch, err
			}
			ops.WaitSupervisorReady = func(ctx context.Context) error { forbidden++; return waitReady(ctx) }
			// These three GUI operations alone are replaced. Native readback,
			// generation, same-user, image, Job, readiness, peer and fleet checks
			// above delegate unchanged to the production composition.
			ops.ObserveHealthy = func(context.Context, windowsProductRecoveryJournalV3) error {
				if guiStarts == 0 {
					return errors.New("headless fixture has no GUI yet")
				}
				return nil
			}
			ops.Reservation = func(context.Context) (gui.OwnedSingleInstanceLease, error) {
				reservations++
				lease, err := gui.AcquireSingleInstanceLockOnlyAt(guiPath)
				if lease != nil {
					t.Cleanup(func() {
						if err := lease.ReleaseErr(); err != nil {
							t.Error(err)
						}
					})
				}
				return lease, err
			}
			startFailure := errors.New("headless GUI start failed")
			ops.StartGUI = func() error {
				guiStarts++
				lease, err := gui.AcquireSingleInstanceLockOnlyAt(guiPath)
				if err != nil {
					return err
				}
				t.Cleanup(func() {
					if err := lease.ReleaseErr(); err != nil {
						t.Error(err)
					}
				})
				if err := lease.ReleaseErr(); err != nil {
					return err
				}
				if failGUIStart {
					return startFailure
				}
				return nil
			}
			err = recoverGUIOwnedPriorSettlementWithOps(ctx, journal, ops)
			wantReadbacks := 2
			if failGUIStart {
				wantReadbacks = 1
				var diagnostic *upgradeGUIPriorSettlementError
				if !errors.Is(err, startFailure) || !errors.As(err, &diagnostic) || diagnostic.operation != upgradeGUIPriorGUIStart {
					t.Fatalf("native replay failed before the headless GUI boundary: %v", err)
				}
			} else if err != nil {
				t.Fatalf("native replay did not continue to headless GUI start: %v", err)
			}
			if readbacks != wantReadbacks || classifications != 1 || fleetProofs != 1 || reservations != 1 || guiStarts != 1 || forbidden != 0 {
				t.Fatalf("replay effects differ: readbacks=%d classify=%d fleet=%d reserve=%d GUI=%d forbidden=%d", readbacks, classifications, fleetProofs, reservations, guiStarts, forbidden)
			}
			current, err := api.ReadSupervisorLockOwner(filepath.Join(stateDir, "supervisor.lock"))
			if err != nil || current != owner || *journal.PreSettlement.Supervisor.Generation != recorded {
				t.Fatalf("native replay changed the observed or journal generation: %v", err)
			}
			creator.mu.Lock()
			custodyChanged := creator.handedOff || creator.settling || creator.settled || creator.proof != binding.proof
			creator.mu.Unlock()
			if custodyChanged {
				t.Fatal("replay aborted or handed off an observation-only supervisor")
			}
			ready, err := api.ReadSupervisorControlReadinessForPeerFromStateDir(ctx, stateDir, owner, binding.proof.peer)
			if err != nil || !ready.ReconcileReadyPresent || !ready.ReconcileReadyValid || !ready.ReconcileReady {
				t.Fatalf("same native peer was not ready after replay: %v", err)
			}
			intent, err := api.ObserveSupervisorRuntimeIntent(ctx, intentPath, time.Now())
			if err != nil || intent == nil || len(intent.Ports) != 1 || !intent.Stopped[daemon.TaskName] {
				t.Fatalf("replay changed the stopped fixture fleet: %v", err)
			}
		})
	}
	t.Run("cleanup-uses-current-operation-context", func(t *testing.T) {
		cancel()
		cleanupCtx, cleanupCancel := canonicalNativeCleanupContext(ctx, deadline, defaultSupervisorLockReleaseTimeout)
		defer cleanupCancel()
		if err := creator.Abort(cleanupCtx); err != nil {
			t.Fatalf("original creator cleanup reused the cancelled launch context: %v", err)
		}
	})
	// Release the native prior only after its test-owned process is settled.
	// Its historical Artifact data must never remain sufficient for readiness.
	if err := abortCanonicalNativeFixtureSupervisor(t, creator); err != nil {
		t.Fatalf("settle native creator before closing original admission: %v", err)
	}
	if err := prior.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("closed-original-refuses-runtime-proof", func(t *testing.T) {
		proofCtx, proofCancel := canonicalNativeCleanupContext(ctx, deadline, 5*time.Second)
		defer proofCancel()
		_, err := deps.validateUpgradeSupervisorIdentity(proofCtx, targets.ProductPath, UpgradeCandidateV1{SHA256: artifact.SHA256}, owner)
		if err == nil || !strings.Contains(err.Error(), "validate original supervisor runtime") || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("closed original retained runtime authority: %v", err)
		}
	})
}

const reliabilityNativeFixtureEnv = "MCPHUB_CANONICAL_NATIVE_ENTRY_FIXTURE"
const reliabilityRequiredFixtureEnv = "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED"

func qualifiedReliabilityProduct(t *testing.T) string {
	t.Helper()
	_, supplied := os.LookupEnv(reliabilityNativeFixtureEnv)
	_, required := os.LookupEnv(reliabilityRequiredFixtureEnv)
	if !supplied && !required {
		return ""
	}

	fixture := loadWindowsCanonicalEntryFixture(t, reliabilityNativeFixtureEnv, reliabilityRequiredFixtureEnv)
	current, err := fixture.Original.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	// The fixture holds the original files and their path components until
	// this test's cleanup. Launch the command Product produced by cmd/mcphub.
	requireCanonicalNativeProduct(t, t.Context(), current.Product.Path, "mcp-local-hub/cmd/mcphub")
	if err := fixture.Original.VerifyUnchanged(); err != nil {
		t.Fatalf("reliability command Product changed: %v", err)
	}
	return current.Product.Path
}

func requireCanonicalGUIReplayStateIsolation(t *testing.T, ctx context.Context, productPath string) {
	t.Helper()
	requireCanonicalNativeProduct(t, ctx, productPath, "")
}

func requireCanonicalNativeProduct(t *testing.T, ctx context.Context, productPath, expectedPackage string) {
	t.Helper()
	if os.Getenv("MCPHUB_CANONICAL_FIXTURE_TEST_PRODUCT") != "1" {
		t.Fatal("native replay requires the explicitly qualified state-isolated test Product")
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("canonical fixture build-tag admission: %v", err)
	}
	info, err := buildinfo.ReadFile(productPath)
	if err != nil {
		t.Fatalf("read Product build settings before native launch: %v", err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("canonical fixture build-tag receiving: %v", err)
	}
	if err := canonicalNativeBuildInfoError(info, expectedPackage); err != nil {
		t.Fatal(err)
	}
}

func canonicalNativeBuildInfoError(info *buildinfo.BuildInfo, expectedPackage string) error {
	if expectedPackage != "" && info.Path != expectedPackage {
		return fmt.Errorf("reliability fixture executable package = %q, want %s", info.Path, expectedPackage)
	}
	for _, setting := range info.Settings {
		if setting.Key != "-tags" {
			continue
		}
		for _, tag := range strings.FieldsFunc(setting.Value, func(r rune) bool { return r == ',' || r == ' ' }) {
			if tag == "test_state_path_env" {
				return nil
			}
		}
	}
	return errors.New("native replay Product was not built with test_state_path_env; refusing launch")
}

func TestReliabilityNativeProductSelection(t *testing.T) {
	t.Run("fixture-path", func(t *testing.T) {
		for _, key := range []string{reliabilityNativeFixtureEnv, reliabilityRequiredFixtureEnv} {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
		if qualifiedReliabilityProduct(t) != "" {
			t.Fatal("absent qualification selected a native Product")
		}
		fixturePath := filepath.Join(t.TempDir(), "actor.json")
		for _, tc := range []struct {
			name, want, wantError string
			env                   map[string]string
		}{
			{name: "absent"},
			{name: "required-missing", env: map[string]string{reliabilityRequiredFixtureEnv: "1"}, wantError: reliabilityNativeFixtureEnv},
			{name: "empty-supplied", env: map[string]string{reliabilityNativeFixtureEnv: ""}, wantError: reliabilityNativeFixtureEnv},
			{name: "relative", env: map[string]string{reliabilityNativeFixtureEnv: "actor.json"}, wantError: reliabilityNativeFixtureEnv},
			{name: "malformed-required", env: map[string]string{reliabilityRequiredFixtureEnv: "0"}, wantError: reliabilityRequiredFixtureEnv},
			{name: "configured", env: map[string]string{reliabilityNativeFixtureEnv: fixturePath, reliabilityRequiredFixtureEnv: "1"}, want: fixturePath},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for key, value := range tc.env {
					t.Setenv(key, value)
				}
				path, err := windowsCanonicalEntryFixturePath(reliabilityNativeFixtureEnv, reliabilityRequiredFixtureEnv)
				if tc.wantError != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantError) || path != "" {
						t.Fatalf("fixture path = %q, error = %v", path, err)
					}
					return
				}
				if err != nil || path != tc.want {
					t.Fatalf("fixture path = %q, error = %v, want %q", path, err, tc.want)
				}
			})
		}
	})
	t.Run("build-information", func(t *testing.T) {
		const command = "mcp-local-hub/cmd/mcphub"
		for _, tc := range []struct {
			name, main, tags, expected string
			wantError                  bool
		}{
			{"isolated-command", command, "one,test_state_path_env two", command, false},
			{"ordinary-command", command, "", command, true},
			{"lookalike-tag", command, "test_state_path_environment", command, true},
			{"wrong-command", "mcp-local-hub/internal/cli.test", "test_state_path_env", command, true},
			{"replay-existing-tag-contract", "mcp-local-hub/internal/cli.test", "test_state_path_env", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				info := &buildinfo.BuildInfo{Path: tc.main, Settings: []debug.BuildSetting{{Key: "-tags", Value: tc.tags}}}
				if err := canonicalNativeBuildInfoError(info, tc.expected); (err != nil) != tc.wantError {
					t.Fatalf("build information error = %v, want error = %t", err, tc.wantError)
				}
			})
		}
	})
	t.Run("selected-command", func(t *testing.T) {
		path, err := windowsCanonicalEntryFixturePath(reliabilityNativeFixtureEnv, reliabilityRequiredFixtureEnv)
		if err != nil {
			t.Fatal(err)
		}
		if path == "" {
			t.Skip("requires the qualified native command Product")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var input windowsCanonicalEntryFixtureInput
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
		targets, err := binaryadmission.CanonicalEntryTargetsV1(filepath.Join(input.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1))
		if err != nil {
			t.Fatal(err)
		}
		if got := ensureMcphubBinary(t); !samePath(got, targets.ProductPath) {
			t.Fatalf("selected command = %q, want qualified native Product %q", got, targets.ProductPath)
		}
	})
}

func retainCanonicalGUIReplayCleanup(t *testing.T, launch SupervisorLaunch) {
	t.Helper()
	if launch == nil {
		return
	}
	t.Cleanup(func() {
		if err := abortCanonicalNativeFixtureSupervisor(t, launch); err != nil {
			t.Errorf("settle test-created native replay supervisor: %v", err)
		}
	})
}

// The package alarm runs in a separate goroutine and cannot run this fixture's
// cleanup for it. Leave the real Abort interval, then the retained-owner allowance
// for file/control receiving. A disabled package alarm still keeps each local cap.
func canonicalNativePhaseDeadline(packageEnd time.Time, limit, reserve time.Duration) time.Time {
	end := time.Now().Add(limit)
	if !packageEnd.IsZero() {
		if latest := packageEnd.Add(-reserve); latest.Before(end) {
			end = latest
		}
	}
	return end
}

func canonicalNativeWorkContext(parent context.Context, packageEnd time.Time, limit time.Duration) (context.Context, context.CancelFunc) {
	reserve := defaultSupervisorLockReleaseTimeout + process.RetainedTerminationAllowance()
	return context.WithDeadline(parent, canonicalNativePhaseDeadline(packageEnd, limit, reserve))
}

func canonicalNativeCleanupContext(parent context.Context, packageEnd time.Time, limit time.Duration) (context.Context, context.CancelFunc) {
	end := canonicalNativePhaseDeadline(packageEnd, limit, process.RetainedTerminationAllowance())
	return context.WithDeadline(context.WithoutCancel(parent), end)
}

func abortCanonicalNativeFixtureSupervisor(t *testing.T, original SupervisorLaunch) error {
	t.Helper()
	deadline, _ := t.Deadline()
	ctx, cancel := canonicalNativeCleanupContext(t.Context(), deadline, defaultSupervisorLockReleaseTimeout)
	defer cancel()
	return original.Abort(ctx)
}

func TestCanonicalNativeFixtureWorkAndCleanupDeadlines(t *testing.T) {
	// Use a short remaining package interval. Work may already be inadmissible
	// while the same original is still entitled to its bounded cleanup.
	now := time.Now()
	receiptAllowance := process.RetainedTerminationAllowance()
	packageEnd := now.Add(defaultSupervisorLockReleaseTimeout / 2)
	work, cancelWork := canonicalNativeWorkContext(t.Context(), packageEnd, time.Minute)
	defer cancelWork()
	workEnd, _ := work.Deadline()
	if !errors.Is(work.Err(), context.DeadlineExceeded) || !workEnd.Equal(packageEnd.Add(-receiptAllowance-defaultSupervisorLockReleaseTimeout)) {
		t.Fatalf("late work admission: deadline %v, error %v", workEnd, work.Err())
	}
	cleanup, cancelCleanup := canonicalNativeCleanupContext(work, packageEnd, defaultSupervisorLockReleaseTimeout)
	defer cancelCleanup()
	cleanupEnd, ok := cleanup.Deadline()
	if !ok || !cleanupEnd.Equal(packageEnd.Add(-receiptAllowance)) || cleanup.Err() != nil {
		t.Fatalf("original cleanup after expired work: deadline %v, error %v", cleanupEnd, cleanup.Err())
	}

	parent, cancelParent := context.WithCancel(t.Context())
	cancelParent()
	canceledWork, release := canonicalNativeWorkContext(parent, time.Time{}, time.Minute)
	defer release()
	if !errors.Is(canceledWork.Err(), context.Canceled) {
		t.Fatal("external cancellation did not stop canonical work")
	}
	short, releaseShort := canonicalNativeCleanupContext(parent, time.Time{}, time.Second)
	defer releaseShort()
	shortEnd, ok := short.Deadline()
	if !ok || short.Err() != nil || shortEnd.Before(now.Add(time.Second)) || shortEnd.After(time.Now().Add(time.Second)) {
		t.Fatalf("local cleanup cap without package alarm: deadline %v, error %v", shortEnd, short.Err())
	}
}

// A context timer can be queued at the instant its absolute deadline is crossed.
type canonicalNativePastDeadline struct{ context.Context }

func (canonicalNativePastDeadline) Deadline() (time.Time, bool) { return time.Unix(1, 0), true }

func TestCanonicalOriginalSupervisorStartAdmission(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	startErr := errors.New("actual exec.Cmd.Start fixture error")
	original := &binaryadmission.WindowsCanonicalEntryRuntimeV1{}
	for _, tc := range []struct {
		name     string
		original *binaryadmission.WindowsCanonicalEntryRuntimeV1
		ctx      context.Context
		want     error
	}{
		{"canceled", original, canceled, context.Canceled},
		{"elapsed-before-cancel-signal", original, canonicalNativePastDeadline{t.Context()}, context.DeadlineExceeded},
		{"admitted-original", original, t.Context(), startErr},
		{"legacy-nil-context", original, nil, startErr},
		{"no-original", nil, canceled, startErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := v5UpgradeDeps{originalRuntime: tc.original, originalContext: tc.ctx}
			cmd := &exec.Cmd{Err: startErr}
			if err := deps.startSupervisorCommand(cmd); !errors.Is(err, tc.want) || cmd.Process != nil {
				t.Fatalf("native start: got %v, process %v, want %v", err, cmd.Process, tc.want)
			}
		})
	}
}
