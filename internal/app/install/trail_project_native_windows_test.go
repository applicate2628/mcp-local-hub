package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func TestTrailInitModuleManifestRequiresExactHeldPaths(t *testing.T) {
	root := t.TempDir()
	entry := filepath.Join(root, "dist", "bin", "trail.js")
	const main = "dist/bin/trail.js"
	if _, err := encodeTrailInitModuleManifest(root, entry, []string{main}); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]string{
		nil, {"dist/bin/other.js"}, {"../escape.js", main}, {main, main},
		{main, "node_modules\\local.js"}, {main, "node_modules/thing.js:stream"},
	} {
		if _, err := encodeTrailInitModuleManifest(root, entry, files); !errors.Is(err, ErrProviderUpdateEvidence) {
			t.Fatalf("unexpected manifest admission for %q: %v", files, err)
		}
	}
	if _, err := encodeTrailInitModuleManifest(root, filepath.Join(root, "trail.js"), []string{main}); !errors.Is(err, ErrProviderUpdateEvidence) {
		t.Fatalf("selected entrypoint was not bound to the held path: %v", err)
	}
}

func TestTrailInitLoaderReceiptRequiresBranchTerminalProof(t *testing.T) {
	for _, ready := range []string{"R0000", "RLCS0"} {
		if err := checkTrailInitLoaderReceipt([]byte(ready)); err != nil {
			t.Fatalf("completed receipt %q refused: %v", ready, err)
		}
	}
	for _, incomplete := range []string{"", "RC0", "RL000", "RLC00", "RL0S0", "R0CS0", "RLCF0", "RLCSX"} {
		if err := checkTrailInitLoaderReceipt([]byte(incomplete)); err == nil {
			t.Fatalf("unsettled or malformed receipt %q accepted", incomplete)
		}
	}
}

func TestTrailInitLoaderReceivesDetachedChildCompletion(t *testing.T) {
	node := os.Getenv("MCPHUB_TEST_TRAIL_CODEX_NODE")
	if node == "" {
		t.Skip("requires an admitted physical Node executable")
	}
	physicalNode, err := process.CanonicalizePathStrict(node)
	if err != nil || !trailProjectAbsolute(node) || !strings.EqualFold(physicalNode, node) {
		t.Fatalf("native fixture input must name the physical Node executable: %v", err)
	}
	trailNativeFixtureTemp(t)
	t.Run("admitted worker completes", func(t *testing.T) { runTrailInitBranchFixture(t, node, true) })
	t.Run("worker denied", func(t *testing.T) { runTrailInitBranchFixture(t, node, false) })
}

func runTrailInitBranchFixture(t *testing.T, node string, admitDependency bool) {
	t.Helper()
	base := t.TempDir()
	packageRoot, state := filepath.Join(base, "package"), filepath.Join(base, "state")
	if err := api.SecureCreateParentDirForConfigLock(state); err != nil {
		t.Fatal(err)
	}
	trailProjectFixtureWrite(t, packageRoot, "package.json", `{"type":"module"}`)
	trailProjectFixtureWrite(t, packageRoot, "dist/bin/branch-dependency.js", `
import { writeFileSync } from 'node:fs';
writeFileSync('branch-dependency-executed', 'executed');
`)
	trailProjectFixtureWrite(t, packageRoot, "dist/bin/trail.js", `
import { spawn } from 'node:child_process';
if (process.argv[2] === '_trail-branches') {
    try { await import('./branch-dependency.js'); } catch { }
} else {
    const child = spawn(process.execPath, [process.argv[1], '_trail-branches', process.cwd()], {
        detached: true, stdio: 'ignore', windowsHide: true,
    });
    child.unref();
}
`)
	modules := []string{"dist/bin/trail.js", "package.json"}
	if admitDependency {
		modules = append([]string{"dist/bin/branch-dependency.js"}, modules...)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	attempted, err := runTrailProjectInitBound(ctx, TrailProjectAdmission{
		Installation: packageRoot, ProjectRoot: base, NodeExecutable: node,
		PackageEntrypoint: filepath.Join(packageRoot, "dist", "bin", "trail.js"),
		GitExecutable:     filepath.Join(base, "git.exe"), TrailHome: base,
	}, func(context.Context, string) ([]string, error) {
		return modules, nil
	}, func(ctx context.Context, manifest []byte) (*trailInitModuleFence, error) {
		return openTrailInitModuleFenceAt(ctx, state, manifest)
	})
	sentinel := filepath.Join(base, "branch-dependency-executed")
	if admitDependency {
		if !attempted || err != nil {
			t.Fatalf("detached completion did not reach the owning operation: attempted=%t err=%v", attempted, err)
		}
		if body, err := os.ReadFile(sentinel); err != nil || string(body) != "executed" {
			t.Fatalf("successful detached worker did not evaluate its admitted dependency: %v", err)
		}
	} else {
		var failed *TrailProjectInitProcessError
		if !attempted || !errors.As(err, &failed) || !failed.Result.Root.Known || failed.Result.Root.ExitCode != 0 ||
			!strings.Contains(err.Error(), "refused an unqualified module") {
			t.Fatalf("detached denial did not reach the owning operation: attempted=%t err=%v", attempted, err)
		}
		if _, err := os.Lstat(sentinel); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unadmitted dependency was evaluated: %v", err)
		}
	}
	if entries, err := os.ReadDir(state); err != nil || len(entries) != 0 {
		t.Fatalf("loader temp files unsettled: count=%d err=%v", len(entries), err)
	}
}

