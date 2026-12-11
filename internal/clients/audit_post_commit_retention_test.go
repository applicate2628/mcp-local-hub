package clients

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPostCommitPrunePreservesAdvertisedBackup(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	earlier := live + backupSuffixPrefix + "20261130-010101"
	advertised := live + backupSuffixPrefix + "20261203-132901"
	for p, bytes := range map[string]string{live: "new config", earlier: "older bytes", advertised: "pre-install config"} {
		if err := os.WriteFile(p, []byte(bytes), 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(earlier, now.Add(time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := PruneBackupsForBackupPath(advertised, 1); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(advertised)
	if err != nil || string(data) != "pre-install config" {
		t.Fatalf("advertised install preimage disappeared or changed: %q, %v", data, err)
	}
	if _, err := os.Stat(earlier); !os.IsNotExist(err) {
		t.Fatalf("older copy not pruned: %v", err)
	}
}

func TestPostCommitPruneDoesNotPruneWhenAdvertisedBackupMissing(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	retained := []string{live + backupSuffixPrefix + "20261128-010101", live + backupSuffixPrefix + "20261129-010101"}
	for _, p := range retained {
		if err := os.WriteFile(p, []byte("prior"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := PruneBackupsForBackupPath(live+backupSuffixPrefix+"20261203-132901", 1); err != nil {
		t.Fatal(err)
	}
	for _, p := range retained {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unconfirmed backup allowed pruning %s: %v", p, err)
		}
	}
}

func TestPostCommitPruneMultipleAdvertisedBackupsSameSeries(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	a := live + backupSuffixPrefix + "20261203-132901"
	b := live + backupSuffixPrefix + "20261203-132902"
	old := live + backupSuffixPrefix + "20261130-010101"
	for p, content := range map[string]string{a: "before first row", b: "before second row", old: "ordinary backup"} {
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// The current installer calls the helper independently for each advertised path.
	for _, p := range []string{a, b} {
		if err := PruneBackupsForBackupPath(p, 1, a, b); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range map[string]string{a: "before first row", b: "before second row"} {
		actual, err := os.ReadFile(p)
		if err != nil || string(actual) != content {
			t.Fatalf("transaction lost an advertised preimage: %q, %v", actual, err)
		}
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("ordinary backup survived after promises consumed the limit: %v", err)
	}
}

func TestPostCommitPruneReservesWholeSeriesWithinCap(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	old := live + backupSuffixPrefix + "20261130-010101"
	a := live + backupSuffixPrefix + "20261203-132901"
	b := live + backupSuffixPrefix + "20261203-132902"
	for _, path := range []string{old, a, b} {
		if err := os.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{a, b} {
		if err := PruneBackupsForBackupPath(path, 2, a, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{a, b} {
		if b, err := os.ReadFile(path); err != nil || string(b) != path {
			t.Fatalf("lost transaction copy %q: %v", path, err)
		}
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old copy survived despite capacity: %v", err)
	}
}

func TestPostCommitPruneIndependentDirectoryAndConservativeCollision(t *testing.T) {
	for _, collision := range []bool{false, true} {
		name := "distinct"
		if collision {
			name = "equal-folded basename"
		}
		t.Run(name, func(t *testing.T) {
			a := filepath.Join(t.TempDir(), "config.toml"+backupSuffixPrefix+"20261203-132901")
			b := filepath.Join(t.TempDir(), "config.toml"+backupSuffixPrefix+"20261203-132902")
			earlierName := "config.toml" + backupSuffixPrefix + "20261130-010101"
			if collision {
				earlierName = "config.toml" + backupSuffixPrefix + "20261203-132902"
			}
			if collision {
				b = filepath.Join(filepath.Dir(b), strings.ToUpper(filepath.Base(b)))
			}
			unrelated := filepath.Join(filepath.Dir(a), earlierName)
			for _, path := range []string{a, b, unrelated} {
				if err := os.WriteFile(path, []byte(path), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := PruneBackupsForBackupPath(a, 1, a, b); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{a, b} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("lost promise: %v", err)
				}
			}
			_, err := os.Stat(unrelated)
			if collision && err != nil {
				t.Fatalf("matching name was not conservatively retained: %v", err)
			}
			if !collision && !os.IsNotExist(err) {
				t.Fatalf("unrelated older copy survived: %v", err)
			}
		})
	}
}

func TestPostCommitPruneDoesNotPruneWhenSecondaryBackupMissing(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.toml")
	old := live + backupSuffixPrefix + "20261130-010100"
	a := live + backupSuffixPrefix + "20261203-132901"
	b := live + backupSuffixPrefix + "20261203-132902"
	for _, p := range []string{old, a} {
		if err := os.WriteFile(p, []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := PruneBackupsForBackupPath(a, 1, a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("missing secondary promise allowed deletion of fallback: %v", err)
	}
}
