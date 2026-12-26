package api

import (
	"errors"
	"mcp-local-hub/internal/clients"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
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
				preview, err := a.backupsCleanInImpl(d, filepath.Base(live), 1, true)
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