func TestTrailInitReceivesOnlyMissingOriginalReleaseProof(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	observationErr := errors.New("initial member observation retained a failure")
	releaseErr := errors.New("original handle close failed")
	original := &trailInitOriginalFixture{t: t, ctx: ctx, observationErr: observationErr, releaseErr: releaseErr}
	initial := process.ForegroundResult{Outcome: process.ForegroundOutcome{Pending: []string{"original-root-wait", "original-job-members"}}}
	final, err := receiveTrailProjectInitOriginal(ctx, original, initial)
	if !errors.Is(err, observationErr) || !errors.Is(err, releaseErr) || !final.ReleaseAttempted || final.Native == nil ||
		!final.Native.MembersExited || final.Root == nil || !final.Root.Known || final.Root.ExitCode != 71 {
		t.Fatalf("original outcomes were lost: final=%+v err=%v", final, err)
	}
	if initial.Root.Known || initial.Native.MembersExited || len(initial.Outcome.Pending) != 2 {
		t.Fatalf("initial foreground outcome was altered: %+v", initial)
	}
	// This is the result shape for a foreground that already entered release.
	initial.Native, initial.Root = *final.Native, *final.Root
	if after, err := receiveTrailProjectInitOriginal(ctx, original, initial); err != nil || after.ReleaseAttempted {
		t.Fatalf("prior release was retried: final=%+v err=%v", after, err)
	}
	if !slices.Equal(original.calls, []string{"observe", "wait", "release"}) {
		t.Fatalf("unexpected original operations: %v", original.calls)
	}
}

type trailInitOriginalFixture struct {
	t                          *testing.T
	ctx                        context.Context
	calls                      []string
	observationErr, releaseErr error
}

func (*trailInitOriginalFixture) Created() bool { return true }

func (f *trailInitOriginalFixture) ObserveOriginal(ctx context.Context, natural bool) (process.ContainedNativeSnapshot, error) {
	if ctx != f.ctx || natural {
		f.t.Fatal("settlement must receive the original operation context")
	}
	f.calls = append(f.calls, "observe")
	return process.ContainedNativeSnapshot{MembersExited: true}, f.observationErr
}

func (f *trailInitOriginalFixture) WaitOriginalContext(ctx context.Context) process.OriginalRootWait {
	if ctx != f.ctx {
		f.t.Fatal("wait must receive the original operation context")
	}
	f.calls = append(f.calls, "wait")
	return process.OriginalRootWait{Known: true, ExitCode: 71}
}

func (f *trailInitOriginalFixture) ReleaseOriginal() (*process.ContainedProcessSettlement, error) {
	f.calls = append(f.calls, "release")
	return nil, f.releaseErr
}

func trailNativeFixtureTemp(t *testing.T) {
	t.Helper()
	temp, err := process.CanonicalizePathStrict(os.TempDir())
	if err != nil {
		t.Fatalf("resolve private fixture temporary directory: %v", err)
	}
	if drive := filepath.VolumeName(temp); drive == "" || strings.EqualFold(drive, "C:") || strings.EqualFold(drive, os.Getenv("SystemDrive")) {
		t.Fatal("native fixture requires TEMP on an admitted non-system volume")
	}
}

