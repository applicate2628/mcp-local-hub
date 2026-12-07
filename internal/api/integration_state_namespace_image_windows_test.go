//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func namespacePublisherFixture(t *testing.T, size int) (*windowsIntegrationStateNamespace, PreparedSerenaFile) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "publisher.exe")
	if err := os.WriteFile(path, make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	expected, _, err := qualifyPreparedSerenaFile(t.Context(), path, int64(size))
	if err != nil {
		t.Fatal(err)
	}
	_, bootstrap, err := newStateFileReadBuilder(t.Context(), path, 0).finish(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &windowsIntegrationStateNamespace{bootstrap: bootstrap}
	t.Cleanup(func() {
		if w.publisherImage != nil {
			if _, err := w.publisherImage.closeOnce(); err != nil {
				t.Error(err)
			}
		}
	})
	return w, expected
}

func TestIntegrationStateNamespacePublisherReadsBytesOnce(t *testing.T) {
	const size = 4 << 20
	w, expected := namespacePublisherFixture(t, size)
	// These are native process read-transfer bytes, including cached reads.
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIoCounters")
	readBytes := func() uint64 {
		t.Helper()
		var counters windows.IO_COUNTERS
		if ok, _, err := proc.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&counters))); ok == 0 {
			t.Fatal(err)
		}
		return counters.ReadTransferCount
	}
	start := readBytes()
	if err := w.holdPublisherImage(t.Context(), expected); err != nil {
		t.Fatal(err)
	}
	held := readBytes()
	for range 8 {
		if err := w.validatePublisherImage(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	borrowed := readBytes()
	if held-start < size || borrowed-held >= size {
		t.Fatalf("publisher read bytes: qualification=%d, eight borrows=%d, file=%d", held-start, borrowed-held, size)
	}
	if err := revalidatePreparedSerenaFile(t.Context(), expected); err != nil {
		t.Fatal(err)
	}
	detached := readBytes() - borrowed
	if detached < size {
		t.Fatalf("detached qualification read %d bytes, file=%d", detached, size)
	}
	t.Logf("native read bytes: acquisition=%d eight borrows=%d detached=%d", held-start, borrowed-held, detached)
	if err := os.WriteFile(expected.Path, []byte("changed"), 0600); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatal("retained image admitted a write or returned an unrelated failure", err)
	}
	if err := os.Rename(expected.Path, expected.Path+".moved"); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatal("retained image admitted a rename or returned an unrelated failure", err)
	}
	source := &IntegrationStateNamespaceObservation{platform: w}
	proof, err := source.CloseObserved()
	if err != nil || proof.Validate(source) != nil || !source.Snapshot().OwnHandlesClosed {
		t.Fatal("original publisher handle close", err)
	}
	if err := os.WriteFile(expected.Path, []byte("changed"), 0600); err != nil {
		t.Fatal("file still locked after original close", err)
	}
	if err := revalidatePreparedSerenaFile(t.Context(), expected); err == nil {
		t.Fatal("detached reader accepted changed original bytes")
	}
}

