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
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

func TestCanonicalRuntimeRecoveryNonUpgradeSettlesWithoutPriorRuntime(t *testing.T) {
	for _, mode := range []WindowsProductPairMode{WindowsProductPairModeSetup, WindowsProductPairModeCanonicalize} {
		t.Run(string(mode), func(t *testing.T) {
			req, journal, _ := canonicalPendingValidationFixture(t, WindowsProductRecoveryPrepared)
			journal.Mode = mode
			path := filepath.Join(req.StateDir, WindowsProductRecoveryFileLeafV3)
			writeCanonicalPendingValidationJournal(t, req.StateDir, journal)
			runtimeRequest, err := windowsCanonicalEntryRecoveryRequestForDomain(req.Context, req.StateDir, req.CanonicalEntryPath, req.LegacyWindowlessPath, false, productJournalFixtureAllowance(), &windowsProductJournalReadEvidence{})
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			req.RecoverPriorSettlementOriginal = func(ctx context.Context, j windowsProductRecoveryJournalV3, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) error {
				calls++
				if j.EntrySet.PriorRuntime != nil || original != nil {
					t.Fatal("non-upgrade fixture unexpectedly acquired a prior runtime")
				}
				return runtimeRequest.RecoverPriorSettlementOriginal(ctx, j, original)
			}
			req.Deps.DiscardTaskStore = func(WindowsProductPairTaskRecovery) error { return nil }
			tasks := &recoveryTaskTxnFake{}
			settled, err := rollbackCanonicalEntryRecovery(req, boundWindowsProductRecoveryDefaults(req), path, journal, tasks)
			if err != nil || settled == nil || settled.Outcome != WindowsProductPairRecoverySettledRollback || calls != 1 || tasks.restoreCalls != 1 {
				t.Fatalf("non-upgrade rollback did not settle: result=%+v calls=%d tasks=%+v error=%v", settled, calls, tasks, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("settled non-upgrade journal remains: %v", err)
			}
		})
	}
}

// The runtime image and recovery owner are real native fixtures. Only process
// creation/readiness is substituted, so no installed service can be launched.
func canonicalPriorRuntimeRecoveryFixture(t *testing.T, live bool) (windowsProductRecoveryJournalV3, *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) {
	t.Helper()
	return canonicalPriorRuntimeWithRoute(t, live, 0)
}

func canonicalPriorRuntimeWithRoute(t *testing.T, live bool, port int) (windowsProductRecoveryJournalV3, *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) {
	t.Helper()
	req, journal, _ := canonicalPendingValidationFixture(t, WindowsProductRecoveryPrepared)
	path := journal.EntrySet.CanonicalEntry.Target
	writeUpgradeGUIAdmittedProduct(t, path, "ORIGINAL-RECOVERY-RUNTIME")
	body := mustReadFile(t, path)
	journal.EntrySet.CanonicalEntry.PriorPresent = true
	journal.EntrySet.CanonicalEntry.PriorSHA256 = recoveryTestSHA(body)
	journal.EntrySet.PriorRuntime = &windowsCanonicalEntryRuntimePreimageV1{Path: path, Present: true, SHA256: recoveryTestSHA(body)}
	journal.Mode = WindowsProductPairModeUpgrade
	journal.FrozenPorts = []api.SupervisorFrozenPort{}
	journal.PreSettlement = &windowsProductPreSettlementV3{
		Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorKnownAbsent},
		GUIOwner:   windowsProductGUIOwnerConfirmedAbsent, SupervisorLockReleased: true,
		Ports: []windowsProductPortSettlementV1{},
	}
	if live {
		journal.PreSettlement.SupervisorLockReleased = false
		journal.PreSettlement.Supervisor = windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled,
			Generation: &windowsProductSupervisorGenerationV1{PID: 4123, StartedAt: "2026-09-29T00:00:00Z"}}
		if port != 0 {
			d := api.BuildBuiltinRouteDaemon(path, port)
			journal.FrozenPorts = []api.SupervisorFrozenPort{{TaskName: d.TaskName, Port: port, ArgvSHA256: windowsProductArgvSHA256(append([]string{d.Command}, d.Args...))}}
			journal.PreSettlement.Ports = []windowsProductPortSettlementV1{{TaskName: d.TaskName, Port: port, PreState: windowsProductPortCanonicalOwned, PrePID: 4124}}
		}
		ports := append([]windowsProductPortSettlementV1{}, journal.PreSettlement.Ports...)
		for i := range ports {
			ports[i].PostUnbound = true
		}
		quiescence, digest, err := projectWindowsProductRecoveryQuiescence(windowsProductQuiescenceReceiptV1{
			ReceiptID: "original-runtime-stopped", Scope: windowsProductQuiescenceScopeV1,
			ObservationSHA256: strings.Repeat("a", 64),
			CanonicalCLIPath:  path, CanonicalWindowlessPath: journal.LegacyWindowless.Target,
			PriorCLI:   windowsProductPreimageV1{Present: true, SHA256: journal.EntrySet.PriorRuntime.SHA256},
			Supervisor: journal.PreSettlement.Supervisor, Ports: ports,
			GUIOwner: windowsProductGUIOwnerConfirmedAbsent, SupervisorLockReleased: true,
			SettledAtUTC: time.Date(2026, 9, 29, 0, 0, 1, 0, time.UTC),
		})
		if err != nil {
			t.Fatal(err)
		}
		journal.Quiescence, journal.QuiescenceReceiptSHA256, journal.PriorFleetReaped = &quiescence, digest, true
	}
	writeCanonicalPendingValidationJournal(t, req.StateDir, journal)
	source, err := prepareCanonicalRecoverySource(req, withWindowsProductRecoveryDefaults(req.Deps), filepath.Join(req.StateDir, WindowsProductRecoveryFileLeafV3), journal, canonicalRecoveryRollback)
	if err != nil {
		t.Fatal(err)
	}
	var owner *binaryadmission.WindowsCanonicalEntryRecoverySetV1
	t.Cleanup(func() {
		if owner != nil {
			if err := owner.Close(); err != nil {
				t.Error(err)
			}
		}
		if source.directory != nil {
			if err := source.directory.Close(); err != nil {
				t.Error(err)
			}
		}
		source.active = false
	})
	if err := source.acquireDirectory(req.Context); err != nil {
		t.Fatal(err)
	}
	owner, err = binaryadmission.AcquireWindowsCanonicalEntryForRecoveryV1(req.Context, source, binaryadmission.WindowsCanonicalRecoveryPriorV1)
	if err != nil {
		t.Fatal(err)
	}
	original, err := owner.RuntimeProduct(req.Context)
	if err != nil || original == nil {
		t.Fatalf("original prior runtime unavailable: %v", err)
	}
	return journal, original
}

