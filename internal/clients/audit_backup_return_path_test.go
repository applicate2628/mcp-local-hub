package clients

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAuditBackupKeepReturnsReadablePreimage(t *testing.T) {
	for _, s := range []struct {
		name   string
		future bool
		limit  int
	}{
		{"ordinary-order", false, 1},
		{"reversed-name-and-mtime", true, 1},
		{"reserve-only-one-retained-slot", true, 2},
		{"zero-disables-prune", true, 0},
	} {
		t.Run(s.name, func(t *testing.T) {
			d := t.TempDir()
			t.Setenv("CODEX_HOME", d)
			adapter, err := NewCodexCLI()
			if err != nil {
				t.Fatal(err)
			}
			live := adapter.ConfigPath()
			sentinel := live + originalSentinelSuffix
			a := live + backupSuffixPrefix + "20000101-090000"
			b := live + backupSuffixPrefix + "20000101-100000"
			for p, data := range map[string]string{live: "current preimage", sentinel: "pristine", a: "older-a", b: "older-b"} {
				if err := os.WriteFile(p, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			older := time.Now().Add(-48 * time.Hour)
			laterThanNew := older.Add(time.Hour)
			if s.future {
				laterThanNew = time.Now().Add(24 * time.Hour)
			}
			if err := os.Chtimes(a, older, older); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(b, laterThanNew, laterThanNew); err != nil {
				t.Fatal(err)
			}
			got, err := adapter.BackupKeep(s.limit)
			if err != nil || got == "" {
				t.Fatalf("no success receipt: %q %v", got, err)
			}
			if data, err := os.ReadFile(got); err != nil || string(data) != "current preimage" {
				t.Fatalf("returned path is not a readable preimage: %v", err)
			}
			if data, err := os.ReadFile(sentinel); err != nil || string(data) != "pristine" {
				t.Fatalf("pristine marker changed: %v", err)
			}
			names, err := filepath.Glob(live + backupSuffixPrefix + "*")
			if err != nil {
				t.Fatal(err)
			}
			names = slices.DeleteFunc(names, func(p string) bool { return p == sentinel })
			want := []string{got}
			if s.limit == 2 {
				want = append(want, b)
			}
			if s.limit == 0 {
				want = append(want, a, b)
			}
			slices.Sort(want)
			if !slices.Equal(names, want) {
				t.Fatalf("wrong retained ordinary set: %v (want %v)", names, want)
			}
		})
	}
}
