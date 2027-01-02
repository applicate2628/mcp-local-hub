package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManifestCreateWindowsSlotStagePublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	const abandoned = "abandoned.tmp"
	const stage = "current.tmp"
	const final = "manifest.yaml"
	if err := os.WriteFile(filepath.Join(dir, abandoned), []byte("abandoned"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openManifestCreateSlot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	f, id, err := s.CreateStage(ctx, stage)
	if err != nil {
		t.Fatal(err)
	}
	const data = "synthetic manifest"
	want := manifestCreateSlotEntry{Name: stage, Identity: id, Size: int64(len(data)), SHA256: ManifestHashContent([]byte(data))}
	_, writeErr := f.WriteString(data)
	if writeErr != nil {
		t.Fatal(errors.Join(writeErr, f.Close()))
	}
	if consumed, err := s.PublishStageNoReplace(ctx, want, final); consumed || err == nil {
		t.Errorf("open stage writer permitted publication: consumed=%v, err=%v", consumed, err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		entries, err := s.Census(ctx)
		if err != nil || len(entries) != 2 {
			t.Fatalf("census = %v, %v", entries, err)
		}
		for _, entry := range entries {
			if entry.SHA256 != "" || entry.Identity == "" || (entry.Name == stage && (entry.Identity != id || entry.Size != want.Size)) {
				t.Fatalf("census did not preserve metadata-only identity: %v", entry)
			}
		}
	}
	drift := want
	drift.SHA256 = ManifestHashContent([]byte("different"))
	if consumed, err := s.PublishStageNoReplace(ctx, drift, final); consumed || err == nil {
		t.Fatalf("changed stage meaning permitted publication: consumed=%v, err=%v", consumed, err)
	}
	if err := os.WriteFile(filepath.Join(dir, final), []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if consumed, err := s.PublishStageNoReplace(ctx, want, final); consumed || !errors.Is(err, os.ErrExist) {
		t.Fatalf("no-replace collision: consumed=%v, err=%v", consumed, err)
	}
	if raw, _, err := s.ReadManifest(ctx, final); err != nil || string(raw) != "foreign" {
		t.Fatalf("existing final was changed: %q, %v", raw, err)
	}
	if err := os.Remove(filepath.Join(dir, final)); err != nil {
		t.Fatal(err)
	}
	if consumed, err := s.PublishStageNoReplace(ctx, want, final); !consumed || err != nil {
		t.Fatalf("publish: consumed=%v, err=%v", consumed, err)
	}
	want.Name = final
	if raw, observed, err := s.ReadManifest(ctx, final); err != nil || string(raw) != data || observed != want {
		t.Fatalf("final readback: %q, %v, %v", raw, observed, err)
	}
	if _, _, err := s.ReadManifest(ctx, stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published stage was still resolvable: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, abandoned)); err != nil || string(raw) != "abandoned" {
		t.Fatalf("abandoned stage was altered: %q, %v", raw, err)
	}
}

func TestManifestCreateWindowsSlotRefusesForeignCleanupAndParentDrift(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	dir := filepath.Join(root, "slot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := openManifestCreateSlot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	const stage = "current.tmp"
	f, id, err := s.CreateStage(ctx, stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveOwnedStage(ctx, stage, "foreign identity"); err == nil {
		t.Fatal("nonmatching stage identity authorized cleanup")
	}
	if err := s.RemoveOwnedStage(ctx, stage, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, stage)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned stage cleanup not corroborated: %v", err)
	}
	moved := filepath.Join(root, "original")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyBinding(ctx); err == nil {
		t.Fatal("canonical directory replacement was not detected")
	}
	if f, _, err := s.CreateStage(ctx, stage); err == nil {
		t.Fatal(errors.Join(errors.New("directory drift authorized stage creation"), f.Close()))
	}
	for _, path := range []string{dir, moved} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
			t.Fatalf("slot was written after directory drift: %v, %v", entries, err)
		}
	}
}
