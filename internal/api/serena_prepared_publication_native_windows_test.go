//go:build windows

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/clients"
)

// This fixture owns a real file writer, lease, reader and namespace. Its
// identifiers grant no installation, MCP or complete publication authority.
func preparedSerenaReadyNativeWriter(t *testing.T, ctx context.Context, size int) (*StateFilePublicationObservation, []byte, PreparedSerenaRecordIO, string) {
	t.Helper()
	parent := hardenedTempDir(t)
	recordIO, err := NewPreparedSerenaRecordIO(parent, filepath.Join(parent, "fixture-intent.json"), "readback-fixture", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("b", 64)
	namespace, err := recordIO.AcquireRecordNamespaceObserved(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var writer *StateFilePublicationObservation
	t.Cleanup(func() {
		proof, closeErr := namespace.CloseObserved()
		if writer != nil && writer.fresh != nil {
			closeErr = errors.Join(closeErr, writer.ReceiveFreshNamespaceClose(proof))
		}
		if closeErr != nil {
			t.Errorf("close original fixture namespace: %v", closeErr)
		}
	})
	path, err := recordIO.recordPath(key)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := NewStateFileFreshCreationEvidence(ctx, namespace, path, "prepared-ready")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the byte count different from both the compact JSON and character counts.
	const prefix, suffix = "{\"fixture\":\"\u00e9", "\"}\r\n"
	raw := []byte(prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix)
	request := clients.ConfigWriteRequest{Context: ctx, Path: path, Contents: raw, FreshCreationEvidence: fresh}
	writer, err = WriteStateFileBytesAtomicObserved(request)
	if err != nil || writer == nil || writer.readback == nil {
		t.Fatalf("original observed writer unavailable: %v", err)
	}
	if err := writer.readback.Validate(ctx, path, int64(size), raw, preparedSerenaHash(raw)); err != nil {
		t.Fatalf("original reader did not bind its actual write-size cap: %v", err)
	}
	if writer.Complete() || writer.ResourcesClosed() || writer.ReceiptSHA256() != "" {
		t.Fatal("writer admitted its outstanding original namespace")
	}
	emptyOwner := NewPreparedSerenaPublicationOwner()
	if err := emptyOwner.readyWritten(ctx, "readback-fixture", writer, writer.readback, raw); err == nil || err.Error() != "SERENA_PREPARED_PUBLICATION_WRITER_UNSETTLED" {
		t.Fatalf("unknown namespace closure admitted: %v", err)
	}
	closeProof, err := namespace.CloseObserved()
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.ReceiveFreshNamespaceClose(closeProof); err != nil {
		t.Fatal(err)
	}
	if !writer.Complete() || !writer.ResourcesClosed() || !preparedSerenaDigest(writer.ReceiptSHA256()) || !bytes.Equal(writer.readbackRaw, raw) {
		t.Fatal("original writer resources or receipt remain unsettled")
	}
	t.Logf("original writer complete; bytes=%d readback_cap=%d receipt=%s", len(raw), writer.readback.maxBytes, writer.ReceiptSHA256())
	return writer, raw, recordIO, key
}

func TestPreparedSerenaReadyPublicationOriginalReadback(t *testing.T) {
	for _, sample := range []struct {
		name           string
		size           int
		want           string
		wantPublicRead bool
	}{
		{"observed-1700-bytes", 1700, "SERENA_PREPARED_PUBLICATION_PREREQUISITES_MISSING", true},
		{"exact-one-mib", 1 << 20, "SERENA_PREPARED_PUBLICATION_PREREQUISITES_MISSING", true},
		{"over-one-mib", (1 << 20) + 1, "SERENA_PREPARED_PUBLICATION_WRITER_UNSETTLED", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			writer, raw, recordIO, key := preparedSerenaReadyNativeWriter(t, ctx, sample.size)
			// Reaching the NEXT guard proves original writer/readback receiving.
			// The owner has no fabricated installation/qualification entries.
			owner := NewPreparedSerenaPublicationOwner()
			err := owner.readyWritten(ctx, "readback-fixture", writer, writer.readback, raw)
			if err == nil || err.Error() != sample.want || len(owner.operations) != 0 {
				t.Fatalf("ready receiving error=%v, want %s with empty owner", err, sample.want)
			}

			if !json.Valid(raw) {
				t.Fatal("Ready fixture must contain valid JSON at every byte size")
			}

			// A later caller opens its own read with the Ready ceiling, not the
			// writer's exact readback budget. Reading bytes grants no Ready authority.
			got, exists, readErr := recordIO.ReadReady(ctx, key)
			if sample.wantPublicRead {
				if readErr != nil || !exists || !bytes.Equal(got, raw) {
					t.Fatalf("public Ready read = (%d bytes, exists=%v, err=%v), want %d exact bytes", len(got), exists, readErr, len(raw))
				}
			} else {
				if readErr == nil || exists || got != nil || ctx.Err() != nil {
					t.Fatalf("public Ready read did not reject the oversized record without data: (%d bytes, exists=%v, err=%v)", len(got), exists, readErr)
				}
				// It is still the same readable test-owned record; a missing or
				// changed file must not be mistaken for a ceiling refusal.
				retained, _, controlErr := ReadStateFileInodeAnchoredObserved(ctx, writer.path, int64(len(raw)))
				if controlErr != nil || !bytes.Equal(retained, raw) {
					t.Fatalf("oversized Ready changed or became unreadable: %v", controlErr)
				}
			}
		})
	}
}

func TestPreparedSerenaReadyPublicationReadbackRefusals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	writer, raw, recordIO, _ := preparedSerenaReadyNativeWriter(t, ctx, 1700)
	wideRaw, wideReader, err := ReadStateFileInodeAnchoredObserved(ctx, writer.path, 1<<20)
	if err != nil || wideReader == nil || !bytes.Equal(wideRaw, raw) {
		t.Fatal("independent wider-cap reader unavailable", err)
	}
	otherPath := filepath.Join(recordIO.Root, "different-path.json")
	if err = WriteStateFileBytesAtomic(otherPath, raw); err != nil {
		t.Fatal(err)
	}
	otherRaw, otherReader, err := ReadStateFileInodeAnchoredObserved(ctx, otherPath, int64(len(raw)))
	if err != nil || otherReader == nil || !bytes.Equal(otherRaw, raw) {
		t.Fatal("independent other-path reader unavailable", err)
	}
	changed := append([]byte(nil), raw...)
	changed[0] = '['
	renewed, cancelRenewed := context.WithTimeout(context.Background(), time.Minute)
	defer cancelRenewed()
	for _, sample := range []struct {
		name   string
		ctx    context.Context
		writer *StateFilePublicationObservation
		reader *StateFileReadObservation
		raw    []byte
	}{
		{"different-read-budget", ctx, writer, wideReader, raw},
		{"different-read-path", ctx, writer, otherReader, raw},
		{"different-data-and-digest", ctx, writer, writer.readback, changed},
		{"missing-reader", ctx, writer, nil, raw},
		{"unknown-writer", ctx, nil, writer.readback, raw},
		{"empty-data", ctx, writer, writer.readback, nil},
		{"renewed-receiving-deadline", renewed, writer, writer.readback, raw},
	} {
		t.Run(sample.name, func(t *testing.T) {
			owner := NewPreparedSerenaPublicationOwner()
			err := owner.readyWritten(sample.ctx, "readback-fixture", sample.writer, sample.reader, sample.raw)
			if err == nil || err.Error() != "SERENA_PREPARED_PUBLICATION_WRITER_UNSETTLED" || len(owner.operations) != 0 {
				t.Fatalf("foreign or incomplete readback admitted: %v", err)
			}
		})
	}
}

