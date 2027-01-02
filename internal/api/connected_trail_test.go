package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestConnectedTrailProjectsUsesTrustedReceivingProject(t *testing.T) {
	manifestDir := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestDir)
	codexHome := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	parent := projectBindingFixtureDir(t, t.TempDir())
	first := projectBindingFixtureDir(t, filepath.Join(parent, "first"))
	second := projectBindingFixtureDir(t, filepath.Join(parent, "second"))
	foreign := projectBindingFixtureDir(t, filepath.Join(parent, "foreign"))
	unbound := projectBindingFixtureDir(t, filepath.Join(parent, "unbound"))
	broken := projectBindingFixtureDir(t, filepath.Join(parent, "broken"))
	mustWriteConnectedTrailTrust(t, codexHome, first, second, unbound, broken, filepath.Join(parent, "missing"))

	mustWriteLegacyConnectedTrailManifest(t, manifestDir, first, first, 26921)
	mustWriteLegacyConnectedTrailManifest(t, manifestDir, second, second, 26922)
	mustWriteLegacyConnectedTrailManifest(t, manifestDir, foreign, foreign, 26923)
	mustWriteLegacyConnectedTrailManifest(t, manifestDir, broken, broken, 26924)
	mustWriteConnectedTrailConfig(t, first, "trail-mcphub", "127.0.0.1", 26921, "enabled = true")
	mustWriteConnectedTrailConfig(t, second, "trail", "[::1]", 26922, "")
	mustWriteConnectedTrailConfig(t, foreign, "trail-mcphub", "localhost", 26923, "enabled = true")
	mustWriteConnectedTrailConfig(t, unbound, "trail-mcphub", "127.0.0.1", 26921, "enabled = true")
	brokenPath := mustWriteConnectedTrailConfig(t, broken, "trail", "127.0.0.1", 26924, "command = 'trail.exe'")

	ctx := context.Background()
	a := NewAPI()
	got, err := a.ConnectedTrailProjects(ctx)
	if !slices.Equal(got, []string{first, second}) || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", broken)) {
		t.Fatalf("got roots %v, error %v; want two exact roots and the malformed route error", got, err)
	}
	route, err := a.verifyConnectedTrailProjectRoute(ctx, first)
	if err != nil || route == nil || route.projectRoot != first || route.daemon.Port != 26921 ||
		route.name != legacyTrailProjectManifestPrefix+WorkspaceKey(first) || route.source == nil {
		t.Fatalf("targeted verification did not return the matched project route: %v", err)
	}
	for _, root := range []string{foreign, unbound, broken} {
		if err := a.VerifyConnectedTrailProject(ctx, root); err == nil {
			t.Fatalf("targeted verification accepted %q", root)
		}
	}

	if err := os.Remove(brokenPath); err != nil {
		t.Fatal(err)
	}
	mustWriteConnectedTrailConfig(t, second, "trail", "[::1]", 26922, "enabled = false")
	got, err = a.ConnectedTrailProjects(ctx)
	if !slices.Equal(got, []string{first}) || err != nil {
		t.Fatalf("got roots %v, error %v; want only the enabled project", got, err)
	}
	mustWriteConnectedTrailTrust(t, codexHome, second, unbound, broken)
	if err := a.VerifyConnectedTrailProject(ctx, first); err == nil || !strings.Contains(err.Error(), "no longer trusted") {
		t.Fatalf("recheck failed to reject revoked trust: %v", err)
	}
}

func TestVerifyConnectedTrailProjectDistinguishesAbsentFromUnverified(t *testing.T) {
	manifestDir := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestDir)
	codexHome := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	root := projectBindingFixtureDir(t, t.TempDir())
	ctx := context.Background()
	a := NewAPI()
	verify := func(wantAbsent bool) {
		t.Helper()
		err := a.VerifyConnectedTrailProject(ctx, root)
		if err == nil || errors.Is(err, ErrNoConnectedTrailProject) != wantAbsent {
			t.Fatalf("verification returned %v, want confirmed absence = %t", err, wantAbsent)
		}
	}

	// Ordinary setup can use a fresh root with no Hub manifest and no Codex profile.
	verify(true)
	manifest := mustWriteLegacyConnectedTrailManifest(t, manifestDir, root, root, 26921)
	mustWriteConnectedTrailConfig(t, root, "trail", "localhost", 26921, "enabled = true")
	verify(false) // The existing route requires a readable trust profile.
	mustWriteConnectedTrailTrust(t, codexHome)
	verify(false) // The profile has no current trust grant for this root.
	mustWriteConnectedTrailTrust(t, codexHome, root)
	configPath := mustWriteConnectedTrailConfig(t, root, "trail", "localhost", 26921, "enabled = 'unknown'")
	verify(false)
	mustWriteConnectedTrailConfig(t, root, "trail", "localhost", 26921, "enabled = false")
	verify(true)
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	verify(true)
	if err := os.Remove(filepath.Dir(configPath)); err != nil {
		t.Fatal(err)
	}
	writeTrailColdFixtureFile(t, filepath.Dir(configPath), "unexpected regular file")
	verify(false)
	mustWriteConnectedTrailTrust(t, codexHome)
	writeTrailColdFixtureFile(t, filepath.Join(manifest, "manifest.yaml"), "not: [valid")
	verify(false) // Incomplete manifest inventory cannot prove route absence.

	if err := a.VerifyConnectedTrailProject(ctx, filepath.Join(root, "missing")); err == nil || errors.Is(err, ErrNoConnectedTrailProject) {
		t.Fatalf("invalid canonical project root returned %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := a.VerifyConnectedTrailProject(cancelled, root); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoConnectedTrailProject) {
		t.Fatalf("cancelled verification returned %v", err)
	}
}

