//go:build windows

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestPreparedSerenaReadyPublicationUsesOriginalWriterReadback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(root))

	record := syntheticPreparedRecord(preparedRequest())
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	io, err := NewPreparedSerenaRecordIO(root, filepath.Join(root, "supervisor-intent.json"), record.OperationID, record.SourceSHA256)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := io.AcquireRecordNamespaceObserved(ctx, record.RequestIdentitySHA256)
	if namespace != nil {
		t.Cleanup(func() {
			if _, err := namespace.CloseObserved(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	io, err = io.BindRecordNamespace(ctx, namespace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.writeReadyObserved(ctx, record.RequestIdentitySHA256, make([]byte, (1<<20)+1)); err == nil || err.Error() != "SERENA_PREPARED_RECORD_SIZE" {
		t.Fatalf("oversize Ready record reached write: %v", err)
	}
	writer, err := io.writeReadyObserved(ctx, record.RequestIdentitySHA256, raw)
	if err != nil {
		t.Fatal(err)
	}

	// Only the reserved operation slot and JSON payload are fixture data. The
	// writer, both readers, lease and namespace above are the native owners.
	owner := NewPreparedSerenaPublicationOwner()
	entry := &preparedSerenaPublicationEvidence{invalid: true}
	owner.operations[record.OperationID] = entry
	refuse := func(label string, callCtx context.Context, reader *StateFileReadObservation, data []byte) {
		t.Helper()
		if err := owner.readyWritten(callCtx, record.OperationID, writer, reader, data); err == nil || !entry.invalid || entry.writer != nil {
			t.Fatalf("%s modified the publication or succeeded: %v", label, err)
		}
	}
	refuse("fresh namespace still open", ctx, writer.readback, raw)
	closeProof, err := namespace.CloseObserved()
	if err = errors.Join(err, closeProof.ValidateSource(namespace)); err != nil || !writer.Complete() {
		t.Fatal("original fresh writer and namespace settlement", err)
	}

	digest := preparedSerenaHash(raw)
	if err := writer.readback.Validate(ctx, writer.path, int64(len(raw)), raw, digest); err != nil {
		t.Fatal("original writer readback", err)
	}
	if err := writer.readback.Validate(ctx, writer.path, 1<<20, raw, digest); err == nil {
		t.Fatal("exact-size readback admitted an unrelated cap")
	}
	otherRaw, other, err := ReadStateFileInodeAnchoredObserved(ctx, writer.path, int64(len(raw)))
	if err != nil || !bytes.Equal(otherRaw, raw) || other == writer.readback {
		t.Fatal("independent same-path reader", err)
	}
	if err := other.Validate(ctx, writer.path, int64(len(raw)), raw, digest); err != nil {
		t.Fatal("independent reader for identical content and cap", err)
	}
	refuse("independent reader", ctx, other, raw)
	changed := bytes.Clone(raw)
	changed[0] ^= 1
	refuse("changed content", ctx, writer.readback, changed)
	stopped, stop := context.WithCancel(ctx)
	stop()
	refuse("canceled receiver", stopped, writer.readback, raw)

	if err := owner.readyWritten(ctx, record.OperationID, writer, writer.readback, raw); err != nil {
		t.Fatal("closed original Ready writer and exact-size readback", err)
	}
	if entry.invalid || entry.writer != writer || entry.reader != writer.readback || entry.readySHA != digest || !bytes.Equal(entry.readyRaw, raw) {
		t.Fatal("original Ready writer, reader and content were not retained")
	}
}
