package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/process"
)

const installAttemptTestName = "synthetic-install-attempt"

var installAttemptTestHash = ManifestHashContent([]byte("synthetic selected manifest"))

func beginTestInstallAttempt(ctx context.Context, request *InstallAttemptRequest) (owner *installAttemptReservation, state InstallAttemptState, err error) {
	err = withInstallManifestLease(InstallOpts{Server: installAttemptTestName, Writer: io.Discard}, func(_ InstallOpts, _ *installManifestLeaseBorrow) error {
		var beginErr error
		owner, state, beginErr = beginInstallAttemptLeaseHeld(ctx, installAttemptTestName, installAttemptTestHash, installAttemptTestHash, request)
		return beginErr
	})
	return owner, state, err
}

func testInstallAck(state InstallAttemptState) InstallAttemptAcknowledgment {
	return InstallAttemptAcknowledgment{Generation: state.Generation, Key: state.Key, ManifestHash: state.ManifestHash, Status: state.Status, Result: state.Result}
}

func cleanupInstallReservation(t *testing.T, reservation *installAttemptReservation) {
	t.Helper()
	t.Cleanup(func() {
		if !reservation.closed.Load() {
			if _, _, err := reservation.finish(context.Background(), installAttemptCompletion{}); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestInstallAttemptLostResponseCannotRepeatEffect(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	initial, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil || initial != initialInstallAttemptState() {
		t.Fatalf("initial state = %+v, %v", initial, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("initial GET touched the state root: %v, %v", entries, err)
	}
	if owner, state, err := beginTestInstallAttempt(ctx, nil); err != nil || owner != nil || state != initial {
		t.Fatalf("virgin legacy admission = %v, %+v, %v", owner != nil, state, err)
	}
	slot, err := installAttemptSlotFor(installAttemptTestName)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{slot.path, slot.path + ".lock"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("virgin legacy admission created attempt state: %v", err)
		}
	}
	request := &InstallAttemptRequest{initial.Generation, newInstallAttemptID()}
	owner, active, err := beginTestInstallAttempt(ctx, request)
	if err != nil || owner == nil || active.Status != InstallAttemptUnknown || active.Reviewable || active.Generation == initial.Generation || active.Key != request.Key {
		t.Fatalf("reservation = %v, %+v, %v", owner != nil, active, err)
	}
	cleanupInstallReservation(t, owner)
	runInstallAttemptProcess(t, root, "active")
	if prior, state, err := beginTestInstallAttempt(ctx, nil); !errors.Is(err, ErrInstallAttemptProtected) || prior != nil || state != active {
		t.Fatalf("active legacy admission = %v, %+v, %v", prior != nil, state, err)
	}
	effects := 0
	effects++ // Synthetic original effect. The owner gate precedes this point.
	state, direct, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultVerified, true})
	if err != nil || state.Status != InstallAttemptAwaitingAck || !state.Reviewable || state.Result != InstallAttemptResultVerified || direct == nil || direct.Token == "" {
		t.Fatalf("finalized = %+v, receipt=%v, %v", state, direct != nil, err)
	}
	if _, duplicateReceipt, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultVerified, true}); duplicateReceipt != nil || !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("duplicate terminal = receipt=%v, %v", duplicateReceipt != nil, err)
	}
	// Drop the direct response and reopen independently. A second server has
	// neither the original reservation nor the token in its process memory.
	runInstallAttemptProcess(t, root, "reopen")
	if duplicate, projection, err := beginTestInstallAttempt(ctx, request); !errors.Is(err, ErrInstallAttemptProtected) || duplicate != nil || projection != state {
		t.Fatalf("duplicate = %v, %+v, %v", duplicate != nil, projection, err)
	}
	if effects != 1 {
		t.Fatalf("effects = %d, want one", effects)
	}
	projection, err := ReadInstallAttempt(ctx, installAttemptTestName)
	public, marshalErr := json.Marshal(projection)
	if err != nil || marshalErr != nil || projection != state || strings.Contains(string(public), "token") || strings.Contains(string(public), direct.Token) || strings.Contains(string(public), root) {
		t.Fatalf("reopened projection has unexpected fields: %s, %v, %v", public, err, marshalErr)
	}
	wrong := testInstallAck(state)
	wrong.Review = true
	wrong.Result = InstallAttemptResultUnknown
	if _, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, wrong); !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("stale outcome was acknowledged: %v", err)
	}
	wrong = testInstallAck(state)
	wrong.Token = newInstallAttemptID()
	if _, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, wrong); !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("incorrect original receipt was acknowledged: %v", err)
	}
	ack := testInstallAck(state)
	ack.Review = true
	acknowledged, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, ack)
	if err != nil || acknowledged.Status != InstallAttemptFree || acknowledged.Result != InstallAttemptResultVerified || acknowledged.Generation != active.Generation {
		t.Fatalf("deliberate review = %+v, %v", acknowledged, err)
	}
	if replayed, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, ack); err != nil || replayed != acknowledged {
		t.Fatalf("exact replay after lost review response = %+v, %v", replayed, err)
	}
	wrongMode := testInstallAck(state)
	wrongMode.Token = direct.Token
	if _, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, wrongMode); !errors.Is(err, ErrInstallAttemptStale) {
		t.Fatalf("direct receipt must not replay an acknowledgment made by review: %v", err)
	}
	if duplicate, _, err := beginTestInstallAttempt(ctx, request); !errors.Is(err, ErrInstallAttemptStale) || duplicate != nil {
		t.Fatalf("consumed start after acknowledgment = %v, %v", duplicate != nil, err)
	}
	if legacy, state, err := beginTestInstallAttempt(ctx, nil); err != nil || legacy != nil || state != acknowledged {
		t.Fatalf("legacy after acknowledgment = %v, %+v, %v", legacy != nil, state, err)
	}
}

