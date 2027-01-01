package api

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-local-hub/internal/config"
)

func TestKiCadInstallProbeRecognizesOnlyPublishedLayout(t *testing.T) {
	curated := curatedKiCadEntryForTest(t)
	if kiCadMarketplaceInstallGlob(curated) == "" {
		t.Fatal("live V2 KiCad entry was not recognized")
	}
	for _, tc := range []struct {
		id      string
		pattern string
		want    bool
	}{
		{"kicad", `C:\Program Files\KiCad\[1-9][0-9]*\bin\kicad-cli.exe`, true},
		{"kicad", `C:/Program Files/kicad/[1-9][0-9]*/Bin/KiCad-CLI.exe`, true},
		{"unrelated", `C:\Program Files\KiCad\[1-9][0-9]*\bin\kicad-cli.exe`, false},
		{"kicad", `D:/Program Files/kicad/[1-9][0-9]*/Bin/KiCad-CLI.exe`, true},
		{"kicad", `C:\KiCad\[1-9][0-9]*\bin\kicad-cli.exe`, false},
		{"kicad", `C:Program Files\KiCad\[1-9][0-9]*\bin\kicad-cli.exe`, false},
		{"kicad", `C:\Program Files\Other\[1-9][0-9]*\bin\kicad-cli.exe`, false},
		{"kicad", `C:\Program Files\KiCad\9*\bin\kicad-cli.exe`, true},
		{"kicad", `C:\Program Files\KiCad\[9*\bin\kicad-cli.exe`, false},
		{"kicad", `C:\Program Files\KiCad\other\9*\bin\kicad-cli.exe`, false},
		{"kicad", `C:\Program Files\KiCad\[1-9][0-9]*\other\kicad-cli.exe`, false},
		{"kicad", `C:\Program Files\KiCad\[1-9][0-9]*\bin\other.exe`, false},
		{"kicad", `\\host\share\Program Files\KiCad\[1-9][0-9]*\bin\kicad-cli.exe`, false},
	} {
		entry := *curated
		entry.ID = tc.id
		entry.InstallProbe = &CatalogAvailabilityProbe{FileGlobs: []string{tc.pattern}}
		if got := kiCadMarketplaceInstallGlob(&entry) != ""; got != tc.want {
			t.Errorf("KiCad glob for entry %q and pattern %q = %t, want %t", tc.id, tc.pattern, got, tc.want)
		}
	}
}

func TestKiCadInstallProbeProgramFolderCandidates(t *testing.T) {
	const selector = "[1-9][0-9]*"
	root := filepath.Join(t.TempDir(), "Programs [Local]")
	versions := map[string]string{}
	readVersion := func(path string) string {
		t.Helper()
		version, ok := versions[path]
		if !ok {
			t.Fatalf("unexpected executable version read at %q", path)
		}
		return version
	}
	if kiCadInstallInProgramFolder(root, selector, readVersion) != "" {
		t.Fatal("absent Programs folder satisfied the probe")
	}
	writeKiCadInstallMarker(t, filepath.Join(root, "KiCad", "9.0"))
	writeKiCadInstallMarker(t, filepath.Join(root, "KiCad", "10-preview"))
	// Even a supported version result must not admit a DLL with the expected name.
	dll := writeKiCadInstallImage(t, filepath.Join(root, "KiCad", "10.0"), true)
	versions[dll] = "12"
	directory := filepath.Join(root, "KiCad", "11.0", "bin", kiCadExecutable)
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	writeKiCadInstallMarker(t, filepath.Join(root, "Other", "10.0"))
	versions[writeKiCadInstallMarker(t, filepath.Join(root, "KiCad", "12.0"))] = "9"
	versions[writeKiCadInstallMarker(t, filepath.Join(root, "KiCad", "13.0"))] = ""
	if got := kiCadInstallInProgramFolder(root, selector, readVersion); got != "" {
		t.Fatalf("an inadmissible candidate satisfied the probe: %q", got)
	}
	want := writeKiCadInstallMarker(t, filepath.Join(root, "KiCad", "99.0"))
	versions[want] = "10"
	if got := kiCadInstallInProgramFolder(root, selector, readVersion); got != want {
		t.Fatalf("supported executable with different folder metadata: got %q, want %q", got, want)
	}
}

