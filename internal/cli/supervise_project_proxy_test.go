package cli

import (
	"os/exec"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestProjectProxyLaunchScrubsOrdinarySpawnEnvironment(t *testing.T) {
	t.Setenv(api.ProjectProxyLaunchEnv, "inherited-selector")
	var records *daemonCreatorRecords
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{name: "implicit inheritance"},
		{name: "explicit overlay", env: []string{"OTHER=kept", strings.ToLower(api.ProjectProxyLaunchEnv) + "=overlay-selector"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &exec.Cmd{Env: tc.env}
			if err := records.prepareProjectProxyLaunch(api.SupervisorDaemon{}, cmd, nil); err != nil {
				t.Fatal(err)
			}
			for _, entry := range cmd.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if strings.EqualFold(key, api.ProjectProxyLaunchEnv) {
					t.Fatal("ordinary child would inherit a project proxy launch selector")
				}
			}
			if tc.env != nil && (len(cmd.Env) != 1 || cmd.Env[0] != "OTHER=kept") {
				t.Fatal("selector scrubbing changed unrelated overlay entries")
			}
		})
	}
}
