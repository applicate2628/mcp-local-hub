package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/app/workspace"
)

func readyWorkspaceEndpoint(server, daemon, task string, port, pid int) api.DaemonStatus {
	return api.DaemonStatus{
		Server: server, Daemon: daemon, TaskName: task, State: "Running", Port: port, PID: pid,
		ReadinessObservation: &api.DaemonReadinessObservationV1{
			TaskName: task, Server: server, Daemon: daemon, Port: port, PID: pid, ProcessState: "Running",
			ObservedPIDGeneration: 1, CurrentPIDGeneration: 1, IntentPresent: true, IntentRunnable: true,
			WrapperStarted: true, ListenerReady: true, MCPInitializeReady: true, MCPToolsListReady: true,
			Policy: api.ReadinessPolicyMCPUpstream,
		},
	}
}

func readyWorkspaceStatus() []api.DaemonStatus {
	return []api.DaemonStatus{
		readyWorkspaceEndpoint(api.BuiltinRouteServer, api.BuiltinRouteDaemonName, api.BuiltinRouteTaskName, 38137, 251),
		readyWorkspaceEndpoint("mcp-cbuild", "custom", "cbuild-task", 38143, 252),
	}
}

func TestWorkspaceEndpointsDiscoversRegisteredProjectWithoutClientConfig(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "src")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	codexProfileRegistry(t, codexProfileRegisteredRow(t, root, "go"), codexProfileRegisteredRow(t, root, "clangd"), codexProfileRegisteredRow(t, root, "python"))
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "absent"))
	rows := readyWorkspaceStatus()
	// A daemon for another server is outside this query even when it has a
	// failing readiness observation and uses a conflicting task identity.
	unrelated := rows[0]
	unrelated.Server = "other"
	unrelated.ReadinessObservation = &api.DaemonReadinessObservationV1{Failures: []api.ReadinessFailureV1{
		{Stage: api.ReadinessStageMCPToolsList, FailureID: "mcp_tools_list_failed"},
	}}
	rows = append(rows, unrelated)
	status := func(ctx context.Context) ([]api.DaemonStatus, error) {
		if _, deadline := ctx.Deadline(); !deadline {
			t.Fatal("status lacks a finite deadline")
		}
		return rows, nil
	}
	output, err := runWorkspaceRead(t, status, "endpoints")
	if err != nil {
		t.Fatal(err)
	}
	var got workspace.Endpoints
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := api.CanonicalWorkspacePath(root)
	if err != nil {
		t.Fatal(err)
	}
	build := workspace.Endpoint{Name: "mcp-cbuild", URL: fmt.Sprintf("http://127.0.0.1:38143/mcp/project/%s", selector)}
	clangd := workspace.Endpoint{Name: "mcp-language-server-clangd", Language: "clangd", URL: fmt.Sprintf("http://127.0.0.1:38137/lsp/clangd/mcp/project/%s", selector)}
	goServer := workspace.Endpoint{Name: "mcp-language-server-go", Language: "go", URL: fmt.Sprintf("http://127.0.0.1:38137/lsp/go/mcp/project/%s", selector)}
	python := workspace.Endpoint{Name: "mcp-language-server-python", Language: "python", URL: fmt.Sprintf("http://127.0.0.1:38137/lsp/python/mcp/project/%s", selector)}
	want := []workspace.Endpoint{build, clangd, goServer, python}
	if got.ProjectRoot != wantRoot || !reflect.DeepEqual(got.Endpoints, want) || got.Selector != "" {
		t.Fatalf("unexpected JSON endpoints: %s", output)
	}
	for _, tc := range []struct {
		filter    []string
		endpoints []workspace.Endpoint
	}{
		{nil, want},
		{[]string{"--language", "go", "--language", "clangd"}, []workspace.Endpoint{build, clangd, goServer}},
	} {
		// The live fixture has a custom build daemon rather than the one
		// selected by the Codex manifest. Pin its port for this comparison.
		profile, err := runWorkspaceRead(t, status, "codex-profile", append(tc.filter, "--cbuild-port=38143")...)
		if err != nil {
			t.Fatal(err)
		}
		assertCodexProfileEndpoints(t, profile, tc.endpoints)
	}
	first := string(output)
	output, err = runWorkspaceRead(t, status, "endpoints", "--project-root", root, "--language", "go", "--language", "clangd", "--language", "python")
	if err != nil || string(output) != first {
		t.Fatalf("explicit selection differs: %q (%v), expected %q", output, err, first)
	}
	output, err = runWorkspaceRead(t, status, "endpoints", "--language", "go")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output, &got); err != nil || !reflect.DeepEqual(got.Endpoints, []workspace.Endpoint{build, goServer}) {
		t.Fatalf("unexpected filtered endpoints: %s (%v)", output, err)
	}
	preview, err := runCodexProfile(t, "--project-root", root, "--language", "go", "--route-port=38137", "--cbuild-port=38143")
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileEndpoints(t, preview, []workspace.Endpoint{build, goServer})
	assertCodexProfilePathAbsent(t, filepath.Join(root, ".codex"))
	if entries, err := os.ReadDir(codexHome); err != nil || len(entries) != 0 {
		t.Fatalf("workspace lookup changed Codex home: %v, %v", entries, err)
	}
}

