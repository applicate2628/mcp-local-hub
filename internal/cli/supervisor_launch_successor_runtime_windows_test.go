//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
)

// Unlike the command-order fixtures, this uses the actual production Product,
// native stage/prior FileObjects and supervisor creator/control/readiness. Only
// Task Scheduler operations are in-process. The recovery store is a real
// private native directory. No GUI, task registration or daemon is started.
func TestCanonicalSuccessorNativeControlRetainsOriginalFiles(t *testing.T) {
	deadline, _ := t.Deadline()
	admission, cancelAdmission := canonicalNativeWorkContext(t.Context(), deadline, 60*time.Second)
	defer cancelAdmission()
	built := loadWindowsCanonicalNativeEntryFixture(t, admission, "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED")
	for _, priorKind := range []string{"absent", "identical", "different-identity"} {
		t.Run(priorKind, func(t *testing.T) {
			ctx, cancel := canonicalNativeWorkContext(t.Context(), deadline, 60*time.Second)
			defer cancel()
			if err := ctx.Err(); err != nil {
				t.Fatalf("canonical successor work admission: %v", err)
			}
			txn, deps, source := newNativeCanonicalSuccessorFixture(t, ctx, built, priorKind)
			if built.current != nil && priorKind == "identical" {
				same, err := reconcileWindowsCurrentEntryNoop(ctx, txn.Opts.StateDir, txn.Opts.Mode, txn.Opts.EntryBundle, txn.Opts.Tasks)
				if same || err == nil || !strings.Contains(err.Error(), "requires a matching V3 receipt") {
					t.Fatal("identical files without a committed receipt authorized an upgrade", same, err)
				}
				view, err := source.SuccessorRuntimeProduct(ctx)
				if view != nil || err == nil || !strings.Contains(err.Error(), "requires transferred custody") {
					t.Fatal("zero-change input issued a successor without transfer", err)
				}
				if err := txn.Opts.EntryBundle.prior.VerifyUnchanged(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}
			assertHeld := func() {
				t.Helper()
				file, err := os.Open(txn.Opts.ProductPath)
				if file != nil {
					if closeErr := file.Close(); closeErr != nil {
						t.Error(closeErr)
					}
				}
				if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("canonical Product lost its native original guard: %v", err)
				}
				if txn.Opts.EntryBundle != nil {
					published, err := txn.Opts.EntryBundle.original.PublishedSnapshot(ctx)
					if err != nil || !reflect.DeepEqual(published, txn.prepared.journal.EntryBundle.Expected) {
						t.Fatal("published bundle differs from the exact retained original", err)
					}
				} else if err := txn.verifyLiveCanonicalEntrySet(); err != nil {
					t.Fatal(err)
				}
			}
			assertHeld()
			launch, err := deps.startCanonicalEntrySuccessorFromOriginal(ctx, txn.Opts.ProductPath, source)
			// Cleanup retains precisely the returned creator and runs before the
			// file owners close, including when the original control probe fails.
			retainCanonicalGUIReplayCleanup(t, launch)
			if err != nil || launch == nil {
				t.Fatalf("start actual promoted Product: %v", err)
			}
			expected := supervisorExpectation(txn.Opts.StateDir, txn.Opts.ProductPath, built.Input.ProductSHA256)
			bindCtx, bindCancel := context.WithTimeout(ctx, 10*time.Second)
			binding, err := launch.BindControl(bindCtx, expected)
			bindCancel()
			if err != nil || binding.proof == nil {
				t.Fatalf("native successor control while original files remain held: %v", err)
			}
			if err := deps.WaitSupervisorReady(ctx, 15*time.Second, txn.Opts.ProductPath, UpgradeCandidateV1{SHA256: built.Input.ProductSHA256}); err != nil {
				t.Fatalf("native successor readiness while original files remain held: %v", err)
			}
			wrong := strings.Repeat("0", 64)
			if wrong == built.Input.ProductSHA256 {
				wrong = strings.Repeat("1", 64)
			}
			if ready, err := deps.probeUpgradeReadyOnce(ctx, txn.Opts.ProductPath, UpgradeCandidateV1{SHA256: wrong}, false); ready || err == nil || !strings.Contains(err.Error(), "path/SHA-256 mismatch") {
				t.Fatalf("held successor accepted a different requested Product: ready=%v err=%v", ready, err)
			}
			assertHeld()
			creator, ok := launch.(*ownedSupervisorLaunch)
			if !ok {
				t.Fatalf("native successor did not retain its creator: %T", launch)
			}
			// Exit consumes the already-accepted creator/peer binding even when
			// a fresh owner observation is unavailable. The real peer IPC stays in use.
			creator.deps.readOwner = func(string) (api.SupervisorLockOwner, error) {
				return api.SupervisorLockOwner{}, errors.New("owner observation unavailable after control binding")
			}
			if err := abortCanonicalNativeFixtureSupervisor(t, launch); err != nil {
				t.Fatalf("settle exact test-created successor: %v", err)
			}
			if err := txn.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := deps.validateUpgradeSupervisorIdentity(ctx, txn.Opts.ProductPath, UpgradeCandidateV1{SHA256: built.Input.ProductSHA256}, binding.proof.owner); err == nil || !strings.Contains(err.Error(), "closed") {
				t.Fatalf("closed successor originals retained runtime authority: %v", err)
			}
		})
	}
}