func TestCanonicalRuntimeRecoveryRestartsStoppedPriorAndReceivesReadiness(t *testing.T) {
	for _, test := range []struct {
		name      string
		failReady bool
	}{{"ready", false}, {"readiness-failure", true}} {
		t.Run(test.name, func(t *testing.T) {
			journal, original := canonicalPriorRuntimeRecoveryFixture(t, true)
			stateDir := apitest.HardenedTempDir(t)
			var order []string
			launch := &fixtureSupervisorLaunch{order: &order}
			readinessFailure := errors.New("prior readiness unconfirmed")
			err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(context.Background(), stateDir, journal, original,
				func(path string) (SupervisorLaunch, error) {
					if path != journal.EntrySet.PriorRuntime.Path {
						t.Fatal("restart selected a different runtime")
					}
					order = append(order, "start")
					return launch, nil
				},
				func(_ context.Context, path, digest string) error {
					if path != journal.EntrySet.PriorRuntime.Path || digest != journal.EntrySet.PriorRuntime.SHA256 {
						t.Fatal("readiness was not bound to the prior runtime")
					}
					order = append(order, "ready")
					if test.failReady {
						return readinessFailure
					}
					return nil
				})
			want := []string{"start", "bind-launch", "ready", "handoff-launch"}
			if test.failReady {
				want[len(want)-1] = "abort-launch"
				if !errors.Is(err, readinessFailure) || launch.handoffs != 0 {
					t.Fatalf("readiness failure was accepted: error=%v launch=%+v", err, launch)
				}
			} else if err != nil || launch.aborts != 0 {
				t.Fatalf("stopped prior did not recover: error=%v launch=%+v", err, launch)
			}
			if !reflect.DeepEqual(order, want) {
				t.Fatalf("runtime restoration order=%v want=%v", order, want)
			}
		})
	}
}

