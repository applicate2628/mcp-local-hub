package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"sync/atomic"
	"time"
)

type InstallAttemptStatus string

const (
	InstallAttemptFree                InstallAttemptStatus = "free"
	InstallAttemptAwaitingAck         InstallAttemptStatus = "awaiting_ack"
	InstallAttemptUnknown             InstallAttemptStatus = "unknown"
	InstallAttemptCommittedUnverified InstallAttemptStatus = "committed_unverified"
)

type InstallAttemptResult string

const (
	InstallAttemptResultPreEffect           InstallAttemptResult = "pre_effect"
	InstallAttemptResultUnknown             InstallAttemptResult = "unknown"
	InstallAttemptResultCommittedUnverified InstallAttemptResult = "committed_unverified"
	InstallAttemptResultVerified            InstallAttemptResult = "verified"
)

const (
	InstallAttemptInitialGeneration = "0"
	installAttemptIDBytes           = 16
	installAttemptHashBytes         = 32
	installAttemptSchema            = "install-attempt-v1"
	// A single fixed-schema JSON record: fixed-width identities, two small enums,
	// a boolean, and field names. This is a storage bound, not an Install limit.
	installAttemptMaxBytes = 640
	// Finalization makes one synchronous local publication and one readback.
	// This budget gates those calls; it does not interrupt a native file call.
	installAttemptFinalizeTimeout = 5 * time.Second
)

var (
	ErrInstallAttemptInvalid     = errors.New("invalid install attempt request")
	ErrInstallAttemptStale       = errors.New("install attempt generation or acknowledgment is stale")
	ErrInstallAttemptProtected   = errors.New("previous install attempt requires confirmation or review")
	ErrInstallAttemptBusy        = errors.New("install attempt is still owned")
	ErrInstallAttemptUnavailable = errors.New("install attempt state is unavailable")
	ErrInstallAttemptUnsettled   = errors.New("install attempt resources are not confirmed settled")
)

// InstallAttemptRequest compares the last observed free generation before
// reserving a new one. The key is a caller-generated correlation identifier.
// The existing expected manifest hash is supplied separately by Install.
type InstallAttemptRequest struct {
	Generation string `json:"generation"`
	Key        string `json:"key"`
}

// InstallAttemptState is safe to return on read or conflict. An acknowledged
// attempt retains its final result and consumed generation. It has no receipt.
type InstallAttemptState struct {
	Generation   string               `json:"generation"`
	Key          string               `json:"key,omitempty"`
	ManifestHash string               `json:"manifest_hash,omitempty"`
	Status       InstallAttemptStatus `json:"status"`
	Result       InstallAttemptResult `json:"result,omitempty"`
	Reviewable   bool                 `json:"reviewable"`
}

// InstallAttemptReceipt belongs only to the original verified invocation. The
// token is never part of the state projection or a duplicate Install response.
type InstallAttemptReceipt struct {
	Generation   string               `json:"generation"`
	Key          string               `json:"key"`
	ManifestHash string               `json:"manifest_hash"`
	Status       InstallAttemptStatus `json:"status"`
	Result       InstallAttemptResult `json:"result"`
	Token        string               `json:"token"`
}

// InstallAttemptAcknowledgment binds confirmation or a deliberate review to
// the exact displayed result. A caller must supply exactly one of Review or
// the original receipt token.
type InstallAttemptAcknowledgment struct {
	Generation   string               `json:"generation"`
	Key          string               `json:"key"`
	ManifestHash string               `json:"manifest_hash"`
	Status       InstallAttemptStatus `json:"status"`
	Result       InstallAttemptResult `json:"result"`
	Token        string               `json:"token,omitempty"`
	Review       bool                 `json:"review,omitempty"`
}

type installAttemptRecord struct {
	Schema       string `json:"schema"`
	ManifestName string `json:"manifest_name_digest"`
	InstallAttemptState
	ReceiptDigest string `json:"receipt_digest,omitempty"`
	AckDigest     string `json:"ack_digest,omitempty"`
	LockIdentity  string `json:"lock_identity,omitempty"`
}

// installAttemptBoundSlot owns the admitted state directory and, after a
// successful tryLock, the original exclusive leaf. All leaf operations stay
// relative to that directory. Only a pristine record can permit lock creation.
type installAttemptBoundSlot interface {
	readRecord(context.Context, int64) ([]byte, error)
	lockExists(context.Context) (bool, error)
	tryLock(context.Context, bool) (identity string, acquired bool, err error)
	replaceRecord(context.Context, []byte) error
	close() error
}

