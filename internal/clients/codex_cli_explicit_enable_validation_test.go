package clients

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCodexExplicitActivationRetainsAddValidation(t *testing.T) {
	const name = "mcp-language-server-go"
	const oldURL = "http://127.0.0.1:7777/lsp/go/mcp"
	for _, tc := range []struct {
		name      string
		activate  bool
		targetURL string
	}{
		{"ordinary_add", false, oldURL},
		{"explicit_same_url", true, oldURL},
		{"explicit_stale_url", true, "http://127.0.0.1:7778/lsp/go/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			original := []byte("[mcp_servers.mcp-language-server-go]\nurl = 'http://127.0.0.1:7777/lsp/go/mcp'\nenabled = false # retain intent\ntool_timeout_sec = 90 # retain policy\n")
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			client := newLockingClient(&codexCLI{path: path})
			before, err := client.GetEntry(name)
			if err != nil || before == nil || !before.Disabled {
				t.Fatalf("fixture = %#v, %v", before, err)
			}
			observed := client.(ConditionalEntryMutator).ConditionalEntryMutation(ConditionalEntryMutationRequest{
				EntryName:           name,
				Operation:           EntryMutationAdd,
				Entry:               MCPEntry{Name: name, URL: tc.targetURL, ToolTimeoutSec: -1},
				ExpectedLive:        func(got *MCPEntry) bool { return reflect.DeepEqual(got, before) },
				EnableDisabledCodex: tc.activate,
			})
			// The plain lock returns errors through PreparationErr; only the
			// bounded-lock path populates ReleaseConfirmed.
			if !observed.Invoked || observed.PreparationErr != nil || observed.ObservationErr != nil ||
				observed.ReleaseErr != nil {
				t.Fatalf("conditional owner = %#v", observed)
			}
			if observed.MutationErr == nil || observed.MutationErr.Error() != "tool_timeout_sec must be non-negative" {
				t.Errorf("negative timeout = %v, want common Add refusal", observed.MutationErr)
			}
			if !reflect.DeepEqual(observed.Before, before) || !reflect.DeepEqual(observed.After, before) {
				t.Errorf("refused Add changed entry: before=%#v after=%#v", observed.Before, observed.After)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, original) {
				t.Error("refused Add changed configuration bytes")
			}
		})
	}
}
