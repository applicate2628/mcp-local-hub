//go:build windows

package api

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/config"
)

type trailInstalledPreparationReader struct{}

func (trailInstalledPreparationReader) ReadPreparedProjectServiceLaunch(context.Context, *ProjectServiceLaunchPreparationRequest) (*ProjectServiceLaunchPreparationObservation, error) {
	panic("launch reader must not run for request validation")
}

func TestTrailInstalledPreparationRefusesUnissuedPackage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := NewAPI()
	a.projectServicePreparationFactory = &projectServicePreparationFactory{api: a, reader: trailInstalledPreparationReader{}}
	raw := []byte("fixture manifest")
	r := &ProjectServiceLaunchPreparationRequest{
		api: a, factory: a.projectServicePreparationFactory, ctx: ctx,
		service: ProjectServiceTrail, sourceKind: ProjectServiceInstalledNPM, canonicalWorkspace: t.TempDir(),
		manifestName: "fixture", manifest: raw, manifestHash: ManifestHashContent(raw),
	}
	if err := r.validate(ctx); err == nil || !strings.Contains(err.Error(), "PROJECT_SERVICE_INSTALLED_SOURCE_UNQUALIFIED") {
		t.Fatalf("installed Trail must require an original package observation: %v", err)
	}
}

// The settlement port is synthetic. The package and project file identities
// are observed by their production owners without running a provider.
type trailInstalledPreparationSettler struct{ marker byte }

func (*trailInstalledPreparationSettler) settleOriginal(context.Context) (bool, error) {
	return true, nil
}
func (*trailInstalledPreparationSettler) validateInstalledOriginal(context.Context, *projectProviderInstalledObservation) error {
	return nil
}

type trailInstalledPreparationLaunch struct {
	profile        ProjectServiceExecutionProfile
	loaderOverride bool
}

func (p trailInstalledPreparationLaunch) ProjectServiceExecutionProfile(context.Context) (ProjectServiceExecutionProfile, error) {
	return p.profile, nil
}

func (p trailInstalledPreparationLaunch) SameProjectServiceExecution(ctx context.Context, other ProjectServicePreparedLaunch) (bool, error) {
	profile, err := other.ProjectServiceExecutionProfile(ctx)
	return err == nil && projectServiceExecutionEqual(p.profile, profile), err
}

func (p trailInstalledPreparationLaunch) EnvironmentValueMatches(name, value string) (bool, bool) {
	return p.loaderOverride && name == "NODE_OPTIONS", false
}