func newNativeCanonicalSuccessorFixture(t *testing.T, ctx context.Context, built *windowsCanonicalEntryFixture, priorKind string) (*WindowsProductTxn, *v5UpgradeDeps, windowsCanonicalSuccessorRuntimeSource) {
	t.Helper()
	root := apitest.HardenedTempDir(t)
	neutralizeClientConfigPathEnv(t, apitest.HardenedDir(t, filepath.Join(root, "home")))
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
		t.Fatal("native successor fixture requires an isolated supervisor pipe")
	}
	entry := filepath.Join(apitest.HardenedDir(t, filepath.Join(root, "product")), binaryadmission.WindowsCanonicalEntryRelativePathV1)
	txn, source := newStagedQualifiedUpgradeTxn(t, ctx, built, stateDir, entry, priorKind)
	if built.current != nil && priorKind == "identical" {
		return txn, nil, source
	}
	if err := txn.Prepare(); err != nil {
		t.Fatalf("prepare original successor transaction: %v", err)
	}
	if txn.Opts.EntryBundle != nil {
		if err := txn.promoteCurrentEntryBundle(ctx); err != nil {
			t.Fatal(err)
		}
	} else {
		if priorKind == "absent" {
			if _, err := txn.promoteProductOriginal(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if err := txn.promoteCanonicalEntryCompanions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	daemon := api.BuildBuiltinRouteDaemon(txn.Opts.ProductPath, port)
	if err := api.WriteStateFileAtomic(api.SettingsPath(), map[string]string{
		api.GUIRunDesiredKey: api.GUIRunRunning, api.MCPFrontPortSettingKey: strconv.Itoa(port),
		api.MCPFrontRoutingTargetSettingKey: string(api.MCPFrontRoutingTargetGUI),
	}); err != nil {
		t.Fatal(err)
	}
	if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{
		Version: 1, IntentGeneration: 1, OwnerMode: api.OwnerModeGUI, Daemons: []api.SupervisorDaemon{daemon},
		Stops: map[string]api.DaemonIntent{daemon.TaskName: {Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: time.Now().UTC()}},
	}); err != nil {
		t.Fatal(err)
	}
	return txn, buildV5UpgradeDeps(txn.Opts.ProductPath, stateDir), source
}

func newStagedQualifiedUpgradeTxn(t *testing.T, ctx context.Context, built *windowsCanonicalEntryFixture, stateDir, entry, priorKind string) (*WindowsProductTxn, windowsCanonicalSuccessorRuntimeSource) {
	t.Helper()
	var order []string
	store, err := newWindowsProductPairTaskStore(stateDir)
	if err != nil {
		if store != nil {
			err = errors.Join(err, store.Close())
		}
		t.Fatal(err)
	}
	tasks := &qualifiedUpgradeFixtureTasks{productPairTaskFake: &productPairTaskFake{order: &order}, store: store}
	txn := &WindowsProductTxn{constructorStore: store, Opts: WindowsProductTxnOpts{
		JournalAllowance: productJournalFixtureAllowance(),
		Context:          ctx, StateDir: stateDir, Mode: WindowsProductPairModeUpgrade,
		Tasks: tasks, FrozenPorts: []windowsProductIntentPortV1{},
		PreSettlement: &windowsProductQuiescenceObservationV1{GUIOwner: windowsProductGUIOwnerConfirmedAbsent,
			Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorKnownAbsent}, Ports: []windowsProductPortSettlementV1{}, SupervisorLockReleased: true},
		Deps: WindowsProductTxnDeps{PublishCommitted: windowsProductEventPublisher(stateDir)},
	}}
	t.Cleanup(func() {
		if err := txn.Close(); err != nil {
			t.Error(err)
		}
	})
	txn.Opts.LegacyWindowlessPath = filepath.Join(filepath.Dir(entry), "mcphub-windowless.exe")
	source := stageQualifiedUpgradeFixture(t, ctx, built, entry, priorKind, &txn.Opts)
	return txn, source
}

