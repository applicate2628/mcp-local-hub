package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/scheduler"
)

type installAttemptWiringReceiver func(context.Context, ReceivingReadinessRequestV1) (CommandSettlementV1, error)

func (receive installAttemptWiringReceiver) Await(ctx context.Context, req ReceivingReadinessRequestV1) (CommandSettlementV1, error) {
	return receive(ctx, req)
}

func setupInstallAttemptWiring(t *testing.T, name string) (InstallOpts, string) {
	t.Helper()
	preparePreflightBinaryChecks(t)
	_, manifestDir, _ := setupAdoptTestEnv(t, name, "[mcp_servers]\n")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("name: %s\nkind: global\ntransport: stdio-bridge\ncommand: %q\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n", name, filepath.ToSlash(exe))
	hash, err := NewAPI().ManifestCreateWithHash(name, manifest)
	if err != nil {
		t.Fatal(err)
	}

	oldPort, oldAdmission := preflightPortInUse, frozenStdioBridgeAdmissionFn
	oldScheduler, oldReconcile := schedulerFactoryFn, supervisorReconcileApplyFn
	t.Cleanup(func() {
		preflightPortInUse, frozenStdioBridgeAdmissionFn = oldPort, oldAdmission
		schedulerFactoryFn, supervisorReconcileApplyFn = oldScheduler, oldReconcile
	})
	preflightPortInUse = func(int) bool { return false }
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return nil, errors.New("system scheduler disabled by fixture") }
	supervisorReconcileApplyFn = func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }
	return InstallOpts{Server: name, ExpectedManifestHash: hash, SkipClientConfigWrites: true, Writer: io.Discard}, manifestDir
}

func TestInstallAttemptWiringSameRevision(t *testing.T) {
	ctx := context.Background()
	opts, manifestDir := setupInstallAttemptWiring(t, "wiring-attempt-fixture")
	stop := errors.New("synthetic stop at provisional daemon boundary")
	effects := 0
	frozenStdioBridgeAdmissionFn = func(_ context.Context, requests []FrozenStdioBridgeAdmissionRequest) error {
		if len(requests) != 1 || requests[0].ManifestHash != opts.ExpectedManifestHash {
			t.Fatalf("unexpected install selection: %+v", requests)
		}
		effects++
		return stop
	}
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("01", installAttemptIDBytes)}
	_, first, receipt, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	if !errors.Is(err, stop) || first.Status != InstallAttemptUnknown || first.Reviewable || receipt != nil {
		t.Fatalf("generic failure was not retained as unknown: state=%+v receipt present=%t err=%v", first, receipt != nil, err)
	}
	_, duplicate, receipt, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	if !errors.Is(err, ErrInstallAttemptProtected) || duplicate != first || receipt != nil {
		t.Fatalf("duplicate has state=%+v receipt present=%t err=%v", duplicate, receipt != nil, err)
	}
	for _, entry := range installLeaseTestEntries() {
		t.Run(entry.name, func(t *testing.T) {
			legacy := opts
			legacy.ExpectedManifestHash = ""
			if err := entry.run(NewAPI(), legacy, manifestDir); !errors.Is(err, ErrInstallAttemptProtected) {
				t.Fatalf("legacy path crossed the protected slot: %v", err)
			}
		})
	}
	if err := NewAPI().InstallAndClose(opts); !errors.Is(err, ErrInstallAttemptProtected) {
		t.Fatalf("headless install crossed the protected slot: %v", err)
	}
	rows := NewCommandCoordinator(NewAPI()).InstallBatch(ctx, []string{opts.Server}, InstallAllOpts{Writer: io.Discard})
	if len(rows) != 1 || !errors.Is(rows[0].Err, ErrInstallAttemptProtected) {
		t.Fatalf("bulk coordinator crossed the protected slot: %+v", rows)
	}
	if effects != 1 {
		t.Fatalf("same selected revision crossed the provisional effect boundary %d times, want 1", effects)
	}
}

