package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestWorkspaceProxySuppliedLaunchRejectsOrdinaryFallback(t *testing.T) {
	for _, tc := range []struct {
		name, launch, want string
		args               []string
	}{
		{name: "empty launch", want: "invalid automatic workspace proxy launch"},
		{name: "malformed launch", launch: "not a launch selector", want: "invalid automatic workspace proxy launch"},
		{name: "registry override", launch: "not a launch selector", args: []string{"--registry="}, want: "requires the Supervisor registry path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(api.ProjectProxyLaunchEnv, tc.launch)
			cmd := newDaemonWorkspaceProxyCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs(append([]string{}, tc.args...))
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("workspace proxy did not reject the supplied launch before ordinary setup: %v", err)
			}
			if _, present := os.LookupEnv(api.ProjectProxyLaunchEnv); present {
				t.Fatal("workspace proxy left its launch selector available for child inheritance")
			}
		})
	}
}

func TestWorkspaceProxyBindsLocalStateAndUsesTheIssuedRegistry(t *testing.T) {
	stateDir, registryDir := t.TempDir(), t.TempDir()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	issued := api.ProjectProxyBootstrapV1{RegistryPath: filepath.Join(registryDir, "workspaces.yaml")}
	registry, err := workspaceProxyBootstrapRegistry(stateDir, issued)
	if err != nil {
		t.Fatalf("bound state with a separate registry was refused: %v", err)
	}
	if registry.LockPath() != issued.RegistryPath+".lock" {
		t.Fatal("workspace proxy did not use the issued registry location")
	}
	if _, err := os.Stat(issued.RegistryPath); !os.IsNotExist(err) {
		t.Fatalf("state check changed the ordinary registry: %v", err)
	}
	if registry, err := workspaceProxyBootstrapRegistry(registryDir, issued); registry != nil || err == nil {
		t.Fatal("workspace proxy accepted a different Supervisor state root")
	}
}
