//go:build windows

package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/process"
)

func TestCodexConfiguredSourceReadsProjectContributors(t *testing.T) {
	client, readIO, _, globalPath, systemRoot := configuredSourceFixture(t)
	projectPath := client.Client.ConfigPath()
	global, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalPath, append(global, "startup_timeout_sec = 17.0\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	const selected = "[mcp_servers.graphify]\ncommand = 'synthetic-project'\nargs = ['first', 'second']\nenabled = false\n"
	if err := os.WriteFile(projectPath, []byte(selected), 0o600); err != nil {
		t.Fatal(err)
	}
	systemPath := filepath.Join(systemRoot, "OpenAI", "Codex", "config.toml")
	user := map[string]any{"name": map[string]any{"type": "user", "file": globalPath, "profile": nil}, "version": "user-v1"}
	project := map[string]any{"name": map[string]any{"type": "project", "dotCodexFolder": filepath.Dir(projectPath)}, "version": "project-v1"}
	system := map[string]any{"name": map[string]any{"type": "system", "file": systemPath}, "version": "system-v1"}
	layer := func(meta map[string]any, entry map[string]any) map[string]any {
		return map[string]any{"name": meta["name"], "version": meta["version"], "config": configuredContributorDocument(entry)}
	}
	reply, err := json.Marshal(map[string]any{"id": 1, "result": map[string]any{
		"config": configuredContributorDocument(map[string]any{
			"command": "synthetic-project", "args": []any{"first", "second"}, "enabled": false,
			"startup_timeout_sec": 17.0, "tool_timeout_sec": nil, "environment_id": "local",
		}),
		"origins": map[string]any{
			"mcp_servers.graphify.command": project, "mcp_servers.graphify.args.0": project,
			"mcp_servers.graphify.args.1": project, "mcp_servers.graphify.enabled": project,
			"mcp_servers.graphify.startup_timeout_sec": user,
		},
		"layers": []any{
			layer(project, map[string]any{"command": "synthetic-project", "args": []any{"first", "second"}, "enabled": false}),
			layer(user, map[string]any{"command": "synthetic-reader", "enabled": false, "startup_timeout_sec": 17.0}),
			layer(system, nil),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	readIO.run = func(ctx context.Context, invocation process.StrictRunInvocation) (process.StrictRunResult, error) {
		t.Helper()
		calls++
		if filepath.Base(invocation.Command.Path) != "codex.exe" || invocation.Command.Dir != filepath.Dir(filepath.Dir(projectPath)) ||
			strings.Join(invocation.Command.Args[1:], "|") != "app-server|--listen|stdio://" || invocation.Sequence == nil ||
			invocation.Input != nil || invocation.InputLimit <= 0 || invocation.StdoutLimit != codexProviderInventoryStdoutLimit ||
			invocation.StderrLimit != codexProviderInventoryStderrLimit {
			t.Fatal("declaration changed or escaped the contained app-server invocation")
		}
		initial, done, err := invocation.Sequence.Advance(ctx, nil, false)
		if err != nil || done || bytes.Contains(initial, []byte("config/read")) {
			t.Fatal("read sent before initialize acknowledgement")
		}
		initReply := []byte("{\"id\":0,\"result\":{}}\n")
		followup, done, err := invocation.Sequence.Advance(ctx, initReply, false)
		if err != nil || done || !bytes.Contains(followup, []byte(`"method":"initialized"`)) ||
			!bytes.Contains(followup, []byte(`"method":"config/read"`)) || invocation.InputLimit != len(initial)+len(followup) {
			t.Fatal("initialize acknowledgement did not gate the ordered followup")
		}
		readReply := append(bytes.Clone(reply), '\n')
		if _, done, err := invocation.Sequence.Advance(ctx, readReply, false); err != nil || !done {
			t.Fatalf("matching receipt did not settle: %v", err)
		}
		captured := append(initReply, readReply...)
		return process.StrictRunResult{Stdout: process.StrictRunCapture{Prefix: captured, Bytes: len(captured)},
			SettledExit: &process.StrictRunSettledExit{}}, nil
	}
	profile, err := client.readConfiguredProjectProfile(t.Context(), "graphify", readIO)
	if err != nil {
		t.Fatalf("configured project contributors rejected: %v (cause: %v)", err, errors.Unwrap(err))
	}
	launch, err := profile.ConfiguredStdioLaunch()
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := profile.ConfiguredEnabled()
	if err != nil || enabled || launch.Command() != "synthetic-project" || !reflect.DeepEqual(launch.Args(), []string{"first", "second"}) ||
		string(profile.configured.fields["startup_timeout_sec"]) != "17" || string(profile.configured.fields["tool_timeout_sec"]) != "null" {
		t.Fatal("configured profile lost a project contributor, disabled state, or inherited timeout")
	}
	if calls != 1 || profile.readKind != codexNativeConfiguredRead || profile.configured.transport != nil ||
		len(profile.payload) != 0 || len(profile.result.Stdout.Prefix) != 0 || profile.result.Stdout.Bytes == 0 {
		t.Fatal("merged read retained broader native bytes or acquired legacy evidence")
	}
	if _, err := profile.SharedStdioSourceEvidence(); !errors.Is(err, ErrCodexConfiguredNativeProofUnavailable) {
		t.Fatalf("merged declaration issued shared writer evidence: %v", err)
	}
	target := MCPEntry{Name: "graphify", RelayExePath: "mcphub", RelayURL: "http://127.0.0.1:1/mcp"}
	if _, err := profile.ReadConfiguredSharedStdioTarget(t.Context(), target); !errors.Is(err, ErrCodexConfiguredNativeProofUnavailable) {
		t.Fatalf("merged declaration entered legacy writer readback: %v", err)
	}

	legacy := codexNativeMCPGet
	if _, err := client.readConfiguredProjectProfileWithKind(t.Context(), "graphify", readIO, &legacy); !errors.Is(err, ErrProjectClientPlanStale) || calls != 1 {
		t.Fatalf("legacy reentry silently switched protocols: %v (calls=%d)", err, calls)
	}
	reentry, err := client.readConfiguredProjectProfileWithKind(t.Context(), "graphify", readIO, &profile.readKind)
	if err != nil || calls != 2 || reentry.fingerprint != profile.fingerprint {
		t.Fatalf("same-kind reentry failed: %v (calls=%d)", err, calls)
	}
	if err := os.WriteFile(projectPath, []byte("[mcp_servers.graphify]\nenabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.readConfiguredProjectProfileWithKind(t.Context(), "graphify", readIO, &profile.readKind); !errors.Is(err, ErrProjectClientPlanStale) || calls != 2 {
		t.Fatalf("merged reentry silently switched protocols: %v (calls=%d)", err, calls)
	}
}

func TestCodexConfiguredReadQualifiesAssociatedNPMRoute(t *testing.T) {
	_, readIO, _, _, _ := configuredSourceFixture(t)
	shim, node, _ := configuredNPMFixture(t, readIO)
	lookup := func(string) (string, error) { return node, nil }
	command, err := resolveCodexProviderCommandWithLookup(shim, lookup, codexNativeConfiguredRead, "")
	if err != nil {
		t.Fatal(err)
	}
	if command.Path != node || strings.Join(command.Args[2:], "|") != "app-server|--listen|stdio://" {
		t.Fatal("app-server arguments escaped the qualified npm route")
	}
	files, definition, err := qualifyCodexConfiguredRoute(shim, command.Path, command.Args, codexNativeConfiguredRead)
	if err != nil || definition.version != "0.162.0" || len(files) == 0 {
		t.Fatalf("associated package and image refused: %v", err)
	}
	if command, err := resolveCodexProviderCommandWithLookup(shim, lookup, codexNativeConfiguredRead, "synthetic-project"); command != nil || err == nil {
		t.Fatal("read route accepted a selected declaration as an argument")
	}
}