func TestInstallAttemptWiringSettlementAndAcknowledgment(t *testing.T) {
	ctx := context.Background()
	opts, _ := setupInstallAttemptWiring(t, "wiring-settled-fixture")
	hash := opts.ExpectedManifestHash
	opts.ExpectedManifestHash = ""
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("02", installAttemptIDBytes)}
	effects, receives := 0, 0
	frozenStdioBridgeAdmissionFn = func(_ context.Context, requests []FrozenStdioBridgeAdmissionRequest) error {
		if len(requests) != 1 || requests[0].ManifestHash != hash {
			t.Fatalf("by-name install lost frozen revision: %+v", requests)
		}
		effects++
		return nil
	}
	a := NewAPI()
	c := NewCommandCoordinator(a)
	c.Receiver = installAttemptWiringReceiver(func(ctx context.Context, req ReceivingReadinessRequestV1) (CommandSettlementV1, error) {
		receives++
		if len(req.ExpectedTasks) != 1 {
			t.Fatalf("readiness lost the frozen task: %+v", req)
		}
		// The per-manifest lease is available. An independent caller
		// nevertheless meets the reservation while readiness is running.
		if err := NewAPI().Install(opts); !errors.Is(err, ErrInstallAttemptProtected) {
			t.Fatalf("legacy Install during readiness was not refused by the attempt slot: %v", err)
		}
		active, err := ReadInstallAttempt(ctx, opts.Server)
		if err != nil || active.Status != InstallAttemptUnknown || active.ManifestHash != hash || active.Reviewable {
			t.Fatalf("reservation did not survive through readiness: state=%+v err=%v", active, err)
		}
		return commandSettlementV1(req.Operation, "settled", nil, ReadinessSnapshotV1{Settled: true}), nil
	})
	settlement, first, receipt, err := c.InstallWithAttempt(ctx, opts, &request)
	if err != nil || settlement.CommitState != "settled" || receipt == nil || receipt.Token == "" ||
		first.Status != InstallAttemptAwaitingAck || first.ManifestHash != hash || !first.Reviewable {
		t.Fatalf("verified install: settlement=%+v state=%+v receipt present=%t err=%v", settlement, first, receipt != nil, err)
	}
	_, replay, replayReceipt, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	if !errors.Is(err, ErrInstallAttemptProtected) || replay != first || replayReceipt != nil {
		t.Fatalf("response loss replay: state=%+v receipt present=%t err=%v", replay, replayReceipt != nil, err)
	}
	ack := InstallAttemptAcknowledgment{Generation: first.Generation, Key: first.Key, ManifestHash: first.ManifestHash, Status: first.Status, Result: first.Result, Token: receipt.Token}
	free, err := AcknowledgeInstallAttempt(ctx, opts.Server, ack)
	if err != nil || free.Status != InstallAttemptFree {
		t.Fatalf("acknowledge: state=%+v err=%v", free, err)
	}
	if _, _, _, err := c.InstallWithAttempt(ctx, opts, &request); !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("old generation was accepted after acknowledgment: %v", err)
	}
	if effects != 1 || receives != 1 {
		t.Fatalf("materialization/receives=%d/%d, want 1/1", effects, receives)
	}
	if err := NewAPI().Install(opts); err != nil || effects != 2 {
		t.Fatalf("deliberate ordinary install after acknowledgment: effects=%d err=%v", effects, err)
	}
}

func TestInstallAttemptWiringAdoptAndMarketplaceAdmission(t *testing.T) {
	ctx := context.Background()
	opts, manifestDir := setupInstallAttemptWiring(t, "wiring-pre-admission-fixture")
	stop := errors.New("synthetic stop before install completion")
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error { return stop }
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("03", installAttemptIDBytes)}
	if _, _, _, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(manifestDir, opts.Server, "manifest.yaml")
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	oldGC := gcOrphanedAdoptingProvenanceFn
	t.Cleanup(func() { gcOrphanedAdoptingProvenanceFn = oldGC })
	gcCalls, creates, installs := 0, 0, 0
	gcOrphanedAdoptingProvenanceFn = func(time.Duration) (int, error) { gcCalls++; return 0, nil }
	a := NewAPI()
	err := a.ExecuteAdoptWithOpts(&AdoptPlan{ManifestName: opts.Server}, io.Discard, ExecuteAdoptOpts{
		installFn: func(context.Context, *API, InstallOpts) error { installs++; return stop },
	})
	if !errors.Is(err, ErrInstallAttemptProtected) || gcCalls != 0 {
		t.Fatalf("Adopt admission: gcCalls=%d err=%v", gcCalls, err)
	}
	hooks := MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
			return &MarketplaceEntry{ID: opts.Server, Name: "Fixture", Transport: "stdio", Command: "echo"}, true, nil
		},
		ServerExists:   func(string) (bool, error) { return false, nil },
		PickGlobalPort: func(int) (int, error) { return 9202, nil },
		Install: func(context.Context, string, string, int) (CommandSettlementV1, error) {
			installs++
			return CommandSettlementV1{}, stop
		},
	}
	req := MarketplaceInstallRequest{ID: opts.Server, Mode: "hub"}
	if result, err := a.InstallMarketplace(ctx, req, hooks); !errors.Is(err, ErrInstallAttemptProtected) || result.ManifestHash != "" {
		t.Fatalf("Marketplace canonical create admission: result=%+v err=%v", result, err)
	}
	hooks.CreateManifest = func(string, string) (string, error) { creates++; return "", stop }
	if result, err := a.InstallMarketplace(ctx, req, hooks); !errors.Is(err, ErrInstallAttemptProtected) || result.ManifestHash != "" {
		t.Fatalf("Marketplace composed create admission: result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(manifestPath); creates != 0 || installs != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("protected entry was republished: creates=%d installs=%d stat=%v", creates, installs, err)
	}
}

