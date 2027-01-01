package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/app/workspace"
	"mcp-local-hub/internal/binaryadmission"
)

func codexProfileRegistry(t *testing.T, rows ...api.WorkspaceEntry) {
	t.Helper()
	state := t.TempDir()
	t.Setenv("LOCALAPPDATA", state)
	t.Setenv("XDG_STATE_HOME", state)
	path, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := api.SecureCreateParentDirForConfigLock(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	registry := api.NewRegistry(path)
	registry.Workspaces = rows
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
}

func codexProfileRegisteredRow(t *testing.T, project, language string) api.WorkspaceEntry {
	t.Helper()
	root, err := api.CanonicalWorkspacePath(project)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	return api.WorkspaceEntry{WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: selector, Language: language, Port: 9317}
}

func runCodexProfile(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	return runWorkspaceRead(t, func(context.Context) ([]api.DaemonStatus, error) {
		return nil, api.ErrSupervisorIPCUnavailable
	}, "codex-profile", args...)
}

func runWorkspaceRead(t *testing.T, status func(context.Context) ([]api.DaemonStatus, error), subcommand string, args ...string) ([]byte, error) {
	t.Helper()
	command := newWorkspaceCmd(func() WorkspaceProfileReads { return workspace.NewReader(api.NewAPI(), status) })
	command.SilenceUsage = true
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs(append([]string{subcommand}, args...))
	err := command.Execute()
	return stdout.Bytes(), err
}
func assertCodexProfileURLs(t *testing.T, contents []byte, project, language string, routePort, buildPort int) {
	t.Helper()
	selector, err := api.ProjectBindingSelector(project)
	if err != nil {
		t.Fatal(err)
	}
	langURL := fmt.Sprintf("http://127.0.0.1:%d/lsp/%s/mcp/project/%s", routePort, language, selector)
	buildURL := fmt.Sprintf("http://127.0.0.1:%d/mcp/project/%s", buildPort, selector)
	assertCodexProfileEndpoints(t, contents, []workspace.Endpoint{{Name: "mcp-language-server-" + language, URL: langURL}, {Name: "mcp-cbuild", URL: buildURL}})
}

func assertCodexProfileEndpoints(t *testing.T, contents []byte, want []workspace.Endpoint) {
	t.Helper()
	var parsed struct {
		Servers map[string]struct {
			URL     string `toml:"url"`
			Enabled bool   `toml:"enabled"`
		} `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(contents, &parsed); err != nil {
		t.Fatalf("parse Codex profile: %v\n%s", err, contents)
	}
	if len(parsed.Servers) != len(want) {
		t.Fatalf("got %d endpoints, want %d", len(parsed.Servers), len(want))
	}
	for _, ep := range want {
		if got := parsed.Servers[ep.Name]; !got.Enabled || got.URL != ep.URL {
			t.Errorf("profile differs for %s", ep.Name)
		}
	}
}

func TestWorkspaceCodexProfileDiscoversNestedWorkingDirectory(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "compile_commands.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(project, "src", "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	codexProfileRegistry(t, codexProfileRegisteredRow(t, project, "clangd"))
	t.Chdir(nested)
	profile, err := runCodexProfile(t, "--route-port=18137", "--cbuild-port=18143")
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileURLs(t, profile, project, "clangd", 18137, 18143)
	assertCodexProfilePathAbsent(t, filepath.Join(project, ".codex"))
}

func TestWorkspaceCodexProfilePrefersNearestProjectBoundary(t *testing.T) {
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, ".clangd"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(outer, "registered")
	child := filepath.Join(inner, "child")
	unregistered := filepath.Join(inner, "different-repository")
	for _, dir := range []string{child, filepath.Join(unregistered, ".git")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--route-port=18137", "--cbuild-port=18143"}
	outerRow := codexProfileRegisteredRow(t, outer, "clangd")
	innerRow := codexProfileRegisteredRow(t, inner, "clangd")
	t.Run("nearest registered root at cwd and from child", func(t *testing.T) {
		codexProfileRegistry(t, outerRow, innerRow)
		t.Setenv("CODEX_HOME", t.TempDir())
		for _, cwd := range []string{outer, inner, child} {
			t.Chdir(cwd)
			profile, err := runCodexProfile(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			want := inner
			if cwd == outer {
				want = outer
			}
			assertCodexProfileURLs(t, profile, want, "clangd", 18137, 18143)
		}
		if _, err := runCodexProfile(t, append(args, "--apply")...); err != nil {
			t.Fatal(err)
		}
		assertCodexProfilePathAbsent(t, filepath.Join(outer, ".codex"))
		assertCodexProfilePathAbsent(t, filepath.Join(child, ".codex"))
		if _, err := os.Stat(filepath.Join(inner, ".codex", "config.toml")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unregistered nearer git repository", func(t *testing.T) {
		codexProfileRegistry(t, outerRow, innerRow)
		t.Chdir(unregistered)
		if _, err := runCodexProfile(t, append(args, "--apply")...); err == nil || !strings.Contains(err.Error(), "no registered project") {
			t.Fatalf("unexpected nested registration outcome: %v", err)
		}
		assertCodexProfilePathAbsent(t, filepath.Join(unregistered, ".codex"))
		assertCodexProfilePathAbsent(t, filepath.Join(outer, ".codex"))
	})
	t.Run("duplicate rows for the same nearest directory", func(t *testing.T) {
		codexProfileRegistry(t, outerRow, innerRow, innerRow)
		t.Chdir(child)
		if _, err := runCodexProfile(t, append(args, "--apply")...); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("unexpected duplicate registration outcome: %v", err)
		}
		assertCodexProfilePathAbsent(t, filepath.Join(outer, ".codex"))
	})
	t.Run("nearest root has another registered language", func(t *testing.T) {
		codexProfileRegistry(t, outerRow, codexProfileRegisteredRow(t, inner, "go"))
		t.Chdir(child)
		profile, err := runCodexProfile(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		assertCodexProfileURLs(t, profile, inner, "go", 18137, 18143)
		if _, err := runCodexProfile(t, append(args, "--language", "clangd", "--apply")...); err == nil || !strings.Contains(err.Error(), "no registered project") {
			t.Fatalf("unexpected wrong language outcome: %v", err)
		}
		assertCodexProfilePathAbsent(t, filepath.Join(outer, ".codex"))
	})
	t.Run("explicit alias resolves the selected registration", func(t *testing.T) {
		codexProfileRegistry(t, outerRow, innerRow)
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(inner, alias); err != nil {
			t.Skipf("symlink support unavailable: %v", err)
		}
		profile, err := runCodexProfile(t, append(args, "--project-root", alias)...)
		if err != nil {
			t.Fatal(err)
		}
		assertCodexProfileURLs(t, profile, inner, "clangd", 18137, 18143)
	})
}

func TestWorkspaceCodexProfileAppliesOnceAndPreservesExistingBytes(t *testing.T) {
	project := t.TempDir()
	codexProfileRegistry(t, codexProfileRegisteredRow(t, project, "go"))
	args := []string{"--project-root", project, "--language=go", "--route-port=18137", "--cbuild-port=18143"}
	profile, err := runCodexProfile(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileURLs(t, profile, project, "go", 18137, 18143)
	args = append(args, "--apply")
	if _, err := runCodexProfile(t, args...); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, ".codex", "config.toml")
	if written, err := os.ReadFile(path); err != nil || !bytes.Equal(written, profile) {
		t.Fatalf("created bytes %q, err=%v\nwant %q", written, err, profile)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runCodexProfile(t, args...); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("exact reapply changed config identity or mtime: %v", err)
	}
	userBytes := []byte("custom user bytes [\n")
	if err := os.WriteFile(path, userBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCodexProfile(t, args...); err == nil || !strings.Contains(err.Error(), "different contents") {
		t.Fatalf("unexpected existing config outcome: %v", err)
	}
	if written, err := os.ReadFile(path); err != nil || !bytes.Equal(written, userBytes) {
		t.Fatalf("existing config changed: %q, err=%v", written, err)
	}
}

func TestWorkspaceCodexProfileRefusesUnregisteredOrAmbiguousProjects(t *testing.T) {
	project := t.TempDir()
	matching := codexProfileRegisteredRow(t, project, "clangd")
	for _, test := range []struct {
		name  string
		rows  []api.WorkspaceEntry
		error string
	}{
		{"unregistered", nil, "no registered project"},
		{"ambiguous", []api.WorkspaceEntry{matching, matching}, "ambiguous"},
	} {
		t.Run(test.name, func(t *testing.T) {
			codexProfileRegistry(t, test.rows...)
			_, err := runCodexProfile(t, "--project-root", project, "--route-port=18137", "--cbuild-port=18143", "--apply")
			if err == nil || !strings.Contains(err.Error(), test.error) {
				t.Fatalf("unexpected registration outcome: %v", err)
			}
			assertCodexProfilePathAbsent(t, filepath.Join(project, ".codex"))
		})
	}
}

func TestWorkspaceCodexProfileUsesActiveEndpointsWithoutOverrides(t *testing.T) {
	project := t.TempDir()
	codexProfileRegistry(t, codexProfileRegisteredRow(t, project, "clangd"))
	status := func(context.Context) ([]api.DaemonStatus, error) {
		return []api.DaemonStatus{
			{Server: api.BuiltinRouteServer, Daemon: api.BuiltinRouteDaemonName, State: "Running", Port: 28137},
			{Server: "mcp-cbuild", Daemon: "default", State: "Running", Port: 28143},
		}, nil
	}
	profile, err := runWorkspaceRead(t, status, "codex-profile", "--project-root", project)
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileURLs(t, profile, project, "clangd", 28137, 28143)
}

func codexProfileRootTestStatus(context.Context) ([]api.DaemonStatus, error) {
	return []api.DaemonStatus{
		{Server: api.BuiltinRouteServer, Daemon: api.BuiltinRouteDaemonName, State: "Running", Port: 38137},
		{Server: "mcp-cbuild", Daemon: "default", State: "Running", Port: 38143},
	}, nil
}

func TestRootWorkspaceCodexProfileUsesInjectedReadsLazily(t *testing.T) {
	project := t.TempDir()
	codexProfileRegistry(t, codexProfileRegisteredRow(t, project, "clangd"))
	var loads int
	deps := RootDependencies{
		WorkspaceProfile: func() WorkspaceProfileReads {
			loads++
			return workspace.NewReader(api.NewAPI(), codexProfileRootTestStatus)
		},
	}
	execute := func(args ...string) ([]byte, error) {
		t.Helper()
		before := loads
		root := NewRootCmdWithDependencies(binaryadmission.WindowsCanonicalEntryBuildBindingV1{}, nil, deps)
		if loads != before {
			t.Fatal("building the command tree initialized the profile reader")
		}
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(args)
		err := root.Execute()
		return out.Bytes(), err
	}
	if _, err := execute("workspace", "codex-profile", "--help"); err != nil || loads != 0 {
		t.Fatalf("profile help: reader calls=%d err=%v", loads, err)
	}
	if _, err := execute("workspace", "codex-profile", "--route-port", "0"); err == nil || loads != 0 {
		t.Fatalf("invalid port: reader calls=%d err=%v", loads, err)
	}
	profile, err := execute("workspace", "codex-profile", "--project-root", project)
	if err != nil || loads != 1 {
		t.Fatalf("profile generation: reader calls=%d err=%v", loads, err)
	}
	assertCodexProfileURLs(t, profile, project, "clangd", 38137, 38143)
}

func assertCodexProfilePathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected absent %s; stat err=%v", path, err)
	}
}

func TestWorkspaceCodexProfileDoesNotAutomaticallyAttachReplacement(t *testing.T) {
	parent := t.TempDir()
	project := filepath.Join(parent, "project")
	nested := filepath.Join(project, "src")
	moved := filepath.Join(parent, "original")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	registration := codexProfileRegisteredRow(t, project, "clangd")
	codexProfileRegistry(t, registration)
	registryPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	registered, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"--route-port=18137", "--cbuild-port=18143"}
	runDiscovered := func(name string, apply bool) (output []byte, commandErr error) {
		t.Run(name, func(t *testing.T) {
			t.Chdir(nested)
			args := append([]string(nil), flags...)
			if apply {
				args = append(args, "--apply")
			}
			output, commandErr = runCodexProfile(t, args...)
		})
		return output, commandErr
	}
	oldSelector, err := api.ProjectBindingSelector(project)
	if err != nil {
		t.Fatal(err)
	}
	originalProfile, err := runDiscovered("ordinary-preview", false)
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileURLs(t, originalProfile, project, "clangd", 18137, 18143)
	relConfig := filepath.Join(".codex", "config.toml")
	if _, err := runDiscovered("ordinary-apply", true); err != nil {
		t.Fatal(err)
	}
	if saved, err := os.ReadFile(filepath.Join(project, relConfig)); err != nil || !bytes.Equal(saved, originalProfile) {
		t.Fatalf("unchanged registration did not create the previewed bytes: %v", err)
	}
	if err := os.Rename(project, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	// Windows obtains the file identifier lazily from os.Stat's path.
	// Both names must point at their final directory objects during this check.
	originalInfo, err := os.Stat(moved)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := os.Stat(project)
	if err != nil || os.SameFile(replacement, originalInfo) {
		t.Fatalf("fixture failed to replace the directory object: %v", err)
	}
	freshSelector, err := api.ProjectBindingSelector(project)
	if err != nil || freshSelector == oldSelector {
		t.Fatalf("replacement did not get a different selector: %v", err)
	}
	observer, err := api.NewProjectBindingObserver()
	if err != nil {
		t.Fatal(err)
	}
	oldRow, oldResolveErr := api.ResolveProjectBinding(observer, oldSelector, "clangd")
	if oldRow != nil || oldResolveErr == nil {
		t.Fatal("the former selector resolved to the replacement")
	}
	if err := applyCodexProjectProfile(t.Context(), project, oldSelector, originalProfile); err == nil {
		t.Fatal("the former selector could still apply a profile to the replacement")
	}
	assertCodexProfilePathAbsent(t, filepath.Join(project, ".codex"))
	if freshRow, freshResolveErr := api.ResolveProjectBinding(observer, freshSelector, "clangd"); freshResolveErr == nil || freshRow != nil {
		t.Fatal("the replacement resolved from the former registration")
	}
	explicit, explicitErr := runCodexProfile(t, append([]string{"--project-root", project}, flags...)...)
	if explicitErr == nil || len(explicit) != 0 {
		t.Fatalf("fresh explicit preview accepted the replacement: %v", explicitErr)
	}
	discovered, discoveryErr := runDiscovered("replacement-preview", false)
	if discoveryErr == nil || len(discovered) != 0 {
		t.Fatalf("fresh implicit preview accepted the replacement: %v", discoveryErr)
	}
	_, applyErr := runDiscovered("replacement-apply", true)
	_, readErr := os.ReadFile(filepath.Join(project, relConfig))
	assertCodexProfilePathAbsent(t, filepath.Join(project, ".codex"))
	status := func(context.Context) ([]api.DaemonStatus, error) {
		t.Fatal("endpoint status queried for a replaced project")
		return nil, nil
	}
	out, endpointErr := runWorkspaceRead(t, status, "endpoints", "--project-root", project)
	if endpointErr == nil || len(out) != 0 {
		t.Fatalf("endpoint discovery accepted the replacement: %v", endpointErr)
	}
	preserved, err := os.ReadFile(filepath.Join(moved, relConfig))
	if err != nil || !bytes.Equal(preserved, originalProfile) {
		t.Fatalf("the original moved project's bytes changed: %v", err)
	}
	afterRegistry, err := os.ReadFile(registryPath)
	if err != nil || !bytes.Equal(afterRegistry, registered) {
		t.Fatalf("the registration changed after directory replacement: %v", err)
	}
	if applyErr == nil || !os.IsNotExist(readErr) {
		t.Fatalf("fresh discovery automatically attached a different directory under the old registration: apply=%v, file read=%v", applyErr, readErr)
	}
}