func TestCanonicalRuntimeRecoveryReadySupervisorAloneCannotRestoreServingRoute(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	journal, original := canonicalPriorRuntimeWithRoute(t, true, port)
	stateDir := apitest.HardenedTempDir(t)
	ready, checks := 0, 0
	launch := &fixtureSupervisorLaunch{verifyIndependent: func(context.Context) error { return nil }}
	launch.verifyListeners = func(ctx context.Context, ports []windowsProductIntentPortV1) error {
		checks++
		if ready != 1 || launch.handoffs != 0 || len(ports) != 1 || ports[0].Port != port || ports[0].TaskName != api.BuiltinRouteTaskName {
			t.Fatal("wrong listener obligation or order")
		}
		lock, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Release()
		limit, stop := context.WithTimeout(ctx, 2*supervisorReadyPollInterval)
		defer stop()
		image, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		return waitPriorFleet(limit, stateDir, image, lock.Owner(), ports)
	}
	ctx := t.Context()
	err = recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(ctx, stateDir, journal, original,
		func(string) (SupervisorLaunch, error) { return launch, nil },
		func(context.Context, string, string) error { ready++; return nil })
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrWindowsProductRecoveryPending) || launch.handoffs != 0 || launch.aborts != 1 || ready != 1 || checks != 1 {
		t.Fatalf("no restored listener: ready=%d checks=%d handoffs=%d aborts=%d err=%v", ready, checks, launch.handoffs, launch.aborts, err)
	}
}

func TestCanonicalRuntimeRecoveryListenerMustSurviveObservation(t *testing.T) {
	before := []upgradeGUIPortOwner{{TaskName: "pending", Port: 20101}, {TaskName: api.BuiltinRouteTaskName, Port: 20100, PID: 417}}
	for _, tc := range []struct {
		name     string
		snapshot map[int]int
		want     error
	}{
		{"unchanged", map[int]int{20100: 417}, nil},
		{"listener closed", map[int]int{}, errPriorListenerTransition},
		{"listener opened", map[int]int{20101: 418, 20100: 417}, errPriorListenerTransition},
		{"changed owner after late bind", map[int]int{20101: 418, 20100: 419}, ErrWindowsProductRecoveryIdentity},
		{"ambiguous owner", map[int]int{20100: 0}, ErrWindowsProductRecoveryIdentity},
		{"no snapshot", nil, ErrWindowsProductRecoveryIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := matchPriorListeners(before, tc.snapshot); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
		})
	}
}

func TestCanonicalRuntimeRecoveryLaunchFailureKeepsPriorPending(t *testing.T) {
	j, original := canonicalPriorRuntimeRecoveryFixture(t, true)
	failure := errors.New("prior launch failed")
	launch := &fixtureSupervisorLaunch{}
	err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(t.Context(), apitest.HardenedTempDir(t), j, original,
		func(string) (SupervisorLaunch, error) { return launch, failure },
		func(context.Context, string, string) error { t.Fatal("readiness after failed launch"); return nil })
	if !errors.Is(err, ErrWindowsProductRecoveryPending) || !errors.Is(err, failure) || launch.aborts != 1 || launch.handoffs != 0 {
		t.Fatal("lost pending restart", err)
	}
}

