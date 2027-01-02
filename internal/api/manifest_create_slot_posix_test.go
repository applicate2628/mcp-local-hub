//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func openPOSIXManifestCreateFixture(t *testing.T) (manifestCreateSlot, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	slot, err := openManifestCreateSlot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := slot.Close(); err != nil {
			t.Error(err)
		}
	})
	return slot, dir
}

func stagePOSIXManifestCreateFixture(t *testing.T, slot manifestCreateSlot, name, body string) manifestCreateSlotEntry {
	t.Helper()
	writer, identity, err := slot.CreateStage(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := writer.WriteString(body)
	if err := errors.Join(writeErr, writer.Sync(), writer.Close()); err != nil {
		t.Fatal(err)
	}
	return manifestCreateSlotEntry{Name: name, Identity: identity, SHA256: ManifestHashContent([]byte(body)), Size: int64(len(body))}
}

func TestPOSIXManifestCreateSlotNoReplaceAndCensus(t *testing.T) {
	slot, dir := openPOSIXManifestCreateFixture(t)
	ctx := context.Background()
	const sibling = ".manifest-create-abandoned.tmp"
	const target = "manifest.yaml"
	if err := os.WriteFile(filepath.Join(dir, sibling), []byte("unowned"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage := stagePOSIXManifestCreateFixture(t, slot, ".manifest-create-owned.tmp", "versioned payload")
	for range 2 {
		entries, err := slot.Census(ctx)
		if err != nil || len(entries) != 2 || entries[0].Name != sibling || entries[0].Identity == "" ||
			entries[0].Size != int64(len("unowned")) || entries[0].SHA256 != "" ||
			entries[1].Name != stage.Name || entries[1].Identity != stage.Identity || entries[1].Size != stage.Size || entries[1].SHA256 != "" {
			t.Fatalf("census returned %+v, %v", entries, err)
		}
	}
	wrong := stage
	wrong.SHA256 = ManifestHashContent([]byte("different"))
	if _, err := slot.PublishStageNoReplace(ctx, wrong, target); err == nil {
		t.Fatal("wrong stage digest published")
	}
	if err := os.WriteFile(filepath.Join(dir, target), []byte("winner"), 0o600); err != nil {
		t.Fatal(err)
	}
	if consumed, err := slot.PublishStageNoReplace(ctx, stage, target); consumed || !errors.Is(err, os.ErrExist) {
		t.Fatalf("collision = (%v, %v), want intact target and retained stage", consumed, err)
	}
	raw, _, err := slot.ReadManifest(ctx, target)
	if err != nil || string(raw) != "winner" {
		t.Fatalf("concurrent winner changed: %q, %v", raw, err)
	}
	if err := os.Remove(filepath.Join(dir, target)); err != nil {
		t.Fatal(err)
	}
	if consumed, err := slot.PublishStageNoReplace(ctx, stage, target); consumed || err != nil {
		t.Fatalf("link publication = (%v, %v)", consumed, err)
	}
	if _, err := slot.Census(ctx); err == nil {
		t.Fatal("census accepted two links to a file")
	}
	if err := slot.RemoveOwnedStage(ctx, stage.Name, stage.Identity); err != nil {
		t.Fatal(err)
	}
	raw, final, err := slot.ReadManifest(ctx, target)
	if err != nil || string(raw) != "versioned payload" || final.Identity != stage.Identity || final.SHA256 != stage.SHA256 ||
		final.Size != stage.Size || final.Name != target {
		t.Fatalf("final verification = %q, %+v, %v", raw, final, err)
	}
	raw, err = os.ReadFile(filepath.Join(dir, sibling))
	if err != nil || string(raw) != "unowned" {
		t.Fatalf("unowned sibling changed: %q, %v", raw, err)
	}
}

func TestPOSIXManifestCreateSlotSettlesOriginalAfterRebind(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "current")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slot, err := openManifestCreateSlot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := slot.Close(); err != nil {
			t.Error(err)
		}
	}()
	stage := stagePOSIXManifestCreateFixture(t, slot, ".stage.tmp", "owned")
	moved := filepath.Join(filepath.Dir(dir), "original")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, stage.Name)
	if err := os.WriteFile(replacement, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := slot.VerifyBinding(ctx); err == nil {
		t.Fatal("replaced slot accepted")
	}
	if _, err := slot.PublishStageNoReplace(ctx, stage, "manifest.yaml"); err == nil {
		t.Fatal("publication followed the replacement slot")
	}
	cancel()
	if err := slot.RemoveOwnedStage(ctx, stage.Name, stage.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(moved, stage.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned stage did not settle in original directory: %v", err)
	}
	raw, err := os.ReadFile(replacement)
	if err != nil || string(raw) != "replacement" {
		t.Fatalf("replacement changed: %q, %v", raw, err)
	}
}

func TestPOSIXManifestCreateSlotRefusesForeignStageAndSymlink(t *testing.T) {
	slot, dir := openPOSIXManifestCreateFixture(t)
	ctx := context.Background()
	stage := stagePOSIXManifestCreateFixture(t, slot, ".stage.tmp", "owned")
	original := filepath.Join(dir, stage.Name)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	cleanupErr := slot.RemoveOwnedStage(ctx, stage.Name, stage.Identity)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if cleanupErr == nil {
		t.Fatal("cleanup accepted a directory writable by other users")
	}
	if err := os.Rename(original, filepath.Join(dir, "moved-stage")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := slot.RemoveOwnedStage(ctx, stage.Name, stage.Identity); err == nil {
		t.Fatal("cleanup accepted a replacement stage")
	}
	if _, err := slot.PublishStageNoReplace(ctx, stage, "manifest.yaml"); err == nil {
		t.Fatal("publication accepted a replacement stage")
	}
	raw, err := os.ReadFile(original)
	if err != nil || string(raw) != "replacement" {
		t.Fatalf("replacement changed: %q, %v", raw, err)
	}

	if err := os.Symlink("moved-stage", filepath.Join(dir, "manifest.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := slot.Census(ctx); err == nil {
		t.Fatal("census accepted a symlink")
	}
	if raw, _, err := slot.ReadManifest(ctx, "manifest.yaml"); raw != nil || err == nil {
		t.Fatalf("final read accepted a symlink: %q, %v", raw, err)
	}
}
