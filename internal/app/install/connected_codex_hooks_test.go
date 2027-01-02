package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"
)

func TestConnectedCodexRegistrationBindsLinkedFile(t *testing.T) {
	dir := t.TempDir()
	hooks := filepath.Join(dir, "hooks.json")
	if _, err := observeConnectedCodexRegistration(hooks); !errors.Is(err, errConnectedCodexHooksAbsent) {
		t.Fatalf("absent registration: got %v, want absent", err)
	}
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte(`{"hooks":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(first, hooks); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("could not create fixture symlink: %v", err)
		}
		t.Fatal(err)
	}
	before, err := observeConnectedCodexRegistration(hooks)
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := os.Lstat(before.referent)
	if err != nil || !os.SameFile(target, actual) {
		t.Fatalf("registration did not resolve to its physical target: %v", err)
	}
	stable, err := observeConnectedCodexRegistration(hooks)
	if err != nil || !before.same(stable) {
		t.Fatalf("unchanged registration did not match its earlier observation: %v", err)
	}
	if err := os.Remove(hooks); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, hooks); err != nil {
		t.Fatal(err)
	}
	after, err := observeConnectedCodexRegistration(hooks)
	if err != nil || before.same(after) {
		t.Fatalf("retargeted registration reused the earlier binding: %v", err)
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if _, err := observeConnectedCodexRegistration(hooks); !errors.Is(err, ErrTrailCodexHookUnverified) || errors.Is(err, errConnectedCodexHooksAbsent) {
		t.Fatalf("dangling registration: got %v, want unverified binding", err)
	}
}

func TestConnectedCodexHooksRejectDifferentReleaseAndProfile(t *testing.T) {
	home := t.TempDir()
	root, err := api.CanonicalWorkspacePath(home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	connected := &api.ConnectedTrailPackage{
		Installation: filepath.Join(home, "package"), Version: "0.35.3",
		NodeExecutable: filepath.Join(home, "node.exe"), TrailHome: filepath.Join(home, ".trail"),
	}
	current := ProviderUpdateRelease{Source: connected.Installation, Version: connected.Version}
	wrong := ProviderUpdateRelease{Source: connected.Installation, Version: "0.35.2"}
	pin := ProviderUpdatePackage{Installation: connected.Installation, Current: current, Target: wrong, Qualified: true, Settled: true}
	if err := verifyConnectedCodexHooks(ctx, root, pin, connected); !errors.Is(err, ErrProviderUpdateStale) {
		t.Fatalf("different release: got %v, want stale pin", err)
	}
	pin.Target = current
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex-other"))
	if err := verifyConnectedCodexHooks(ctx, root, pin, connected); !errors.Is(err, ErrTrailCodexHookUnverified) {
		t.Fatalf("different native profile: got %v, want unverified shared hooks", err)
	}
}

func TestConnectedCodexHookRowsRequireCurrentSharedNativeTrust(t *testing.T) {
	home := t.TempDir()
	hooks := filepath.Join(home, ".codex", "hooks.json")
	shim := filepath.Join(home, ".codex", "hooks", "graft", "graft-hooks.cjs")
	row := func(event, matcher, argument string) clients.CodexProjectHook {
		return clients.CodexProjectHook{
			EventName: event, Matcher: matcher, HandlerType: "command",
			Command: `node "` + filepath.ToSlash(shim) + `" ` + argument + ` || exit 0`,
			Source:  "user", SourcePath: filepath.ToSlash(hooks), Enabled: true,
			TrustStatus: "trusted", CurrentHash: "sha256:" + strings.Repeat("b", 64),
		}
	}
	rows := []clients.CodexProjectHook{
		row("sessionStart", "startup|resume|clear|compact", "session-start"),
		row("userPromptSubmit", "", "prompt"),
		row("postToolUse", "apply_patch|Write|Edit|MultiEdit", "post-edit"),
		row("postToolUse", "Bash", "codex-post-bash"),
		row("preToolUse", "Bash", "pre-bash"),
		row("stop", "", "stop"),
		{Source: "user", SourcePath: hooks, Command: "unrelated hook"},
		{Source: "project", SourcePath: filepath.Join(home, "project", ".codex", "hooks.json"),
			Command: `node "` + filepath.ToSlash(filepath.Join(home, "project", "graft-hooks.cjs")) + `" stop || exit 0`},
	}
	for _, tc := range []struct {
		name   string
		change func([]clients.CodexProjectHook) []clients.CodexProjectHook
		want   error
	}{
		{name: "trusted with unrelated hooks"},
		{name: "one absent", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			return rows[1:]
		}, want: errConnectedCodexHooksAbsent},
		{name: "one disabled", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[2].Enabled = false
			return rows
		}, want: errConnectedCodexHooksDisabled},
		{name: "trust required", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[4].TrustStatus = "untrusted"
			return rows
		}, want: ErrTrailCodexHookTrustPending},
		{name: "trust no longer current", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[3].TrustStatus = "modified"
			return rows
		}, want: ErrTrailCodexHookTrustPending},
		{name: "hash missing despite trusted label", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[2].CurrentHash = ""
			return rows
		}, want: ErrTrailCodexHookUnverified},
		{name: "wrong native source", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[2].Source = "project"
			return rows
		}, want: ErrTrailCodexHookUnverified},
		{name: "wrong shared path", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[2].SourcePath = filepath.Join(home, "other", "hooks.json")
			return rows
		}, want: ErrTrailCodexHookUnverified},
		{name: "inexact command", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[1].Command += " && another-command"
			return rows
		}, want: ErrTrailCodexHookUnverified},
		{name: "duplicate exact registration", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			return append(rows, rows[0])
		}, want: ErrTrailCodexHookUnverified},
		{name: "wrong matcher", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[0].Matcher = ".*"
			return rows
		}, want: ErrTrailCodexHookUnverified},
		{name: "wrong handler type", change: func(rows []clients.CodexProjectHook) []clients.CodexProjectHook {
			rows[0].HandlerType = "prompt"
			return rows
		}, want: ErrTrailCodexHookUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reported := slices.Clone(rows)
			if tc.change != nil {
				reported = tc.change(reported)
			}
			if err := checkConnectedCodexHookRows(reported, hooks, shim); !errors.Is(err, tc.want) {
				t.Errorf("verify native rows: got %v, want %v", err, tc.want)
			}
		})
	}
}