func TestIntegrationStateNamespacePublisherReopensOriginalPath(t *testing.T) {
	w, expected := namespacePublisherFixture(t, 32)
	if err := w.holdPublisherImage(t.Context(), expected); err != nil {
		t.Fatal(err)
	}
	// A DELETE-access handle to the directory is compatible with the retained
	// leaf. The full and borrowed readers must both request a conflicting
	// share on that ancestor during their fresh path walk.
	parent := filepath.Dir(expected.Path)
	h, err := ntOpenStateReadRootMode(parent, windows.DELETE|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		t.Fatal("acquire directory sharing conflict", err)
	}
	other := &serenaTreeHandle{handle: h}
	defer func() {
		if _, err := other.closeOnce(); err != nil {
			t.Error(err)
		}
	}()
	for _, check := range []func() error{
		func() error { return revalidatePreparedSerenaFile(t.Context(), expected) },
		func() error { return w.validatePublisherImage(t.Context()) },
	} {
		err := check()
		if !errors.Is(err, windows.STATUS_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatal("ancestor DELETE access failed to exclude a fresh pathname read", err)
		}
	}
	if _, err := other.closeOnce(); err != nil {
		t.Fatal(err)
	}
	if err := w.validatePublisherImage(t.Context()); err != nil {
		t.Fatal("borrow after original sharing conflict ended", err)
	}
	// Exercise the path binding independently while the original file remains
	// held. A second regular file with the same bytes must have a different ID.
	second := filepath.Join(parent, "second.exe")
	if err := os.WriteFile(second, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	w.publisherFile.Path = second
	if err := w.validatePublisherImage(t.Context()); err == nil {
		t.Fatal("borrow accepted a same-content replacement")
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := createJunctionForTest(link, parent); err != nil {
		t.Fatal(err)
	}
	w.publisherFile.Path = filepath.Join(link, filepath.Base(expected.Path))
	if err := w.validatePublisherImage(t.Context()); err == nil {
		t.Fatal("borrow followed a junction to the original file")
	}
	w.publisherFile = expected
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.validatePublisherImage(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("borrow ignored its canceled context", err)
	}
}

func TestIntegrationStateNamespacePublisherRetainsPartialAcquisition(t *testing.T) {
	w, expected := namespacePublisherFixture(t, 32)
	expected.SHA256 = preparedSerenaHash([]byte("other bytes"))
	if err := w.holdPublisherImage(t.Context(), expected); err == nil || w.publisherImage == nil {
		t.Fatal("failed qualification lost its original handle", err)
	}
	if err := w.validatePublisherImage(t.Context()); err == nil {
		t.Fatal("failed qualification granted a publisher borrow")
	}
	if err := os.WriteFile(expected.Path, []byte("changed"), 0600); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatal("partial acquisition lost file custody before close", err)
	}
	source := &IntegrationStateNamespaceObservation{platform: w}
	proof, err := source.CloseObserved()
	if err != nil || proof.Validate(source) != nil || source.Snapshot().Acquired {
		t.Fatal("partial acquisition close", err)
	}
	if err := os.WriteFile(expected.Path, []byte("changed"), 0600); err != nil {
		t.Fatal("partial acquisition did not release the original image", err)
	}
}

func TestIntegrationStateNamespacePublisherRetainsFailedProbeClose(t *testing.T) {
	w, expected := namespacePublisherFixture(t, 32)
	if err := w.holdPublisherImage(t.Context(), expected); err != nil {
		t.Fatal(err)
	}
	const protectFromClose = 2 // HANDLE_FLAG_PROTECT_FROM_CLOSE
	var protected windows.Handle
	err := withPreparedSerenaPath(t.Context(), expected.Path, false, func(leaf windows.Handle) error {
		if err := windows.SetHandleInformation(leaf, protectFromClose, protectFromClose); err != nil {
			return err
		}
		protected = leaf
		return nil
	})
	if protected != 0 {
		// Only the fixture can remove its deliberate native close protection.
		defer func() {
			if err := windows.SetHandleInformation(protected, protectFromClose, 0); err != nil {
				t.Error(err)
			} else if err := windows.CloseHandle(protected); err != nil {
				t.Error(err)
			}
		}()
	}
	err = w.receivePublisherPathError(err)
	var original *preparedSerenaFileCloseError
	if !errors.As(err, &original) || original.handle != protected || protected == 0 {
		t.Fatal("missing original failed native close", err)
	}
	if err := w.validatePublisherImage(t.Context()); !errors.Is(err, original) {
		t.Fatal("fresh borrow erased uncertain probe close", err)
	}
	source := &IntegrationStateNamespaceObservation{platform: w}
	proof, err := source.CloseObserved()
	again, repeated := source.CloseObserved()
	if !errors.Is(err, original) || !errors.Is(repeated, original) || again != proof || !w.publisherImage.close.Closed {
		t.Fatal("source close lost failed probe or retained publisher", err, repeated)
	}
	if source.Snapshot().OwnHandlesClosed || proof.Validate(source) == nil {
		t.Fatal("failed temporary close certified namespace closure")
	}
}
