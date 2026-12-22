//go:build !windows

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWithCodexProjectLayerBytesPOSIX(t *testing.T) {
	// Some systems give the temporary directory an alias. Only the fixture
	// resolves it; the actual observation accepts only the real directory.
	root, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	left, right := filepath.Join(root, "left"), filepath.Join(root, "right")
	missingConfig := filepath.Join(root, "missing-config")
	layer := func(dir string) string { return filepath.Join(dir, ".codex", "config.toml") }
	makeLayerDir := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(layer(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{root, left, missingConfig} {
		makeLayerDir(dir)
	}
	if err := os.Mkdir(right, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, dir := range []string{root, left} {
		if err := os.WriteFile(layer(dir), []byte{byte('a' + i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	getOwner := func(cwd string, expected []string, want []string) (rootID, cwdID string) {
		t.Helper()
		var borrowed []byte
		var escaped func(int) ([]byte, bool, error)
		err := withCodexProjectLayerBytes(ctx, root, cwd, expected, func(rid, wid string, read func(int) ([]byte, bool, error)) error {
			rootID, cwdID, escaped = rid, wid, read
			for i, value := range want {
				image, present, err := read(i)
				if err != nil {
					return err
				}
				if present != (value != "") || string(image) != value || !present && image != nil {
					return fmt.Errorf("unexpected fixture layer at %d (present=%t size=%d)", i, present, len(image))
				}
				for _, b := range borrowed {
					if b != 0 {
						return errors.New("prior borrowed fixture image not wiped")
					}
				}
				borrowed = image
			}
			return nil
		})
		if err != nil || rootID == "" || cwdID == "" || escaped == nil {
			t.Fatalf("project scope did not settle with original identities: %v", err)
		}
		for _, b := range borrowed {
			if b != 0 {
				t.Fatal("last borrowed fixture image not wiped at scope exit")
			}
		}
		if image, present, err := escaped(0); err == nil || present || image != nil {
			t.Fatal("escaped fixture read still has an active scope")
		}
		return rootID, cwdID
	}

	rootID, same := getOwner(root, []string{layer(root)}, []string{"a"})
	leftRoot, leftID := getOwner(left, []string{layer(root), layer(left)}, []string{"a", "b"})
	leftAgainRoot, leftAgainID := getOwner(left, []string{layer(root), layer(left)}, []string{"a", "b"})
	rightRoot, rightID := getOwner(right, []string{layer(root), layer(right)}, []string{"a", ""})
	missingRoot, missingID := getOwner(missingConfig, []string{layer(root), layer(missingConfig)}, []string{"a", ""})
	if rootID != same || rootID != leftRoot || rootID != leftAgainRoot || rootID != rightRoot || rootID != missingRoot ||
		leftID != leftAgainID || leftID == rootID || rightID == rootID || rightID == leftID || missingID == rootID {
		t.Fatal("original root and sibling directory identities did not bind")
	}
	for dir, want := range map[string]string{root: rootID, left: leftID, right: rightID, missingConfig: missingID} {
		var st unix.Stat_t
		if err := unix.Stat(dir, &st); err != nil || codexProjectLayerIdentityPOSIX(observedStateReadPOSIXIdentity(st)) != want {
			t.Fatalf("bound identity is not the known fixture directory: %v", err)
		}
	}
	for _, missing := range []string{filepath.Dir(layer(right)), layer(missingConfig)} {
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("project read created a missing fixture layer: %v", err)
		}
	}

	t.Run("two_links_refuse_physical_proof", func(t *testing.T) {
		file := layer(left)
		other := filepath.Join(filepath.Dir(file), "owned-second-link")
		if err := os.Link(file, other); err != nil {
			t.Fatal(err)
		}
		ordinary, err := readStateFileInodeAnchoredWithStrictPolicyNoAudit(file, func() bool { return true })
		if err != nil || string(ordinary) != "b" {
			t.Fatalf("ordinary read unexpectedly changed: %v", err)
		}
		err = withCodexProjectLayerBytes(ctx, root, left, []string{layer(root), file}, func(_, _ string, read func(int) ([]byte, bool, error)) error {
			if data, present, err := read(0); err != nil || !present || string(data) != "a" {
				return fmt.Errorf("single-linked neighboring layer should still be readable: %v", err)
			}
			data, present, err := read(1)
			if data != nil || present || !errors.Is(err, errCodexProjectLayerNotSingleLinkPOSIX) {
				return fmt.Errorf("linked layer returned data or wrong refusal: %v", err)
			}
			return err
		})
		if !errors.Is(err, errCodexProjectLayerNotSingleLinkPOSIX) {
			t.Fatalf("native proof did not refuse the original two-link file: %v", err)
		}
		for _, path := range []string{file, other} {
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "b" {
				t.Fatalf("proof read did not preserve the two test names and bytes: %v", err)
			}
		}
	})

	// Inspect the same native directory scope used above, not a substitute
	// closer or a process-wide open-descriptor count.
	t.Run("original_directories_closed", func(t *testing.T) {
		var opened []codexProjectLayerDirectoryPOSIX
		cause := errors.New("fixture visitor refused")
		err := withCodexProjectLayerDirectoriesPOSIX(ctx, root, []string{"left"}, func(dirs []codexProjectLayerDirectoryPOSIX) error {
			opened = append(opened, dirs...)
			for _, dir := range dirs {
				var st unix.Stat_t
				if err := unix.Fstat(dir.fd, &st); err != nil || codexProjectLayerIdentityPOSIX(observedStateReadPOSIXIdentity(st)) != dir.identity {
					t.Errorf("held fixture directory did not match recorded identity: %v", err)
				}
			}
			return cause
		})
		if len(opened) != 2 || !errors.Is(err, cause) {
			t.Fatalf("scope did not preserve a visitor error: %v", err)
		}
		for _, dir := range opened {
			var st unix.Stat_t
			err := unix.Fstat(dir.fd, &st)
			if err == nil && codexProjectLayerIdentityPOSIX(observedStateReadPOSIXIdentity(st)) == dir.identity {
				t.Error("the original fixture directory remained live after the scope")
			} else if err != nil && !errors.Is(err, unix.EBADF) {
				t.Errorf("check original fixture directory closure: %v", err)
			}
		}
	})
}
