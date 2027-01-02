package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConnectedTrailLauncherResolvesOnlySelectedNVMJunction(t *testing.T) {
	manager := t.TempDir()
	version := filepath.Join(manager, "installs", "33.2.1")
	foreign := t.TempDir()
	for _, dir := range []string{version, foreign} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "trail.exe"), []byte("launcher fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(manager, ".nodejs")
	if err := createJunctionForTest(alias, version); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(alias) })
	selected, nvmAlias, err := connectedTrailLauncher(filepath.Join(alias, "trail.exe"), manager)
	if err != nil || !nvmAlias || !strings.EqualFold(selected, filepath.Join(version, "trail.exe")) {
		t.Fatalf("NVM junction selection = %q, err = %v", selected, err)
	}
	if err := os.Link(selected, filepath.Join(version, "launcher-copy.exe")); err != nil {
		t.Fatal(err)
	}
	if _, err := readConnectedTrailRuntimeFile(t.Context(), selected, connectedTrailAssetOptions{allowShimLinks: nvmAlias}, nil); err != nil {
		t.Fatalf("verified hard-linked NVM shim observation failed: %v", err)
	}
	if _, err := readConnectedTrailRuntimeFile(t.Context(), selected, connectedTrailAssetOptions{}, nil); err == nil {
		t.Fatal("hard-linked launcher was accepted without the NVM shim exception")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := createJunctionForTest(alias, foreign); err != nil {
		t.Fatal(err)
	}
	if _, _, err := connectedTrailLauncher(filepath.Join(alias, "trail.exe"), manager); err == nil {
		t.Fatal("launcher junction to a foreign installation was accepted")
	}
}

func TestConnectedTrailBareLauncherRefusesProjectShadow(t *testing.T) {
	project := t.TempDir()
	shadow := filepath.Join(project, "trail.exe")
	if err := os.WriteFile(shadow, []byte("launcher fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := connectedTrailLauncher("trail.exe", project); err == nil || !strings.Contains(err.Error(), "project directory") {
		t.Fatalf("project-local executable did not refuse the lookup: %v", err)
	}
}

func TestConnectedTrailInputPinAcrossReadLifetimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trail.js")
	contents := []byte("runtime fixture")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	readPin := func() connectedTrailFilePin {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		pin, err := readConnectedTrailRuntimeFile(ctx, path, connectedTrailAssetOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return pin
	}
	original := readPin()
	if current := readPin(); current != original {
		t.Fatal("new read of the same physical file did not match")
	}
	if err := os.Rename(path, path+".prior"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if replaced := readPin(); replaced == original || replaced.digest != original.digest {
		t.Fatal("byte-preserving file replacement was not distinguished")
	}
}

func TestConnectedTrailInstalledPackageReadsPublicAssets(t *testing.T) {
	root := hardenedTempDir(t)
	installation := filepath.Join(root, "node_modules", "@trailhq", "trail-code")
	entry := filepath.Join(installation, filepath.FromSlash(connectedTrailPublicBin))
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		t.Fatal(err)
	}
	selected := connectedTrailPackageSelection{
		node: filepath.Join(root, "node.exe"), git: filepath.Join(root, "git.exe"),
		metadata: filepath.Join(installation, "package.json"),
	}
	for path, contents := range map[string]string{
		selected.node: "synthetic Node file", selected.git: "synthetic Git file", entry: "synthetic entrypoint",
		selected.metadata: `{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"dist/bin/trail.js"}}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		applyFileDACLWithAuthUsersWriteACE(t, path)
	}
	if _, err := readStateFileInodeAnchoredWithStrictPolicy(selected.metadata, func() bool { return false }); !errors.Is(err, ErrDaclOutsideAllowlist) {
		t.Fatalf("private state reader accepted public file permissions: %v", err)
	}
	files, err := observeConnectedTrailPackageFiles(t.Context(), selected)
	if err != nil || files.version != "1.2.3" || files.entry.path != entry || files.metadata.parent == "" || files.metadata.leaf == "" || files.metadata.digest == "" {
		t.Fatalf("public installation file evidence is incomplete: %v", err)
	}
	if err := os.Link(selected.node, filepath.Join(root, "node-copy.exe")); err != nil {
		t.Fatal(err)
	}
	if _, err := observeConnectedTrailPackageFiles(t.Context(), selected); err == nil || !strings.Contains(err.Error(), "single-link") {
		t.Fatalf("hard-linked executable did not refuse installation: %v", err)
	}
}
