package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

func TestOrdinaryLSPRuntimeHintScrubbedBeforeUnownedLaunch(t *testing.T) {
	const preserved = "MCPHUB_FIXTURE_ORDINARY_ENV"
	t.Setenv(ordinaryLSPRuntimeCreatorEnv, "inherited-fixture-hint")
	t.Setenv(preserved, "kept")
	for _, tc := range []struct {
		name string
		desc api.SupervisorDaemon
		env  []string
	}{
		{name: "unrelated launch with inherited environment"},
		{
			name: "workspace proxy without a retained creator",
			desc: api.BuildSupervisorDaemonForLSP(api.WorkspaceEntry{WorkspaceKey: "fixture", Language: "go", Port: 41001}, "fixture.exe"),
			env:  []string{preserved + "=kept", strings.ToLower(ordinaryLSPRuntimeCreatorEnv) + "=overlaid-fixture-hint"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var creators *daemonCreatorRecords
			cmd := &exec.Cmd{Env: tc.env}
			if err := creators.prepareProjectProxyLaunch(tc.desc, cmd, nil); err != nil {
				t.Fatal(err)
			}
			assertOrdinaryLSPRuntimeHintAbsent(t, cmd.Environ())
			for _, entry := range cmd.Environ() {
				if entry == preserved+"=kept" {
					return
				}
			}
			t.Fatal("scrubbing the creator hint removed an unrelated environment entry")
		})
	}
}

func TestOrdinaryLSPRuntimeHintLoaderConsumesSelector(t *testing.T) {
	t.Setenv("LOCALAPPDATA", apitest.HardenedTempDir(t))
	state := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
	lock, err := api.AcquireSupervisorLock(filepath.Join(state, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	owner, err := newRouteAggregateSupervisor(t.Context(), state, lock.Owner())
	if err != nil {
		t.Fatal(err)
	}
	registryPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o700); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(state, "workspace")
	if err := os.Mkdir(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	workspace, err := api.CanonicalWorkspacePath(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(workspace)
	if err != nil {
		t.Fatal(err)
	}
	key := api.WorkspaceKey(workspace)
	row := api.WorkspaceEntry{
		WorkspaceKey: key, WorkspacePath: workspace, Language: "go", Backend: "gopls-mcp",
		TaskName: api.LSPTaskNameForWorkspaceLanguage(key, "go"), ProjectSelector: selector,
		Port: 41001, LSPRegistrationID: "fixture-original",
	}
	reg := api.NewRegistry(registryPath)
	unlock, err := reg.Lock()
	if err != nil {
		t.Fatal(err)
	}
	reg.Put(row)
	if err := errors.Join(reg.Save(), unlock()); err != nil {
		t.Fatal(err)
	}

	descriptor := api.BuildSupervisorDaemonForLSP(row, owner.launch.Peer.ImagePath)
	creators := &daemonCreatorRecords{routeAggregate: owner}
	operation, err := creators.begin(descriptor.TaskName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := creators.enterPreparedDaemon(t.Context(), descriptor, operation); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(descriptor.Command, descriptor.Args...)
	cmd.Dir = descriptor.Workspace
	if err := creators.prepareProjectProxyLaunch(descriptor, cmd, nil); err != nil {
		t.Fatal(err)
	}
	if err := creators.prepareOrdinaryLSPRuntimeLaunch(operation, descriptor, cmd); err != nil {
		t.Fatal(err)
	}
	var raw string
	for _, entry := range cmd.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, ordinaryLSPRuntimeCreatorEnv) {
			raw = value
		}
	}
	if raw == "" {
		t.Fatal("retained launch preparation did not issue a creator hint")
	}
	t.Setenv(ordinaryLSPRuntimeCreatorEnv, raw)
	loaded, err := takeOrdinaryLSPRuntimeLaunch()
	if err != nil || loaded == nil {
		t.Fatalf("workspace proxy could not load its creator hint: %v", err)
	}
	want := api.ProjectProxyLaunchV1{Supervisor: owner.launch, TaskName: descriptor.TaskName, CreatorID: operation.id}
	if *loaded != want {
		t.Fatal("workspace proxy did not load the original creator operation selector")
	}
	assertOrdinaryLSPRuntimeHintAbsent(t, (&exec.Cmd{}).Environ())
	if inherited, err := takeOrdinaryLSPRuntimeLaunch(); err != nil || inherited != nil {
		t.Fatalf("workspace proxy did not consume its launch hint exactly once: %v", err)
	}

	// Registration data stays on the creator operation. The post-proof check
	// applies that exact binding against the current row and directory.
	binding := operation.ordinaryLSPRuntime
	if binding == nil || binding.matches(registryPath, workspace, row) != nil {
		t.Fatal("original creator did not retain its exact registration binding")
	}
	replacement := row
	replacement.LSPRegistrationID = "fixture-replacement"
	if err := binding.matches(registryPath, workspace, replacement); err == nil {
		t.Fatal("original binding matched a replacement registration at the same path and port")
	}
	if err := os.Rename(projectDir, filepath.Join(state, "retired-workspace")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := binding.matches(registryPath, workspace, row); err == nil {
		t.Fatal("original binding matched a replacement directory at the same workspace path")
	}
}

func TestOrdinaryLSPRuntimeHintRejectsMalformedValuesAndScrubs(t *testing.T) {
	for _, value := range []string{"", "invalid-fixture-hint"} {
		// Windows environment names are case-insensitive.
		t.Setenv(strings.ToLower(ordinaryLSPRuntimeCreatorEnv), value)
		if loaded, err := takeOrdinaryLSPRuntimeLaunch(); err == nil || loaded != nil {
			t.Fatal("supplied invalid creator hint did not fail closed")
		}
		assertOrdinaryLSPRuntimeHintAbsent(t, (&exec.Cmd{}).Environ())
	}
}

func assertOrdinaryLSPRuntimeHintAbsent(t *testing.T, env []string) {
	t.Helper()
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, ordinaryLSPRuntimeCreatorEnv) {
			t.Fatal("child environment still contains an ordinary LSP creator hint")
		}
	}
}
