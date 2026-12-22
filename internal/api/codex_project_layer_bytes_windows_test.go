//go:build windows

package api

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Exercise the same scoped reader on real temporary directories only. Changing
// the directory at one spelling between settled reads must change its ID.
func TestWindowsCodexProjectLayerBytesScope(t *testing.T) {
	root := hardenedTempDir(t)
	gap := filepath.Join(root, "no-codex-dir")
	empty := filepath.Join(gap, "no-config-file")
	cwd := filepath.Join(empty, "working")
	entries, err := allowlistExplicitAccess()
	if err != nil {
		t.Fatal(err)
	}
	writeConfig := func(path, image string) {
		t.Helper()
		parent := filepath.Dir(path)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatal(err)
		}
		applyProtectedDACLFromEntries(t, parent, entries)
		if err := os.WriteFile(path, []byte(image), 0o600); err != nil {
			t.Fatal(err)
		}
		applyProtectedDACLFromEntries(t, path, entries)
	}
	paths := []string{
		filepath.Join(root, ".codex", "config.toml"),
		filepath.Join(gap, ".codex", "config.toml"),
		filepath.Join(empty, ".codex", "config.toml"),
		filepath.Join(cwd, ".codex", "config.toml"),
	}
	const rootImage = "label = \"root\"\n"
	writeConfig(paths[0], rootImage)
	writeConfig(paths[3], "")
	if err := os.Mkdir(filepath.Dir(paths[2]), 0o700); err != nil {
		t.Fatal(err)
	}
	applyProtectedDACLFromEntries(t, filepath.Dir(paths[2]), entries)

	type observation struct{ root, working string }
	check := func(workingDir string, layers []string, expectedPresent []bool) observation {
		t.Helper()
		var got observation
		var expiredRead func(int) ([]byte, bool, error)
		err := withCodexProjectLayerBytes(t.Context(), root, workingDir, layers,
			func(rootID, workingID string, read func(int) ([]byte, bool, error)) error {
				got = observation{rootID, workingID}
				expiredRead = read
				for i, want := range expectedPresent {
					raw, present, err := read(i)
					if err != nil {
						return err
					}
					if present != want || (raw != nil) != want || (i == 0 && string(raw) != rootImage) ||
						(i != 0 && len(raw) != 0) {
						return fmt.Errorf("wrong original image or presence for layer %d", i)
					}
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if expiredRead == nil {
			t.Fatal("scope completed without delivering its original reader")
		}
		if raw, present, err := expiredRead(0); err == nil || raw != nil || present {
			t.Fatal("completed scope still allows a layer read")
		}
		return got
	}
	original := check(cwd, paths, []bool{true, false, false, true})
	if original.root == "" || original.working == "" || original.root == original.working {
		t.Fatal("distinct original directories must both have distinct IDs")
	}
	atRoot := check(root, paths[:1], []bool{true})
	if atRoot.root != original.root || atRoot.working != original.root {
		t.Fatal("root equal to working directory must use the original root ID")
	}
	for _, missing := range []string{filepath.Dir(paths[1]), paths[2]} {
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read changed an absent fixture layer: %v", err)
		}
	}

	// Keep the original object alive under an ordinary sibling name, so a
	// valid native ID cannot be reused by the replacement directory.
	if err := os.Rename(cwd, filepath.Join(empty, "retired-working")); err != nil {
		t.Fatal(err)
	}
	visited := false
	err = withCodexProjectLayerBytes(t.Context(), root, cwd, paths,
		func(string, string, func(int) ([]byte, bool, error)) error {
			visited = true
			return nil
		})
	if err == nil || visited {
		t.Fatal("missing working directory was treated as an optional config layer")
	}
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	replacement := check(cwd, paths, []bool{true, false, false, false})
	if replacement.root != original.root || replacement.working == original.working {
		t.Fatal("working directory ID followed the spelling, not the current object")
	}

	// Only the original config name is selected; duplicate selected IDs alone
	// cannot rule out an additional name for that same file.
	if err := os.Link(paths[0], filepath.Join(filepath.Dir(paths[0]), "fixture-second-name.toml")); err != nil {
		t.Fatal(err)
	}
	readAttempted := false
	err = withCodexProjectLayerBytes(t.Context(), root, root, paths[:1],
		func(_ string, _ string, read func(int) ([]byte, bool, error)) error {
			readAttempted = true
			raw, present, readErr := read(0)
			if raw != nil || present {
				t.Error("two-link project layer returned an image or presence evidence")
			}
			return readErr
		})
	if !readAttempted || !errors.Is(err, ErrIrregularFile) {
		t.Fatalf("two-link project layer must refuse: attempted=%v, err=%v", readAttempted, err)
	}
}