func TestCanonicalRuntimeRecoveryMissingCreatorProofKeepsPriorPending(t *testing.T) {
	j, _ := canonicalPriorRuntimeRecoveryFixture(t, true)
	j.FrozenPorts = []api.SupervisorFrozenPort{{TaskName: api.BuiltinRouteTaskName, Port: 20100, ArgvSHA256: strings.Repeat("e", 64)}}
	j.PreSettlement.Ports = []windowsProductPortSettlementV1{{TaskName: api.BuiltinRouteTaskName, Port: 20100, PreState: windowsProductPortCanonicalOwned, PrePID: 4124}}
	launch := &fixtureSupervisorLaunch{}
	err := receiveStartedPriorSupervisor(t.Context(), launch, supervisorExpectation(t.TempDir(), "runtime", j.EntrySet.PriorRuntime.SHA256), &j, func() error { return nil })
	if !errors.Is(err, ErrWindowsProductRecoveryPending) || !errors.Is(err, errSupervisorControlBinding) || launch.aborts != 1 || launch.handoffs != 0 {
		t.Fatal("missing creator proof did not retain recovery", err)
	}
}

func TestCanonicalRuntimeRecoveryOnlyRequiresPreviouslyServingRows(t *testing.T) {
	j, _ := canonicalPriorRuntimeRecoveryFixture(t, true)
	frozen := []windowsProductIntentPortV1{
		{TaskName: "unbound", Port: 20111, ArgvSHA256: strings.Repeat("a", 64)},
		{TaskName: api.BuiltinRouteTaskName, Port: 20112, ArgvSHA256: strings.Repeat("b", 64)},
		{TaskName: "previous", Port: 20113, ArgvSHA256: strings.Repeat("c", 64)},
	}
	j.FrozenPorts = projectWindowsProductFrozenPorts(frozen)
	j.PreSettlement.Ports = []windowsProductPortSettlementV1{
		{TaskName: frozen[2].TaskName, Port: frozen[2].Port, PreState: windowsProductPortRetainedOwned, PrePID: 4102},
		{TaskName: frozen[0].TaskName, Port: frozen[0].Port, PreState: windowsProductPortUnbound},
		{TaskName: frozen[1].TaskName, Port: frozen[1].Port, PreState: windowsProductPortCanonicalOwned, PrePID: 4101},
	}
	launch := &fixtureSupervisorLaunch{verifyIndependent: func(context.Context) error { return nil }}
	checked := false
	launch.verifyListeners = func(ctx context.Context, rows []windowsProductIntentPortV1) error {
		checked = true
		if !reflect.DeepEqual(projectWindowsProductFrozenPorts(rows), projectWindowsProductFrozenPorts(frozen[1:])) {
			t.Fatal("incorrect prior serving set")
		}
		return ctx.Err()
	}
	err := receiveStartedPriorSupervisor(t.Context(), launch, supervisorExpectation(t.TempDir(), "runtime", j.EntrySet.PriorRuntime.SHA256), &j, func() error { return nil })
	if err != nil || !checked || launch.aborts != 0 || launch.handoffs != 1 {
		t.Fatal("prior serving set did not settle", err)
	}
}

func TestCanonicalRuntimeRecoveryAbsenceOnlySettlesOriginallyAbsent(t *testing.T) {
	journal, _ := canonicalPriorRuntimeRecoveryFixture(t, false)
	stateDir := apitest.HardenedTempDir(t)
	if err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(context.Background(), stateDir, journal, nil, nil, nil); err != nil {
		t.Fatalf("unchanged prior absence did not settle: %v", err)
	}
	for _, guiOwner := range []string{windowsProductGUIOwnerConfirmedAbsent, windowsProductGUIOwnerConfirmedPresent} {
		journal, _ := canonicalPriorRuntimeRecoveryFixture(t, true)
		journal.PreSettlement.GUIOwner = guiOwner
		if err := recoverWindowsCanonicalEntryPriorRuntime(context.Background(), stateDir, journal, nil); !errors.Is(err, ErrWindowsProductRecoveryPending) {
			t.Fatalf("previously live runtime accepted without original owner: gui=%s error=%v", guiOwner, err)
		}
	}
}

