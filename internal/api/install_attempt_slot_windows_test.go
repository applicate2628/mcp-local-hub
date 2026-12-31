package api

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func windowsInstallAttemptTestPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	h := openWindowsPathForNamespaceTest(t, dir, windows.READ_CONTROL|windows.WRITE_DAC, true)
	if err := errors.Join(setRestrictiveDACL(h), windows.CloseHandle(h)); err != nil {
		t.Fatalf("protect test directory: %v", err)
	}
	return filepath.Join(dir, "attempt.json")
}

func openWindowsInstallAttemptTestSlot(t *testing.T, path string) installAttemptBoundSlot {
	t.Helper()
	slot, err := openInstallAttemptBoundSlot(t.Context(), path)
	if err != nil {
		t.Fatalf("open slot: %v", err)
	}
	t.Cleanup(func() {
		if err := slot.close(); err != nil {
			t.Errorf("close slot: %v", err)
		}
	})
	return slot
}

func TestWindowsInstallAttemptBoundSlotLifecycle(t *testing.T) {
	ctx := t.Context()
	path := windowsInstallAttemptTestPath(t)
	first := openWindowsInstallAttemptTestSlot(t, path)
	second := openWindowsInstallAttemptTestSlot(t, path)

	if _, err := first.readRecord(ctx, 16); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read pristine record: %v", err)
	}
	if err := first.replaceRecord(ctx, []byte("pristine")); err != nil {
		t.Fatalf("publish pristine record: %v", err)
	}
	if identity, acquired, err := first.tryLock(ctx, false); !errors.Is(err, fs.ErrNotExist) || acquired || identity != "" {
		t.Fatalf("existing-only lock on absent leaf: %q, %t, %v", identity, acquired, err)
	}
	if exists, err := second.lockExists(ctx); err != nil || exists {
		t.Fatalf("metadata after refused existing-only open: %t, %v", exists, err)
	}

	identity, acquired, err := first.tryLock(ctx, true)
	decoded, hexErr := hex.DecodeString(identity)
	if err != nil || !acquired || hexErr != nil || len(decoded) != 32 || strings.ToLower(identity) != identity {
		t.Fatalf("lock acquisition or identity: %q, %t, %v", identity, acquired, err)
	}
	if exists, err := second.lockExists(ctx); err != nil || !exists {
		t.Fatalf("metadata probe while first handle holds the lock: %t, %v", exists, err)
	}
	if id, acquired, err := second.tryLock(ctx, true); err != nil || acquired || id != "" {
		t.Fatalf("contender must observe a busy lock without error: %q, %t, %v", id, acquired, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := second.tryLock(cancelled, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled acquisition: %v", err)
	}

	if raw, err := first.readRecord(ctx, 3); err == nil || raw != nil {
		t.Fatalf("over-limit record read: %q, %v", raw, err)
	}
	if raw, err := first.readRecord(ctx, 16); err != nil || string(raw) != "pristine" {
		t.Fatalf("read pristine record: %q, %v", raw, err)
	}
	if err := first.replaceRecord(ctx, []byte("reserved")); err != nil {
		t.Fatalf("publish replacement: %v", err)
	}
	if err := first.close(); err != nil {
		t.Fatalf("release the original handle: %v", err)
	}
	if id, acquired, err := second.tryLock(ctx, false); err != nil || !acquired || id != identity {
		t.Fatalf("next owner must acquire the original lock identity: %q, %t, %v", id, acquired, err)
	}
	if raw, err := second.readRecord(ctx, 16); err != nil || string(raw) != "reserved" {
		t.Fatalf("read the replacement record: %q, %v", raw, err)
	}
	if err := second.close(); err != nil {
		t.Fatalf("release second lock handle: %v", err)
	}
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatalf("remove synthetic established leaf: %v", err)
	}
	recovered := openWindowsInstallAttemptTestSlot(t, path)
	if id, acquired, err := recovered.tryLock(ctx, false); !errors.Is(err, fs.ErrNotExist) || acquired || id != "" {
		t.Fatalf("missing established leaf must stay missing: %q, %t, %v", id, acquired, err)
	}
	if exists, err := recovered.lockExists(ctx); err != nil || exists {
		t.Fatalf("established acquisition recreated a leaf: %t, %v", exists, err)
	}
}

func TestWindowsInstallAttemptBoundSlotFirstWritePreservesWinner(t *testing.T) {
	ctx := t.Context()
	path := windowsInstallAttemptTestPath(t)
	first := openWindowsInstallAttemptTestSlot(t, path)
	second := openWindowsInstallAttemptTestSlot(t, path)
	for _, slot := range []installAttemptBoundSlot{first, second} {
		if _, err := slot.readRecord(ctx, 16); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("both slots must observe pristine absence: %v", err)
		}
	}
	if err := first.replaceRecord(ctx, []byte("winner")); err != nil {
		t.Fatalf("first publication: %v", err)
	}
	if err := second.replaceRecord(ctx, []byte("loser")); err == nil {
		t.Fatal("stale first publication must refuse to overwrite the winner")
	}
	if raw, err := second.readRecord(ctx, 16); err != nil || string(raw) != "winner" {
		t.Fatalf("read the preserved winner: %q, %v", raw, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("record publication left an unexpected temporary: %v, %v", entries, err)
	}
}

func TestWindowsInstallAttemptBoundSlotAnchorsRenamedParent(t *testing.T) {
	ctx := t.Context()
	path := windowsInstallAttemptTestPath(t)
	slot := openWindowsInstallAttemptTestSlot(t, path)
	parent := filepath.Dir(path)
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(parent, moved); err != nil {
		t.Fatalf("move synthetic parent while its handle is retained: %v", err)
	}
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatalf("create decoy parent: %v", err)
	}
	if err := os.WriteFile(path, []byte("decoy"), 0o600); err != nil {
		t.Fatalf("seed decoy record: %v", err)
	}
	if _, err := slot.readRecord(ctx, 16); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("retained parent must be empty: %v", err)
	}
	if err := slot.replaceRecord(ctx, []byte("original")); err != nil {
		t.Fatalf("publish to retained parent: %v", err)
	}
	if _, acquired, err := slot.tryLock(ctx, true); err != nil || !acquired {
		t.Fatalf("create lock only under retained parent: %t, %v", acquired, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "decoy" {
		t.Fatalf("decoy record changed: %q, %v", raw, err)
	}
	movedPath := filepath.Join(moved, filepath.Base(path))
	if raw, err := os.ReadFile(movedPath); err != nil || string(raw) != "original" {
		t.Fatalf("read native publication under original parent: %q, %v", raw, err)
	}
	if exists, err := slot.lockExists(ctx); err != nil || !exists {
		t.Fatalf("find lock leaf under original parent: %t, %v", exists, err)
	}
	if _, err := os.Stat(path + ".lock"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lock leaf escaped into the decoy parent: %v", err)
	}
}