type installAttemptSlot struct {
	path         string
	manifestName string
	storage      installAttemptBoundSlot
	lockIdentity string
	releaseGate  func()
}

func installAttemptHex(value string, byteCount int) bool {
	if len(value) != 2*byteCount {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func newInstallAttemptID() string {
	var value [installAttemptIDBytes]byte
	rand.Read(value[:])
	return hex.EncodeToString(value[:])
}

func installAttemptSlotFor(name string) (installAttemptSlot, error) {
	if checkManifestName(name) != nil {
		return installAttemptSlot{}, ErrInstallAttemptInvalid
	}
	root, err := DaemonStateDirReadOnly()
	if err != nil {
		return installAttemptSlot{}, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return installAttemptSlot{}, ErrInstallAttemptUnavailable
	}
	// Fixed-size names avoid imposing a new limit on supported manifest names.
	digest := ManifestHashContent([]byte(name))
	return installAttemptSlot{path: filepath.Join(root, "install-attempt-"+digest+".json"), manifestName: digest}, nil
}

func initialInstallAttemptState() InstallAttemptState {
	return InstallAttemptState{Generation: InstallAttemptInitialGeneration, Status: InstallAttemptFree}
}

func (record installAttemptRecord) pristine() bool {
	return record.InstallAttemptState == initialInstallAttemptState() && record.ReceiptDigest == "" && record.AckDigest == "" && record.LockIdentity == ""
}

func (record installAttemptRecord) validFor(slot installAttemptSlot) bool {
	if record.Schema != installAttemptSchema || record.ManifestName != slot.manifestName {
		return false
	}
	if record.pristine() {
		return true
	}
	if !installAttemptHex(record.Generation, installAttemptIDBytes) || !installAttemptHex(record.Key, installAttemptIDBytes) ||
		!installAttemptHex(record.ManifestHash, installAttemptHashBytes) || !installAttemptHex(record.LockIdentity, installAttemptHashBytes) {
		return false
	}
	if record.AckDigest != "" && (record.Status != InstallAttemptFree || !installAttemptHex(record.AckDigest, installAttemptHashBytes)) {
		return false
	}
	switch record.Status {
	case InstallAttemptFree:
		if record.Reviewable || record.ReceiptDigest != "" {
			return false
		}
		switch record.Result {
		case InstallAttemptResultPreEffect:
			return record.AckDigest == ""
		case InstallAttemptResultUnknown, InstallAttemptResultCommittedUnverified, InstallAttemptResultVerified:
			return record.AckDigest != ""
		}
		return false
	case InstallAttemptAwaitingAck:
		return record.Reviewable && record.Result == InstallAttemptResultVerified && installAttemptHex(record.ReceiptDigest, installAttemptHashBytes)
	case InstallAttemptUnknown:
		return record.Result == InstallAttemptResultUnknown && record.ReceiptDigest == ""
	case InstallAttemptCommittedUnverified:
		return record.Result == InstallAttemptResultCommittedUnverified && record.ReceiptDigest == ""
	default:
		return false
	}
}

func (slot *installAttemptSlot) open(ctx context.Context) error {
	storage, err := openInstallAttemptBoundSlot(ctx, slot.path)
	if err != nil {
		return err
	}
	if storage == nil {
		return ErrInstallAttemptUnavailable
	}
	slot.storage = storage
	return nil
}

func (slot installAttemptSlot) read(ctx context.Context) (installAttemptRecord, error) {
	raw, err := slot.storage.readRecord(ctx, installAttemptMaxBytes)
	if err != nil {
		return installAttemptRecord{}, err
	}
	var record installAttemptRecord
	if json.Unmarshal(raw, &record) != nil || !record.validFor(slot) {
		return installAttemptRecord{}, ErrInstallAttemptUnavailable
	}
	// The only producer uses the canonical encoding. Reject duplicate fields,
	// unknown fields and mixed schema versions before interpreting anything.
	canonical, err := json.Marshal(record)
	if err != nil || !bytes.Equal(raw, canonical) {
		return installAttemptRecord{}, ErrInstallAttemptUnavailable
	}
	return record, nil
}

func (slot installAttemptSlot) load(ctx context.Context) (installAttemptRecord, error) {
	record, err := slot.read(ctx)
	if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrLockReleaseUnconfirmed) {
		return record, err
	}
	// The retained flock leaf distinguishes fresh absence from a disappeared
	// record or an interrupted first publication. Neither established case
	// can authorize another effect. Re-read to allow concurrent publication.
	exists, err := slot.storage.lockExists(ctx)
	if err != nil {
		return installAttemptRecord{}, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	if !exists {
		return installAttemptRecord{InstallAttemptState: initialInstallAttemptState()}, nil
	}
	record, err = slot.read(ctx)
	if err != nil {
		return installAttemptRecord{}, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	return record, nil
}

// ReadInstallAttempt is a non-creating observation. A free observation can go
// stale immediately; only the compare-and-reserve owner can authorize Install.
func ReadInstallAttempt(ctx context.Context, name string) (state InstallAttemptState, resultErr error) {
	if err := ctx.Err(); err != nil {
		return state, err
	}
	slot, err := installAttemptSlotFor(name)
	if err != nil {
		return state, err
	}
	if err := slot.open(ctx); err != nil {
		if errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrLockReleaseUnconfirmed) {
			return initialInstallAttemptState(), ctx.Err()
		}
		return state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	defer func() { ReleaseAndJoin(&resultErr, slot.close, "close install attempt observation") }()
	record, err := slot.load(ctx)
	if err != nil {
		return state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	return record.InstallAttemptState, ctx.Err()
}

// lock is entered only under the canonical manifest lease. Keep the local
// gate and the same native attempt owner through readiness if transferred.
func (slot *installAttemptSlot) lock(ctx context.Context, allowCreate bool) error {
	lockPath := slot.path + ".lock"
	if err := unconfirmedLockRelease(lockPath); err != nil {
		return errors.Join(ErrInstallAttemptUnavailable, err)
	}
	gate := ledgeredLeafGate(lockPath)
	if !gate.TryLock() {
		return ErrInstallAttemptBusy
	}
	slot.releaseGate = gate.Unlock
	if err := unconfirmedLockRelease(lockPath); err != nil {
		return errors.Join(ErrInstallAttemptUnavailable, err)
	}
	identity, acquired, err := slot.storage.tryLock(ctx, allowCreate)
	if err != nil {
		if errors.Is(err, ErrLockReleaseUnconfirmed) {
			err = recordUnconfirmedLockRelease(lockPath, err)
		}
		return errors.Join(ErrInstallAttemptUnavailable, err)
	}
	if !acquired {
		return ErrInstallAttemptBusy
	}
	if !installAttemptHex(identity, installAttemptHashBytes) {
		return ErrInstallAttemptUnavailable
	}
	slot.lockIdentity = identity
	return nil
}

func (slot *installAttemptSlot) close() error {
	err := slot.storage.close()
	if slot.releaseGate != nil {
		defer slot.releaseGate()
		if err != nil {
			return recordUnconfirmedLockRelease(slot.path+".lock", err)
		}
	}
	return err
}

// persist verifies one replacement by reading it back exactly once, including
// after a write error. Durable state and the original write error can coexist.
func (slot installAttemptSlot) persist(ctx context.Context, record installAttemptRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !record.validFor(slot) {
		return false, ErrInstallAttemptUnavailable
	}
	raw, err := json.Marshal(record)
	if err != nil || len(raw) > installAttemptMaxBytes {
		return false, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	writeErr := slot.storage.replaceRecord(ctx, raw)
	readback, readErr := slot.read(ctx)
	if readErr != nil || readback != record {
		return false, errors.Join(ErrInstallAttemptUnavailable, writeErr, readErr, ctx.Err())
	}
	if writeErr != nil {
		return true, errors.Join(ErrInstallAttemptUnavailable, writeErr, ctx.Err())
	}
	return true, ctx.Err()
}

// installAttemptReservation owns the original lock acquired beneath the
// canonical manifest lease. After mutation, its caller can release that lease
// and await readiness while retaining this owner. Finish never reacquires it.
type installAttemptReservation struct {
	slot   *installAttemptSlot
	record installAttemptRecord
	self   *installAttemptReservation
	closed atomic.Bool
}

type installAttemptCompletion struct {
	result           InstallAttemptResult
	resourcesSettled bool
}

// beginInstallAttemptLeaseHeld is called under the existing canonical manifest
// lease after selecting the actual manifest and before the first effect. A nil
// reservation on success is the legacy path. A nonnil reservation transfers
// one original attempt lock to the caller, which must always finish it.
func beginInstallAttemptLeaseHeld(ctx context.Context, name, expectedHash, selectedHash string, request *InstallAttemptRequest) (_ *installAttemptReservation, state InstallAttemptState, resultErr error) {
	if err := ctx.Err(); err != nil {
		return nil, state, err
	}
	if request != nil && (!installAttemptHex(request.Key, installAttemptIDBytes) ||
		(request.Generation != InstallAttemptInitialGeneration && !installAttemptHex(request.Generation, installAttemptIDBytes)) ||
		!installAttemptHex(expectedHash, installAttemptHashBytes) || !installAttemptHex(selectedHash, installAttemptHashBytes)) {
		return nil, state, ErrInstallAttemptInvalid
	}
	slot, err := installAttemptSlotFor(name)
	if err != nil {
		return nil, state, err
	}
	if err := slot.open(ctx); err != nil {
		return nil, state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	transferred := false
	defer func() {
		if !transferred {
			ReleaseAndJoin(&resultErr, slot.close, "close install attempt admission")
		}
	}()
	current, err := slot.load(ctx)
	if err != nil {
		return nil, state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	state = current.InstallAttemptState
	if err := unconfirmedLockRelease(slot.path + ".lock"); err != nil {
		return nil, state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	if state.Status != InstallAttemptFree {
		return nil, state, ErrInstallAttemptProtected
	}
	if request == nil && current.Schema == "" {
		// A virgin legacy install remains artifactless. The manifest lease
		// excludes initialization while the two attempt leaves are absent.
		return nil, state, ctx.Err()
	}
	if request != nil {
		if state.Generation != request.Generation || state.Key == request.Key {
			return nil, state, ErrInstallAttemptStale
		}
		if expectedHash != selectedHash {
			return nil, state, ErrManifestHashMismatch
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, state, err
	}
	if current.Schema == "" {

		// The manifest lease exclusively owns initialization while neither
		// record nor lock exists. An interruption before the attempt lock is
		// created leaves a recoverable pristine record, without effect authority.
		current.Schema, current.ManifestName = installAttemptSchema, slot.manifestName
		initCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installAttemptFinalizeTimeout)
		_, err = slot.persist(initCtx, current)
		cancel()
		if err != nil {
			return nil, state, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, state, err
	}
	if err := slot.lock(ctx, current.pristine()); err != nil {
		return nil, state, err
	}
	underLock, err := slot.read(ctx)
	if err != nil || underLock != current || (!underLock.pristine() && underLock.LockIdentity != slot.lockIdentity) {
		return nil, state, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, state, err
	}
	if request == nil {
		return nil, underLock.InstallAttemptState, nil
	}
	generation := newInstallAttemptID()
	if generation == current.Generation {
		return nil, state, ErrInstallAttemptUnavailable
	}
	record := installAttemptRecord{Schema: installAttemptSchema, ManifestName: slot.manifestName, LockIdentity: slot.lockIdentity, InstallAttemptState: InstallAttemptState{
		Generation: generation, Key: request.Key, ManifestHash: selectedHash, Status: InstallAttemptUnknown, Result: InstallAttemptResultUnknown,
	}}
	reserveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installAttemptFinalizeTimeout)
	defer cancel()
	applied, err := slot.persist(reserveCtx, record)
	if err != nil {
		if applied {
			return nil, record.InstallAttemptState, err
		}
		return nil, InstallAttemptState{}, err
	}
	reservation := &installAttemptReservation{slot: &slot, record: record}
	reservation.self = reservation
	transferred = true
	if err := ctx.Err(); err != nil {
		state, _, finishErr := reservation.finish(ctx, installAttemptCompletion{InstallAttemptResultPreEffect, true})
		return nil, state, errors.Join(err, finishErr)
	}
	return reservation, record.InstallAttemptState, nil
}

func (reservation *installAttemptReservation) finish(ctx context.Context, completion installAttemptCompletion) (state InstallAttemptState, receipt *InstallAttemptReceipt, resultErr error) {
	if reservation == nil || reservation.self != reservation || !reservation.closed.CompareAndSwap(false, true) {
		return state, nil, ErrInstallAttemptStale
	}
	applied := false
	defer func() {
		releaseAndJoinApplied(&resultErr, reservation.slot.close, "release install attempt lock", applied)
		if resultErr != nil {
			receipt = nil
		}
	}()
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installAttemptFinalizeTimeout)
	defer cancel()
	record := reservation.record
	current, err := reservation.slot.read(finishCtx)
	if err != nil || current != record {
		return state, nil, errors.Join(ErrInstallAttemptUnavailable, err)
	}
	var token string
	switch completion.result {
	case InstallAttemptResultUnknown:
		record.Reviewable = completion.resourcesSettled
	case InstallAttemptResultPreEffect:
		if completion.resourcesSettled {
			record.Status, record.Result, record.Reviewable = InstallAttemptFree, InstallAttemptResultPreEffect, false
		}
	case InstallAttemptResultVerified, InstallAttemptResultCommittedUnverified:
		record.Status, record.Result = InstallAttemptCommittedUnverified, InstallAttemptResultCommittedUnverified
		record.Reviewable = completion.resourcesSettled
		if completion.result == InstallAttemptResultVerified && completion.resourcesSettled {
			record.Status, record.Result = InstallAttemptAwaitingAck, InstallAttemptResultVerified
			token = newInstallAttemptID()
			record.ReceiptDigest = ManifestHashContent([]byte(token))
		}
	}
	if current != record {
		applied, err = reservation.slot.persist(finishCtx, record)
		if !applied {
			return state, nil, err
		}
		if err != nil {
			return record.InstallAttemptState, nil, err
		}
	}
	if token != "" {
		receipt = &InstallAttemptReceipt{Generation: record.Generation, Key: record.Key, ManifestHash: record.ManifestHash, Status: record.Status, Result: record.Result, Token: token}
	}
	return record.InstallAttemptState, receipt, nil
}

func (ack InstallAttemptAcknowledgment) digest() (string, error) {
	// Canonical struct encoding binds confirmation mode, the exact reviewed
	// outcome tuple, and the original token where direct confirmation was used.
	raw, err := json.Marshal(ack)
	if err != nil {
		return "", ErrInstallAttemptInvalid
	}
	return ManifestHashContent(raw), nil
}

// AcknowledgeInstallAttempt releases only the exact protected generation. An
// exact retry of that acknowledgment observes its already-recorded result.
// Review requires affirmative resource settlement from the original owner.
func AcknowledgeInstallAttempt(ctx context.Context, name string, ack InstallAttemptAcknowledgment) (state InstallAttemptState, resultErr error) {
	if !installAttemptHex(ack.Generation, installAttemptIDBytes) || !installAttemptHex(ack.Key, installAttemptIDBytes) ||
		!installAttemptHex(ack.ManifestHash, installAttemptHashBytes) || ack.Review == (ack.Token != "") ||
		(ack.Token != "" && !installAttemptHex(ack.Token, installAttemptIDBytes)) {
		return state, ErrInstallAttemptInvalid
	}
	if err := ctx.Err(); err != nil {
		return state, err
	}
	digest, err := ack.digest()
	if err != nil {
		return state, err
	}
	resultErr = withInstallManifestLease(InstallOpts{Server: name, Writer: io.Discard}, func(_ InstallOpts, _ *installManifestLeaseBorrow) (ackErr error) {
		slot, err := installAttemptSlotFor(name)
		if err != nil {
			return err
		}
		if err := slot.open(ctx); err != nil {
			return errors.Join(ErrInstallAttemptUnavailable, err)
		}
		applied := false
		defer func() { releaseAndJoinApplied(&ackErr, slot.close, "close install attempt acknowledgment", applied) }()
		observed, err := slot.load(ctx)
		if err != nil {
			return errors.Join(ErrInstallAttemptUnavailable, err)
		}
		state = observed.InstallAttemptState
		if observed.pristine() {
			return ErrInstallAttemptStale
		}
		if err := slot.lock(ctx, false); err != nil {
			return err
		}
		record, err := slot.read(ctx)
		if err != nil || record.LockIdentity != slot.lockIdentity {
			return errors.Join(ErrInstallAttemptUnavailable, err)
		}
		state = record.InstallAttemptState
		if err := ctx.Err(); err != nil {
			return err
		}
		if ack.Generation != state.Generation || ack.Key != state.Key || ack.ManifestHash != state.ManifestHash || ack.Result != state.Result {
			return ErrInstallAttemptStale
		}
		if state.Status == InstallAttemptFree {
			if subtle.ConstantTimeCompare([]byte(record.AckDigest), []byte(digest)) != 1 {
				return ErrInstallAttemptStale
			}
			return nil
		}
		if ack.Status != state.Status {
			return ErrInstallAttemptStale
		}
		if !state.Reviewable {
			return ErrInstallAttemptUnsettled
		}
		if !ack.Review && (state.Status != InstallAttemptAwaitingAck ||
			subtle.ConstantTimeCompare([]byte(record.ReceiptDigest), []byte(ManifestHashContent([]byte(ack.Token)))) != 1) {
			return ErrInstallAttemptStale
		}
		record.Status, record.Reviewable, record.ReceiptDigest, record.AckDigest = InstallAttemptFree, false, "", digest
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installAttemptFinalizeTimeout)
		defer cancel()
		applied, err = slot.persist(ackCtx, record)
		if applied {
			state = record.InstallAttemptState
		}
		return err
	})
	return state, resultErr
}
