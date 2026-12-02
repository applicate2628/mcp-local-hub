package clients

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodegraphCodexInheritedEnabledTransport(t *testing.T) {
	const stdio = "[mcp_servers.codegraph]\ncommand = 'codegraph'\n"
	const http = "[mcp_servers.codegraph]\nurl = 'http://127.0.0.1:12345/mcp'\n"
	const enabled = "[mcp_servers.codegraph]\nenabled = true\n"
	for _, tc := range []struct {
		name, global, project, nested, target, refusal string
		inherited                                      bool
	}{
		{name: "alias over inherited global stdio", global: stdio, project: enabled, refusal: "transport_missing", inherited: true},
		{name: "same inherited transport", global: http, project: enabled, refusal: "transport_missing", inherited: true},
		{name: "nested contribution over project stdio", project: stdio, nested: enabled, refusal: "transport_missing"},
		{name: "multiple enabled contributions", global: stdio, project: enabled, nested: enabled, refusal: "transport_missing", inherited: true},
		{name: "unbound enabled", project: enabled, refusal: "transport_missing"},
		{name: "global enabled not inherited", global: enabled, project: stdio, refusal: "transport_missing"},
		{name: "disabled remains refused", global: stdio, project: "[mcp_servers.codegraph]\nenabled = false\n", refusal: "transport_missing"},
		{name: "wrong type remains refused", global: stdio, project: "[mcp_servers.codegraph]\nenabled = 'true'\n", refusal: "transport_missing"},
		{name: "unknown field remains refused", global: stdio, project: enabled + "unknown = true\n", refusal: "transport_missing"},
		{name: "mixed remains refused", global: stdio, project: http + "command = 'codegraph'\n", refusal: "transport_mixed"},
		{name: "malformed transport remains refused", global: stdio, project: "[mcp_servers.codegraph]\nurl = 7\n", refusal: "transport_type_invalid"},
		{name: "alias conditions still strict", global: stdio, project: http + "[mcp_servers.codegraph-mcphub]\nenabled = true\n", refusal: "transport_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "project")
			working := filepath.Join(root, "nested")
			globalPath := filepath.Join(t.TempDir(), "config.toml")
			for _, dir := range []string{filepath.Join(root, ".codex"), filepath.Join(working, ".codex")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				globalPath: tc.global,
				filepath.Join(root, ".codex", "config.toml"):    tc.project,
				filepath.Join(working, ".codex", "config.toml"): tc.nested,
			}
			for path, contents := range files {
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := (&codexCLI{path: globalPath}).ResolveTransportTarget(CodexTransportTargetRequest{
				LogicalEntryName: "codegraph",
				DesiredTransport: CodexTransportHTTP,
				ProjectRoot:      root,
				WorkingDir:       working,
			})
			if tc.inherited && (got.TargetEntryName != "codegraph" || got.ExistingExactTarget) {
				t.Errorf("refusal selected a new target: %+v", got)
			}
			gotInherited := err != nil && strings.Contains(err.Error(), "CODEX_PROJECT_TRANSPORT_INHERITED")
			if gotInherited != tc.inherited {
				t.Errorf("inherited diagnostic = %v, want %v: %v", gotInherited, tc.inherited, err)
			}
			if tc.refusal != "" {
				if !errors.Is(err, ErrCodexLayerParseFailed) || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("got %v, want layer refusal %q", err, tc.refusal)
				}
			} else if err != nil || got.TargetEntryName != tc.target || !got.ProjectLayerPresent ||
				got.CrossLayerCollision != (tc.target == "codegraph-mcphub") || got.ExistingExactTarget {
				t.Errorf("target = %+v, error = %v, want %q", got, err, tc.target)
			}
			for path, before := range files {
				after, err := os.ReadFile(path)
				if err != nil || string(after) != before {
					t.Errorf("planner modified fixture: %v", err)
				}
			}
		})
	}
}