func TestInstallAttemptWiringCanceledBeforeEffects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opts, _ := setupInstallAttemptWiring(t, "wiring-pre-effect-fixture")
	preflightPortInUse = func(int) bool { cancel(); return false }
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error {
		t.Fatal("canceled install crossed the provisional effect boundary")
		return nil
	}
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("04", installAttemptIDBytes)}
	_, state, receipt, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	if !errors.Is(err, context.Canceled) || state.Status != InstallAttemptFree ||
		state.Result != InstallAttemptResultPreEffect || state.Generation == request.Generation || receipt != nil {
		t.Fatalf("canceled reservation: state=%+v receipt present=%t err=%v", state, receipt != nil, err)
	}
	persisted, err := ReadInstallAttempt(context.Background(), opts.Server)
	if err != nil || persisted != state {
		t.Fatalf("canceled reservation readback: state=%+v err=%v", persisted, err)
	}
}

func TestInstallAttemptWiringCanceledDuringReadiness(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opts, _ := setupInstallAttemptWiring(t, "wiring-receiving-cancel-fixture")
	c := NewCommandCoordinator(NewAPI())
	c.Receiver = installAttemptWiringReceiver(func(ctx context.Context, req ReceivingReadinessRequestV1) (CommandSettlementV1, error) {
		cancel()
		return receivingReadinessContextSettlement(req, ReadinessSnapshotV1{}, ctx.Err())
	})
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("05", installAttemptIDBytes)}
	settlement, state, receipt, err := c.InstallWithAttempt(ctx, opts, &request)
	var readinessErr *ReadinessErrorV1
	if !errors.As(err, &readinessErr) || readinessErr.FailureID != "readiness_cancelled" ||
		settlement.CommitState != CommandCommitStateCommittedUnverified ||
		state.Status != InstallAttemptCommittedUnverified || !state.Reviewable || receipt != nil {
		t.Fatalf("readiness canceled: settlement=%+v state=%+v receipt present=%t err=%v", settlement, state, receipt != nil, err)
	}
	persisted, err := ReadInstallAttempt(context.Background(), opts.Server)
	if err != nil || persisted != state {
		t.Fatalf("canceled committed install readback: state=%+v err=%v", persisted, err)
	}
	if err := NewAPI().Install(opts); !errors.Is(err, ErrInstallAttemptProtected) {
		t.Fatalf("canceled committed install was replayed: %v", err)
	}
}

func TestInstallAttemptWiringPanicReleasesReservation(t *testing.T) {
	ctx := context.Background()
	opts, _ := setupInstallAttemptWiring(t, "wiring-panic-fixture")
	stop := errors.New("synthetic panic at provisional daemon boundary")
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error { panic(stop) }
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("06", installAttemptIDBytes)}
	func() {
		defer func() {
			if got := recover(); got != stop {
				t.Fatalf("install panic: got %v, want synthetic panic", got)
			}
		}()
		_, _, _, _ = NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	}()
	state, err := ReadInstallAttempt(ctx, opts.Server)
	if err != nil || state.Status != InstallAttemptUnknown || state.Reviewable {
		t.Fatalf("panic did not retain unknown state: state=%+v err=%v", state, err)
	}
	slot, err := installAttemptSlotFor(opts.Server)
	if err != nil {
		t.Fatal(err)
	}
	if err := slot.open(ctx); err != nil {
		t.Fatalf("open attempt storage after panic: %v", err)
	}
	lockErr := slot.lock(ctx, false)
	closeErr := slot.close()
	if err := errors.Join(lockErr, closeErr); err != nil {
		t.Fatalf("reacquire and close attempt lock after panic: %v", err)
	}
	if err := NewAPI().Install(opts); !errors.Is(err, ErrInstallAttemptProtected) {
		t.Fatalf("panic was replayed: %v", err)
	}
}