func TestConnectedTrailRejectsAmbiguousPortAndWrongLaunchRoot(t *testing.T) {
	manifestDir := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestDir)
	codexHome := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	project := projectBindingFixtureDir(t, t.TempDir())
	other := projectBindingFixtureDir(t, t.TempDir())
	mustWriteConnectedTrailTrust(t, codexHome, project)
	mustWriteConnectedTrailConfig(t, project, "trail-mcphub", "localhost", 26921, "enabled = true")
	mustWriteLegacyConnectedTrailManifest(t, manifestDir, project, project, 26921)
	otherManifest := mustWriteLegacyConnectedTrailManifest(t, manifestDir, other, other, 26921)

	ctx := context.Background()
	a := NewAPI()
	if got, err := a.ConnectedTrailProjects(ctx); len(got) != 0 || err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("got roots %v, error %v; want an ambiguous endpoint error", got, err)
	}
	if err := os.Remove(filepath.Join(otherManifest, "manifest.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(otherManifest); err != nil {
		t.Fatal(err)
	}
	if err := a.VerifyConnectedTrailProject(ctx, project); err != nil {
		t.Fatalf("route was rejected after the colliding manifest was removed: %v", err)
	}
	mustWriteLegacyConnectedTrailManifest(t, manifestDir, project, other, 26921)
	if err := a.VerifyConnectedTrailProject(ctx, project); err == nil || !strings.Contains(err.Error(), "unambiguous Trail project binding") {
		t.Fatalf("recheck accepted the same endpoint with a different launch root: %v", err)
	}
}

func TestConnectedTrailRequiresCurrentManagedManifestGeneration(t *testing.T) {
	fixture := NewTrailColdRuntimeFixtureForTest(t)
	codexHome := projectBindingFixtureDir(t, t.TempDir())
	t.Setenv("CODEX_HOME", codexHome)
	mustWriteConnectedTrailTrust(t, codexHome, fixture.root.path)
	mustWriteConnectedTrailConfig(t, fixture.root.path, "trail", "127.0.0.1", 26819, "enabled = true")
	ctx := context.Background()
	a := NewAPI()
	if err := a.VerifyConnectedTrailProject(ctx, fixture.root.path); err == nil {
		t.Fatal("definition alone qualified without installed project provenance")
	}

	definition, err := projectServiceDefinitionSHA256(fixture.raw, fixture.root.path, "trail", fixture.metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	manifestHash := ManifestHashContent(fixture.raw)
	now := time.Now().UTC()
	record := AdoptProvenanceRecord{
		ManifestName: fixture.Name, Port: 26819, AdoptManifestHash: manifestHash, ExpectedManifestHash: manifestHash,
		CreatedAt: now, UpdatedAt: now, OperationState: AdoptOperationStateDefined,
		ProjectService: &ProjectServiceProvenanceV1{
			Schema: projectServiceCreatedSchemaV1, Service: ProjectServiceTrail, WorkspacePath: fixture.root.path,
			WorkspaceKey: WorkspaceKey(fixture.root.path), ProfileSHA256: manifestHash,
			CreatedOrigin: &ProjectServiceCreatedOriginV1{
				Schema: projectServiceInstalledNPMOriginSchemaV1, LogicalEntryName: "trail",
				ProviderPackageJSONPath: fixture.metadataPath, DefinitionSHA256: definition,
			},
		},
	}
	if err := writeAdoptedEntries(&AdoptedEntries{selectedProjectService: fixture.Name, Records: []AdoptProvenanceRecord{record}}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.ConnectedTrailProjects(ctx); !slices.Equal(got, []string{fixture.root.path}) || err != nil {
		t.Fatalf("got roots %v, error %v; want the qualified managed project", got, err)
	}
	writeTrailColdFixtureFile(t, fixture.ManifestPath, string(fixture.raw)+"\n# changed generation\n")
	if err := a.VerifyConnectedTrailProject(ctx, fixture.root.path); err == nil || !strings.Contains(err.Error(), "MANIFEST_GENERATION_CHANGED") {
		t.Fatalf("recheck accepted the changed manifest generation: %v", err)
	}
}

func mustWriteConnectedTrailTrust(t *testing.T, codexHome string, roots ...string) {
	t.Helper()
	var trust strings.Builder
	for _, root := range roots {
		fmt.Fprintf(&trust, "[projects.%q]\ntrust_level = 'trusted'\n", root)
	}
	writeTrailColdFixtureFile(t, filepath.Join(codexHome, "config.toml"), trust.String())
}

func mustWriteConnectedTrailConfig(t *testing.T, root, name, host string, port int, extra string) string {
	t.Helper()
	path := filepath.Join(root, ".codex", "config.toml")
	writeTrailColdFixtureFile(t, path, fmt.Sprintf("[mcp_servers.%s]\nurl = 'http://%s:%d/mcp'\n%s\n", name, host, port, extra))
	return path
}

func mustWriteLegacyConnectedTrailManifest(t *testing.T, manifestDir, root, launchRoot string, port int) string {
	t.Helper()
	name := legacyTrailProjectManifestPrefix + WorkspaceKey(root)
	dir := filepath.Join(manifestDir, name)
	writeTrailColdFixtureFile(t, filepath.Join(dir, "manifest.yaml"), fmt.Sprintf(`name: %s
kind: global
transport: stdio-bridge
command: trail.exe
base_args: [mcp, %q]
env: {DO_NOT_TRACK: '1'}
daemons:
  - name: default
    port: %d
    cwd: %q
client_bindings: []
weekly_refresh: false
`, name, launchRoot, port, root))
	return dir
}
