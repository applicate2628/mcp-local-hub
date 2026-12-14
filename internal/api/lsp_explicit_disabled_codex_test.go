package api

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pelletier/go-toml/v2"

	"mcp-local-hub/internal/clients"
)

const (
	enableCodexName       = "mcp-language-server-go"
	enableCodexLegacy     = "mcp-language-server-go-abcd"
	enableCodexURL        = "http://127.0.0.1:7777/lsp/go/mcp"
	enableCodexOldURL     = "http://127.0.0.1:7778/lsp/go/mcp"
	enableCodexForeignURL = "https://operator.invalid/router"
	enableCodexMetadata   = "operator = { label = 'keep', enabled = false }\r\n"
	enableCodexSibling    = "\r\n# unrelated server\r\n[mcp_servers.other]\r\nurl = 'https://other.invalid/mcp'\r\nenabled = false\r\n"
)

type explicitCodexFixture struct {
	api            *API
	client         clients.Client
	opts           LSPClientRouterOpts
	path, original string
	writes         []string
}

func newExplicitCodexFixture(t *testing.T, url string, legacy bool) *explicitCodexFixture {
	t.Helper()
	seedLSPRouterManifest(t, []string{"go"})
	home := hermeticHome(t)
	t.Cleanup(SetDaemonStateRootForTest(filepath.Join(home, "state")))
	t.Cleanup(overrideLSPRouterRegistry(t))
	client, err := clients.NewCodexCLI()
	if err != nil {
		t.Fatal(err)
	}
	path := client.ConfigPath()
	relative, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(relative) {
		t.Fatalf("Codex config escaped fixture home: %q (%v)", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("# test configuration\r\n[mcp_servers.%s]\r\nurl = %q\r\n", enableCodexName, url) +
		"  \"enabled\"  =  false   # operator note\r\n" +
		"http_headers = { 'X-Fixture' = 'synthetic' }\r\n" + enableCodexMetadata + enableCodexSibling
	if legacy {
		seedLegacyLSPWorkspace(t, "codex-cli", enableCodexLegacy)
		body += fmt.Sprintf("\r\n[mcp_servers.%s]\r\nurl = 'http://localhost:9200/mcp'\r\n", enableCodexLegacy)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// The original sentinel predates this operation. One successful invocation
	// must add precisely the rolling backup named in the report.
	if err := os.WriteFile(path+".bak-mcp-local-hub-original", []byte("# pristine fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &explicitCodexFixture{
		api: NewAPI(), client: client, path: path, original: body,
		opts: LSPClientRouterOpts{GUIPort: 7777, Languages: []string{"go"}, Clients: map[string]clients.Client{"codex-cli": client}},
	}
	// Observe the selected writer and forward the original bytes through it.
	// Settings writes belong to the public preference operation.
	writer := clients.WriteConfigFile
	clients.WriteConfigFile = func(target string, data []byte) error {
		if filepath.Clean(target) == filepath.Clean(path) {
			f.writes = append(f.writes, string(data))
		}
		return writer(target, data)
	}
	t.Cleanup(func() { clients.WriteConfigFile = writer })
	return f
}

func codexFixtureRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *explicitCodexFixture) backups(t *testing.T) map[string]string {
	t.Helper()
	paths, err := clients.BackupsNewestFirst(f.path, "codex-cli")
	if err != nil {
		t.Fatal(err)
	}
	cohort := make(map[string]string, len(paths))
	for _, path := range paths {
		cohort[path] = codexFixtureRead(t, path)
	}
	return cohort
}

func (f *explicitCodexFixture) assertCanonicalSuccess(t *testing.T, r *LSPClientRouterReport, err error, oldBackups map[string]string) {
	t.Helper()
	if err != nil || r == nil || len(r.Failed) != 0 || len(r.Applied) != 1 || len(r.Backups) != 1 ||
		r.Applied[0].Client != "codex-cli" || r.Applied[0].EntryName != enableCodexName || r.Applied[0].URL != enableCodexURL || r.Backups[0].Client != "codex-cli" {
		t.Fatalf("public enable report=%+v err=%v", r, err)
	}
	cohort := f.backups(t)
	path := r.Backups[0].Path
	if _, existed := oldBackups[path]; existed || cohort[path] != f.original {
		t.Fatal("reported backup is not a new copy of the exact preimage")
	}
	delete(cohort, path)
	if !maps.Equal(oldBackups, cohort) {
		t.Fatal("other backup files changed")
	}
	entry, err := f.client.GetEntry(enableCodexName)
	if err != nil || entry == nil || entry.Disabled || entry.URL != enableCodexURL {
		t.Fatalf("canonical readback=%+v err=%v", entry, err)
	}
}

func (f *explicitCodexFixture) assertRefusal(t *testing.T, op, cause, wantFile string, backups map[string]string) {
	t.Helper()
	r, err := f.api.EnableLSPRouterClient("codex-cli", f.opts)
	if err == nil || r == nil || len(r.Failed) != 1 || r.Failed[0].Client != "codex-cli" || r.Failed[0].EntryName != enableCodexName ||
		r.Failed[0].Op != op || !strings.Contains(r.Failed[0].Err, cause) || len(r.Applied) != 0 || len(r.Removed) != 0 || len(r.Backups) != 0 {
		t.Fatalf("expected %s / %q, got report=%+v err=%v", op, cause, r, err)
	}
	if len(f.writes) != 0 || codexFixtureRead(t, f.path) != wantFile || !maps.Equal(f.backups(t), backups) {
		t.Fatal("refusal changed client bytes, the legacy route or the backup cohort")
	}
}

// Timing fixture for a real compare-and-mutate. The embedder forwards group
// removals to the real locking client so a mistaken cleanup remains observable.
type driftBeforeCodexMutation struct {
	clients.Client
	clients.ConditionalEntryGroupMutator
	drift func()
}

func (d driftBeforeCodexMutation) ConditionalEntryMutation(req clients.ConditionalEntryMutationRequest) clients.EntryMutationObserved {
	d.drift()
	return d.Client.(clients.ConditionalEntryMutator).ConditionalEntryMutation(req)
}

func TestLSPRouterExplicitEnableDisabledCodex(t *testing.T) {
	t.Run("correct endpoint and repeat", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexURL, false)
		baseline := f.backups(t)
		r, err := f.api.EnableLSPRouterClient("codex-cli", f.opts)
		f.assertCanonicalSuccess(t, r, err, baseline)
		want := strings.Replace(f.original, "\"enabled\"  =  false", "\"enabled\"  =  true", 1)
		if len(r.Removed) != 0 || len(f.writes) != 1 || f.writes[0] != want || codexFixtureRead(t, f.path) != want {
			t.Fatal("exact endpoint must publish only the native boolean value once")
		}
		beforeRepeat := f.backups(t)
		r, err = f.api.EnableLSPRouterClient("codex-cli", f.opts)
		if err != nil || r == nil || len(r.Failed)+len(r.Applied)+len(r.Removed)+len(r.Backups) != 0 ||
			len(f.writes) != 1 || codexFixtureRead(t, f.path) != want || !maps.Equal(beforeRepeat, f.backups(t)) {
			t.Fatalf("repeat report=%+v err=%v writes=%d", r, err, len(f.writes))
		}
	})

	t.Run("obsolete endpoint and dependent cleanup", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexOldURL, true)
		baseline := f.backups(t)
		r, err := f.api.EnableLSPRouterClient("codex-cli", f.opts)
		f.assertCanonicalSuccess(t, r, err, baseline)
		if len(r.Removed) != 1 || r.Removed[0].EntryName != enableCodexLegacy || len(f.writes) != 2 {
			t.Fatalf("cleanup report=%+v writes=%d", r, len(f.writes))
		}
		decode := func(text string) map[string]any {
			t.Helper()
			var document map[string]any
			if err := toml.Unmarshal([]byte(text), &document); err != nil {
				t.Fatal(err)
			}
			return document
		}
		expected := decode(f.original)
		servers := expected["mcp_servers"].(map[string]any)
		canonical := servers[enableCodexName].(map[string]any)
		canonical["url"], canonical["enabled"] = enableCodexURL, true
		delete(canonical, "http_headers") // Existing stale transport replacement owns headers.
		if !reflect.DeepEqual(decode(f.writes[0]), expected) || !strings.Contains(f.writes[0], enableCodexMetadata) ||
			!strings.Contains(f.writes[0], enableCodexSibling) || !strings.Contains(f.writes[0], "\"enabled\"  =  true   # operator note\r\n") {
			t.Fatal("first publication must activate and relocate together while preserving metadata, sibling bytes and the legacy entry")
		}
		delete(servers, enableCodexLegacy)
		if !reflect.DeepEqual(decode(f.writes[1]), expected) || codexFixtureRead(t, f.path) != f.writes[1] {
			t.Fatal("second publication may remove only the legacy entry")
		}
	})

	for _, mode := range []string{"automatic", "different explicit client"} {
		t.Run(mode, func(t *testing.T) {
			f := newExplicitCodexFixture(t, enableCodexOldURL, true)
			baseline := f.backups(t)
			var r *LSPClientRouterReport
			var err error
			if mode == "automatic" {
				r, err = f.api.EnsureLSPRouterClientEntries(f.opts)
			} else {
				f.opts.Clients["claude-code"] = newLSPRouterFakeClient(t, "claude-code", true)
				r, err = f.api.EnableLSPRouterClient("claude-code", f.opts)
				if err == nil && (r == nil || len(r.Applied) != 1 || r.Applied[0].Client != "claude-code") {
					t.Fatalf("named client was not enabled: %+v", r)
				}
			}
			if err != nil || r == nil || len(r.Failed) != 0 || len(f.writes) != 0 || codexFixtureRead(t, f.path) != f.original || !maps.Equal(f.backups(t), baseline) {
				t.Fatalf("Codex file or backup cohort changed: report=%+v err=%v", r, err)
			}
		})
	}

	t.Run("ordinary add preserves disabled policy", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexOldURL, false)
		if err := f.client.AddEntry(clients.MCPEntry{Name: enableCodexName, URL: enableCodexURL}); err != nil {
			t.Fatal(err)
		}
		entry, err := f.client.GetEntry(enableCodexName)
		if err != nil || entry == nil || !entry.Disabled || entry.URL != enableCodexURL {
			t.Fatalf("ordinary add changed disabled policy: entry=%+v err=%v", entry, err)
		}
	})

	t.Run("foreign ownership", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexForeignURL, true)
		f.assertRefusal(t, "ownership", "live entry is not hub-owned", f.original, f.backups(t))
	})
	t.Run("preimage drift", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexOldURL, true)
		drifted := strings.Replace(f.original, enableCodexOldURL, enableCodexForeignURL, 1)
		f.opts.Clients["codex-cli"] = driftBeforeCodexMutation{
			Client: f.client, ConditionalEntryGroupMutator: f.client.(clients.ConditionalEntryGroupMutator),
			drift: func() {
				if err := os.WriteFile(f.path, []byte(drifted), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		}
		f.assertRefusal(t, "precondition", ErrLSPRouterPlanPreconditionConflict.Error(), drifted, f.backups(t))
	})
	t.Run("backup refusal", func(t *testing.T) {
		f := newExplicitCodexFixture(t, enableCodexOldURL, true)
		synctest.Test(t, func(t *testing.T) {
			// A directory at the exact rolling destination makes the regular
			// backup copy fail on both platforms without permissions or sleeps.
			blocked := f.path + ".bak-mcp-local-hub-" + time.Now().Format("20060102-150405")
			if err := os.Mkdir(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			f.assertRefusal(t, "prepare", filepath.Base(blocked), f.original, f.backups(t))
		})
	})
}