func TestInstallAttemptWiringCatalogBindsEmbeddedRevision(t *testing.T) {
	ctx := context.Background()
	opts, manifestDir := setupInstallAttemptWiring(t, "mcp-cbuild")
	diskHash := opts.ExpectedManifestHash
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", "")
	embedded, err := NewAPI().CatalogManifestGet(opts.Server)
	if err != nil {
		t.Fatal(err)
	}
	embeddedHash := ManifestHashContent([]byte(embedded))
	if diskHash == embeddedHash {
		t.Fatal("fixture did not create a different disk revision")
	}

	stop := errors.New("synthetic stop at provisional daemon boundary")
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error { return stop }
	request := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("07", installAttemptIDBytes)}
	if _, _, _, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request); !errors.Is(err, ErrManifestHashMismatch) {
		t.Fatalf("disk shadow was accepted as the selected revision: %v", err)
	}
	opts.ExpectedManifestHash = ""
	_, state, receipt, err := NewCommandCoordinator(NewAPI()).InstallWithAttempt(ctx, opts, &request)
	if err == nil || state.ManifestHash != embeddedHash || receipt != nil {
		t.Fatalf("by-name Catalog install did not bind the embedded bytes: state=%+v receipt present=%t err=%v", state, receipt != nil, err)
	}
	disk, err := os.ReadFile(filepath.Join(manifestDir, opts.Server, "manifest.yaml"))
	if err != nil || ManifestHashContent(disk) != diskHash {
		t.Fatalf("Catalog install altered the disk shadow: %v", err)
	}
}

func TestInstallAttemptWiringMarketplaceCreatorKeepsManifestLease(t *testing.T) {
	const name = "wiring-marketplace-creator-lease"
	setupAdoptTestEnv(t, name, "[mcp_servers]\n")
	a := NewAPI()
	creates := 0
	hooks := MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
			return &MarketplaceEntry{ID: name, Name: "Fixture", Transport: "stdio", Command: "echo"}, true, nil
		},
		PickGlobalPort: func(int) (int, error) { return 9202, nil },
		CreateManifest: func(_ string, manifest string) (string, error) {
			creates++
			lease, acquired, err := tryAcquireManifestMutationLease(name)
			if acquired {
				if err := lease.Unlock(); err != nil {
					t.Fatal(err)
				}
				t.Error("a competing owner acquired the manifest lease inside publication")
			} else if err != nil && !hasLeaseFailureID(err, adoptLeaseFailureBusy) {
				t.Fatalf("manifest ownership check: %v", err)
			}
			return ManifestHashContent([]byte(manifest)), nil
		},
		Install: func(context.Context, string, string, int) (CommandSettlementV1, error) {
			lease, acquired, err := tryAcquireManifestMutationLease(name)
			if err != nil || !acquired {
				t.Fatalf("create did not release the manifest lease before Install: acquired=%t err=%v", acquired, err)
			}
			return CommandSettlementV1{}, lease.Unlock()
		},
	}
	result, err := a.InstallMarketplace(context.Background(), MarketplaceInstallRequest{ID: name, Mode: "hub"}, hooks)
	if creates != 1 || result.ManifestHash == "" || err != nil {
		t.Fatalf("Marketplace fixture publication: creates=%d hash present=%t err=%v", creates, result.ManifestHash != "", err)
	}
}

type installAttemptWiringFaultMutation struct {
	apiCommandMutationAdapter
	closeFault error
}

func (p installAttemptWiringFaultMutation) installWithAttempt(ctx context.Context, opts InstallOpts, mutation *installAttemptMutation) (InstallMutationReceiptV1, error) {
	receipt, err := p.apiCommandMutationAdapter.installWithAttempt(ctx, opts, mutation)
	if owner := mutation.reservation; owner != nil {
		owner.slot.storage = &installAttemptFaultSlot{
			installAttemptBoundSlot: owner.slot.storage,
			closeFault:              p.closeFault,
		}
	}
	return receipt, err
}

