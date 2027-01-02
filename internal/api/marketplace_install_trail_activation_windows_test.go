//go:build windows

package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/config"
)

// TrailMarketplaceActivationFixtureForTest uses the original package issuer
// with offline npm and registry inputs. It never starts the prepared MCP launch.
type TrailMarketplaceActivationFixtureForTest struct {
	API                                        *API
	Workspace, ManifestPath, PackagePath, Node string
	LaunchReads                                int
}

func NewTrailMarketplaceActivationFixtureForTest(t *testing.T) *TrailMarketplaceActivationFixtureForTest {
	t.Helper()
	root, executable := makeTrailPackageFixture(t)
	manifestRoot := isolateAdoptPortAllocatorForTest(t)
	isolateStateDir(t)
	t.Setenv("GRAFT_DIR", "")
	workspace := filepath.Join(root, "project")
	node := filepath.Join(root, "node.exe")
	stamp := filepath.Join(workspace, ".trail", "cache", ".cache", "wiring-stamp.json")
	for path, body := range map[string]string{
		stamp:                                 `{"version":"1.2.3","hosts":["agents"],"opts":{"global":true,"mcp":false,"hooks":true,"statusline":true},"at":"2026-03-19T22:29:40.000Z"}`,
		filepath.Join(workspace, "AGENTS.md"): "<!-- trail:start -->\nFixture project instructions\n<!-- trail:end -->\n",
		node:                                  "inert interpreter fixture",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	binding := observeProjectBindingRoot(workspace)
	if binding.err != nil {
		t.Fatal(binding.err)
	}
	scope := filepath.Join(root, "node_modules", "@trailhq")
	integrity := writeMarketplaceTrailPackageFixture(t, root, scope)
	fixture := &TrailMarketplaceActivationFixtureForTest{
		Workspace:    binding.path,
		ManifestPath: filepath.Join(manifestRoot, projectServiceSlot(projectServiceSubject{workspace: binding.path, service: ProjectServiceTrail}), "manifest.yaml"),
		PackagePath:  filepath.Join(scope, "trail-code"),
		Node:         node,
	}
	a := NewAPIWithSerenaAndProjectServicePreparation(nil, fixture)
	fixture.API = a
	a.projectProviderPackageComposition = &projectProviderPackageComposition{
		catalogClient: &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodGet || req.URL.String() != ProjectProviderMarketplaceRegistryURL {
				return nil, fmt.Errorf("unexpected catalog request: %s %s", req.Method, req.URL)
			}
			const catalog = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
			return &http.Response{StatusCode: http.StatusOK, Request: req, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(catalog))}, nil
		})},
		releaseClient: trailFixtureReleaseClientForBin(integrity, marketplaceTrailFixtureBin, func() string { return "1.2.3" }),
		executable:    executable,
		workingDir:    root,
		prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
			if err := run.openCaptureRoot(ctx, root); err != nil {
				return err
			}
			return run.createFiles(ctx, root)
		},
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.CloseOwnedOperations(ctx); err != nil {
			t.Errorf("close owned operations: %v", err)
		}
	})
	return fixture
}

func (f *TrailMarketplaceActivationFixtureForTest) Association() (*AdoptProvenanceRecord, error) {
	record, _, err := readProjectServiceAssociation(projectServiceSubject{workspace: f.Workspace, service: ProjectServiceTrail})
	return record, err
}

func (f *TrailMarketplaceActivationFixtureForTest) ReadPreparedProjectServiceLaunch(ctx context.Context, request *ProjectServiceLaunchPreparationRequest) (*ProjectServiceLaunchPreparationObservation, error) {
	f.LaunchReads++
	_, raw, err := request.ManifestForPreparation(ctx)
	if err != nil {
		return nil, err
	}
	manifest, err := config.ParseManifest(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if len(manifest.Daemons) != 1 {
		return nil, fmt.Errorf("expected one fixture daemon, got %d", len(manifest.Daemons))
	}
	command := manifest.Command
	if command == "node" {
		command = f.Node
	}
	daemon := manifest.Daemons[0]
	source := trailMarketplaceActivationLaunch{launch: trailInstalledPreparationLaunch{profile: ProjectServiceExecutionProfile{
		CommandPath: command, Arguments: append(manifest.BaseArgs, daemon.ExtraArgs...), WorkingDirectory: daemon.Cwd,
		EffectiveEnvironmentSHA256: ManifestHashContent([]byte("isolated marketplace fixture environment")),
	}}}
	return request.ObservePreparedLaunch(ctx, source)
}

type trailMarketplaceActivationLaunch struct {
	launch trailInstalledPreparationLaunch
}

func (s trailMarketplaceActivationLaunch) ObserveProjectServiceLaunch(ctx context.Context, request *ProjectServiceLaunchPreparationRequest) (ProjectServiceLaunchProjection, error) {
	input, err := request.ProviderFilesForPreparation(ctx)
	if err != nil {
		return ProjectServiceLaunchProjection{}, err
	}
	return request.ProjectPreparedLaunch(ctx, nil, s.launch, input.Reads, []ProjectServiceLaunchReadObservation{trailMarketplaceActivationFileRead{input.Reads[0]}})
}

func (s trailMarketplaceActivationLaunch) RecheckProjectServiceLaunch(ctx context.Context, request *ProjectServiceLaunchPreparationRequest) (ProjectServiceLaunchProjection, error) {
	return s.ObserveProjectServiceLaunch(ctx, request)
}

func (s trailMarketplaceActivationLaunch) ReadProjectServiceProviderInputs(ctx context.Context, request *ProjectServiceLaunchPreparationRequest) (ProjectServiceProviderInputRead, error) {
	metadata, entry, err := request.InstalledPackageForPreparation(ctx)
	if err != nil {
		return ProjectServiceProviderInputRead{}, err
	}
	node, err := ReadProjectServiceProviderDigest(ctx, s.launch.profile.CommandPath)
	if err != nil {
		return ProjectServiceProviderInputRead{}, err
	}
	packageJSON, err := ReadTrailInstalledProjectServiceMetadata(ctx, metadata)
	if err != nil {
		return ProjectServiceProviderInputRead{}, err
	}
	bin, err := ReadProjectServiceProviderDigest(ctx, entry)
	if err != nil {
		return ProjectServiceProviderInputRead{}, err
	}
	return ProjectServiceProviderInputRead{
		Execution: s.launch,
		Files: []ProjectServiceProviderFileInput{
			{Role: ProjectServiceProviderInterpreter, Path: s.launch.profile.CommandPath},
			{Role: ProjectServiceProviderMetadata, Path: metadata},
			{Role: ProjectServiceProviderEntry, Path: entry},
		},
		Reads: []ProjectServiceProviderFileRead{node, packageJSON, bin},
	}, nil
}

type trailMarketplaceActivationFileRead struct {
	file ProjectServiceProviderFileRead
}

func (r trailMarketplaceActivationFileRead) ValidateProjectServiceLaunchRead(ctx context.Context) error {
	return r.file.validate(ctx)
}
