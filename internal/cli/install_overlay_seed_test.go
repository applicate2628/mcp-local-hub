package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/daemon_env_overlay"
	"mcp-local-hub/internal/config"
)

// TestSeedOverlayFromDiscoveryWritesAutoDiscoveryRow seeds a synthetic
// temp dir with one fake binary and a fabricated global manifest
// declaring RequiredBinaries: [clangd]. The seeder must write an
// overlay row keyed by the canonical SupervisorDaemon.TaskName
// (\mcp-local-hub-clangd-default) with source: auto-discovery and a
// Path env value that joins the bin dir to ${parent_path} via the
// OS-correct PathListSeparator.
func TestSeedOverlayFromDiscoveryWritesAutoDiscoveryRow(t *testing.T) {
	binDir := apitest.HardenedTempDir(t)
	binName := "clangd"
	if runtime.GOOS == "windows" {
		binName = "clangd.exe"
	}
	binPath := filepath.Join(binDir, binName)
	if err := os.WriteFile(binPath, []byte{0x4d, 0x5a}, 0o755); err != nil {
		t.Fatalf("seed fake binary: %v", err)
	}

	manifest := &config.ServerManifest{
		Name:             "clangd",
		Kind:             "global",
		Transport:        "stdio-bridge",
		Command:          "clangd",
		RequiredBinaries: []string{"clangd"},
	}

	stateDir := apitest.HardenedTempDir(t)
	overlayPath := filepath.Join(stateDir, "daemon-env-overrides.yaml")

	ctx := context.Background()
	err := daemon_env_overlay.SeedFromDiscovery(ctx, []*config.ServerManifest{manifest},
		overlayPath, []string{binDir}, "")
	if err != nil {
		t.Fatalf("seedOverlayFromDiscovery: %v", err)
	}

	ov, err := daemon_env_overlay.Load(overlayPath)
	if err != nil {
		t.Fatalf("load overlay: %v", err)
	}
	wantKey := `\mcp-local-hub-clangd-default`
	row, ok := ov.Daemons[wantKey]
	if !ok {
		got := make([]string, 0, len(ov.Daemons))
		for k := range ov.Daemons {
			got = append(got, k)
		}
		t.Fatalf("missing key %q in overlay; got %v", wantKey, got)
	}
	if row.Source != "auto-discovery" {
		t.Fatalf("Source = %q, want auto-discovery", row.Source)
	}
	// Auto-discovery rows MUST use the uppercase "PATH" key — POSIX
	// merges by exact case in mergeDaemonEnv (supervise.go:1664), so a
	// `Path` key would fail to override the parent's `PATH`. Bot review
	// PR #222 P1 finding (install_overlay_seed.go:199).
	gotPath, ok := row.Env["PATH"]
	if !ok {
		got := make([]string, 0, len(row.Env))
		for k := range row.Env {
			got = append(got, k)
		}
		t.Fatalf("env missing PATH key (got keys: %v)", got)
	}
	if !strings.Contains(gotPath, binDir) {
		t.Fatalf("PATH %q should contain binDir %q", gotPath, binDir)
	}
	if !strings.Contains(gotPath, "${parent_path}") {
		t.Fatalf("PATH %q should include ${parent_path} token", gotPath)
	}
	wantSep := string(os.PathListSeparator)
	if !strings.Contains(gotPath, wantSep+"${parent_path}") {
		t.Fatalf("PATH %q should join binDir to ${parent_path} via OS separator %q", gotPath, wantSep)
	}
}

