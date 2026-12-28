package api

import (
	"errors"
	"mcp-local-hub/internal/clients"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestAuditBackupRetentionSelectsOnlySameOwnedTimestampedClass(t *testing.T) {
	for _, mode := range []string{"explicit-preview-and-apply", "automatic-retention"} {
		t.Run(mode, func(t *testing.T) {
			d := t.TempDir()
			live := filepath.Join(d, "config.toml")
			older := live + ".bak-mcp-local-hub-20261203-090000"
			latest := live + ".bak-mcp-local-hub-20261203-100000"
			sentinel := live + ".bak-mcp-local-hub-original"
			notBackup := live + ".bak-mcp-local-hub-manual-note"
			guarded := live + ".mcphub-lsp-checkpoint-unverified"
			signedLookalike := latest + "-+00000002"
			names := []string{live, older, latest, sentinel, notBackup, guarded, signedLookalike}
			stamp := time.Date(2026, time.December, 3, 11, 0, 0, 0, time.UTC)
			for _, p := range names {
				if err := os.WriteFile(p, []byte(filepath.Base(p)), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(p, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "explicit-preview-and-apply" {
				a := NewAPI()
				preview, err := a.BackupsCleanPreviewIn(d, filepath.Base(live), 1)
				if err != nil || !slices.Equal(preview, []string{older}) {
					t.Errorf("preview named wrong class or tie winner: %v %v", preview, err)
				}
				for _, p := range names {
					if _, err := os.Stat(p); err != nil {
						t.Fatalf("preview caused mutation: %v", err)
					}
				}
				removed, err := a.BackupsCleanIn(d, filepath.Base(live), 1)
				if err != nil || !slices.Equal(removed, []string{older}) {
					t.Errorf("apply differs from accepted preview: %v %v", removed, err)
				}
			} else if err := clients.PruneBackupsForBackupPath(latest, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(older); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("older eligible backup survived: %v", err)
			}
			for _, p := range []string{live, latest, sentinel, notBackup, guarded, signedLookalike} {
				b, err := os.ReadFile(p)
				if err != nil || string(b) != filepath.Base(p) {
					t.Errorf("protected fixture changed: %s %v", filepath.Base(p), err)
				}
			}
		})
	}
}

func TestAuditBackupRetentionPreviewLimitsAndReach(t *testing.T) {
	a := NewAPI()
	d := t.TempDir()
	live := filepath.Join(d, "config.toml")
	first := live + ".bak-mcp-local-hub-20261203-101515"
	collision := first + "-000000002"
	name := filepath.Base(live)
	for _, p := range []string{first, collision} {
		if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []struct {
		keep int
		want int
	}{{5, 0}, {0, 2}} {
		got, err := a.BackupsCleanPreviewIn(d, name, v.keep)
		if err != nil || len(got) != v.want {
			t.Fatalf("keep %d: got %v (%v)", v.keep, got, err)
		}
	}
	if got, err := a.BackupsCleanPreviewIn(d, "absent.toml", 0); err != nil || len(got) != 0 {
		t.Fatalf("empty series: %v %v", got, err)
	}
	if _, err := a.BackupsCleanPreviewIn(d, name, -1); err == nil {
		t.Fatal("accepted negative retention")
	}
	if _, err := a.BackupsCleanPreviewIn(d, "nested/config.toml", 0); err == nil {
		t.Fatal("accepted non-leaf live name")
	}
	for _, p := range []string{first, collision} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("preview mutated fixture: %v", err)
		}
	}
}

func TestBackupsCleanInReplansUnderConfigLock(t *testing.T) {
	dir := t.TempDir()
	const liveName = "config.toml"
	live := filepath.Join(dir, liveName)
	older := live + ".bak-mcp-local-hub-20261203-090000"
	latest := live + ".bak-mcp-local-hub-20261203-100000"
	sentinel := live + ".bak-mcp-local-hub-original"
	for _, name := range []string{older, latest, sentinel} {
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := NewAPI()
	preview, err := a.BackupsCleanPreviewIn(dir, liveName, 1)
	if err != nil || !slices.Equal(preview, []string{older}) {
		t.Fatalf("preview: %v, %v", preview, err)
	}
	if _, err := os.Stat(live + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview touched lock: %v", err)
	}
	lock := flock.New(live + ".lock")
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Unlock(); err != nil {
			t.Errorf("cleanup unlock: %v", err)
		}
	})
	var removed []string
	done := make(chan error, 1)
	go func() {
		var cleanErr error
		removed, cleanErr = a.BackupsCleanIn(dir, liveName, 1)
		done <- cleanErr
	}()
	select {
	case err := <-done:
		t.Fatalf("cleanup returned while config lock was held: %v, %v", removed, err)
	case <-time.After(200 * time.Millisecond):
	}
	// A writer changes which file should survive while the cleaner is waiting.
	newStamp := time.Now().Add(time.Hour)
	if err := os.Chtimes(older, newStamp, newStamp); err != nil {
		t.Fatal(err)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || !slices.Equal(removed, []string{latest}) {
		t.Fatalf("locked cleanup: %v, %v", removed, err)
	}
	removed, err = a.BackupsCleanIn(dir, liveName, 0)
	if err != nil || !slices.Equal(removed, []string{older}) {
		t.Fatalf("explicit keep=0: %v, %v", removed, err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel: %v", err)
	}
}

func TestBackupsCleanInFailsClosedWhenConfigLockUnavailable(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	backup := live + ".bak-mcp-local-hub-20261203-090000"
	a := NewAPI()
	if got, err := a.BackupsCleanIn(dir, "config.toml", 0); err != nil || len(got) != 0 {
		t.Fatalf("empty apply: %v, %v", got, err)
	}
	if _, err := os.Stat(live + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty apply touched lock: %v", err)
	}
	if err := os.WriteFile(backup, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(live+".lock", 0700); err != nil {
		t.Fatal(err)
	}
	got, err := a.BackupsCleanIn(dir, "config.toml", 0)
	if err == nil || len(got) != 0 {
		t.Fatalf("unavailable lock: %v, %v", got, err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("cleanup exposed config directory: %v", err)
	}
	if b, err := os.ReadFile(backup); err != nil || string(b) != "fixture" {
		t.Fatalf("backup changed after lock failure: %q, %v", b, err)
	}
}