func TestInstallAttemptCanceledEffectAndSettlement(t *testing.T) {
	for _, tc := range []struct {
		name       string
		completion installAttemptCompletion
		status     InstallAttemptStatus
		reviewable bool
	}{
		{"verified", installAttemptCompletion{InstallAttemptResultVerified, true}, InstallAttemptAwaitingAck, true},
		{"committed", installAttemptCompletion{InstallAttemptResultCommittedUnverified, true}, InstallAttemptCommittedUnverified, true},
		{"uncertain_after_cleanup", installAttemptCompletion{InstallAttemptResultUnknown, true}, InstallAttemptUnknown, true},
		{"uncertain_without_cleanup", installAttemptCompletion{InstallAttemptResultUnknown, false}, InstallAttemptUnknown, false},
		{"pre_effect_proved", installAttemptCompletion{InstallAttemptResultPreEffect, true}, InstallAttemptFree, false},
		{"pre_effect_unproved", installAttemptCompletion{InstallAttemptResultPreEffect, false}, InstallAttemptUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := hardenedTempDir(t)
			withDaemonStateRootOverride(t, root)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request := &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()}
			owner, reserved, err := beginTestInstallAttempt(ctx, request)
			if err != nil || owner == nil {
				t.Fatalf("reserve %v: %v", owner != nil, err)
			}
			cleanupInstallReservation(t, owner)
			cancel()
			state, direct, err := owner.finish(ctx, tc.completion)
			if err != nil || state.Status != tc.status || state.Reviewable != tc.reviewable || state.Generation != reserved.Generation {
				t.Fatalf("finalize canceled = %+v, %v", state, err)
			}
			projection, err := ReadInstallAttempt(context.Background(), installAttemptTestName)
			if err != nil || projection != state {
				t.Fatalf("reopened canceled = %+v, %v", projection, err)
			}
			ack := testInstallAck(state)
			ack.Review = direct == nil
			if direct != nil {
				ack.Token = direct.Token
			}
			free, err := AcknowledgeInstallAttempt(context.Background(), installAttemptTestName, ack)
			switch {
			case tc.reviewable:
				if err != nil || free.Status != InstallAttemptFree || free.Result != tc.completion.result {
					t.Fatalf("exact acknowledgment = %+v, %v", free, err)
				}
				if replayed, err := AcknowledgeInstallAttempt(context.Background(), installAttemptTestName, ack); err != nil || replayed != free {
					t.Fatalf("replayed acknowledgment = %+v, %v", replayed, err)
				}
				if direct != nil {
					badToken := ack
					badToken.Token = newInstallAttemptID()
					if _, err := AcknowledgeInstallAttempt(context.Background(), installAttemptTestName, badToken); !errors.Is(err, ErrInstallAttemptStale) {
						t.Fatalf("wrong token replay = %v", err)
					}
				}
			case tc.status != InstallAttemptFree:
				if !errors.Is(err, ErrInstallAttemptUnsettled) {
					t.Fatalf("cold unproven review = %+v, %v", free, err)
				}
				if next, _, err := beginTestInstallAttempt(context.Background(), nil); !errors.Is(err, ErrInstallAttemptProtected) || next != nil {
					t.Fatalf("unproven legacy retry = %v, %v", next != nil, err)
				}
			}
		})
	}
}