// TestSeedOverlayFromDiscoveryPreservesOperatorRow seeds a temp overlay
// with an existing source: operator row and verifies that running the
// seeder against the same task name LEAVES that row untouched (CAS).
func TestSeedOverlayFromDiscoveryPreservesOperatorRow(t *testing.T) {
	binDir := apitest.HardenedTempDir(t)
	binName := "clangd"
	if runtime.GOOS == "windows" {
		binName = "clangd.exe"
	}
	if err := os.WriteFile(filepath.Join(binDir, binName), []byte{0x4d, 0x5a}, 0o755); err != nil {
		t.Fatalf("seed binary: %v", err)
	}

	stateDir := apitest.HardenedTempDir(t)
	overlayPath := filepath.Join(stateDir, "daemon-env-overrides.yaml")

	// Pre-seed an operator row.
	const operatorPath = "C:/operator/custom/bin"
	pre := daemon_env_overlay.WriteOverlay(overlayPath, func(o *daemon_env_overlay.Overlay) error {
		o.Daemons[`\mcp-local-hub-clangd-default`] = daemon_env_overlay.DaemonRow{
			Env:    map[string]string{"Path": operatorPath},
			Source: "operator",
		}
		return nil
	})
	if pre != nil {
		t.Fatalf("pre-seed operator row: %v", pre)
	}

	manifest := &config.ServerManifest{
		Name:             "clangd",
		Kind:             "global",
		Transport:        "stdio-bridge",
		Command:          "clangd",
		RequiredBinaries: []string{"clangd"},
	}

	err := daemon_env_overlay.SeedFromDiscovery(context.Background(),
		[]*config.ServerManifest{manifest}, overlayPath, []string{binDir}, "")
	if err != nil {
		t.Fatalf("seedOverlayFromDiscovery: %v", err)
	}

	ov, err := daemon_env_overlay.Load(overlayPath)
	if err != nil {
		t.Fatalf("load overlay: %v", err)
	}
	row := ov.Daemons[`\mcp-local-hub-clangd-default`]
	if row.Source != "operator" {
		t.Fatalf("Source = %q, want operator (CAS must preserve)", row.Source)
	}
	if row.Env["Path"] != operatorPath {
		t.Fatalf("Path = %q, want %q (operator row must be unchanged)", row.Env["Path"], operatorPath)
	}
}

func TestSeedDiscoveryMultipleDirectories(t *testing.T) {
	a, b := apitest.HardenedTempDir(t), apitest.HardenedTempDir(t)
	for name, dir := range map[string]string{"alpha": a, "beta": b, "another": a} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, names := range [][]string{{"alpha", "another", "beta"}, {"beta", "alpha", "another"}} {
		path := filepath.Join(apitest.HardenedTempDir(t), "daemon-env-overrides.yaml")
		manifest := &config.ServerManifest{Name: "test", RequiredBinaries: names}
		if err := daemon_env_overlay.SeedFromDiscovery(context.Background(), []*config.ServerManifest{manifest}, path, []string{a, b}, ""); err != nil {
			t.Fatal(err)
		}
		ov, err := daemon_env_overlay.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		got := ov.Daemons[`\mcp-local-hub-test-default`].Env["PATH"]
		want := strings.Join([]string{a, b, "${parent_path}"}, string(os.PathListSeparator))
		if got != want {
			t.Errorf("%v: got %q, want %q", names, got, want)
		}
	}
}

func TestDiscoveryCancelledLeavesOverlayAbsent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := filepath.Join(apitest.HardenedTempDir(t), overlayBaseName)
	m := &config.ServerManifest{Name: "test", RequiredBinaries: []string{"fixture-tool"}}
	err := daemon_env_overlay.SeedFromDiscovery(ctx, []*config.ServerManifest{m}, path, []string{t.TempDir()}, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("scan returned %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled scan created overlay: %v", err)
	}
}

