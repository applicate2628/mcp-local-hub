package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
)

func TestRollbackCommandSelectsLatestUnderClientLock(t *testing.T) {
	home := t.TempDir()
	neutralizeClientConfigPathEnv(t, home)
	live := filepath.Join(home, ".claude.json")
	prefix := live + ".bak-mcp-local-hub-"
	for path, content := range map[string]string{
		live: "live", prefix + "original": "original", prefix + "20260101-000000": "earlier",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Publish another same-second backup immediately before acquisition of
	// the client flock. A scan already done outside the lock misses it.
	newest := prefix + "20260101-000000-000000002"
	previous := clients.SecureCreateParentDir
	t.Cleanup(func() { clients.SecureCreateParentDir = previous })
	clients.SecureCreateParentDir = func(dir string) error {
		if dir == home {
			if err := os.WriteFile(newest, []byte("newest\r\n"), 0600); err != nil {
				return err
			}
		}
		return previous(dir)
	}
	var out bytes.Buffer
	cmd := newRollbackCmdReal()
	cmd.SetArgs([]string{})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(live)
	if err != nil || string(data) != "newest\r\n" || !strings.Contains(out.String(), "claude-code restored from "+newest) {
		t.Fatalf("live=%q read=%v output=%q", data, err, out.String())
	}
}

func TestRollbackCommandOriginalRestoresMissingLiveConfig(t *testing.T) {
	home := t.TempDir()
	neutralizeClientConfigPathEnv(t, home)
	live := filepath.Join(home, ".claude.json")
	source := []byte("{\r\n  \"original\": true\r\n}\r\n")
	if err := os.WriteFile(live+".bak-mcp-local-hub-original", source, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live+".bak-mcp-local-hub-20260101-000000", []byte("later"), 0600); err != nil {
		t.Fatal(err)
	}
	// A factory refusal for another client must be visible while this
	// client still completes under its own config lock.
	t.Setenv("CODEX_HOME", filepath.Join(home, "missing-codex-home"))
	var out bytes.Buffer
	cmd := newRollbackCmdReal()
	cmd.SetArgs([]string{"--original"})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(live)
	if err != nil || !bytes.Equal(data, source) || !strings.Contains(out.String(), "Restored claude-code") || !strings.Contains(out.String(), "codex-cli: resolve client config") {
		t.Fatalf("live=%q read=%v output=%q", data, err, out.String())
	}
}
