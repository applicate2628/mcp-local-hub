package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecureCreateCodexProjectProfileRefusesGlobalConfigOverlap(t *testing.T) {
	for _, mode := range []string{"default home", "configured home", "physical alias"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, ".codex")
			if mode == "default home" {
				t.Setenv("CODEX_HOME", "")
				t.Setenv("USERPROFILE", root)
				t.Setenv("HOME", root)
			} else {
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				home := parent
				if mode == "physical alias" {
					home = filepath.Join(t.TempDir(), "alias")
					if err := os.Symlink(parent, home); err != nil {
						t.Skipf("symlink support unavailable: %v", err)
					}
				}
				t.Setenv("CODEX_HOME", home)
			}
			selector, err := ProjectBindingSelector(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := SecureCreateCodexProjectProfile(t.Context(), root, selector, []byte("profile")); err == nil || !strings.Contains(err.Error(), "overlaps the global Codex config") {
				t.Fatalf("global config overlap outcome: %v", err)
			}
			path := filepath.Join(parent, "config.toml")
			if mode == "default home" {
				path = parent
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("global config destination changed at %s: %v", path, err)
			}
		})
	}
}

func TestSecureCreateCodexProjectProfileRefusesReplacedProjectRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	selector, err := ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	original := root + "-original"
	if err := os.Rename(root, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := SecureCreateCodexProjectProfile(t.Context(), root, selector, []byte("profile")); err == nil {
		t.Fatal("accepted a replacement project directory with the old selector")
	}
	for _, path := range []string{root, original} {
		if _, err := os.Lstat(filepath.Join(path, ".codex")); !os.IsNotExist(err) {
			t.Fatalf("project directory changed at %s: %v", path, err)
		}
	}
}

func TestSecureCreateCodexProjectProfileRefusesConfigLinks(t *testing.T) {
	for _, linkDir := range []bool{true, false} {
		name := "file"
		if linkDir {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			root, target := t.TempDir(), t.TempDir()
			foreign := filepath.Join(target, "config.toml")
			if err := os.WriteFile(foreign, []byte("user config"), 0600); err != nil {
				t.Fatal(err)
			}
			link, dest := filepath.Join(root, ".codex"), target
			if !linkDir {
				if err := os.Mkdir(link, 0700); err != nil {
					t.Fatal(err)
				}
				link, dest = filepath.Join(link, "config.toml"), foreign
			}
			if err := os.Symlink(dest, link); err != nil {
				t.Skipf("symlink support unavailable: %v", err)
			}
			selector, err := ProjectBindingSelector(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := SecureCreateCodexProjectProfile(t.Context(), root, selector, []byte("profile")); err == nil {
				t.Fatalf("accepted project .codex %s symlink", name)
			}
			if after, err := os.Readlink(link); err != nil || after != dest {
				t.Fatalf("existing link changed: target=%q err=%v", after, err)
			}
			if after, err := os.ReadFile(foreign); err != nil || string(after) != "user config" {
				t.Fatalf("foreign file changed: bytes=%q err=%v", after, err)
			}
		})
	}
}

func TestSecureCreateClientConfigIfMissingKeepsExistingFile(t *testing.T) {
	root := t.TempDir()
	selector, err := ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SecureCreateCodexProjectProfile(t.Context(), root, selector, []byte("profile")); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, ".codex")
	path := filepath.Join(parent, "regular-file")
	if created, err := SecureCreateClientConfigIfMissing(path, []byte("original")); err != nil || !created {
		t.Fatalf("create new file: created=%v err=%v", created, err)
	}
	if created, err := SecureCreateClientConfigIfMissing(path, []byte("replacement")); err != nil || created {
		t.Fatalf("repeat existing file: created=%v err=%v", created, err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != "original" {
		t.Fatalf("existing file changed: bytes=%q err=%v", after, err)
	}
	if created, err := SecureCreateClientConfigIfMissing(parent, []byte("replacement")); err == nil || created {
		t.Fatalf("accepted existing directory: created=%v err=%v", created, err)
	}
}