func TestPreparedSerenaPriorReaderIsNotTheNextRequest(t *testing.T) {
	original, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	writer, raw, _, _ := preparedSerenaReadyNativeWriter(t, original, 128)
	const bound = 1048576
	data, prior, err := ReadStateFileInodeAnchoredObserved(original, writer.path, bound)
	if err != nil || !bytes.Equal(data, raw) {
		t.Fatalf("original read: %v", err)
	}
	if err := prior.Validate(original, writer.path, bound, raw, writer.SHA256()); err != nil {
		t.Fatal(err)
	}
	next, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := prior.Validate(next, writer.path, bound, raw, writer.SHA256()); err == nil || err.Error() != "reader receiving deadline renewed" {
		t.Fatalf("prior admitted as live: %v", err)
	}
	if err := prior.validateFinalizedBinding(writer.path, bound, raw, writer.SHA256()); err != nil {
		t.Fatalf("lost issued binding: %v", err)
	}
	for _, item := range []struct {
		reader *StateFileReadObservation
		path   string
		limit  int64
		data   []byte
		digest string
	}{
		{nil, writer.path, bound, raw, writer.SHA256()},
		{prior, writer.path + ".other", bound, raw, writer.SHA256()},
		{prior, writer.path, bound - 1, raw, writer.SHA256()},
		{prior, writer.path, bound, bytes.Repeat([]byte("z"), len(raw)), writer.SHA256()},
		{prior, writer.path, bound, raw, strings.Repeat("f", 64)},
	} {
		if item.reader.validateFinalizedBinding(item.path, item.limit, item.data, item.digest) == nil {
			t.Fatal("unrelated historical evidence matched")
		}
	}
	fresh, current, err := ReadStateFileInodeAnchoredObserved(next, writer.path, bound)
	if err != nil || current == prior || current.Validate(next, writer.path, bound, fresh, writer.SHA256()) != nil {
		t.Fatalf("fresh read: %v", err)
	}
	cancel()
	if err := current.Validate(next, writer.path, bound, fresh, writer.SHA256()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller: %v", err)
	}
}
