//go:build windows

package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Installation is outside this fixture. Prepare receives its own real progress
// writer, then stops before root acquisition. Its real finalizer must settle
// that same writer under the original work and cleanup deadlines.
type preparationWorkReceiptFixture struct {
	fakePreparedSerena
	native          *preparedSerenaRuntimeEffects
	update          PreparedSerenaOperationUpdateV2
	stopAfterWrite  error
	cancelCaller    context.CancelFunc
	work            context.Context
	writer          *StateFilePublicationObservation
	atFinish        *StateFilePublicationObservation
	workErrAtFinish error
	completeBefore  bool
	finish          *PreparedSerenaPreparationCloseObservation
	finishErr       error
}

func (f *preparationWorkReceiptFixture) BeginOperation(context.Context, PreparedSerenaRequest, string) (PreparedSerenaOperationUpdateV2, error) {
	return f.update, nil
}

func (f *preparationWorkReceiptFixture) PersistOperation(work context.Context, update PreparedSerenaOperationUpdateV2) (*StateFilePublicationObservation, error) {
	f.work = work
	var err error
	f.writer, err = f.native.PreparedSerenaRecordIO.PersistOperation(work, update)
	if err != nil {
		return f.writer, err
	}
	if f.cancelCaller != nil {
		f.cancelCaller()
	}
	return f.writer, f.stopAfterWrite
}

func (f *preparationWorkReceiptFixture) FinishPreparation(cleanup context.Context, r PreparedSerenaRequest, last *StateFilePublicationObservation) (*PreparedSerenaPreparationCloseObservation, error) {
	f.atFinish = last
	if f.work != nil {
		f.workErrAtFinish = f.work.Err()
		f.completeBefore = last.Complete()
	}
	f.finish, f.finishErr = f.native.FinishPreparation(cleanup, r, last)
	if f.finishErr == nil {
		f.finishErr = f.finish.Validate(cleanup, f.native, r)
	}
	// The concrete finalizer owns its observation; the test double only
	// returns its controlled failure and cannot issue an outward binding.
	return nil, errors.Join(f.stopAfterWrite, f.finishErr)
}

func TestPreparedSerenaWorkContextOutlivesOriginalOutcomeReceiving(t *testing.T) {
	for _, mode := range []string{"live-work-through-close", "caller-canceled-after-write", "expired-before-write"} {
		t.Run(mode, func(t *testing.T) {
			r := preparedRequest()
			r.Namespace = hardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(r.Namespace))
			r.WorkLimit, r.CleanupLimit = 30*time.Second, 30*time.Second
			r.WorkDeadline = time.Now().Add(r.WorkLimit)
			if mode == "expired-before-write" {
				r.WorkDeadline = time.Now().Add(-time.Second)
			}
			r.AbsoluteCleanupDeadline = r.WorkDeadline.Add(r.CleanupLimit)
			setup, stopSetup := context.WithDeadline(t.Context(), r.AbsoluteCleanupDeadline)
			defer stopSetup()
			key, err := r.Identity()
			if err != nil {
				t.Fatal(err)
			}
			_, op := policyOperationData(t)
			io, err := NewPreparedSerenaRecordIO(r.Namespace, filepath.Join(r.Namespace, "supervisor-intent.json"), r.OperationID, op.SourceEpoch)
			if err != nil {
				t.Fatal(err)
			}
			keep := func(ns *SerenaRecordNamespaceObservation, err error) *SerenaRecordNamespaceObservation {
				t.Helper()
				if ns != nil {
					t.Cleanup(func() {
						if _, err := ns.CloseObserved(); err != nil {
							t.Error(err)
						}
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				return ns
			}
			ready := keep(io.AcquireRecordNamespaceObserved(setup, key))
			io, err = io.BindRecordNamespace(setup, ready)
			if err != nil {
				t.Fatal(err)
			}
			operation := keep(io.AcquireOperationNamespaceObserved(setup, key, r.OperationID, true))
			op.OperationID, op.GenerationID = r.OperationID, r.GenerationID
			op.PackageKey, op.RequestIdentitySHA256 = key, key
			op.PackageManifestProjectionSHA256, op.BuildEnvironmentSHA256 = r.PackageManifestProjectionSHA256, r.BuildEnvironmentSHA256
			op.NamespaceSHA256, err = operation.NamespaceSHA256(setup)
			if err != nil {
				t.Fatal(err)
			}
			op.PublisherIncarnation.OperationID, op.PublisherIncarnation.NamespaceSHA256 = r.OperationID, op.NamespaceSHA256
			op.LeafParentSHA256, err = operation.LeafParentSHA256(setup)
			if err != nil {
				t.Fatal(err)
			}
			native := &preparedSerenaRuntimeEffects{
				PreparedSerenaRecordIO: io, acquisition: preparedSerenaAcquisition{inputs: SerenaPreparationInputs{Request: r}},
				publication: NewPreparedSerenaPublicationOwner(), readyNamespaceAttempted: true,
				operationNamespace: operation, operationNamespaceAttempted: true,
			}
			fixture := &preparationWorkReceiptFixture{
				native: native, update: PreparedSerenaOperationUpdateV2{Record: op, NamespaceSource: operation},
				stopAfterWrite: errors.New("stop fixture after original progress write"),
			}
			parent, stop := context.WithCancel(t.Context())
			defer stop()
			if mode == "caller-canceled-after-write" {
				fixture.cancelCaller = stop
			}
			owner := &PreparedSerenaRuntimeOwner{effects: fixture}
			binding, err := owner.Prepare(parent, r)
			if err == nil || binding.Schema != "" || fixture.finish == nil || !fixture.finish.view.InOriginalBound || fixture.finish.view.OperationNamespace != "closed" {
				t.Fatalf("work failure or original cleanup lost: binding=%+v close=%+v err=%v", binding, fixture.finish.Snapshot(), err)
			}
			if mode == "expired-before-write" {
				if !errors.Is(err, context.DeadlineExceeded) || fixture.work != nil || fixture.writer != nil || fixture.atFinish != nil || fixture.finishErr != nil {
					t.Fatalf("expired work performed publication or lost cleanup: %v, %v", err, fixture.finishErr)
				}
				return
			}
			if !errors.Is(err, fixture.stopAfterWrite) || fixture.work == nil || fixture.writer == nil || fixture.atFinish != fixture.writer || fixture.writer.request.Context != fixture.work || fixture.completeBefore || !fixture.writer.ResourcesClosed() {
				t.Fatalf("original retained progress writer or native closure lost: %v, %v", err, fixture.finishErr)
			}
			deadline, finite := fixture.work.Deadline()
			if !finite || !deadline.Equal(r.WorkDeadline) || !errors.Is(fixture.work.Err(), context.Canceled) {
				t.Fatalf("work deadline or final cancel changed: %v, %v", deadline, fixture.work.Err())
			}
			if mode == "caller-canceled-after-write" {
				if !errors.Is(fixture.workErrAtFinish, context.Canceled) || fixture.writer.Complete() || fixture.finishErr == nil || !strings.Contains(fixture.finishErr.Error(), "SERENA_PREPARATION_OUTCOME_FINAL_CLOSE_PENDING") {
					t.Fatalf("caller cancellation admitted completion: %v, %v", fixture.workErrAtFinish, fixture.finishErr)
				}
			} else if fixture.workErrAtFinish != nil || fixture.finishErr != nil || !fixture.writer.Complete() {
				t.Fatalf("owner canceled work before receiving its last original writer: %v, %v", fixture.workErrAtFinish, fixture.finishErr)
			}
		})
	}
}