func TestInstallAttemptRefusesMissingEstablishedRecordAndCorruption(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "corrupt"}[corrupt], func(t *testing.T) {
			ctx := context.Background()
			root := hardenedTempDir(t)
			withDaemonStateRootOverride(t, root)
			request := &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()}
			owner, _, err := beginTestInstallAttempt(ctx, request)
			if err != nil || owner == nil {
				t.Fatalf("reserve %v: %v", owner != nil, err)
			}
			cleanupInstallReservation(t, owner)
			if corrupt {
				err = WriteStateFileBytesLockHeld(owner.slot.path, []byte(`{"schema":"wrong-version"}`))
			} else {
				err = os.Remove(owner.slot.path) // Synthetic record only; retain the established lock marker.
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, direct, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultVerified, true}); !errors.Is(err, ErrInstallAttemptUnavailable) || direct != nil {
				t.Fatalf("receipt after losing state = %v, %v", direct != nil, err)
			}
			if _, err := ReadInstallAttempt(ctx, installAttemptTestName); !errors.Is(err, ErrInstallAttemptUnavailable) {
				t.Fatalf("unqualified state read = %v", err)
			}
			if again, _, err := beginTestInstallAttempt(ctx, nil); !errors.Is(err, ErrInstallAttemptUnavailable) || again != nil {
				t.Fatalf("unqualified legacy admission = %v, %v", again != nil, err)
			}
		})
	}
}

func TestInstallAttemptFreeRequiresAcknowledgmentForPossibleEffect(t *testing.T) {
	for _, result := range []InstallAttemptResult{
		InstallAttemptResultUnknown, InstallAttemptResultCommittedUnverified, InstallAttemptResultVerified,
	} {
		t.Run(string(result), func(t *testing.T) {
			ctx := context.Background()
			withDaemonStateRootOverride(t, hardenedTempDir(t))
			owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()})
			if err != nil || owner == nil {
				t.Fatalf("reservation=%v, %v", owner != nil, err)
			}
			cleanupInstallReservation(t, owner)
			record, err := owner.slot.read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Install the canonical bytes of a structurally free record without
			// the proof that an attempt with possible effects was acknowledged.
			record.Status, record.Result = InstallAttemptFree, result
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := owner.slot.storage.replaceRecord(ctx, raw); err != nil {
				t.Fatal(err)
			}
			if _, _, err := owner.finish(ctx, installAttemptCompletion{}); !errors.Is(err, ErrInstallAttemptUnavailable) {
				t.Fatalf("finish after synthetic record replacement=%v", err)
			}
			if state, err := ReadInstallAttempt(ctx, installAttemptTestName); !errors.Is(err, ErrInstallAttemptUnavailable) {
				t.Errorf("unacknowledged free record read as %+v, err=%v", state, err)
			}
			request := &InstallAttemptRequest{record.Generation, newInstallAttemptID()}
			for _, req := range []*InstallAttemptRequest{nil, request} {
				reservation, _, err := beginTestInstallAttempt(ctx, req)
				if reservation != nil {
					cleanupInstallReservation(t, reservation)
				}
				if reservation != nil || !errors.Is(err, ErrInstallAttemptUnavailable) {
					t.Errorf("unacknowledged free record admitted install (keyed=%v, reservation=%v, err=%v)", req != nil, reservation != nil, err)
				}
			}
		})
	}
}

func TestInstallAttemptRevisionMismatchDoesNotReserve(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	request := &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()}
	err := withInstallManifestLease(InstallOpts{Server: installAttemptTestName, Writer: io.Discard}, func(_ InstallOpts, _ *installManifestLeaseBorrow) error {
		owner, state, err := beginInstallAttemptLeaseHeld(ctx, installAttemptTestName, installAttemptTestHash, ManifestHashContent([]byte("other revision")), request)
		if owner != nil || state.Status != InstallAttemptFree {
			t.Fatalf("mismatched hash reserved an attempt: %v, %+v", owner != nil, state)
		}
		return err
	})
	if !errors.Is(err, ErrManifestHashMismatch) {
		t.Fatal(err)
	}
	if again, err := ReadInstallAttempt(ctx, installAttemptTestName); err != nil || again != initialInstallAttemptState() {
		t.Fatalf("read after hash mismatch = %+v, %v", again, err)
	}
}

