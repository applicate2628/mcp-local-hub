package clients

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveUnchangedEntryLegacySource(t *testing.T) {
	const original = `{"context_servers":{"srv":{"command":"mcphub","args":["relay","--url","http://localhost:9128/mcp"],"custom":1},"sibling":{"command":"user"}}}`
	for _, tc := range []string{"unchanged", "opaque change", "publication change", "release failure"} {
		t.Run(tc, func(t *testing.T) {
			installRemovalGuardedTestWriter(t)
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			client := newLockingClient(&zedClient{path: path})
			var injected error
			const replacement = `{"context_servers":{"srv":{"command":"mcphub","args":["relay","--url","http://localhost:9128/mcp"],"custom":2},"sibling":{"command":"user"}}}`
			removed, err := RemoveUnchangedEntry(client, "srv", nil, func(entry *MCPEntry) bool {
				switch tc {
				case "opaque change":
					if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
						t.Fatal(err)
					}
				case "publication change":
					previous := WriteConfigFileRequest
					WriteConfigFileRequest = func(req ConfigWriteRequest) error {
						if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
							return err
						}
						return previous(req)
					}
				case "release failure":
					injected = injectMutationOutcomeReleaseFailure(t, path)
				}
				return entry.RelayURL == "http://localhost:9128/mcp"
			})
			if tc == "publication change" {
				got, readErr := os.ReadFile(path)
				if removed || !errors.Is(err, ErrConfigWriteSnapshotConflict) || readErr != nil || string(got) != replacement {
					t.Fatalf("publication guard: removed=%v err=%v data=%q readErr=%v", removed, err, got, readErr)
				}
				return
			}
			if tc == "opaque change" {
				got, readErr := os.ReadFile(path)
				if removed || !errors.Is(err, ErrEntryMutationPreconditionConflict) || readErr != nil || string(got) != replacement {
					t.Fatalf("opaque change: removed=%v err=%v data=%q readErr=%v", removed, err, got, readErr)
				}
				return
			}
			if tc == "release failure" {
				if removed || injected == nil || !errors.Is(err, injected) || !errors.Is(err, ErrConfigLockReleaseUnconfirmed) {
					t.Fatalf("release failure credited or lost: removed=%v err=%v", removed, err)
				}
			} else if !removed || err != nil {
				t.Fatalf("unchanged legacy target: removed=%v err=%v", removed, err)
			}
			if live, err := client.GetEntry("srv"); live != nil || err != nil {
				t.Fatalf("target survived: %v, %v", live, err)
			}
			if peer, err := client.GetEntry("sibling"); peer == nil || err != nil {
				t.Fatalf("sibling lost: %v, %v", peer, err)
			}
		})
	}
}
