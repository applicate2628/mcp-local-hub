package api

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/clients"
)

// TestBackupsListFiltersByKind verifies BackupsList classifies entries as
// "original" (sentinel) vs "timestamped".
func TestBackupsListFiltersByKind(t *testing.T) {
	tmp := t.TempDir()
	live := filepath.Join(tmp, ".claude.json")
	_ = os.WriteFile(live, []byte("{}"), 0600)
	_ = os.WriteFile(live+".bak-mcp-local-hub-original", []byte("{}"), 0600)
	_ = os.WriteFile(live+".bak-mcp-local-hub-20260417-150000", []byte("{}"), 0600)
	_ = os.WriteFile(live+".bak-mcp-local-hub-20260417-160000", []byte("{}"), 0600)

	a := NewAPI()
	list, err := a.BackupsListIn(tmp, ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	var origs, ts int
	for _, b := range list {
		if b.Kind == "original" {
			origs++
		}
		if b.Kind == "timestamped" {
			ts++
		}
	}
	if origs != 1 {
		t.Errorf("expected 1 original, got %d", origs)
	}
	if ts != 2 {
		t.Errorf("expected 2 timestamped, got %d", ts)
	}
}

type failingBackupEntry struct {
	os.DirEntry
	err error
}

func (e failingBackupEntry) Info() (os.FileInfo, error) { return nil, e.err }

func TestBackupsListIncompleteInventory(t *testing.T) {
	home := hermeticHome(t)
	a := NewAPI()
	live := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(live+".bak-mcp-local-hub-original", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := a.BackupsList()
	if err != nil || len(rows) != 1 || rows[0].Client != "claude-code" {
		t.Fatalf("missing client directories: rows=%v err=%v", rows, err)
	}

	if err := os.WriteFile(filepath.Join(home, ".codex"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	rows, err = a.BackupsList()
	if err == nil || rows != nil || strings.Contains(err.Error(), home) {
		t.Fatalf("blocked config directory: rows=%v err=%v", rows, err)
	}
}

func TestBackupsListInvalidClientConfigRoot(t *testing.T) {
	home := hermeticHome(t)
	t.Setenv("CODEX_HOME", filepath.Join(home, "missing-config-root"))
	rows, err := NewAPI().BackupsList()
	if err == nil || rows != nil || !strings.Contains(err.Error(), "codex-cli") || strings.Contains(err.Error(), home) {
		t.Fatalf("unresolved client config: rows=%v err=%v", rows, err)
	}
}

func TestBackupsListEntryFailure(t *testing.T) {
	dir := t.TempDir()
	for _, suffix := range []string{"original", "timestamp"} {
		if err := os.WriteFile(filepath.Join(dir, "config.toml.bak-mcp-local-hub-"+suffix), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries[1] = failingBackupEntry{entries[1], os.ErrNotExist}
	rows, err := backupRows(dir, "config.toml", entries)
	if rows != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disappeared matching entry: rows=%v err=%v", rows, err)
	}
}

// TestBackupsCleanKeepsN prunes timestamped backups down to keepN, never
// touches the original sentinel.
func TestBackupsCleanKeepsN(t *testing.T) {
	tmp := t.TempDir()
	live := filepath.Join(tmp, ".claude.json")
	_ = os.WriteFile(live, []byte("{}"), 0600)
	_ = os.WriteFile(live+".bak-mcp-local-hub-original", []byte("orig"), 0600)

	// Create 6 timestamped backups with distinct mtimes.
	base := time.Now().Add(-10 * time.Hour)
	for i := 0; i < 6; i++ {
		p := live + ".bak-mcp-local-hub-" + base.Add(time.Duration(i)*time.Hour).Format("20060102-150405")
		_ = os.WriteFile(p, []byte("bak"), 0600)
		_ = os.Chtimes(p, base.Add(time.Duration(i)*time.Hour), base.Add(time.Duration(i)*time.Hour))
	}

	a := NewAPI()
	removed, err := a.BackupsCleanIn(tmp, ".claude.json", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 3 {
		t.Errorf("expected 3 removed (6 - keepN=3), got %d", len(removed))
	}

	// Original sentinel intact.
	if _, err := os.Stat(live + ".bak-mcp-local-hub-original"); err != nil {
		t.Error("sentinel removed")
	}
}

func TestBackupsCleanInRejectsNegativeKeepN(t *testing.T) {
	tmp := t.TempDir()
	live := filepath.Join(tmp, ".claude.json")
	_ = os.WriteFile(live, []byte("{}"), 0600)

	a := NewAPI()
	_, err := a.BackupsCleanIn(tmp, ".claude.json", -1)
	if err == nil {
		t.Fatal("expected error for negative keepN, got nil")
	}
}

func TestBackupsCleanPreviewRejectsNegativeKeepN(t *testing.T) {
	a := NewAPI()
	_, err := a.BackupsCleanPreview(-1)
	if err == nil {
		t.Fatal("expected error for negative keepN, got nil")
	}
}

func TestRollbackOriginalWriterFailurePreservesLiveBytes(t *testing.T) {
	home := hermeticHome(t)
	live := filepath.Join(home, ".claude.json")
	prior := []byte("{\r\n  \"prior\": true\r\n}\r\n")
	source := []byte("{\r\n  \"original\": true\r\n}\r\n")
	if err := os.WriteFile(live, prior, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live+".bak-mcp-local-hub-original", source, 0600); err != nil {
		t.Fatal(err)
	}

	writer := clients.WriteConfigFile
	t.Cleanup(func() { clients.WriteConfigFile = writer })
	injected := errors.New("injected writer failure before replacement")
	clients.WriteConfigFile = func(path string, data []byte) error {
		if path != live || string(data) != string(source) {
			t.Errorf("unexpected write: path=%q data=%q", path, data)
		}
		return injected
	}

	rows, err := NewAPI().RollbackOriginal()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Client != "claude-code" {
			continue
		}
		got, readErr := os.ReadFile(live)
		if readErr != nil || string(got) != string(prior) || !strings.Contains(row.Err, injected.Error()) || row.Restored != "" {
			t.Fatalf("live bytes=%q, read=%v, result=%+v", got, readErr, row)
		}
		return
	}
	t.Fatal("missing claude-code rollback result")
}