type installAttemptFaultSlot struct {
	installAttemptBoundSlot
	closeFault   error
	replaceFault error
	replacements int
}

func (slot *installAttemptFaultSlot) close() error {
	return errors.Join(slot.installAttemptBoundSlot.close(), slot.closeFault)
}

func (slot *installAttemptFaultSlot) replaceRecord(ctx context.Context, raw []byte) error {
	slot.replacements++
	return errors.Join(slot.installAttemptBoundSlot.replaceRecord(ctx, raw), slot.replaceFault)
}

func TestInstallAttemptReleaseFaultDoesNotExposeDirectReceipt(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()})
	if err != nil || owner == nil {
		t.Fatalf("reserve %v: %v", owner != nil, err)
	}
	lockPath := owner.slot.path + ".lock"
	fault := errors.New("synthetic loss of original attempt-lock release result")
	owner.slot.storage = &installAttemptFaultSlot{installAttemptBoundSlot: owner.slot.storage, closeFault: fault}
	t.Cleanup(func() {
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	cleanupInstallReservation(t, owner)
	state, direct, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultVerified, true})
	if !errors.Is(err, ErrAppliedLockReleaseUnconfirmed) || !errors.Is(err, fault) || direct != nil {
		t.Fatalf("finish release fault = direct receipt %v, %v", direct != nil, err)
	}
	observed, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil || state != observed || state.Status != InstallAttemptAwaitingAck || state.Result != InstallAttemptResultVerified {
		t.Fatalf("durable verified effect = %+v, %+v, %v", state, observed, err)
	}
	ack := testInstallAck(observed)
	ack.Review = true
	if _, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, ack); !errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatalf("warm poisoned owner permitted review: %v", err)
	}
}

func TestInstallAttemptFinishKeepsVerifiedReadbackOnWriteError(t *testing.T) {
	ctx := context.Background()
	withDaemonStateRootOverride(t, hardenedTempDir(t))
	owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()})
	if err != nil || owner == nil {
		t.Fatalf("reserve %v: %v", owner != nil, err)
	}
	cleanupInstallReservation(t, owner)
	fault := errors.New("synthetic loss of record publication result")
	faultSlot := &installAttemptFaultSlot{installAttemptBoundSlot: owner.slot.storage, replaceFault: fault}
	owner.slot.storage = faultSlot
	state, direct, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultVerified, true})
	if faultSlot.replacements != 1 || direct != nil || !errors.Is(err, fault) {
		t.Fatalf("finalization write attempts=%d receipt=%v, %v", faultSlot.replacements, direct != nil, err)
	}
	observed, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil || state != observed || state.Status != InstallAttemptAwaitingAck || state.Result != InstallAttemptResultVerified {
		t.Fatalf("durable verified effect=%+v, %+v, %v", state, observed, err)
	}
}

func TestInstallAttemptReopensPristineRecordAfterBootstrapInterruption(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	slot, err := installAttemptSlotFor(installAttemptTestName)
	if err != nil {
		t.Fatal(err)
	}
	initial := installAttemptRecord{Schema: installAttemptSchema, ManifestName: slot.manifestName, InstallAttemptState: initialInstallAttemptState()}
	writeFault := errors.New("synthetic loss of initial writer response")
	// The existing manifest owner alone can publish the pristine state. This
	// fixture stops after durable publication but before attempting the lock.
	err = withInstallManifestLease(InstallOpts{Server: installAttemptTestName, Writer: io.Discard}, func(_ InstallOpts, _ *installManifestLeaseBorrow) (resultErr error) {
		if err := slot.open(ctx); err != nil {
			return err
		}
		defer func() { ReleaseAndJoin(&resultErr, slot.close, "close synthetic initial storage") }()
		if _, err := slot.read(ctx); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("first publication preimage=%v", err)
		}
		faultSlot := &installAttemptFaultSlot{installAttemptBoundSlot: slot.storage, replaceFault: writeFault}
		slot.storage = faultSlot
		applied, err := slot.persist(ctx, initial)
		if !applied || faultSlot.replacements != 1 {
			t.Fatalf("initial readback=%v, writes=%d, %v", applied, faultSlot.replacements, err)
		}
		return err
	})
	if !errors.Is(err, writeFault) {
		t.Fatalf("initial write fault=%v", err)
	}
	if _, err := os.Lstat(slot.path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bootstrap created the lock before initial record completion: %v", err)
	}
	observed, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil || observed != initial.InstallAttemptState {
		t.Fatalf("interrupted bootstrap state=%+v, %v", observed, err)
	}
	owner, reserved, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{observed.Generation, newInstallAttemptID()})
	if err != nil || owner == nil || reserved.Status != InstallAttemptUnknown {
		t.Fatalf("reopened bootstrap owner=%v, %+v, %v", owner != nil, reserved, err)
	}
	cleanupInstallReservation(t, owner)
	if state, _, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultPreEffect, true}); err != nil || state.Status != InstallAttemptFree {
		t.Fatalf("finish before effect=%+v, %v", state, err)
	}
}

