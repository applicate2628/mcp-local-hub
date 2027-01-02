package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectedTrailNVMShimSelectsPhysicalRuntime(t *testing.T) {
	manager := t.TempDir()
	installs := filepath.Join(manager, "installs")
	shim := filepath.Join(manager, ".shim")
	project := t.TempDir()
	version := filepath.Join(installs, "v23.15.8")
	installation := filepath.Join(version, "node_modules", "@trailhq", "trail-code")
	entry := filepath.Join(installation, filepath.FromSlash(connectedTrailPublicBin))
	gitRoot := filepath.Join(manager, "Git")
	git := filepath.Join(gitRoot, "cmd", "git.exe")
	for _, dir := range []string{shim, filepath.Dir(entry), filepath.Join(installs, "v41.2.0"), filepath.Dir(git)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	launcher := filepath.Join(shim, "trail.exe")
	selected := connectedTrailPackageSelection{
		node: filepath.Join(version, "node.exe"), metadata: filepath.Join(installation, "package.json"),
		gitRoot: gitRoot,
	}
	for path, contents := range map[string]string{
		launcher: "NVM shim", filepath.Join(version, "trail.cmd"): "npm launcher",
		selected.node: "Node image", git: "Git image", entry: "Trail entrypoint",
		selected.metadata: `{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"dist/bin/trail.js"}}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(launcher, filepath.Join(shim, "nvm-shim.exe")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(manager, ".nodejs")
	if err := createJunctionForTest(alias, shim); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(alias) })
	command := filepath.Join(alias, "trail.exe")
	preferences := connectedTrailNVMPreferences{installRoot: installs, activeVersion: "23.15.8"}
	readNVM := func() (connectedTrailNVMPreferences, error) { return preferences, nil }
	legacy, err := connectedTrailLauncher(t.Context(), command, project, readNVM)
	if err != nil || !strings.EqualFold(legacy.root, version) || !strings.EqualFold(legacy.launcher, launcher) || !legacy.nvmLauncher {
		t.Fatalf("NVM shim selection = %+v, err = %v", legacy, err)
	}
	selected.legacy = legacy
	files, err := observeConnectedTrailPackageFiles(t.Context(), selected)
	if err != nil || files.node.path != selected.node || files.launcher.path != launcher || files.entry.path != entry {
		t.Fatalf("physical runtime and shim did not bind separately: %+v, %v", files, err)
	}

	preferences.activeVersion = "41.2.0"
	current, err := connectedTrailLauncher(t.Context(), command, project, readNVM)
	if err != nil || current == legacy || !strings.EqualFold(current.root, filepath.Join(installs, "v41.2.0")) || current.launcher != legacy.launcher {
		t.Fatalf("changed NVM selector did not change the runtime selection: %+v, err = %v", current, err)
	}
	for _, tc := range []struct {
		root, version, errorText string
	}{
		{installs, "", "active version is not exact"},
		{installs, "latest", "active version is not exact"},
		{installs, `..\41.2.0`, "active version is not exact"},
		{installs, "100.2.0", "active version directory is missing or redirected"},
		{filepath.Join(project, "installs"), "41.2.0", "install root does not match"},
	} {
		preferences = connectedTrailNVMPreferences{installRoot: tc.root, activeVersion: tc.version}
		if _, err := connectedTrailLauncher(t.Context(), command, project, readNVM); err == nil || !strings.Contains(err.Error(), tc.errorText) {
			t.Errorf("invalid selector %q at %q returned %v, want %q", tc.version, tc.root, err, tc.errorText)
		}
	}
}

func TestConnectedTrailNVMShimRejectsAmbiguousAutoUse(t *testing.T) {
	manager := t.TempDir()
	installs := filepath.Join(manager, "installs")
	ancestor := t.TempDir()
	project := filepath.Join(ancestor, "project")
	for _, dir := range []string{project, filepath.Join(installs, "v28.0.0")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker := ".test-nvm-" + filepath.Base(filepath.Dir(ancestor))
	preferences := connectedTrailNVMPreferences{
		installRoot: installs, activeVersion: "28.0.0", autoUse: true, autoDetect: []string{marker},
	}
	readNVM := func() (connectedTrailNVMPreferences, error) { return preferences, nil }
	selectRoot := func() error {
		_, _, _, err := selectConnectedTrailNVMShimRoot(t.Context(), manager, project, readNVM)
		return err
	}
	if err := selectRoot(); err != nil {
		t.Fatalf("enabled AutoUse with absent markers refused the active version: %v", err)
	}
	for _, dir := range []string{project, ancestor} {
		path := filepath.Join(dir, marker)
		if err := os.WriteFile(path, []byte("not parsed by discovery"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := selectRoot(); err == nil || !strings.Contains(err.Error(), "global selection ambiguous") {
			t.Errorf("AutoUse marker at %q did not refuse the active version: %v", dir, err)
		}
		preferences.autoUse = false
		if err := selectRoot(); err != nil {
			t.Fatalf("disabled AutoUse marker affected the active version: %v", err)
		}
		preferences.autoUse = true
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	preferences.autoDetect = []string{`..\marker`}
	if err := selectRoot(); err == nil || !strings.Contains(err.Error(), "marker name is unsupported") {
		t.Fatalf("unsafe AutoUse marker name did not refuse the active version: %v", err)
	}
}