func TestKiCadInstallProbeRegisteredCandidates(t *testing.T) {
	const selector = "[1-9][0-9]*"
	root := filepath.Join(t.TempDir(), "Custom [KiCad] root")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if kiCadRegisteredMarker(selector, "10", "10.0.7", root, func(string) string { return "12" }) != "" {
		t.Fatal("registration with a missing marker passed")
	}
	marker := writeKiCadInstallMarker(t, root)
	for _, tc := range []struct {
		name, key, version, root, executableVersion string
		want                                        bool
	}{
		{"custom-root", "KiCad 10.0", "10.0.7", filepath.ToSlash(root) + "/", "12", true},
		{"old-executable", "KiCad 10.0", "10.0.7", root, "9", false},
		{"nonversioned-executable", "KiCad 10.0", "10.0.7", root, "", false},
		{"old", "KiCad 9.0", "9.0.8", root, "12", false},
		{"other-product", "Other KiCad 10.0", "10.0.7", root, "12", false},
		{"wrong-version", "KiCad 11.0", "10.0.7", root, "12", false},
		{"empty-version", "KiCad 10.0", "", root, "12", false},
		{"invalid-version", "KiCad 10.0", "10..7", root, "12", false},
		{"empty-root", "KiCad 10.0", "10.0.7", "", "12", false},
		{"relative-root", "KiCad 10.0", "10.0.7", `KiCad\10.0`, "12", false},
		{"unc-root", "KiCad 10.0", "10.0.7", `\\host\share\KiCad`, "12", false},
		{"traversal", "KiCad 10.0", "10.0.7", root + `\bin\..`, "12", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readVersion := func(path string) string {
				t.Helper()
				if path != marker {
					t.Fatalf("unexpected executable version read at %q", path)
				}
				return tc.executableVersion
			}
			path := kiCadRegisteredMarker(selector, kiCadUninstallKeyMajor(tc.key), tc.version, tc.root, readVersion)
			if got := path != ""; got != tc.want {
				t.Errorf("registered KiCad marker = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestKiCadInstallRejectsNonversionedAutomaticMarker(t *testing.T) {
	const selector = "[1-9][0-9]*"
	programs := t.TempDir()
	installRoot := filepath.Join(programs, "KiCad", "10.0")
	marker := filepath.Join(installRoot, "bin", kiCadExecutable)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("ordinary file, not a versioned executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if !kiCadUsableMarker(marker) || kiCadExecutableVersion(marker) != "" {
		t.Fatal("fixture must be an ordinary local marker without a product version")
	}
	if got := kiCadInstallInProgramFolder(programs, selector, kiCadExecutableVersion); got != "" {
		t.Errorf("program-folder probe accepted nonversioned marker %q", got)
	}
	if got := kiCadRegisteredMarker(selector, "10", "10.0", installRoot, kiCadExecutableVersion); got != "" {
		t.Errorf("registry probe accepted nonversioned marker %q", got)
	}
	entry := &MarketplaceEntry{Env: map[string]string{kiCadCLIEnvironment: marker}}
	glob := filepath.Join(programs, "KiCad", selector, "bin", kiCadExecutable)
	binding, reason := resolveKiCadMarketplaceInstall(entry, glob)
	if binding.path != "" || !strings.Contains(reason, "override "+kiCadCLIEnvironment) {
		t.Fatalf("the same nonversioned file as an explicit override: bound %q, reason %q", binding.path, reason)
	}
}

func TestKiCadInstallExplicitVersionGateDoesNotFallBack(t *testing.T) {
	const selector = "[1-9][0-9]*"
	programs := t.TempDir()
	auto := writeKiCadInstallMarker(t, filepath.Join(programs, "KiCad", "11.0"))
	explicit := writeKiCadInstallMarker(t, t.TempDir())
	glob := filepath.Join(programs, "KiCad", selector, "bin", kiCadExecutable)
	if got := kiCadInstallInProgramFolder(programs, selector, func(string) string { return "12" }); got != auto {
		t.Fatalf("fixture lacks a supported automatic candidate: %q", got)
	}
	entry := &MarketplaceEntry{Env: map[string]string{kiCadCLIEnvironment: explicit}}
	for _, tc := range []struct {
		name, productVersion string
		want                 bool
	}{
		{"older", "9", false},
		{"nonversioned", "", false},
		{"supported", "10", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readVersion := func(path string) string {
				t.Helper()
				if path != explicit {
					t.Fatalf("explicit override attempted automatic discovery at %q", path)
				}
				return tc.productVersion
			}
			binding, reason := resolveKiCadMarketplaceInstallWithVersion(entry, glob, readVersion)
			if tc.want {
				if binding.path != explicit || binding.envKey != kiCadCLIEnvironment || reason != "" {
					t.Fatalf("supported override was not preserved: %+v, %q", binding, reason)
				}
			} else if binding.path != "" || !strings.Contains(reason, "override "+kiCadCLIEnvironment) {
				t.Fatalf("unsupported override did not refuse: %+v, %q", binding, reason)
			}
		})
	}
}

func writeKiCadInstallMarker(t *testing.T, root string) string {
	t.Helper()
	return writeKiCadInstallImage(t, root, false)
}

func writeKiCadInstallImage(t *testing.T, root string, dll bool) string {
	t.Helper()
	const peOffset, optionalOffset, optionalSize = 0x80, 0x80 + 24, 0xf0
	// Header-only, inert PE32+ fixture. Tests supply product versions separately.
	image := make([]byte, optionalOffset+optionalSize)
	copy(image, "MZ")
	binary.LittleEndian.PutUint32(image[0x3c:], peOffset)
	copy(image[peOffset:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(image[peOffset+4:], 0x8664)
	binary.LittleEndian.PutUint16(image[peOffset+20:], optionalSize)
	characteristics := uint16(0x0022)
	if dll {
		characteristics |= 0x2000
	}
	binary.LittleEndian.PutUint16(image[peOffset+22:], characteristics)
	binary.LittleEndian.PutUint16(image[optionalOffset:], 0x20b)
	binary.LittleEndian.PutUint16(image[optionalOffset+68:], 3)

	marker := filepath.Join(root, "bin", kiCadExecutable)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, image, 0600); err != nil {
		t.Fatal(err)
	}
	return marker
}

func TestKiCadInstallProbePreservesAvailabilityGateOrder(t *testing.T) {
	entry := curatedKiCadEntryForTest(t)
	entry.InstallProbe.Platforms = []string{"linux/amd64"}
	t.Setenv("PATH", t.TempDir())
	assertKiCadAdmissionReason(t, AvailabilityAdmissionEntry(entry), "host platform")
	entry.InstallProbe.Platforms = nil
	assertKiCadAdmissionReason(t, AvailabilityAdmissionEntry(entry), `"uvx" not found on PATH`)
}

func TestKiCadInstallExplicitInvalidOverrideFailsClosed(t *testing.T) {
	entry := curatedKiCadEntryForTest(t)
	uvDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uvDir, "uvx.exe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", uvDir)
	for _, override := range []string{"", "relative.exe", filepath.Join(t.TempDir(), "kicad-cli.exe")} {
		entry.Env = map[string]string{kiCadCLIEnvironment: override}
		projected, err := PrepareMarketplaceEntryInstall(entry)
		if projected != nil {
			t.Fatal("invalid override produced a prepared entry")
		}
		assertKiCadAdmissionReason(t, err, "override "+kiCadCLIEnvironment)
		draft, _, err := GenerateDraftManifest(entry, GenerateOpts{})
		if draft != "" {
			t.Fatal("invalid override produced a draft")
		}
		assertKiCadAdmissionReason(t, err, "override "+kiCadCLIEnvironment)
	}
}

func TestKiCadInstallBindingProjectsExistingRequirements(t *testing.T) {
	entry := curatedKiCadEntryForTest(t)
	entry.Env = map[string]string{"EXISTING": "value"}
	marker := kiCadMarketplaceInstallGlob(entry)
	entry.InstallProbe.FileGlobs = append(entry.InstallProbe.FileGlobs, `Z:\Other\path*`)
	entry.InstallProbe.Files = []string{`Z:\another.marker`}
	entry.InstallProbe.Platforms = []string{"windows/amd64"}
	path := `Z:\KiCad 10.0\bin\kicad-cli.exe`
	bound := (kiCadInstallBinding{path: path, envKey: kiCadCLIEnvironment}).project(entry, marker)
	draft, _, err := GenerateDraftManifest(bound, GenerateOpts{WorkspaceFolder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m, err := config.ParseManifest(strings.NewReader(strings.Replace(draft, "port: 0", "port: 9311", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Env[kiCadCLIEnvironment] != path || m.Env["EXISTING"] != "value" || len(m.InstallProbe.Files) != 2 ||
		m.InstallProbe.Files[1] != path || len(m.InstallProbe.FileGlobs) != 1 || m.InstallProbe.FileGlobs[0] != `Z:\Other\path*` ||
		len(m.InstallProbe.Binaries) != 1 || m.InstallProbe.Binaries[0] != "uvx" || len(m.InstallProbe.Platforms) != 1 ||
		m.InstallProbe.Platforms[0] != "windows/amd64" || m.Availability != config.AvailabilityDisabledUntilProbe {
		t.Fatalf("draft lost the given binding or its prerequisites: %#v", m.InstallProbe)
	}
	if len(entry.Env) != 1 || len(entry.InstallProbe.Files) != 1 || len(entry.InstallProbe.FileGlobs) != 2 {
		t.Fatal("catalog entry was mutated")
	}
}

func TestKiCadInstallBindingAliasWinsOverInheritedCanonical(t *testing.T) {
	entry := curatedKiCadEntryForTest(t)
	explicit := `Z:\operator\bin\kicad-cli.exe`
	stale := `Z:\old\bin\kicad-cli.exe`
	entry.Env = map[string]string{kiCadInteroperableEnvironment: explicit}
	t.Setenv(kiCadCLIEnvironment, stale)
	key, value, ambiguous := kiCadExplicitOverride(entry.Env)
	if key != kiCadInteroperableEnvironment || value != explicit || ambiguous {
		t.Fatalf("explicit KiCad alias lost to an inherited canonical value: key=%q", key)
	}
	marker := kiCadMarketplaceInstallGlob(entry)
	bound := (kiCadInstallBinding{path: value, envKey: key}).project(entry, marker)
	draft, _, err := GenerateDraftManifest(bound, GenerateOpts{WorkspaceFolder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := config.ParseManifest(strings.NewReader(strings.Replace(draft, "port: 0", "port: 9311", 1)))
	if err != nil {
		t.Fatal(err)
	}
	oldEnv := strings.ToLower(kiCadCLIEnvironment) + "=" + stale
	cmd := exec.Cmd{Env: []string{oldEnv}}
	for key, value := range manifest.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	launch := cmd.Environ()
	if !slices.Contains(launch, kiCadCLIEnvironment+"="+explicit) ||
		!slices.Contains(launch, kiCadInteroperableEnvironment+"="+explicit) || slices.Contains(launch, oldEnv) {
		t.Fatalf("the effective daemon environment did not retain the resolved KiCad binding: %v", launch)
	}
	if len(entry.Env) != 1 || entry.Env[kiCadInteroperableEnvironment] != explicit {
		t.Fatal("the original explicit environment entry was mutated")
	}
}

func assertKiCadAdmissionReason(t *testing.T, err error, reason string) {
	t.Helper()
	var admission *AdmissionError
	if !errors.As(err, &admission) || !strings.Contains(admission.Error(), reason) {
		t.Fatalf("got %v, want typed admission error containing %q", err, reason)
	}
}

func TestKiCadUninstallSelectionStableWithinView(t *testing.T) {
	const first = "KiCad 10.0.2"
	const second = "KiCad 11.0.1"
	const unreadable = "KiCad 10.0.1"
	for _, names := range [][]string{
		{first, unreadable, second},
		{second, first, unreadable},
		{unreadable, second, first},
		{second, unreadable},
	} {
		want := first
		if len(names) == 2 {
			want = second
		}
		got := kiCadInstallInUninstallKey(names, "[1-9][0-9]", func(name, major string) string {
			if name == unreadable {
				return ""
			}
			return name
		})
		if got != want {
			t.Fatalf("resolved %q from %q, want %q", got, names, want)
		}
	}
}
