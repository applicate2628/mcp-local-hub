package daemon_env_overlay

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/config"
)

func TestDiscoveryIncompleteDefaultInventoryPreservesOverlay(t *testing.T) {
	path := filepath.Join(apitest.HardenedTempDir(t), "overlay.yaml")
	const auto = `\mcp-local-hub-fixture-auto`
	const manual = `\mcp-local-hub-fixture-manual`
	manifests := []*config.ServerManifest{{
		Name:             "fixture",
		RequiredBinaries: []string{"fixture-binary"},
		Daemons:          []config.DaemonSpec{{Name: "auto"}, {Name: "manual"}},
	}}
	err := WriteOverlay(path, func(o *Overlay) error {
		o.Daemons[auto] = DaemonRow{Source: "auto-discovery", Env: map[string]string{"PATH": "previous"}}
		o.Daemons[manual] = DaemonRow{Source: "operator", Env: map[string]string{"PATH": "operator-path"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	newDir := t.TempDir()
	missingDir := t.TempDir()
	binary := "fixture-binary"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if err := os.WriteFile(filepath.Join(newDir, binary), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{newDir, missingDir} {
		err := seedFromDiscovery(t.Context(), manifests, path, nil, "", func() ([]string, error) {
			return []string{dir}, &os.PathError{Op: "readdir", Path: "installation root", Err: os.ErrPermission}
		})
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("incomplete inventory returned %v", err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("incomplete inventory changed existing bytes: %v", err)
		}
	}

	for _, dir := range []string{newDir, missingDir} {
		err := seedFromDiscovery(t.Context(), manifests, path, nil, "", func() ([]string, error) {
			return []string{dir}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		after, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if after.Daemons[manual].Env["PATH"] != "operator-path" {
			t.Fatal("operator PATH changed")
		}
		row, present := after.Daemons[auto]
		if dir == newDir {
			want := newDir + string(os.PathListSeparator) + parentPathToken
			if row.Env["PATH"] != want {
				t.Fatalf("complete refresh produced %q, want %q", row.Env["PATH"], want)
			}
		} else if present {
			t.Fatal("complete empty inventory retained stale automatic PATH")
		}
	}
}
