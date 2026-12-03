package clients

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCodexProjectAttachmentValidatesSelectedInheritedTransport(t *testing.T) {
	root, path, _ := writeCodexProjectFixture(t)
	original := []byte("[mcp_servers.codegraph]\nenabled = true\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	const logical = "codegraph"
	const target = "http://127.0.0.1:9300/mcp"
	client, _, err := NewCodexCLIForProject(root, logical, immediateCodexProjectConfigLockRunnerFactory)
	if err != nil {
		t.Fatal(err)
	}
	owner := client.(ProjectHTTPAttachmentClient)
	for _, tc := range []struct {
		name, selected, reason string
		defaults               bool
	}{
		{"mixed disabled", "enabled = false\ncommand = 'fixture'\nurl = 'http://127.0.0.1:9301/mcp'\n", "transport_mixed", false},
		{"invalid command", "command = 1\n", "transport_type_invalid", false},
		{"invalid URL", "url = 1\n", "transport_type_invalid", false},
		{"stdio", "command = 'fixture'\nargs = ['serve']\nenv = { FIXTURE = 'value' }\n", "", false},
		{"HTTP", "url = 'http://127.0.0.1:9301/mcp'\n", "", false},
		{"policy only", "", "", false},
		{"native defaults mixed disabled", "enabled = false\ncommand = 'fixture'\nurl = 'http://127.0.0.1:9301/mcp'\n", "transport_mixed", true},
		{"native defaults invalid URL", "url = 1\n", "transport_type_invalid", true},
		{"native defaults policy only", "", "", true},
		{"native defaults selected absent", "", "", true},
		{"native defaults valid stdio", "command = 'fixture'\n", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			global := []byte("[mcp_servers.codegraph]\n" + tc.selected + "tool_timeout_sec = 19\n\n[mcp_servers.unrelated]\ncommand = 1\n")
			if tc.name == "native defaults selected absent" {
				global = []byte("[mcp_servers.unrelated]\ncommand = 1\n")
			}
			before := bytes.Clone(global)
			source := "inherited-global"
			if tc.defaults {
				source = "native-defaults"
			}
			prep, err := owner.PrepareProjectHTTPAttachment(logical, MCPEntry{Name: logical + "-mcphub", URL: target}, source, global)
			current, readErr := os.ReadFile(path)
			if readErr != nil || !bytes.Equal(current, original) || !bytes.Equal(global, before) {
				t.Fatalf("preview changed a source: %v", readErr)
			}
			if tc.reason != "" {
				if prep != nil || !errors.Is(err, ErrCodexLayerParseFailed) || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("malformed selected transport: plan=%t err=%v", prep != nil, err)
				}
				return
			}
			if err != nil || prep == nil {
				t.Fatalf("valid preview refused: %v", err)
			}
			desired := prep.DesiredEntry()
			if desired.URL != target || (!tc.defaults && desired.ToolTimeoutSec != 19) || (tc.defaults && desired.ToolTimeoutSec == 19) {
				t.Fatalf("preview did not retain the applicable HTTP target and policy")
			}
		})
	}
}