func TestDiscoveryAllMissingReconcilesOnlySelectedAutoPath(t *testing.T) {
	path := filepath.Join(apitest.HardenedTempDir(t), overlayBaseName)
	const key = `\mcp-local-hub-test-target`
	const other = `\mcp-local-hub-test-other`
	m := &config.ServerManifest{Name: "test", RequiredBinaries: []string{"missing"}, Daemons: []config.DaemonSpec{{Name: "target"}, {Name: "other"}}}
	// An empty first scan has no previous automatic value to remove.
	if err := daemon_env_overlay.SeedFromDiscovery(t.Context(), []*config.ServerManifest{m}, path, []string{t.TempDir()}, "target"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty scan created an overlay: %v", err)
	}
	for _, tc := range []struct {
		name, source string
		extra        bool
	}{{"automatic", "auto-discovery", false}, {"unrelated_env", "auto-discovery", true}, {"operator", "operator", false}, {"unlabelled", "", false}} {
		t.Run(tc.name, func(t *testing.T) {
			err := daemon_env_overlay.WriteOverlay(path, func(o *daemon_env_overlay.Overlay) error {
				env := map[string]string{"PATH": "stale"}
				if tc.extra {
					env["EXTRA"] = "keep"
				}
				o.Daemons[key] = daemon_env_overlay.DaemonRow{Source: tc.source, Env: env}
				o.Daemons[other] = daemon_env_overlay.DaemonRow{Source: "auto-discovery", Env: map[string]string{"PATH": "other"}}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			scan := func(ctx context.Context) error {
				return daemon_env_overlay.SeedFromDiscovery(ctx, []*config.ServerManifest{m}, path, []string{t.TempDir()}, "target")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := scan(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if before, err := daemon_env_overlay.Load(path); err != nil || before.Daemons[key].Env["PATH"] != "stale" {
				t.Fatalf("cancelled scan changed overlay: %v", err)
			}
			if err := scan(context.Background()); err != nil {
				t.Fatal(err)
			}
			after, err := daemon_env_overlay.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if after.Daemons[other].Env["PATH"] != "other" {
				t.Fatal("unselected daemon changed")
			}
			row, present := after.Daemons[key]
			switch {
			case tc.source != "auto-discovery":
				if row.Env["PATH"] != "stale" || row.Source != tc.source {
					t.Fatal("operator override changed")
				}
			case tc.extra:
				if len(row.Env) != 1 || row.Env["EXTRA"] != "keep" {
					t.Fatalf("unexpected auto row: %+v", row)
				}
			case present:
				t.Fatalf("stale auto row: %+v", row)
			}
		})
	}
}

func TestDiscoveryPreservesUnlabelledPathOnHitAndFailedScan(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fixture"), []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(apitest.HardenedTempDir(t), overlayBaseName)
	const manual = `\mcp-local-hub-test-manual`
	const fresh = `\mcp-local-hub-test-new`
	m := &config.ServerManifest{Name: "test", RequiredBinaries: []string{"fixture"}, Daemons: []config.DaemonSpec{{Name: "manual"}, {Name: "new"}}}
	if err := daemon_env_overlay.WriteOverlay(path, func(o *daemon_env_overlay.Overlay) error {
		o.Daemons[manual] = daemon_env_overlay.DaemonRow{Env: map[string]string{"PATH": "hand-authored"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	scan := func(hints []string) error {
		return daemon_env_overlay.SeedFromDiscovery(t.Context(), []*config.ServerManifest{m}, path, hints, "")
	}
	if err := scan([]string{bin}); err != nil {
		t.Fatal(err)
	}
	ov, err := daemon_env_overlay.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if row := ov.Daemons[manual]; row.Env["PATH"] != "hand-authored" || row.Source != "" {
		t.Errorf("unlabelled manual PATH claimed on hit: %+v", row)
	}
	auto := ov.Daemons[fresh]
	if auto.Source != "auto-discovery" || auto.Env["PATH"] != bin+string(os.PathListSeparator)+"${parent_path}" {
		t.Fatalf("new row = %+v", auto)
	}
	// NUL makes Stat fail independently of the current user's privileges.
	if err := scan([]string{bin + "\x00"}); err == nil {
		t.Error("failed scan reported success")
	}
	after, err := daemon_env_overlay.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Daemons[fresh].Env["PATH"]; got != auto.Env["PATH"] {
		t.Fatalf("failed scan removed PATH: %q", got)
	}
}