func TestTrailInstalledPreparationBindsCurrentPackageAndRoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	root := hardenedTempDir(t)
	workspace, npmRoot := filepath.Join(root, "workspace"), filepath.Join(root, "node_modules")
	name, command, _ := projectProviderOfficialPackage(string(ProjectServiceTrail))
	pkg := filepath.Join(npmRoot, filepath.FromSlash(name))
	metadataPath, binPath := filepath.Join(pkg, "package.json"), filepath.Join(pkg, "cli.js")
	for _, dir := range []string{workspace, pkg} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, contents := range map[string]string{
		metadataPath: `{"name":"@trailhq/trail-code","version":"99.12.3","bin":{"trail":"cli.js"}}`,
		binPath:      "inert public bin",
	} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	binding := observeProjectBindingRoot(workspace)
	if binding.err != nil {
		t.Fatal(binding.err)
	}
	metadata, present, err := inspectGlobalProjectProvider(ctx, npmRoot, name, command)
	if err != nil || !present {
		t.Fatalf("inspect installed fixture: present=%v err=%v", present, err)
	}
	a := NewAPI()
	a.projectServicePreparationFactory = &projectServicePreparationFactory{api: a, reader: trailInstalledPreparationReader{}}
	settler := &trailInstalledPreparationSettler{marker: 1}
	op := &projectProviderPackageOperation{api: a, ctx: ctx, settler: settler, entry: MarketplaceEntry{Service: string(ProjectServiceTrail), Package: &MarketplaceProjectPackage{Name: name, Bin: command}}}
	op.self = op
	installed := &projectProviderInstalledObservation{api: a, ctx: ctx, operation: op, composition: a.projectProviderPackageComposition, source: settler, read: &globalProjectProviderRead{root: npmRoot, present: true, metadata: metadata}}
	installed.self = installed
	args := []string{binPath, "mcp", binding.path}
	raw := []byte(renderProviderStdioBridgeManifestYAML("fixture", "node", args, nil, nil, binding.path, adoptPortStart, nil, ""))
	r := &ProjectServiceLaunchPreparationRequest{
		api: a, factory: a.projectServicePreparationFactory, ctx: ctx, service: ProjectServiceTrail, sourceKind: ProjectServiceInstalledNPM,
		canonicalWorkspace: binding.path, workspaceSelector: binding.selector, logicalEntryName: string(ProjectServiceTrail), packageJSONPath: metadataPath, installed: installed,
		manifestName: "fixture", manifest: raw, manifestHash: ManifestHashContent(raw), trailProvisionalCommand: true,
	}
	if meta, bin, err := r.InstalledPackageForPreparation(ctx); err != nil || meta != metadataPath || bin != binPath {
		t.Fatalf("expected observed package paths: %v", err)
	}
	foreign, stopForeign := context.WithCancel(ctx)
	defer stopForeign()
	if meta, bin, err := r.InstalledPackageForPreparation(foreign); err == nil || meta != "" || bin != "" {
		t.Fatal("foreign invocation obtained package paths")
	}
	nodePath := filepath.Join(root, "node.exe")
	if err := os.WriteFile(nodePath, []byte("inert interpreter"), 0600); err != nil {
		t.Fatal(err)
	}
	node, err := ReadProjectServiceProviderDigest(ctx, nodePath)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := ReadProjectServiceProviderDigest(ctx, binPath)
	if err != nil {
		t.Fatal(err)
	}
	metadataRaw, metadataReceipt, err := ReadStateFileInodeAnchoredObserved(ctx, metadataPath, int64(len(metadata.inspection.manifestBytes)))
	if err != nil {
		t.Fatal(err)
	}
	reads := []ProjectServiceProviderFileRead{node, {Observation: metadataReceipt, Raw: metadataRaw}, bin}
	input := ProjectServiceProviderInputRead{Files: []ProjectServiceProviderFileInput{
		{Role: ProjectServiceProviderInterpreter, Path: nodePath},
		{Role: ProjectServiceProviderMetadata, Path: metadataPath},
		{Role: ProjectServiceProviderEntry, Path: binPath},
	}, Reads: reads}
	launch := trailInstalledPreparationLaunch{profile: ProjectServiceExecutionProfile{CommandPath: nodePath, Arguments: args, WorkingDirectory: binding.path, EffectiveEnvironmentSHA256: ManifestHashContent([]byte("test environment"))}}
	if recipe, err := qualifyProjectServiceRecipe(ctx, r, launch.profile, launch, input, reads); err != nil || recipe.dataset != binding.path || recipe.definitionSHA256 == "" {
		t.Fatalf("qualify explicit stopped Trail launch: %v", err)
	}
	canonical := renderInstalledTrailStoppedManifest("fixture", nodePath, binPath, binding.path, adoptPortStart, "")
	if r.trailProvisionalCommand || !bytes.Equal(r.manifest, canonical) || r.manifestHash != ManifestHashContent(canonical) {
		t.Fatal("direct-run preview did not seal the original qualified Node and canonical manifest hash")
	}
	if recipe, err := qualifyProjectServiceRecipe(ctx, r, launch.profile, launch, input, reads); err != nil || recipe == nil {
		t.Fatalf("canonical launch recheck failed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		adjust func(*trailInstalledPreparationLaunch)
	}{
		{"wrong working directory", func(p *trailInstalledPreparationLaunch) { p.profile.WorkingDirectory = root }},
		{"wrong project operand", func(p *trailInstalledPreparationLaunch) { p.profile.Arguments = []string{binPath, "mcp", root} }},
		{"missing project operand", func(p *trailInstalledPreparationLaunch) { p.profile.Arguments = args[:2] }},
		{"loader override", func(p *trailInstalledPreparationLaunch) { p.loaderOverride = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := launch
			tc.adjust(&changed)
			if recipe, err := qualifyProjectServiceRecipe(ctx, r, changed.profile, changed, input, reads); err == nil || recipe != nil {
				t.Fatal("changed launch received a recipe")
			}
		})
	}
	withClient := []byte(renderProviderStdioBridgeManifestYAML("fixture", "node", args, nil, nil, binding.path, adoptPortStart, []config.ClientBinding{{Client: "codex-cli", Daemon: "default"}}, ""))
	if digest, err := projectServiceDefinitionSHA256(withClient, binding.path, string(ProjectServiceTrail), metadataPath); digest != "" || err == nil {
		t.Fatal("a client-bound manifest received a definition digest")
	}
	providerFiles, err := projectServiceProviderFiles(ctx, input, reads)
	if err != nil {
		t.Fatal(err)
	}
	trailProfile, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, launch.profile, binding.path, "", binding.selector, providerFiles)
	if err != nil {
		t.Fatal(err)
	}
	otherSelector := ManifestHashContent([]byte(binding.selector))
	otherProfile, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, launch.profile, binding.path, "", otherSelector, providerFiles)
	if err != nil || otherProfile.profileSHA256 == trailProfile.profileSHA256 {
		t.Fatalf("project directory identity must affect Trail profile: %v", err)
	}
	t.Run("missing file identity", func(t *testing.T) {
		incomplete := maps.Clone(providerFiles)
		metadata := incomplete[ProjectServiceProviderMetadata]
		physical := *metadata.Observation
		physical.view.LeafIdentitySHA256 = nil
		metadata.Observation = &physical
		incomplete[ProjectServiceProviderMetadata] = metadata
		if recipe, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, launch.profile, binding.path, "", binding.selector, incomplete); err == nil || recipe != nil || !strings.Contains(err.Error(), "PROJECT_SERVICE_TRAIL_FILE_IDENTITY_REQUIRED") {
			t.Fatalf("missing file identity must fail qualification: %v", err)
		}
	})
	for _, tc := range []struct {
		role, path string
		contents   []byte
	}{
		{ProjectServiceProviderInterpreter, nodePath, []byte("inert interpreter")},
		{ProjectServiceProviderMetadata, metadataPath, metadataRaw},
		{ProjectServiceProviderEntry, binPath, []byte("inert public bin")},
	} {
		t.Run("same-byte replacement "+tc.role, func(t *testing.T) {
			priorPath := tc.path + ".prior"
			if err := os.Rename(tc.path, priorPath); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(tc.path, tc.path+".fixture-replacement"); err != nil && !os.IsNotExist(err) {
					t.Error(err)
				}
				if err := os.Rename(priorPath, tc.path); err != nil {
					t.Error(err)
				}
			})
			if err := os.WriteFile(tc.path, tc.contents, 0600); err != nil {
				t.Fatal(err)
			}
			var fresh ProjectServiceProviderFileRead
			if tc.role == ProjectServiceProviderMetadata {
				raw, observed, err := ReadStateFileInodeAnchoredObserved(ctx, tc.path, int64(len(tc.contents)))
				if err != nil {
					t.Fatal(err)
				}
				fresh = ProjectServiceProviderFileRead{Observation: observed, Raw: raw}
			} else {
				observed, err := ReadProjectServiceProviderDigest(ctx, tc.path)
				if err != nil {
					t.Fatal(err)
				}
				fresh = observed
			}
			prior := providerFiles[tc.role]
			if fresh.contentSHA256() != prior.contentSHA256() || fresh.Observation.path != prior.Observation.path || sameProjectServiceFileRead(ctx, fresh, prior) {
				t.Fatal("fixture must preserve content and path while replacing physical identity")
			}
			replacement := maps.Clone(providerFiles)
			replacement[tc.role] = fresh
			profile, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, launch.profile, binding.path, "", binding.selector, replacement)
			if err != nil || profile.profileSHA256 == trailProfile.profileSHA256 {
				t.Fatalf("same-byte replacement must invalidate the persisted Trail profile: %v", err)
			}
			for _, service := range []ProjectServiceKind{ProjectServiceGraphify, ProjectServiceGraft} {
				before, err := projectServiceRecipeForPreparedExecution(service, launch.profile, binding.path, "", "", providerFiles)
				if err != nil {
					t.Fatal(err)
				}
				after, err := projectServiceRecipeForPreparedExecution(service, launch.profile, binding.path, "", otherSelector, replacement)
				if err != nil || before.profileSHA256 != after.profileSHA256 {
					t.Fatalf("historical profile must preserve its digest for %s: %v", service, err)
				}
			}
		})
	}
	if err := os.WriteFile(binPath, []byte("changed public bin"), 0600); err != nil {
		t.Fatal(err)
	}
	if meta, bin, err := r.InstalledPackageForPreparation(ctx); err == nil || !strings.Contains(err.Error(), "PROJECT_SERVICE_INSTALLED_PACKAGE_CHANGED") || meta != "" || bin != "" {
		t.Fatalf("package drift must refuse preparation: %v", err)
	}
	if err := os.Rename(workspace, filepath.Join(root, "old-workspace")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.validate(ctx); err == nil || !strings.Contains(err.Error(), "PROJECT_SERVICE_TRAIL_ROOT_CONFLICT") {
		t.Fatalf("same-path project replacement must refuse preparation: %v", err)
	}
}
