package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestManagedTrailManifestNameIsExact(t *testing.T) {
	for name, want := range map[string]bool{
		"project-service-trail-0123abcd":       true,
		"trail":                                false,
		"project-service-graft-0123abcd":       false,
		"project-service-trail-0123abc":        false,
		"project-service-trail-0123abcde":      false,
		"project-service-trail-0123abcg":       false,
		"project-service-trail-0123ABCd":       false,
		"other-project-service-trail-0123abcd": false,
	} {
		if got := IsManagedTrailManifestName(name); got != want {
			t.Errorf("reserved name %q: got %v, want %v", name, got, want)
		}
	}
}

type trailColdPreparedFixture struct {
	profile ProjectServiceExecutionProfile
	read    func()
}

func (p *trailColdPreparedFixture) ProjectServiceExecutionProfile(ctx context.Context) (ProjectServiceExecutionProfile, error) {
	if p.read != nil {
		p.read()
	}
	return p.profile, ctx.Err()
}

func (p *trailColdPreparedFixture) SameProjectServiceExecution(_ context.Context, other ProjectServicePreparedLaunch) (bool, error) {
	return p == other, nil
}

func (*trailColdPreparedFixture) EnvironmentValueMatches(name, expected string) (bool, bool) {
	value, present := os.LookupEnv(name)
	return present, present && value == expected
}

func requireTrailRuntimeHold(t *testing.T, err error, stage string) {
	t.Helper()
	var runtimeErr *trailRuntimeStartError
	if !errors.Is(err, ErrTrailRuntimeStartUnavailable) || !errors.As(err, &runtimeErr) || runtimeErr.stage != stage {
		t.Fatalf("runtime guard = %v, want unavailable at %s", err, stage)
	}
}

func TestTrailColdRuntimeRequiresProvisionedRecord(t *testing.T) {
	isolateStateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	name := "project-service-trail-0123abcd"
	run := func() error {
		return NewAPI().GuardProjectServiceRuntimeStart(ctx, ctx, name, adoptDefaultDaemonName, nil, &trailColdPreparedFixture{}, func() error {
			t.Fatal("start called without a provisioned Trail record")
			return nil
		})
	}
	requireTrailRuntimeHold(t, run(), "PROVISIONED_RECORD_REQUIRED")

	ordinary := sampleAdoptRecord()
	ordinary.ManifestName = name
	if err := writeAdoptedEntries(&AdoptedEntries{Records: []AdoptProvenanceRecord{ordinary}}); err != nil {
		t.Fatal(err)
	}
	requireTrailRuntimeHold(t, run(), "PROVISIONED_RECORD_REQUIRED")

	if err := writeHubMcpStateFile(adoptedEntriesFileLeaf, []byte("{")); err != nil {
		t.Fatal(err)
	}
	requireTrailRuntimeHold(t, run(), "PROVISIONED_RECORD_UNAVAILABLE")
}

type TrailColdRuntimeFixtureForTest struct {
	Name, StateDir, ManifestPath, Workspace, StampPath, NodePath string
	root                                                         projectBindingRoot
	metadataPath, binPath                                        string
	raw                                                          []byte
}

const trailColdFixtureStamp = `{"version":"19.0.0","at":"2026-01-01T00:00:00Z","hosts":["agents"],"opts":{"global":false,"mcp":false,"hooks":false,"statusline":false}}`

func NewTrailColdRuntimeFixtureForTest(t *testing.T) *TrailColdRuntimeFixtureForTest {
	t.Helper()
	stateDir := isolateStateDir(t)
	t.Setenv("GRAFT_DIR", "graph")
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("NODE_PATH", "")
	manifestDir := hardenedTempDir(t)
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestDir)
	base := hardenedTempDir(t)
	workspace := filepath.Join(base, "workspace")
	pkg := filepath.Join(base, "node_modules", "@trailhq", "trail-code")
	metadataPath := filepath.Join(pkg, "package.json")
	binPath := filepath.Join(pkg, "dist", "bin", "trail.js")
	nodePath := filepath.Join(base, "node.exe")
	stampPath := filepath.Join(workspace, "graph", ".cache", "wiring-stamp.json")
	writeTrailColdFixtureFile(t, metadataPath, `{"name":"@trailhq/trail-code","version":"19.0.0","bin":{"trail":"dist/bin/trail.js"}}`)
	writeTrailColdFixtureFile(t, binPath, "// inert provider fixture\n")
	writeTrailColdFixtureFile(t, nodePath, "inert file used solely as an interpreter identity fixture")
	writeTrailColdFixtureFile(t, filepath.Join(workspace, "AGENTS.md"), "<!-- trail:start -->\nFixture instructions\n<!-- trail:end -->\n")
	writeTrailColdFixtureFile(t, stampPath, trailColdFixtureStamp)
	root := observeProjectBindingRoot(workspace)
	if root.err != nil {
		t.Fatal(root.err)
	}
	name := projectServiceSlot(projectServiceSubject{workspace: root.path, service: ProjectServiceTrail})
	raw := renderInstalledTrailStoppedManifest(name, nodePath, binPath, root.path, 26819, "")
	manifestPath := filepath.Join(manifestDir, name, "manifest.yaml")
	writeTrailColdFixtureFile(t, manifestPath, string(raw))
	return &TrailColdRuntimeFixtureForTest{
		Name: name, StateDir: stateDir, ManifestPath: manifestPath, Workspace: workspace, StampPath: stampPath, NodePath: nodePath,
		root: root, metadataPath: metadataPath, binPath: binPath, raw: raw,
	}
}

func writeTrailColdFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *TrailColdRuntimeFixtureForTest) publishPending(t *testing.T, ctx context.Context, profile ProjectServiceExecutionProfile) *AdoptedEntries {
	t.Helper()
	evidence, err := observeTrailRuntimePackage(ctx, profile, f.metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := projectServiceDefinitionSHA256(f.raw, f.root.path, "trail", f.metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, profile, f.root.path, "", f.root.selector, evidence.files)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := AdoptProvenanceRecord{
		ManifestName: f.Name, Port: 26819, AdoptManifestHash: ManifestHashContent(f.raw), ExpectedManifestHash: ManifestHashContent(f.raw),
		CreatedAt: now, UpdatedAt: now, OperationState: AdoptOperationStateAdopting,
		ProjectService: &ProjectServiceProvenanceV1{
			Schema: projectServiceCreatedSchemaV1, Service: ProjectServiceTrail, WorkspacePath: f.root.path,
			WorkspaceKey: WorkspaceKey(f.root.path), ProfileSHA256: recipe.profileSHA256,
			CreatedOrigin: &ProjectServiceCreatedOriginV1{
				Schema: projectServiceInstalledNPMOriginSchemaV1, LogicalEntryName: "trail",
				ProviderPackageJSONPath: f.metadataPath, DefinitionSHA256: digest,
			},
		},
	}
	store := &AdoptedEntries{selectedProjectService: f.Name, Records: []AdoptProvenanceRecord{record}}
	if err := writeAdoptedEntries(store); err != nil {
		t.Fatal(err)
	}
	return store
}

func (f *TrailColdRuntimeFixtureForTest) PublishForTest(t *testing.T, ctx context.Context, profile ProjectServiceExecutionProfile, state AdoptOperationState) {
	t.Helper()
	store := f.publishPending(t, ctx, profile)
	if state == AdoptOperationStateDefined {
		store.Records[0].OperationState = state
		if err := writeAdoptedEntries(store); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *TrailColdRuntimeFixtureForTest) DuplicateProvenanceForTest(t *testing.T) {
	t.Helper()
	store, err := readCanonicalGraphifyAdoptedEntries()
	if err != nil || len(store.Records) != 1 || store.Records[0].ManifestName != f.Name {
		t.Fatalf("expected one canonical fixture row before introducing ambiguity: %v", err)
	}
	store.Records = append(store.Records, store.Records[0])
	raw, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// A duplicate row models invalid persisted evidence. The canonical
	// publisher rejects that shape, so inject it only in this isolated store.
	if err := writeHubMcpStateFile(adoptedEntriesFileLeaf, raw); err != nil {
		t.Fatal(err)
	}
}

func TestTrailColdRuntimeUsesFreshGenerationAndRefusesUnqualifiedSource(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("installed provider digest observation requires Windows")
	}
	f := NewTrailColdRuntimeFixtureForTest(t)
	profile := ProjectServiceExecutionProfile{
		CommandPath: f.NodePath, Arguments: []string{f.binPath, "mcp", f.root.path},
		WorkingDirectory: f.root.path, EffectiveEnvironmentSHA256: strings.Repeat("a", 64),
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := f.publishPending(t, ctx, profile)
	a := NewAPI()
	source, err := a.ManifestGetObserved(ctx, f.Name)
	if err != nil {
		t.Fatal(err)
	}
	run := func(prepared *trailColdPreparedFixture, stage string) {
		t.Helper()
		err := a.GuardProjectServiceRuntimeStart(ctx, ctx, f.Name, adoptDefaultDaemonName, source, prepared, func() error {
			t.Fatalf("start called at %s", stage)
			return nil
		})
		requireTrailRuntimeHold(t, err, stage)
	}
	prepared := &trailColdPreparedFixture{profile: profile}
	run(prepared, "PROVISIONED_RECORD_REQUIRED")
	store.Records[0].OperationState = AdoptOperationStateDefined
	if err := writeAdoptedEntries(store); err != nil {
		t.Fatal(err)
	}
	run(prepared, "STARTUP_SOURCE_REQUALIFICATION_REQUIRED")

	drifted := &trailColdPreparedFixture{profile: profile}
	drifted.profile.EffectiveEnvironmentSHA256 = strings.Repeat("b", 64)
	run(drifted, "PREPARED_PROFILE_CHANGED")

	writeTrailColdFixtureFile(t, f.StampPath, strings.Replace(trailColdFixtureStamp, "19.0.0", "18.0.0", 1))
	run(prepared, "NATIVE_WIRING_UNQUALIFIED")
	writeTrailColdFixtureFile(t, f.StampPath, trailColdFixtureStamp)

	// The disk generation changes after the caller has selected its source.
	changed := append(bytes.Clone(f.raw), []byte("\n# replaced generation\n")...)
	driftOnRead := &trailColdPreparedFixture{profile: profile, read: func() { writeTrailColdFixtureFile(t, f.ManifestPath, string(changed)) }}
	run(driftOnRead, "MANIFEST_SELECTION_CHANGED")
	writeTrailColdFixtureFile(t, f.ManifestPath, string(f.raw))

	// A replacement directory keeps its short slot name but changes identity.
	if err := os.Rename(f.Workspace, filepath.Join(filepath.Dir(f.Workspace), "previous-workspace")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.Workspace, 0700); err != nil {
		t.Fatal(err)
	}
	run(prepared, "PREPARED_PROFILE_CHANGED")
}