func TestInstallAttemptEstablishedLockRequiresOriginalObject(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()})
	if err != nil || owner == nil {
		t.Fatalf("reserve %v: %v", owner != nil, err)
	}
	cleanupInstallReservation(t, owner)
	free, _, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultPreEffect, true})
	if err != nil || free.Status != InstallAttemptFree {
		t.Fatalf("free state=%+v, %v", free, err)
	}
	lockPath := owner.slot.path + ".lock"
	if err := os.Rename(lockPath, lockPath+".fixture-original"); err != nil {
		t.Fatal(err)
	}
	request := &InstallAttemptRequest{free.Generation, newInstallAttemptID()}
	for _, req := range []*InstallAttemptRequest{request, nil} {
		if next, _, err := beginTestInstallAttempt(ctx, req); !errors.Is(err, ErrInstallAttemptUnavailable) || next != nil {
			t.Fatalf("missing established lock admitted: %v, %v", next != nil, err)
		}
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("established lock was recreated: %v", err)
	}
	// Simulate a replacement with an ordinary, natively lockable leaf. The
	// original object remains in the fixture so the inode cannot be recycled.
	err = withInstallManifestLease(InstallOpts{Server: installAttemptTestName, Writer: io.Discard}, func(_ InstallOpts, _ *installManifestLeaseBorrow) (resultErr error) {
		candidate, err := installAttemptSlotFor(installAttemptTestName)
		if err != nil {
			return err
		}
		if err := candidate.open(ctx); err != nil {
			return err
		}
		defer func() { ReleaseAndJoin(&resultErr, candidate.close, "close synthetic replacement lock") }()
		record, err := candidate.read(ctx)
		if err != nil {
			return err
		}
		if record.InstallAttemptState != free || record.LockIdentity != owner.record.LockIdentity {
			t.Fatal("replacement fixture did not observe the committed original binding")
		}
		if err := candidate.lock(ctx, true); err != nil {
			return err
		}
		if candidate.lockIdentity == owner.record.LockIdentity {
			t.Fatal("replacement did not change native lock identity")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []*InstallAttemptRequest{request, nil} {
		if next, _, err := beginTestInstallAttempt(ctx, req); !errors.Is(err, ErrInstallAttemptUnavailable) || next != nil {
			t.Fatalf("replacement established lock admitted: %v, %v", next != nil, err)
		}
	}
}

func TestInstallAttemptNativeContentionAndUnconfirmedRelease(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{InstallAttemptInitialGeneration, newInstallAttemptID()})
	if err != nil || owner == nil {
		t.Fatalf("reserve %v: %v", owner != nil, err)
	}
	cleanupInstallReservation(t, owner)
	if state, _, err := owner.finish(ctx, installAttemptCompletion{InstallAttemptResultPreEffect, true}); err != nil || state.Status != InstallAttemptFree {
		t.Fatalf("settled before effect = %+v, %v", state, err)
	}
	unconfirmed := errors.New("synthetic attempt-lock acknowledgment loss")
	lockPath := owner.slot.path + ".lock"
	release, acquired, err := tryLockLeafLedgeredWithUnlock(lockPath, func(lock *flock.Flock) error {
		return errors.Join(lock.Unlock(), unconfirmed)
	})
	if err != nil || !acquired {
		t.Fatalf("native competing lock acquired = %v, %v", acquired, err)
	}
	t.Cleanup(func() {
		_ = release()
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	runInstallAttemptProcess(t, root, "lock-contention")
	if err := release(); !errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatalf("release fault = %v", err)
	}
	if next, _, err := beginTestInstallAttempt(ctx, nil); !errors.Is(err, ErrLockReleaseUnconfirmed) || next != nil {
		t.Fatalf("legacy crossed poisoned attempt leaf = %v, %v", next != nil, err)
	}
}

func TestInstallAttemptColdReservationKeepsHold(t *testing.T) {
	ctx := context.Background()
	root := hardenedTempDir(t)
	withDaemonStateRootOverride(t, root)
	runInstallAttemptProcess(t, root, "abandon")
	state, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil || state.Status != InstallAttemptUnknown || state.Reviewable {
		t.Fatalf("cold reservation = %+v, %v", state, err)
	}
	ack := testInstallAck(state)
	ack.Review = true
	if _, err := AcknowledgeInstallAttempt(ctx, installAttemptTestName, ack); !errors.Is(err, ErrInstallAttemptUnsettled) {
		t.Fatalf("cold review was admitted: %v", err)
	}
	if owner, _, err := beginTestInstallAttempt(ctx, nil); !errors.Is(err, ErrInstallAttemptProtected) || owner != nil {
		t.Fatalf("cold legacy was admitted: %v, %v", owner != nil, err)
	}
}

func runInstallAttemptProcess(t *testing.T, root, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInstallAttemptChild$", "-test.v")
	process.NoConsole(cmd)
	cmd.Env = append(os.Environ(), "MCPHUB_INSTALL_ATTEMPT_TEST_ROOT="+root, "MCPHUB_INSTALL_ATTEMPT_TEST_MODE="+mode)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "INSTALL_ATTEMPT_CHILD_PROBE_OK") {
		t.Fatalf("independent %s probe: %v\n%s", mode, err, output)
	}
}

func TestInstallAttemptChild(t *testing.T) {
	mode := os.Getenv("MCPHUB_INSTALL_ATTEMPT_TEST_MODE")
	if mode == "" {
		return
	}
	root := os.Getenv("MCPHUB_INSTALL_ATTEMPT_TEST_ROOT")
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		t.Fatal("missing fixture root")
	}
	withDaemonStateRootOverride(t, root)
	ctx := context.Background()
	state, err := ReadInstallAttempt(ctx, installAttemptTestName)
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "active":
		if state.Status != InstallAttemptUnknown || state.Reviewable {
			t.Fatalf("independent active observation = %+v", state)
		}
	case "reopen":
		if state.Status != InstallAttemptAwaitingAck || !state.Reviewable {
			t.Fatalf("independent reopen observation = %+v", state)
		}
	case "abandon":
		if state != initialInstallAttemptState() {
			t.Fatalf("independent initial observation = %+v", state)
		}
		owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{state.Generation, newInstallAttemptID()})
		if owner == nil || err != nil {
			t.Fatalf("independent original reserve = %v, %v", owner != nil, err)
		}
		// Let the helper process exit with a durable reservation and its native
		// handles. This models owner loss before it could qualify resources.
		t.Log("INSTALL_ATTEMPT_CHILD_PROBE_OK")
		return
	case "lock-contention":
		if state.Status != InstallAttemptFree {
			t.Fatalf("independent free observation = %+v", state)
		}
		owner, _, err := beginTestInstallAttempt(ctx, &InstallAttemptRequest{state.Generation, newInstallAttemptID()})
		if owner != nil || !errors.Is(err, ErrInstallAttemptBusy) {
			t.Fatalf("independent native lock contention = %v, %v", owner != nil, err)
		}
		t.Log("INSTALL_ATTEMPT_CHILD_PROBE_OK")
		return
	default:
		t.Fatal("bad fixture mode")
	}
	request := &InstallAttemptRequest{InstallAttemptInitialGeneration, state.Key}
	next, blocked, err := beginTestInstallAttempt(ctx, request)
	if !errors.Is(err, ErrInstallAttemptProtected) || next != nil || blocked != state {
		t.Fatalf("independent competing begin = %v, %+v, %v", next != nil, blocked, err)
	}
	t.Log("INSTALL_ATTEMPT_CHILD_PROBE_OK")
}
