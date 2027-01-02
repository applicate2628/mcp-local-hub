//go:build windows

package clients

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestTrustedCodexProjectRootsAnchoredProfile(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, ".codex", "config.toml")
	if err := os.Mkdir(filepath.Dir(profile), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", "")
	// No candidate exists on disk. Discovery needs only the trusted global
	// profile, including when candidate configs cannot be read.
	alpha := filepath.Join(home, "absent", "Alpha")
	beta := filepath.Join(home, "absent", "Beta")
	conflict := filepath.Join(home, "absent", "Conflict")
	malformed := filepath.Join(home, "absent", "Malformed")
	unknown := filepath.Join(home, "absent", "Unknown")
	entries := fmt.Sprintf(`[projects]
%q = false
[projects.%q]
trust_level = 'trusted'
[projects.%q]
trust_level = 'trusted'
[projects.%q]
trust_level = 'trusted'
[projects.%q]
trust_level = 'trusted'
[projects.%q]
trust_level = 'untrusted'
[projects.%q]
trust_level = 'trusted'
[projects.%q]
trust_level = true
[projects."relative/path"]
trust_level = 'trusted'
`, malformed, beta, alpha, filepath.ToSlash(alpha)+"/", conflict, conflict+`\`, filepath.ToSlash(malformed), unknown)

	for _, scenario := range []struct {
		name    string
		profile string
		want    []string
		wantErr bool
	}{
		{name: "trusted equivalents", profile: entries, want: []string{alpha, beta}},
		{name: "no trust table", profile: "model = 'test'"},
		{name: "wrong trust table type", profile: "projects = []", wantErr: true},
		{name: "malformed TOML", profile: "[projects", wantErr: true},
		{name: "settings unrelated to project trust", profile: "cli_auth_credentials_store = 'file'\nproject_root_markers = []\n" + entries, want: []string{alpha, beta}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if err := os.WriteFile(profile, []byte(scenario.profile), 0o600); err != nil {
				t.Fatal(err)
			}
			roots, err := TrustedCodexProjectRoots(context.Background())
			if (err != nil) != scenario.wantErr || !slices.Equal(roots, scenario.want) {
				t.Fatalf("trusted roots = %q, err = %v, want %q, want error %v", roots, err, scenario.want, scenario.wantErr)
			}
		})
	}
	if _, err := os.Lstat(profile + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("discovery touched the profile lock: %v", err)
	}
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if roots, err := TrustedCodexProjectRoots(context.Background()); err == nil || len(roots) != 0 {
		t.Fatalf("missing profile returned roots %q, err = %v", roots, err)
	}
}

func TestTrustedCodexProjectRootsHomeOverrideAndLinkedProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("CODEX_HOME", home)
	t.Setenv("OPENAI_API_KEY", "synthetic-unused")
	root := filepath.Join(home, "absent")
	profile := filepath.Join(home, "config.toml")
	contents := fmt.Sprintf("[projects.%q]\ntrust_level = 'trusted'\n", root)
	if err := os.WriteFile(profile, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	assertRoots := func(t *testing.T) {
		t.Helper()
		roots, err := TrustedCodexProjectRoots(context.Background())
		if err != nil || !slices.Equal(roots, []string{root}) {
			t.Fatalf("trusted roots = %q, err = %v, want %q", roots, err, root)
		}
	}
	t.Run("ordinary profile", assertRoots)
	t.Run("linked profile", func(t *testing.T) {
		targetDir := t.TempDir()
		target := filepath.Join(targetDir, "trusted.toml")
		if err := os.WriteFile(target, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		junction := filepath.Join(t.TempDir(), "linked-root")
		createCodexJunctionForTest(t, junction, targetDir)
		if err := os.Remove(profile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(junction, "trusted.toml"), profile); err != nil {
			t.Skipf("file symlink unavailable: %v", err)
		}
		assertRoots(t)
		observation, err := ObserveCodexHomeFile(profile)
		if err != nil || !observation.IsSymlink() {
			t.Fatalf("observe selected profile: %v", err)
		}
		if same, err := observation.MatchesReferent(target); err != nil || !same {
			t.Fatalf("resolved referent does not match: %v", err)
		}
	})
}

func TestObserveCodexHomeFileRefusesRepointDuringRead(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "config.toml")
	first := filepath.Join(dir, "first.toml")
	second := filepath.Join(dir, "second.toml")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("[projects]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(first, profile); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}
	_, err := observeCodexHomeFile(profile, func(*os.File, os.FileInfo) error {
		if err := os.Remove(profile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(second, profile); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if !errors.Is(err, ErrProjectClientPlanStale) {
		t.Fatalf("repointing returned %v", err)
	}
}

func TestTrustedCodexProjectRootsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if roots, err := TrustedCodexProjectRoots(ctx); !errors.Is(err, context.Canceled) || len(roots) != 0 {
		t.Fatalf("canceled discovery returned roots %q, err = %v", roots, err)
	}
}
