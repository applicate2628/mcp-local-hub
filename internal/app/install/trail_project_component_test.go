package install

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

const trailProjectFixtureStamp = `{"version":"1.2.3","at":"2027-01-02T00:00:00Z","hosts":["agents"],"opts":{"global":false,"mcp":false,"hooks":true,"statusline":true}}`
const trailProjectFixtureSection = "<!-- trail:start -->\nTrail project instructions.\n<!-- trail:end -->\n"

func TestTrailProjectComponentMigratesAndDoesNotReplayReadyWiring(t *testing.T) {
	a := trailProjectFixture(t)
	const originalAgents = "# Project instructions\n\nKeep local guidance.\n"
	trailProjectFixtureWrite(t, a.ProjectRoot, "AGENTS.md", originalAgents)
	trailProjectFixtureWrite(t, a.ProjectRoot, "graft/INDEX.md", "old map index\n")
	trailProjectFixtureWrite(t, a.ProjectRoot, "graft/.graph/wiring.json", "old map graph\n")
	trailProjectFixtureWrite(t, a.ProjectRoot, ".codex/config.toml", "# selected Hub route\n")
	trailProjectFixtureWrite(t, a.ProjectRoot, ".git/info/exclude", "# local rules\n/local-only\n")
	runs := 0
	owner, err := withTrailProjectWiring(ProviderUpdateOwner{RequiredComponents: []string{}}, a,
		api.VerifyTrailProjectWiring, func(_ context.Context, got TrailProjectAdmission) (bool, error) {
			runs++
			if got.ProjectRoot != a.ProjectRoot || got.Release != a.Release {
				t.Fatalf("wrong project or release: %+v", got.Release)
			}
			trailProjectFixtureWrite(t, a.ProjectRoot, ".trail/README.md", "trail\n")
			if err := os.Rename(filepath.Join(a.ProjectRoot, "graft"), filepath.Join(a.ProjectRoot, ".trail", "cache")); err != nil {
				t.Fatal(err)
			}
			trailProjectFixtureWrite(t, a.ProjectRoot, "AGENTS.md", originalAgents+"\n"+trailProjectFixtureSection)
			trailProjectFixtureWrite(t, a.ProjectRoot, ".trail/cache/.cache/wiring-stamp.json", trailProjectFixtureStamp)
			trailProjectFixtureWrite(t, a.ProjectRoot, ".git/info/exclude", "# local rules\n/local-only\n/.trail\n")
			return true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if state, err := owner.VerifyComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); err != nil || state != ProviderUpdateComponentMissing {
		t.Fatalf("preflight state=%q err=%v", state, err)
	}
	if err := owner.PrepareComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); err != nil {
		t.Fatal(err)
	}
	if state, err := owner.VerifyComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); err != nil || state != ProviderUpdateComponentVerified {
		t.Fatalf("readback state=%q err=%v", state, err)
	}
	if err := owner.PrepareComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); err != nil || runs != 1 {
		t.Fatalf("ready wiring replayed: runs=%d err=%v", runs, err)
	}
}

func TestTrailProjectComponentHoldsPartialEffectsEvenWithCurrentStamp(t *testing.T) {
	a := trailProjectFixture(t)
	trailProjectFixtureWrite(t, a.ProjectRoot, "AGENTS.md", "# Project instructions\n")
	trailProjectFixtureWrite(t, a.ProjectRoot, ".mcp.json", `{}`)
	runs := 0
	owner, err := withTrailProjectWiring(ProviderUpdateOwner{RequiredComponents: []string{}}, a,
		api.VerifyTrailProjectWiring, func(context.Context, TrailProjectAdmission) (bool, error) {
			runs++
			trailProjectFixtureWrite(t, a.ProjectRoot, "AGENTS.md", "# Project instructions\n\n"+trailProjectFixtureSection)
			trailProjectFixtureWrite(t, a.ProjectRoot, ".trail/cache/.cache/wiring-stamp.json", trailProjectFixtureStamp)
			trailProjectFixtureWrite(t, a.ProjectRoot, ".mcp.json", `{"unexpected":true}`)
			return true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := owner.PrepareComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); !errors.Is(err, ErrTrailProjectWiringPending) {
		t.Fatalf("route drift did not hold the attempt: %v", err)
	}
	if state, err := owner.VerifyComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); state != ProviderUpdateComponentUnverified || !errors.Is(err, ErrTrailProjectWiringPending) {
		t.Fatalf("partial state was accepted: state=%q err=%v", state, err)
	}
	if err := owner.PrepareComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); runs != 1 || !errors.Is(err, ErrTrailProjectWiringPending) {
		t.Fatalf("partial attempt replayed: runs=%d err=%v", runs, err)
	}
}