// The ordinary transaction decides when the real store may be discarded.
// A journal that still names it needs the same directory after process exit.
type qualifiedUpgradeFixtureTasks struct {
	*productPairTaskFake
	store *api.RetainedTaskXMLMaterialStore
}

func (f *qualifiedUpgradeFixtureTasks) RecoveryDescriptor() (WindowsProductPairTaskRecovery, error) {
	return WindowsProductPairTaskRecovery{StoreRoot: f.store.RootPath(), Backups: []WindowsProductPairTaskBackup{}}, nil
}

func (f *qualifiedUpgradeFixtureTasks) DiscardRecoveryStore() error { return f.store.Close() }

// Seed only admitted objects into a private target. Keep the production staging
// and prior owners in the transaction even when staging returns an error.
func stageQualifiedUpgradeFixture(t *testing.T, ctx context.Context, built *windowsCanonicalEntryFixture, entry, priorKind string, opts *WindowsProductTxnOpts) windowsCanonicalSuccessorRuntimeSource {
	t.Helper()
	if built.current != nil {
		targets, err := binaryadmission.CanonicalEntryTargetsV2(entry)
		if err != nil {
			t.Fatal(err)
		}
		if priorKind != "absent" {
			v2TxnSeedPrior(t, ctx, built.currentTargets, targets, built.currentSnapshot)
			if priorKind == "different-identity" {
				body := distinctNativeFixtureIdentity(t, mustReadFile(t, targets.IdentityPath))
				if err := os.WriteFile(targets.IdentityPath, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		opts.EntryBundle, err = stageCurrentEntryBundleForUpgrade(ctx, built.current, entry)
		if err != nil {
			t.Fatal(err)
		}
		opts.CanonicalEntryPath, opts.ProductPath, opts.IdentityPath = targets.CanonicalEntryPath, targets.ProductPath, targets.IdentityPath
		opts.StagedProduct, err = currentStageProductPath(opts.EntryBundle.original)
		if err != nil {
			t.Fatal(err)
		}
		return opts.EntryBundle.original
	}
	targets, err := binaryadmission.CanonicalEntryTargetsV1(entry)
	if err != nil {
		t.Fatal(err)
	}
	if priorKind != "absent" {
		apitest.HardenedDir(t, filepath.Dir(targets.ProductPath))
		for _, pair := range [][2]string{{built.Targets.CanonicalEntryPath, targets.CanonicalEntryPath}, {built.Targets.ProductPath, targets.ProductPath}, {built.Targets.IdentityPath, targets.IdentityPath}} {
			if err := ctx.Err(); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(pair[0])
			if err != nil {
				t.Fatal(err)
			}
			if pair[1] == targets.IdentityPath && priorKind == "different-identity" {
				body = distinctNativeFixtureIdentity(t, body)
			}
			if err := os.WriteFile(pair[1], body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	stage, err := built.Original.Stage(ctx, targets.CanonicalEntryPath)
	if stage != nil {
		opts.EntrySet = &stagedWindowsCanonicalEntrySetV1{original: stage}
	}
	if err != nil || stage == nil {
		t.Fatalf("stage native successor fixture: %v", err)
	}
	paths, err := stage.Targets()
	if err != nil {
		t.Fatal(err)
	}
	opts.CanonicalEntryPath, opts.ProductPath, opts.IdentityPath = targets.CanonicalEntryPath, targets.ProductPath, targets.IdentityPath
	opts.StagedProduct = paths.ProductPath
	return stage
}

func distinctNativeFixtureIdentity(t *testing.T, body []byte) []byte {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	different, err := json.MarshalIndent(value, "", "  ")
	if err != nil || string(different) == string(body) {
		t.Fatal("fixture requires a distinct valid identity encoding", err)
	}
	return different
}