// The opt-in inputs must be the runner's qualified installed distribution and
// signed executables. This exercises project init, not native hook dispatch.
func TestTrailProjectWiringRunsInstalledCLIOnce(t *testing.T) {
	packageRoot := os.Getenv("MCPHUB_TEST_TRAIL_CODEX_PACKAGE")
	node := os.Getenv("MCPHUB_TEST_TRAIL_CODEX_NODE")
	git := os.Getenv("MCPHUB_TEST_TRAIL_GIT")
	if packageRoot == "" && node == "" && git == "" {
		t.Skip("requires an admitted local Trail package, Node, and Git for Windows")
	}
	for _, path := range []string{packageRoot, node, git} {
		if !trailProjectAbsolute(path) {
			t.Fatal("all three native fixture inputs must be clean absolute paths")
		}
		physical, err := process.CanonicalizePathStrict(path)
		if err != nil || !strings.EqualFold(physical, path) {
			t.Fatalf("native fixture input must name the physical installation: %v", err)
		}
	}
	trailNativeFixtureTemp(t)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	metadataPath := filepath.Join(packageRoot, "package.json")
	metadata, err := api.ReadTrailInstalledProjectServiceMetadata(ctx, metadataPath)
	if err != nil {
		t.Fatalf("read installed Trail metadata: %v", err)
	}
	var distribution struct {
		Name, Version string
		Bin           map[string]string
	}
	if err := json.Unmarshal(metadata.Raw, &distribution); err != nil || distribution.Name != "@trailhq/trail-code" || distribution.Version == "" {
		t.Fatalf("expected official Trail package metadata: %v", err)
	}
	bin := filepath.FromSlash(distribution.Bin["trail"])
	if !filepath.IsLocal(bin) || filepath.Base(bin) != "trail.js" {
		t.Fatal("installed package must declare its local Trail JavaScript entrypoint")
	}
	entry := filepath.Join(packageRoot, bin)
	for _, path := range []string{node, git, entry} {
		if _, err := api.ReadProjectServiceProviderDigest(ctx, path); err != nil {
			t.Fatalf("observe an admitted native fixture file: %v", err)
		}
	}

	base := t.TempDir()
	project := filepath.Join(base, "project")
	home := filepath.Join(base, "home")
	trailHome := filepath.Join(home, ".trail")
	state := filepath.Join(base, "hub-state")
	roaming, local, scratch := filepath.Join(home, "roaming"), filepath.Join(home, "local"), filepath.Join(base, "tmp")
	for _, dir := range []string{project, trailHome, roaming, local, scratch} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := api.SecureCreateParentDirForConfigLock(state); err != nil {
		t.Fatalf("open private fixture state root: %v", err)
	}
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home, "APPDATA": roaming, "LOCALAPPDATA": local,
		"TEMP": scratch, "TMP": scratch, "GRAFT_DIR": "",
	} {
		t.Setenv(name, value)
	}
	project, err = api.CanonicalWorkspacePath(project)
	if err != nil {
		t.Fatal(err)
	}
	gitRun := func(args ...string) []byte {
		t.Helper()
		out, err := runInstalledTrailGit(ctx, project, git, args...)
		if err != nil {
			t.Fatalf("fixture Git %s: %v", args[0], err)
		}
		return out
	}
	gitRun("init", "--quiet", "--template=")
	gitRun("config", "--local", "user.name", "Trail Fixture")
	gitRun("config", "--local", "user.email", "trail-fixture@example.invalid")
	gitRun("config", "--local", "core.autocrlf", "false")
	const originalAgents = "# Private fixture\n\nKeep this project guidance.\n"
	const originalExclude = "/graft/\n/local-only/\n"
	const originalIndex = "# Private legacy Trail map\n"
	const originalRoute = "[mcp_servers.trail-mcphub]\nurl = 'http://127.0.0.1:19277/mcp'\n"
	trailProjectFixtureWrite(t, project, "AGENTS.md", originalAgents)
	trailProjectFixtureWrite(t, project, trailProjectGitExclude, originalExclude)
	trailProjectFixtureWrite(t, project, "graft/INDEX.md", originalIndex)
	trailProjectFixtureWrite(t, project, ".codex/config.toml", originalRoute)
	gitRun("add", "--", "AGENTS.md")
	gitRun("commit", "--quiet", "-m", "Fixture preimage")
	gitRun("check-ignore", "--", "graft/INDEX.md")
	tracked := gitRun("ls-files", "--stage", "-z")

	readProject := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(project, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	verifyRoute := func(ctx context.Context) error {
		data, err := os.ReadFile(filepath.Join(project, ".codex", "config.toml"))
		if err != nil {
			return err
		}
		if !bytes.Equal(data, []byte(originalRoute)) {
			return errors.New("private project HTTP route changed")
		}
		return ctx.Err()
	}
	release := ProviderUpdateRelease{Source: packageRoot, Version: distribution.Version}
	pin := ProviderUpdatePackage{Installation: packageRoot, Current: release, Target: release, Qualified: true, Settled: true}
	// This opt-in fixture owns its module inventory and temp-root admission.
	// Connected setup only receives publisher-qualified names from WithInputsHeld.
	var fixtureModules []string
	if err := fs.WalkDir(os.DirFS(packageRoot), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			fixtureModules = append(fixtureModules, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(fixtureModules)
	runFixture := func(ctx context.Context, admission TrailProjectAdmission) (bool, error) {
		return runTrailProjectInitBound(ctx, admission,
			func(ctx context.Context, selected string) ([]string, error) {
				if selected != packageRoot {
					return nil, ErrProviderUpdateStale
				}
				return fixtureModules, ctx.Err()
			},
			func(ctx context.Context, manifest []byte) (*trailInitModuleFence, error) {
				return openTrailInitModuleFenceAt(ctx, state, manifest)
			},
		)
	}
	writeAdmissions := 0
	settle := func() []ProviderUpdateComponentResult {
		t.Helper()
		admission := installedTrailAdmission{
			root: project, version: release.Version, verify: verifyRoute,
			stateDir: func() (string, error) { return state, nil },
			gitPreimage: func(ctx context.Context) (installedTrailGitPreimage, error) {
				return captureInstalledTrailGitPreimage(ctx, project, git, runInstalledTrailGit)
			},
			// The project and the complete Trail home are private to this
			// fixture. No other setup or upkeep can write any destination.
			withWriterAdmission: func(_ context.Context, apply func() error) error { return apply() },
		}
		owner, err := withTrailProjectWiring(ProviderUpdateOwner{
			RequiredComponents: []string{},
			ObservePackage: func(ctx context.Context) (ProviderUpdatePackage, error) {
				return pin, verifyRoute(ctx)
			},
		}, TrailProjectAdmission{
			Installation: packageRoot, Release: release, ProjectRoot: project,
			NodeExecutable: node, PackageEntrypoint: entry, GitExecutable: git, TrailHome: trailHome,
			WithAdmission: func(ctx context.Context, apply bool, run func(context.Context) error) error {
				if apply {
					writeAdmissions++
				}
				return admission.withAdmission(ctx, apply, run)
			},
		}, api.VerifyTrailProjectWiring, runFixture)
		if err != nil {
			t.Fatal(err)
		}
		result, err := owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
		if err != nil {
			t.Fatalf("settle native Trail project wiring: %v", err)
		}
		return result
	}
	if ready, err := api.VerifyTrailProjectWiring(ctx, project, release.Version); ready || err != nil {
		t.Fatalf("fixture must require first-time wiring: ready=%t error=%v", ready, err)
	}
	want := []ProviderUpdateComponentResult{{Name: TrailProjectWiringComponent, State: ProviderUpdateComponentVerified, PrepareAttempted: true}}
	if got := settle(); !slices.Equal(got, want) || writeAdmissions != 1 {
		t.Fatalf("first setup = %+v, write admissions=%d", got, writeAdmissions)
	}
	agents, exclude := readProject("AGENTS.md"), readProject(trailProjectGitExclude)
	if !bytes.HasPrefix(agents, []byte(originalAgents)) || !bytes.Contains(agents, []byte("<!-- trail:start -->")) ||
		!bytes.HasPrefix(exclude, []byte(originalExclude)) || !trailProjectHasExcludeRule(exclude) {
		t.Fatal("native init did not preserve the original project guidance and ignore rules")
	}
	if _, err := os.Lstat(filepath.Join(project, trailProjectLegacyMap)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("native init did not migrate the legacy map: %v", err)
	}
	if !bytes.Equal(readProject(".trail/cache/INDEX.md"), []byte(originalIndex)) || !bytes.Equal(gitRun("ls-files", "--stage", "-z"), tracked) {
		t.Fatal("native init changed the legacy map bytes or tracked index entries")
	}
	stampPath := filepath.ToSlash(filepath.Join(trailProjectMap, trailProjectStamp))
	stamp := readProject(stampPath)
	want[0].PrepareAttempted = false
	if got := settle(); !slices.Equal(got, want) || writeAdmissions != 1 {
		t.Fatalf("fresh owner repeated setup: result=%+v write admissions=%d", got, writeAdmissions)
	}
	if !bytes.Equal(readProject(stampPath), stamp) || !bytes.Equal(readProject("AGENTS.md"), agents) ||
		!bytes.Equal(readProject(trailProjectGitExclude), exclude) || !bytes.Equal(readProject(".codex/config.toml"), []byte(originalRoute)) {
		t.Fatal("fresh owner changed the settled wiring or project HTTP route")
	}
}