func TestTrailProjectComponentRefusesUnboundOrWorkspaceTargets(t *testing.T) {
	a := trailProjectFixture(t)
	base := ProviderUpdateOwner{RequiredComponents: []string{}, componentProjectRoot: filepath.Join(a.ProjectRoot, "different")}
	if _, err := WithTrailProjectWiring(base, a); !errors.Is(err, ErrProviderUpdateStale) {
		t.Fatalf("different project bound: %v", err)
	}
	base.componentProjectRoot = a.ProjectRoot
	trailProjectFixtureWrite(t, a.ProjectRoot, "graft/workspace.json", `{"version":1,"children":["other"]}`)
	owner, err := withTrailProjectWiring(base, a, api.VerifyTrailProjectWiring, func(context.Context, TrailProjectAdmission) (bool, error) {
		t.Fatal("init must not run against a workspace parent")
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := owner.PrepareComponent(ctx, a.Installation, a.Release, TrailProjectWiringComponent); !errors.Is(err, ErrProviderUpdateUnsafe) {
		t.Fatalf("workspace parent did not fail preflight: %v", err)
	}
}

func TestTrailProjectInstructionPreservation(t *testing.T) {
	const original = "# Before\r\n<!-- graft:start -->\r\nold\r\n<!-- graft:end -->\r\n# After\r\n"
	const migrated = "# Before\r\n<!-- trail:start -->\r\nnew\r\n<!-- trail:end -->\r\n# After\r\n"
	if !trailProjectInstructionsPreserved([]byte(original), []byte(migrated)) {
		t.Fatal("isolated CRLF section replacement was refused")
	}
	for _, modified := range []string{"x" + migrated, migrated + "trailing content", "# Before\n" + migrated[len("# Before\r\n"):]} {
		if trailProjectInstructionsPreserved([]byte(original), []byte(modified)) {
			t.Fatalf("unrelated modifications accepted: %q", modified)
		}
	}
}

func TestTrailProjectGitExcludePreservation(t *testing.T) {
	for _, test := range []struct {
		before, after string
		ok            bool
	}{
		{"", "/.trail\n", true},
		{"/other", "/other\n/.trail\n", true},
		{"/other\r\n", "/other\r\n/.trail\n", true},
		{"/.trail\r\n", "/.trail\r\n", true},
		{"/.trail\n", "/.trail\n/.trail\n", false},
		{"/other\n", "/.trail\n", false},
		{"/other\n", "/other\n/.trail\n/unexpected\n", false},
	} {
		if got := trailProjectExcludePreserved([]byte(test.before), []byte(test.after)); got != test.ok {
			t.Errorf("Git exclude preservation before=%q after=%q want=%t", test.before, test.after, test.ok)
		}
	}
}

func TestTrailProjectPreflightRefusesLinkedStamp(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows launches Trail init")
	}
	for _, mapDir := range []string{trailProjectMap, trailProjectLegacyMap} {
		t.Run(mapDir, func(t *testing.T) {
			a := trailProjectFixture(t)
			trailProjectFixtureWrite(t, a.ProjectRoot, mapDir+"/.cache/unrelated.json", trailProjectFixtureStamp)
			path := func(relative string) string { return filepath.Join(a.ProjectRoot, filepath.FromSlash(relative)) }
			if err := os.Link(path(mapDir+"/.cache/unrelated.json"), path(mapDir+"/"+trailProjectStamp)); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(a.ProjectRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if _, err := captureTrailProjectPreimage(context.Background(), root); !errors.Is(err, ErrProviderUpdateUnsafe) {
				t.Fatalf("linked stamp accepted: %v", err)
			}
		})
	}
}

func TestTrailProjectPreflightChecksOnlySelectedKnownTrailHomeRepo(t *testing.T) {
	a := trailProjectFixture(t)
	known, err := json.Marshal(map[string]map[string]string{
		"example.test/owner/target": {"path": a.ProjectRoot},
		"example.test/owner/other":  {"path": t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	trailProjectFixtureWrite(t, a.TrailHome, "repos/known.json", string(known))
	trailProjectFixtureWrite(t, a.TrailHome, "repos/example.test/owner/other/notes", "unrelated data")
	if err := checkTrailProjectHomeWrites(context.Background(), a.ProjectRoot, a.TrailHome); err != nil {
		t.Fatalf("unrelated repo obstructed project preflight: %v", err)
	}
	trailProjectFixtureWrite(t, a.TrailHome, "repos/example.test/owner/target/notes", "obstructed destination")
	if err := checkTrailProjectHomeWrites(context.Background(), a.ProjectRoot, a.TrailHome); !errors.Is(err, ErrProviderUpdateUnsafe) {
		t.Fatalf("non-directory selected notes path accepted: %v", err)
	}
}

func TestTrailProjectPreflightRefusesLinkedTrailHomeBookkeeping(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows launches Trail init")
	}
	a := trailProjectFixture(t)
	trailProjectFixtureWrite(t, a.TrailHome, "repos/unrelated.json", "{}")
	if err := os.Link(filepath.Join(a.TrailHome, "repos", "unrelated.json"), filepath.Join(a.TrailHome, "repos", "known.json")); err != nil {
		t.Fatal(err)
	}
	if err := checkTrailProjectHomeWrites(context.Background(), a.ProjectRoot, a.TrailHome); !errors.Is(err, ErrProviderUpdateUnsafe) {
		t.Fatalf("linked Trail home bookkeeping accepted: %v", err)
	}
}

func trailProjectFixture(t *testing.T) TrailProjectAdmission {
	t.Helper()
	root, err := api.CanonicalWorkspacePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "trail-home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	return TrailProjectAdmission{
		Installation: "synthetic-installation", Release: ProviderUpdateRelease{Source: "synthetic-release", Version: "1.2.3"},
		ProjectRoot: root, NodeExecutable: filepath.Join(root, "node.exe"), PackageEntrypoint: filepath.Join(root, "trail.js"),
		GitExecutable: filepath.Join(root, "git.exe"), TrailHome: home,
		WithAdmission: func(ctx context.Context, _ bool, run func(context.Context) error) error { return run(ctx) },
	}
}

func trailProjectFixtureWrite(t *testing.T, root, relative, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