func TestInstallAttemptWiringVerifiedEffectSurvivesFinishError(t *testing.T) {
	ctx := context.Background()
	opts, _ := setupInstallAttemptWiring(t, "wiring-attempt-release-fixture")
	slot, err := installAttemptSlotFor(opts.Server)
	if err != nil {
		t.Fatal(err)
	}
	releaseFailure := errors.New("synthetic install-attempt unlock error")
	t.Cleanup(func() {
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, slot.path+".lock")
		unconfirmedLockReleasesMu.Unlock()
	})
	a := NewAPI()
	c := NewCommandCoordinator(a)
	c.Mutation = installAttemptWiringFaultMutation{apiCommandMutationAdapter{api: a}, releaseFailure}
	c.Receiver = installAttemptWiringReceiver(func(_ context.Context, req ReceivingReadinessRequestV1) (CommandSettlementV1, error) {
		return commandSettlementV1(req.Operation, "settled", nil, ReadinessSnapshotV1{Settled: true}), nil
	})
	req := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("08", installAttemptIDBytes)}
	settlement, state, receipt, err := c.InstallWithAttempt(ctx, opts, &req)
	if !errors.Is(err, ErrAppliedLockReleaseUnconfirmed) || !errors.Is(err, releaseFailure) ||
		settlement.CommitState != "settled" || !settlement.Snapshot.Settled || receipt != nil {
		t.Fatalf("verified effect and failed finalization: commit=%s settled=%t receipt present=%t err=%v",
			settlement.CommitState, settlement.Snapshot.Settled, receipt != nil, err)
	}
	persisted, err := ReadInstallAttempt(ctx, opts.Server)
	if err != nil || persisted != state || state.Status != InstallAttemptAwaitingAck || state.Result != InstallAttemptResultVerified {
		t.Fatalf("verified effect during failed finalization: state=%+v persisted=%+v err=%v", state, persisted, err)
	}
}

func TestInstallAttemptWiringLostAcknowledgmentAndNewActor(t *testing.T) {
	ctx := context.Background()
	opts, _ := setupInstallAttemptWiring(t, "wiring-lost-ack-fixture")
	effects := 0
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error {
		effects++
		return nil
	}
	newActor := func() CommandCoordinator {
		c := NewCommandCoordinator(NewAPI())
		c.Receiver = installAttemptWiringReceiver(func(_ context.Context, req ReceivingReadinessRequestV1) (CommandSettlementV1, error) {
			return commandSettlementV1(req.Operation, "settled", nil, ReadinessSnapshotV1{Settled: true}), nil
		})
		return c
	}
	original := newActor()
	first := InstallAttemptRequest{Generation: InstallAttemptInitialGeneration, Key: strings.Repeat("09", installAttemptIDBytes)}
	_, firstState, firstReceipt, err := original.InstallWithAttempt(ctx, opts, &first)
	if err != nil || firstReceipt == nil || firstState.Status != InstallAttemptAwaitingAck || effects != 1 {
		t.Fatalf("original install: state=%+v receipt present=%t effects=%d err=%v", firstState, firstReceipt != nil, effects, err)
	}
	ack := InstallAttemptAcknowledgment{
		Generation: firstState.Generation, Key: firstState.Key, ManifestHash: firstState.ManifestHash,
		Status: firstState.Status, Result: firstState.Result, Token: firstReceipt.Token,
	}
	// The owner applies the exact acknowledgment, then its reply is lost.
	if _, err := AcknowledgeInstallAttempt(ctx, opts.Server, ack); err != nil {
		t.Fatalf("ack owner: %v", err)
	}
	fresh := newActor()
	observed, err := ReadInstallAttempt(ctx, opts.Server)
	if err != nil || observed.Status != InstallAttemptFree || observed.Generation != ack.Generation ||
		observed.Key != ack.Key || observed.Result != InstallAttemptResultVerified {
		t.Fatalf("new actor could not reconcile lost acknowledgment: state=%+v err=%v", observed, err)
	}
	replayed, err := AcknowledgeInstallAttempt(ctx, opts.Server, ack)
	if err != nil || replayed != observed || effects != 1 {
		t.Fatalf("exact lost acknowledgment retry: state=%+v effects=%d err=%v", replayed, effects, err)
	}
	consumed := InstallAttemptRequest{Generation: observed.Generation, Key: first.Key}
	if _, _, receipt, err := fresh.InstallWithAttempt(ctx, opts, &consumed); !errors.Is(err, ErrInstallAttemptStale) || receipt != nil {
		t.Fatalf("new actor reused consumed key: receipt present=%t err=%v", receipt != nil, err)
	}
	second := InstallAttemptRequest{Generation: observed.Generation, Key: strings.Repeat("0a", installAttemptIDBytes)}
	_, secondState, secondReceipt, err := fresh.InstallWithAttempt(ctx, opts, &second)
	if err != nil || secondReceipt == nil || secondState.Status != InstallAttemptAwaitingAck ||
		secondState.Generation == ack.Generation || effects != 2 {
		t.Fatalf("new intent: state=%+v receipt present=%t effects=%d err=%v", secondState, secondReceipt != nil, effects, err)
	}
	if _, err := AcknowledgeInstallAttempt(ctx, opts.Server, ack); !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("old acknowledgment altered the new generation: %v", err)
	}
	pending, err := ReadInstallAttempt(ctx, opts.Server)
	if err != nil || pending != secondState || effects != 2 {
		t.Fatalf("lost ACK and replay changed the new generation: pending=%+v effects=%d err=%v", pending, effects, err)
	}
}
