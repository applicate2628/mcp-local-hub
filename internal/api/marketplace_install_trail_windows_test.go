//go:build windows

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const marketplaceTrailFixtureBin = "dist/bin/trail.js"

func TestInstallMarketplaceTrailObservedPackage(t *testing.T) {
	_, executable := makeTrailPackageFixture(t)
	const approvedCatalog = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
	const currentStamp = `{"version":"1.2.3","hosts":["agents","pi"],"opts":{"global":true,"mcp":false,"hooks":true,"statusline":true,"laptop":["agents"]},"at":"2026-03-19T22:29:40.000Z"}`
	const wiringStage = "project_native_wiring"
	const trailInstructions = "<!-- trail:start -->\nFixture project instructions\n<!-- trail:end -->\n"
	trustPending := errors.New("fixture native trust pending")
	componentFailure := errors.New("fixture component verification failed")
	for _, tc := range []struct {
		name           string
		packagePresent bool
		replaceProject bool
		catalogDrifts  bool
		stamp          string
		instructions   string
		contextDir     string
		components     string
		stage          string
		packageState   string
		cause          error
	}{
		{
			name: "installed package without native wiring", packagePresent: true,
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "stale native wiring", packagePresent: true,
			stamp: strings.Replace(currentStamp, `"1.2.3"`, `"1.2.2"`, 1), instructions: trailInstructions,
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "default direct MCP is unsafe", packagePresent: true,
			stamp: strings.Replace(currentStamp, `"mcp":false,`, ``, 1), instructions: trailInstructions,
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "enabled direct MCP is unsafe", packagePresent: true,
			stamp: strings.Replace(currentStamp, `"mcp":false`, `"mcp":true`, 1), instructions: trailInstructions,
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "selected host has no native wiring", packagePresent: true, stamp: currentStamp,
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "truncated shared section", packagePresent: true, stamp: currentStamp,
			instructions: "<!-- trail:start -->\nFixture project instructions\n",
			stage:        wiringStage, packageState: "already-prepared",
		},
		{
			name: "empty shared section", packagePresent: true, stamp: currentStamp,
			instructions: "<!-- trail:start -->\n \t\n<!-- trail:end -->\n",
			stage:        wiringStage, packageState: "already-prepared",
		},
		{
			name: "mismatched shared section markers", packagePresent: true, stamp: currentStamp,
			instructions: "<!-- trail:start -->\nFixture project instructions\n<!-- graft:end -->\n",
			stage:        wiringStage, packageState: "already-prepared",
		},
		{
			name: "inline marker mentions are ordinary user text", packagePresent: true, stamp: currentStamp,
			instructions: "Example: <!-- trail:start -->\nFixture project instructions\n<!-- trail:end -->\n",
			stage:        wiringStage, packageState: "already-prepared",
		},
		{
			name: "legacy shared section awaits ready HTTP", packagePresent: true, stamp: currentStamp,
			instructions: "\ufeff\t<!-- graft:start --> \r\nFixture project instructions\r\n <!-- graft:end -->\r\n",
			stage:        marketplaceTrailProjectStage, packageState: "already-prepared", cause: errMarketplaceTrailProjectPending,
		},
		{
			name: "current project wiring awaits ready HTTP", packagePresent: true, stamp: currentStamp, instructions: trailInstructions,
			stage: marketplaceTrailProjectStage, packageState: "already-prepared", cause: errMarketplaceTrailProjectPending,
		},
		{
			name: "current project wiring in project-owned override", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, contextDir: "project-graph",
			stage: marketplaceTrailProjectStage, packageState: "already-prepared", cause: errMarketplaceTrailProjectPending,
		},
		{
			name: "external context cannot prove project wiring", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, contextDir: "../another-project",
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "current wiring without a component owner", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "absent",
			stage: wiringStage, packageState: "already-prepared", cause: errMarketplaceProviderComponentOwnerRequired,
		},
		{
			name: "native trust pending", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "trust-pending",
			stage: wiringStage, packageState: "already-prepared", cause: trustPending,
		},
		{
			name: "component verification failed", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "failed",
			stage: wiringStage, packageState: "already-prepared", cause: componentFailure,
		},
		{
			name: "success without an original read", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "ignored",
			stage: wiringStage, packageState: "already-prepared", cause: errMarketplaceProviderComponentReadRequired,
		},
		{
			name: "observer refuses a foreign context", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "foreign",
			stage: wiringStage, packageState: "already-prepared", cause: errMarketplaceProviderComponentObserverStale,
		},
		{
			name: "package changes during component preparation", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "package-changed",
			stage: wiringStage, packageState: "already-prepared",
		},
		{
			name: "project changes during component preparation", packagePresent: true, stamp: currentStamp, instructions: trailInstructions, components: "project-changed",
			stage: marketplaceTrailProjectStage, packageState: "already-prepared", cause: errMarketplaceTrailProjectChanged,
		},
		{
			name: "changed project keeps package outcome", packagePresent: true, replaceProject: true,
			stage: marketplaceTrailProjectStage, packageState: "already-prepared", cause: errMarketplaceTrailProjectChanged,
		},
		{
			name:  "missing package requires immutable release",
			stage: marketplaceTrailPackageStage, packageState: "preparation-failed", cause: errProjectProviderReleaseHeld,
		},
		{
			name: "changed catalog refuses package operation", packagePresent: true, catalogDrifts: true,
			stage: marketplaceTrailPackageStage, packageState: "preparation-failed", cause: errProjectProviderSelectionChanged,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifestRoot := isolateAdoptPortAllocatorForTest(t)
			isolateStateDir(t)
			root := hardenedTempDir(t)
			project := filepath.Join(root, "project")
			if err := os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			originalProject := observeProjectBindingRoot(project)
			if originalProject.err != nil {
				t.Fatal(originalProject.err)
			}
			t.Setenv("GRAFT_DIR", tc.contextDir)
			var stampPath string
			if tc.stamp != "" {
				contextDir := tc.contextDir
				if contextDir == "" {
					contextDir = filepath.Join(".trail", "cache")
				}
				stampPath = filepath.Join(project, filepath.FromSlash(contextDir), ".cache", "wiring-stamp.json")
				if err := os.MkdirAll(filepath.Dir(stampPath), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stampPath, []byte(tc.stamp), 0600); err != nil {
					t.Fatal(err)
				}
				if tc.instructions != "" {
					if err := os.WriteFile(filepath.Join(project, "AGENTS.md"), []byte(tc.instructions), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			scope := filepath.Join(root, "node_modules", "@trailhq")
			if err := os.MkdirAll(scope, 0700); err != nil {
				t.Fatal(err)
			}
			var releaseClient *http.Client
			if tc.packagePresent {
				integrity := writeMarketplaceTrailPackageFixture(t, root, scope)
				releaseClient = trailFixtureReleaseClientForBin(integrity, marketplaceTrailFixtureBin, func() string { return "1.2.3" })
			}

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			a := NewAPI()
			catalogReads, packageRuns := 0, 0
			a.projectProviderPackageComposition = &projectProviderPackageComposition{
				releaseClient: releaseClient,
				catalogClient: &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
					if req.URL.String() != ProjectProviderMarketplaceRegistryURL || req.Method != http.MethodGet {
						return nil, fmt.Errorf("unexpected catalog request: %s %s", req.Method, req.URL)
					}
					catalogReads++
					body := approvedCatalog
					if tc.catalogDrifts && catalogReads == 2 {
						body = `{"schema_version":"3","entries":[]}`
					}
					return &http.Response{
						StatusCode: http.StatusOK, Request: req, Header: make(http.Header),
						Body: io.NopCloser(strings.NewReader(body)),
					}, nil
				})},
				executable: executable,
				workingDir: root,
				prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
					packageRuns++
					if tc.replaceProject && packageRuns == 1 {
						if err := os.Rename(project, filepath.Join(root, "original-project")); err != nil {
							return err
						}
						if err := os.Mkdir(project, 0700); err != nil {
							return err
						}
					}
					if err := run.openCaptureRoot(ctx, root); err != nil {
						return err
					}
					return run.createFiles(ctx, root)
				},
			}

			var observer MarketplaceProviderComponentObserver
			var componentCalls int
			hooks := MarketplaceInstallHooks{
				LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
					t.Fatal("Trail used the ordinary catalog")
					return nil, false, nil
				},
				ServerExists: func(string) (bool, error) {
					t.Fatal("Trail checked the ordinary manifest namespace")
					return false, nil
				},
				CreateManifest: func(string, string) (string, error) {
					t.Fatal("Trail created an ordinary manifest")
					return "", nil
				},
				Install: func(context.Context, string, string, int) (CommandSettlementV1, error) {
					t.Fatal("Trail invoked the ordinary install executor")
					return CommandSettlementV1{}, nil
				},
			}
			if tc.components != "absent" {
				hooks.ProviderComponents = func(actionCtx context.Context, observed MarketplaceProviderComponentObserver) (MarketplaceProviderComponentCheck, error) {
					componentCalls++
					observer = observed
					unusedCheck := func(context.Context, MarketplaceProviderComponentObserver) error {
						t.Fatal("an unassembled project service reached the activation recheck")
						return nil
					}
					if tc.components == "ignored" {
						return unusedCheck, nil
					}
					if tc.components == "foreign" {
						foreign, stop := context.WithCancel(actionCtx)
						defer stop()
						if release, err := observed.Observe(foreign); !errors.Is(err, errMarketplaceProviderComponentObserverStale) || release != (MarketplaceProviderRelease{}) {
							t.Fatalf("foreign context obtained package evidence: release=%+v error=%v", release, err)
						}
						return unusedCheck, nil
					}
					packageRoot := filepath.Join(scope, "trail-code")
					want := MarketplaceProviderRelease{Provider: "trail", Installation: packageRoot, Source: packageRoot, Version: "1.2.3", ProjectRoot: originalProject.path}
					if release, err := observed.Observe(actionCtx); err != nil || release != want {
						t.Fatalf("original package evidence: release=%+v error=%v, want %+v", release, err, want)
					}
					switch tc.components {
					case "trust-pending":
						return nil, trustPending
					case "failed":
						return nil, componentFailure
					case "package-changed":
						bin := filepath.Join(packageRoot, filepath.FromSlash(marketplaceTrailFixtureBin))
						if err := os.Rename(bin, bin+".original"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(bin, []byte("fixture"), 0600); err != nil {
							t.Fatal(err)
						}
					case "project-changed":
						if err := os.Rename(project, filepath.Join(root, "original-project")); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(project, 0700); err != nil {
							t.Fatal(err)
						}
						stampPath = filepath.Join(root, "original-project", filepath.Join(".trail", "cache", ".cache", "wiring-stamp.json"))
					}
					return unusedCheck, nil
				}
			}
			result, err := a.InstallMarketplace(ctx, MarketplaceInstallRequest{
				ID: " trail ", Mode: "hub", ProjectSourceRoot: project,
			}, hooks)
			if err := a.CloseOwnedOperations(ctx); err != nil {
				t.Fatalf("close owned operations: %v", err)
			}
			if tc.packagePresent && !tc.replaceProject && !tc.catalogDrifts && tc.components != "absent" {
				if componentCalls != 1 {
					t.Fatalf("component settlement calls = %d, want 1", componentCalls)
				}
				if release, err := observer.Observe(ctx); !errors.Is(err, errMarketplaceProviderComponentObserverStale) || release != (MarketplaceProviderRelease{}) {
					t.Fatalf("retained observer obtained package evidence: release=%+v error=%v", release, err)
				}
			} else if componentCalls != 0 {
				t.Fatalf("component settlement ran before its original package and project were verified: %d", componentCalls)
			}

			causeMatches := errors.Is(err, tc.cause)
			if tc.stage == wiringStage {
				causeMatches = errors.Is(err, errMarketplaceTrailNativeWiring) && err.Error() == "MARKETPLACE_TRAIL_NATIVE_WIRING_PENDING" && (tc.cause == nil || causeMatches)
			}
			if !causeMatches || result.Mode != "hub" || result.Name != "trail" ||
				result.ManifestHash != "" || result.Settlement.CommitState != "" || result.PendingStage != tc.stage {
				t.Fatalf("Marketplace Trail result = %+v, error = %v", result, err)
			}
			if stampPath != "" {
				raw, err := os.ReadFile(stampPath)
				if err != nil || string(raw) != tc.stamp {
					t.Fatalf("read-only receiver changed native stamp: %v", err)
				}
			}
			subject := projectServiceSubject{workspace: originalProject.path, service: ProjectServiceTrail}
			if record, _, err := readProjectServiceAssociation(subject); err != nil || record != nil {
				t.Fatalf("pending install wrote a project-service association: record=%+v error=%v", record, err)
			}
			if _, err := os.Stat(filepath.Join(manifestRoot, projectServiceSlot(subject), "manifest.yaml")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pending install wrote a project-service manifest: %v", err)
			}
			pkg := result.ProjectProviderPackage
			if pkg == nil || pkg.State != tc.packageState || pkg.Published || pkg.CleanupPending {
				t.Fatalf("Marketplace Trail package result = %+v", pkg)
			}
			if catalogReads != 2 {
				t.Fatalf("catalog reads = %d, want selection and revalidation", catalogReads)
			}
			if tc.catalogDrifts {
				if packageRuns != 0 || pkg.ReadbackVerified || pkg.SettlementComplete {
					t.Fatalf("catalog drift reached the package owner: runs = %d, result = %+v", packageRuns, pkg)
				}
			} else if packageRuns == 0 || !pkg.SettlementComplete {
				t.Fatalf("package operation did not settle: runs = %d, result = %+v", packageRuns, pkg)
			}
			if tc.packagePresent && !tc.catalogDrifts {
				if !pkg.ReadbackVerified || pkg.ResolvedVersion != "1.2.3" || pkg.VersionState != "current" {
					t.Fatalf("package readback was lost: %+v", pkg)
				}
			}
			if !tc.packagePresent && (pkg.ReadbackVerified || pkg.FailureID != errProjectProviderReleaseHeld.Error()) {
				t.Fatalf("missing package result lost its release hold: %+v", pkg)
			}
		})
	}
}

func TestInstallMarketplaceTrailProjectContinuationRequiresObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	root := hardenedTempDir(t)
	original := observeProjectBindingRoot(root)
	if original.err != nil {
		t.Fatal(original.err)
	}
	state, err := NewAPI().continueMarketplaceTrailProject(ctx, root, original, nil, "", nil)
	if state != "" || err == nil || err.Error() != "PROJECT_SERVICE_INSTALLED_PACKAGE_UNISSUED" {
		t.Fatalf("continuation without the original observation: %v", err)
	}
}

func writeMarketplaceTrailPackageFixture(t *testing.T, root, scope string) string {
	t.Helper()
	pkg := filepath.Join(scope, "trail-code")
	bin := filepath.Join(pkg, filepath.FromSlash(marketplaceTrailFixtureBin))
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"` + marketplaceTrailFixtureBin + `"}}`
	const binContents = "fixture"
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(binContents), 0600); err != nil {
		t.Fatal(err)
	}
	return writeTrailPackageArchiveFixture(t, root, manifest, marketplaceTrailFixtureBin, binContents)
}