func TestWorkspaceEndpointsRefusesUnreadyAndAmbiguousTargets(t *testing.T) {
	root := t.TempDir()
	codexProfileRegistry(t, codexProfileRegisteredRow(t, root, "clangd"))
	for _, tc := range []struct {
		name string
		rows func([]api.DaemonStatus) []api.DaemonStatus
		want string
	}{
		{"absent CBuild", func(rows []api.DaemonStatus) []api.DaemonStatus { return rows[:1] }, "no ready mcp-cbuild"},
		{"CBuild process alone", func(rows []api.DaemonStatus) []api.DaemonStatus {
			rows[1].ReadinessObservation = nil
			return rows
		}, "no ready mcp-cbuild"},
		{"ambiguous CBuild", func(rows []api.DaemonStatus) []api.DaemonStatus {
			return append(rows, readyWorkspaceEndpoint("mcp-cbuild", "second", "other-cbuild", 38243, 253))
		}, "ambiguous ready targets"},
		{"ambiguous route", func(rows []api.DaemonStatus) []api.DaemonStatus {
			return append(rows, rows[0])
		}, "ambiguous Hub endpoint task identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := func(context.Context) ([]api.DaemonStatus, error) { return tc.rows(readyWorkspaceStatus()), nil }
			out, err := runWorkspaceRead(t, status, "endpoints", "--project-root", root)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(out) != 0 {
				t.Fatalf("got stdout %q and err=%v, expected %q and empty stdout", out, err, tc.want)
			}
		})
	}
}

func TestWorkspaceEndpointsNoWritesWhenStateOrRegistrationAbsent(t *testing.T) {
	fixture := t.TempDir()
	state := filepath.Join(fixture, "missing-state")
	registryParent := filepath.Join(fixture, "missing-registry")
	root := t.TempDir()
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	t.Setenv("LOCALAPPDATA", registryParent)
	t.Setenv("XDG_STATE_HOME", registryParent)
	noStatus := func(context.Context) ([]api.DaemonStatus, error) {
		t.Fatal("status called without a project registration")
		return nil, nil
	}
	out, err := runWorkspaceRead(t, noStatus, "endpoints", "--project-root", root)
	if err == nil || len(out) != 0 {
		t.Fatalf("missing registry returned %q, err=%v", out, err)
	}
	assertCodexProfilePathAbsent(t, registryParent)
	codexProfileRegistry(t, codexProfileRegisteredRow(t, root, "clangd"))
	out, err = runWorkspaceRead(t, api.DialSupervisorIPCStatusReadOnly, "endpoints", "--project-root", root)
	if err == nil || !strings.Contains(err.Error(), "observe ready Hub endpoints") || len(out) != 0 {
		t.Fatalf("missing supervisor returned %q, err=%v", out, err)
	}
	assertCodexProfilePathAbsent(t, state)
	assertCodexProfilePathAbsent(t, filepath.Join(root, ".codex"))
}

func TestWorkspaceEndpointsRechecksRegistryAfterStatus(t *testing.T) {
	root := t.TempDir()
	row := codexProfileRegisteredRow(t, root, "clangd")
	codexProfileRegistry(t, row)
	path, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	status := func(context.Context) ([]api.DaemonStatus, error) {
		// Simulate an independent completed unregister during the status read.
		if err := api.NewRegistry(path).Save(); err != nil {
			t.Fatal(err)
		}
		return readyWorkspaceStatus(), nil
	}
	out, err := runWorkspaceRead(t, status, "endpoints", "--project-root", root)
	if err == nil || !strings.Contains(err.Error(), "recheck project registration") || len(out) != 0 {
		t.Fatalf("registry drift returned %q, err=%v", out, err)
	}
}

func TestWorkspaceEndpointsFilterDoesNotCrossNestedProjectMarker(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "nested")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".clangd"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	codexProfileRegistry(t, codexProfileRegisteredRow(t, root, "go"))
	unreachable := func(context.Context) ([]api.DaemonStatus, error) {
		t.Fatal("status was queried for an unregistered project boundary")
		return nil, nil
	}
	out, err := runWorkspaceRead(t, unreachable, "endpoints", "--language", "go")
	if err == nil || !strings.Contains(err.Error(), "no registered project") || len(out) != 0 {
		t.Fatalf("language filter crossed another project's marker: %q, err=%v", out, err)
	}
	profile, err := runWorkspaceRead(t, unreachable, "codex-profile", "--language", "go", "--apply")
	if err == nil || !strings.Contains(err.Error(), "no registered project") || len(profile) != 0 {
		t.Fatalf("profile crossed another project's marker: %q, err=%v", profile, err)
	}
	assertCodexProfilePathAbsent(t, filepath.Join(root, ".codex"))
	assertCodexProfilePathAbsent(t, filepath.Join(project, ".codex"))
	profile, err = runCodexProfile(t, "--project-root", root, "--language", "go", "--route-port=38137", "--cbuild-port=38143")
	if err != nil {
		t.Fatal(err)
	}
	assertCodexProfileURLs(t, profile, root, "go", 38137, 38143)
}

func TestWorkspaceEndpointsDoesNotPrintRawStatusDiagnostics(t *testing.T) {
	root := t.TempDir()
	codexProfileRegistry(t, codexProfileRegisteredRow(t, root, "go"))
	const rawIPC = "test-opaque-credential-in-malformed-ipc"
	for _, status := range []func(context.Context) ([]api.DaemonStatus, error){
		func(context.Context) ([]api.DaemonStatus, error) {
			return nil, fmt.Errorf("bad raw frame: %s", rawIPC)
		},
		func(context.Context) ([]api.DaemonStatus, error) {
			rows := readyWorkspaceStatus()
			rows[1].ReadinessObservation.Failures = []api.ReadinessFailureV1{
				{Stage: api.ReadinessStageMCPToolsList, FailureID: rawIPC},
			}
			return rows, nil
		},
	} {
		out, err := runWorkspaceRead(t, status, "endpoints", "--project-root", root)
		if err == nil || strings.Contains(err.Error(), rawIPC) || len(out) != 0 {
			t.Fatalf("raw IPC status was disclosed: %q, err=%v", out, err)
		}
	}
}