func TestCanonicalRuntimeRecoveryCancellationPreventsStart(t *testing.T) {
	journal, original := canonicalPriorRuntimeRecoveryFixture(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(ctx, apitest.HardenedTempDir(t), journal, original,
		func(string) (SupervisorLaunch, error) {
			t.Fatal("cancelled recovery started a supervisor")
			return nil, nil
		},
		func(context.Context, string, string) error {
			t.Fatal("cancelled recovery waited for readiness")
			return nil
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestCanonicalRuntimeRecoveryStillRequiresUpgradeProjection(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{
		Mode: WindowsProductPairModeUpgrade, EntrySet: &windowsCanonicalEntrySetJournalV1{},
		PreSettlement: &windowsProductPreSettlementV3{},
	}
	err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(context.Background(), t.TempDir(), journal, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "complete-set recovery has no bound original prior runtime") {
		t.Fatalf("Upgrade without its runtime projection was accepted: %v", err)
	}
}

// A valid typed projection reaches the original-lender gate before GUI,
// supervisor, port, or launch probes. The surrounding recovery owns admission
// of the complete durable journal and the native original.
func TestCanonicalRuntimeRecoveryV2ReachesPriorLenderGate(t *testing.T) {
	root := t.TempDir()
	launcher := filepath.Join(root, "mcphub.exe")
	product := filepath.Join(root, "mcphub-product", "mcphub.exe")
	prior := &windowsCanonicalEntryRuntimePreimageV1{
		Path: product, Present: true, SHA256: strings.Repeat("a", 64),
	}
	const transactionID = "0123456789abcdef0123456789abcdef"
	v1 := &windowsCanonicalEntrySetJournalV1{
		Schema: binaryadmission.WindowsCanonicalEntrySetSchemaV1, TransactionID: transactionID,
		CanonicalEntry: windowsProductRecoveryArtifactV3{Target: launcher}, PriorRuntime: prior,
	}
	v2 := &windowsCanonicalEntrySetJournalV2{
		Schema: binaryadmission.WindowsCanonicalEntrySetSchemaV2, TransactionID: transactionID,
		CanonicalEntry: windowsProductRecoveryArtifactV3{Target: launcher}, PriorRuntime: prior,
	}
	for _, tc := range []struct {
		name    string
		entry   *windowsCanonicalEntrySetJournalV1
		bundle  *windowsCanonicalEntrySetJournalV2
		wantErr error
	}{
		{"legacy_v1", v1, nil, ErrWindowsProductRecoveryPending},
		{"current_v2", nil, v2, ErrWindowsProductRecoveryPending},
		{"missing_arm", nil, nil, ErrWindowsProductRecoveryIdentity},
		{"mixed_arms", v1, v2, ErrWindowsProductRecoveryIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := windowsProductRecoveryJournalV3{
				Schema: WindowsProductRecoverySchemaV3, TransactionID: transactionID,
				Mode: WindowsProductPairModeUpgrade, Phase: WindowsProductRecoverySuccessorStarting,
				Product: windowsProductRecoveryArtifactV3{Target: product}, EntrySet: tc.entry, EntryBundle: tc.bundle,
				PreSettlement: &windowsProductPreSettlementV3{
					GUIOwner: windowsProductGUIOwnerConfirmedAbsent,
					Supervisor: windowsProductSupervisorSettlementV1{
						State:      windowsProductSupervisorGracefullySettled,
						Generation: &windowsProductSupervisorGenerationV1{PID: 31, StartedAt: "2026-11-20T00:00:00Z"},
					},
				},
			}
			err := recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(t.Context(), root, journal, nil,
				func(string) (SupervisorLaunch, error) {
					t.Fatal("recovery without an original attempted a launch")
					return nil, nil
				},
				func(context.Context, string, string) error {
					t.Fatal("recovery without an original attempted readiness")
					return nil
				})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("prior settlement boundary: got %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == ErrWindowsProductRecoveryPending &&
				!strings.Contains(err.Error(), "original recovery runtime view unavailable for a previously live runtime") {
				t.Fatalf("typed projection did not reach the original-lender gate: %v", err)
			}
		})
	}
}

// This is a real native pipe/held-generation check for the read-only replay
// operation. It does not launch a Product or issue any service mutation.
func TestCanonicalRuntimeRecoveryReplayReadinessBindsNativePeer(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("native recovery test requires a deadline")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if os.Getenv(supervisorPeerSenderChildEnv) != "" {
		t.Fatal("unexpected sender helper sentinel")
	}
	for _, foreign := range []bool{false, true} {
		name := "original-native-peer"
		if foreign {
			name = "foreign-native-peer-with-copied-hello"
		}
		t.Run(name, func(t *testing.T) {
			peer, err := api.ObserveSupervisorProcessIdentityV1(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			if foreign {
				_, peer = startSupervisorPeerSenderFixture(t, ctx, deadline)
				if peer.PID == os.Getpid() {
					t.Fatal("foreign-server fixture must have a distinct original process")
				}
			}
			owner := api.SupervisorLockOwner{PID: peer.PID, StartedAt: peer.CreationTime}
			held, err := process.HoldPIDForJobObservation(owner.PID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := held.Close(); err != nil {
					t.Error(err)
				}
			})
			requests := 0
			_, receive := supervisorPeerSenderPipe(t, ctx, func(conn net.Conn) error {
				helloErr := (&SupervisorIPCListener{pid: owner.PID, startedAt: owner.StartedAt}).WriteHello(conn)
				var request api.IPCRequest
				readErr := json.NewDecoder(conn).Decode(&request)
				if readErr != nil {
					if foreign && supervisorPeerSenderDisconnected(helloErr) && supervisorPeerSenderDisconnected(readErr) {
						return nil
					}
					return errors.Join(helloErr, readErr)
				}
				requests++
				if request.Cmd != "status" {
					return errors.New("read-only recovery sent a non-status request")
				}
				return errors.Join(helloErr, json.NewEncoder(conn).Encode(api.IPCResponse{
					ID: request.ID, OK: true, Final: true,
					Result: map[string]any{"state": "running", "daemons": []any{}, "reconcile_ready": true},
				}))
			})
			stateDir := os.Getenv("MCPHUB_STATE_DIR_OVERRIDE")
			if err := api.WriteStateFileAtomic(filepath.Join(stateDir, "supervisor.lock.owner.json"), owner); err != nil {
				t.Fatal(err)
			}
			err = waitCanonicalRecoveredSupervisorReady(ctx, stateDir, peer.ImagePath, owner, held)
			if foreign {
				if !errors.Is(err, api.ErrSupervisorControlPeerIdentity) {
					t.Fatalf("foreign readiness was not refused by native peer identity: %v", err)
				}
			} else if err != nil {
				t.Fatalf("original native readiness was refused: %v", err)
			}
			if receiveErr := receive(); receiveErr != nil {
				t.Fatal(receiveErr)
			}
			if foreign {
				if requests != 0 {
					t.Fatalf("foreign native peer received %d client requests", requests)
				}
			} else if requests != 1 {
				t.Fatalf("original native peer received %d client requests, want one", requests)
			}
			if err := held.VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: peer.ImagePath, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}); err != nil {
				t.Fatalf("read-only recovery disturbed the observed generation: %v", err)
			}
		})
	}
}
