package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/scheduler"
)

func TestReconcileHubModeDryRunKeepsMissingStateDirectoryAbsent(t *testing.T) {
	root := t.TempDir()
	neutralizeClientConfigPathEnv(t, root)
	stateDir := filepath.Join(root, "unprovisioned-state")
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
		return &setupFakeScheduler{}, nil
	}))
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", t.TempDir())

	codexPath, err := clients.ConfigPathForName("codex-cli")
	if err != nil {
		t.Fatal(err)
	}
	apitest.HardenedDir(t, filepath.Dir(codexPath))
	const config = "[mcp_servers.mcphub-hub]\nurl = 'http://127.0.0.1:4321/clients/codex-cli/mcp'\n"
	if err := os.WriteFile(codexPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture state dir must be absent before execution: %v", err)
	}

	var output bytes.Buffer
	cmd := newInstallCmdReal()
	cmd.SetArgs([]string{"--reconcile-hub-mode", "--dry-run"})
	cmd.SetOut(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, "Reconcile mode: gate OFF") ||
		!strings.Contains(got, "client=codex-cli  entry=mcphub-hub") {
		t.Fatalf("expected the gate-OFF removal preview for the fixture entry: %q", got)
	}
	if info, err := os.Lstat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry-run changed the missing state directory: info=%v err=%v", info, err)
	}
	if got, err := os.ReadFile(codexPath); err != nil || string(got) != config {
		t.Errorf("dry-run changed the client fixture: got %q, error %v", got, err)
	}
}
