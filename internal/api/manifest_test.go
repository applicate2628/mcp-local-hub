package api

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/secrets"
)

func TestManifestListReturnsAllYAML(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, "foo"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, "foo", "manifest.yaml"),
		[]byte("name: foo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9200\n"), 0644)
	_ = os.MkdirAll(filepath.Join(tmp, "bar"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, "bar", "manifest.yaml"),
		[]byte("name: bar\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9201\n"), 0644)
	_ = os.MkdirAll(filepath.Join(tmp, "draft"), 0755)
	// draft dir has no manifest.yaml — should be skipped.

	a := NewAPI()
	names, err := a.ManifestListIn(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 {
		t.Errorf("expected 2 manifests, got %v", names)
	}
}

func TestManifestValidateCatchesMissingFields(t *testing.T) {
	a := NewAPI()
	warnings := a.ManifestValidate("name: foo\n") // missing kind, transport, command, daemons
	if len(warnings) == 0 {
		t.Error("expected warnings for incomplete manifest, got none")
	}
}

func TestManifestValidateWorkspaceScopedAllowsNoDaemons(t *testing.T) {
	a := NewAPI()
	yaml := "name: mcp-language-server\nkind: workspace-scoped\ntransport: stdio-bridge\ncommand: mcp-language-server\nport_pool: {start: 9200, end: 9299}\nlanguages:\n  - name: go\n    backend: gopls-mcp\n    transport: stdio\n    lsp_command: gopls\n"
	warnings := a.ManifestValidate(yaml)
	for _, w := range warnings {
		if w == "no daemons declared" {
			t.Fatalf("unexpected warning for workspace-scoped manifest: %v", warnings)
		}
	}
}

// TestManifestValidateRemoteHTTPAllowsNoDaemons pins codex bot r3
// P1 closure (PR #169): remote-http manifests legitimately have
// no local daemon (client connects directly to the remote URL),
// so the "no daemons declared" soft warning MUST be exempted.
// Without this exemption, ManifestCreateIn/ManifestEditIn would
// reject every valid remote-http manifest at the soft-warning gate.
func TestManifestValidateRemoteHTTPAllowsNoDaemons(t *testing.T) {
	a := NewAPI()
	yaml := `name: ctx7
kind: global
transport: remote-http
url: https://mcp.context7.com/mcp
headers:
  Authorization: Bearer ${secret:TEST_KEY}
client_bindings:
  - client: claude-code
`
	warnings := a.ManifestValidate(yaml)
	for _, w := range warnings {
		if w == "no daemons declared" {
			t.Fatalf("unexpected warning for remote-http manifest: %v", warnings)
		}
	}
}

// TestManifestAdvisoryWarnings_RemoteHTTPWeeklyRefreshTrue pins
// the G6 spec §"Validation rules" advisory: remote-http has no
// local daemon to refresh, so weekly_refresh:true is a no-op.
// We emit a NON-BLOCKING advisory so install-time / launch-time
// surfaces can show it; the GUI save path (which gates on
// ManifestValidate output) does NOT see this advisory — codex
// bot r10 P2 closure (PR #169) showed surfacing it through
// ManifestValidate would block GUI save of an accepted-but-no-op
// configuration.
//
// The test exercises both halves of the contract:
//   - advisory appears when WeeklyRefresh=true on remote-http
//   - advisory does NOT leak into ManifestValidate output (the
//     blocking surface)
func TestManifestAdvisoryWarnings_RemoteHTTPWeeklyRefreshTrue(t *testing.T) {
	m := &config.ServerManifest{
		Name:          "ctx7",
		Kind:          config.KindGlobal,
		Transport:     config.TransportRemoteHTTP,
		URL:           "https://x.example",
		WeeklyRefresh: true,
	}
	advisories := manifestAdvisoryWarnings(m)
	found := false
	for _, w := range advisories {
		if strings.Contains(w, "weekly_refresh") && strings.Contains(w, "remote-http") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected weekly_refresh advisory; got %v", advisories)
	}

	// The advisory MUST NOT appear in ManifestValidate's blocking
	// surface — that gate is for save-time errors. GUI save would
	// otherwise treat the advisory as fatal.
	a := NewAPI()
	blocking := a.ManifestValidate(`name: ctx7
kind: global
transport: remote-http
url: https://x.example
weekly_refresh: true
client_bindings:
  - client: claude-code
`)
	for _, w := range blocking {
		if strings.Contains(w, "weekly_refresh") {
			t.Errorf("weekly_refresh advisory leaked into ManifestValidate output (would block GUI save): %v", blocking)
		}
	}
}

// TestManifestAdvisoryWarnings_RemoteHTTPWeeklyRefreshFalse pins
// that the advisory ONLY fires for explicit true. Default (absent)
// maps to false → no advisory.
func TestManifestAdvisoryWarnings_RemoteHTTPWeeklyRefreshFalse(t *testing.T) {
	m := &config.ServerManifest{
		Name:          "ctx7",
		Kind:          config.KindGlobal,
		Transport:     config.TransportRemoteHTTP,
		URL:           "https://x.example",
		WeeklyRefresh: false,
	}
	advisories := manifestAdvisoryWarnings(m)
	for _, w := range advisories {
		if strings.Contains(w, "weekly_refresh") {
			t.Errorf("unexpected weekly_refresh advisory when WeeklyRefresh==false: %v", advisories)
		}
	}
}

// TestManifestValidateGlobalStdioBridgeStillWarnsOnNoDaemons pins
// the negative case: ordinary global stdio-bridge / native-http
// manifests with no daemons SHOULD still emit the warning. The
// remote-http exemption is narrow.
func TestManifestValidateGlobalStdioBridgeStillWarnsOnNoDaemons(t *testing.T) {
	a := NewAPI()
	yaml := "name: bad-stdio\nkind: global\ntransport: stdio-bridge\ncommand: echo\nclient_bindings: []\nweekly_refresh: false\n"
	warnings := a.ManifestValidate(yaml)
	found := false
	for _, w := range warnings {
		if w == "no daemons declared" {
			found = true
		}
	}
	if !found {
		t.Errorf("global stdio-bridge manifest with no daemons must still emit warning; got %v", warnings)
	}
}
func TestManifestCreateWritesYAML(t *testing.T) {
	tmp := t.TempDir()
	a := NewAPI()
	body := "name: newsrv\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"
	if err := a.ManifestCreateIn(tmp, "newsrv", body); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tmp, "newsrv", "manifest.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "name: newsrv") {
		t.Error("manifest content not written")
	}
}

type failingCreateLease struct {
	err      error
	releases int
}

func (l *failingCreateLease) AcquireAdoptLease(string) (AdoptLease, bool, error) { return l, true, nil }
func (l *failingCreateLease) Unlock() error                                      { l.releases++; return l.err }
func (l *failingCreateLease) ReleaseAndRemove() error                            { panic("create must only unlock") }

func TestManifestCreateReportsPublicationOnReleaseFailure(t *testing.T) {
	const name = "release-fixture"
	_, root, _ := setupAdoptTestEnv(t, name, "")
	const body = "name: release-fixture\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"
	lease := &failingCreateLease{err: errors.New("release refused")}
	a := NewAPI()
	hash, err := a.manifestCreateWithLeaseOwner(name, body, lease)
	var created *ManifestCreatedError
	if !errors.As(err, &created) || !errors.Is(err, lease.err) || lease.releases != 1 {
		t.Fatalf("publication lost: err=%v releases=%d", err, lease.releases)
	}
	// A subsequent collision has a file on disk, but this attempt did not publish it.
	failedHash, err := a.manifestCreateWithLeaseOwner(name, body, lease)
	if failedHash != "" || errors.As(err, &created) || !errors.Is(err, ErrManifestNameExists) || !errors.Is(err, lease.err) || lease.releases != 2 {
		t.Fatalf("misclassified collision: err=%v releases=%d", err, lease.releases)
	}
	if raw, err := os.ReadFile(filepath.Join(root, name, "manifest.yaml")); err != nil || string(raw) != body || hash != ManifestHashContent(raw) {
		t.Fatalf("published bytes or revision changed: hash=%q err=%v", hash, err)
	}
}

func TestManifestCreateRefusesWhileDeAdoptLeaseHeld(t *testing.T) {
	_ = isolateStateDir(t)

	const name = "manifest-create-during-deadopt"
	manifestRoot, err := CanonicalManifestDir()
	if err != nil {
		t.Fatalf("resolve canonical manifest root: %v", err)
	}
	manifestDir := filepath.Join(manifestRoot, name)
	if err := os.RemoveAll(manifestDir); err != nil {
		t.Fatalf("remove stale test manifest: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(manifestDir) })

	body := "name: " + name + "\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"

	lease, acquired, err := tryAcquireAdoptManifestLease(name)
	if err != nil || !acquired {
		t.Fatalf("acquire de-adopt lease: acquired=%v err=%v", acquired, err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			_ = lease.Unlock()
		}
	})

	err = NewAPI().ManifestCreate(name, body)
	var failure *LeaseFailure
	if !errors.As(err, &failure) || !failure.Retryable {
		t.Fatalf("ManifestCreate while de-adopt lease held error=%v, want retryable lease refusal", err)
	}
	if _, statErr := os.Stat(filepath.Join(manifestDir, "manifest.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest was created while de-adopt owned its cleanup lease: stat err=%v", statErr)
	}

	if err := lease.Unlock(); err != nil {
		t.Fatalf("release de-adopt lease: %v", err)
	}
	released = true
	if err := NewAPI().ManifestCreate(name, body); err != nil {
		t.Fatalf("ManifestCreate after de-adopt lease release: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(manifestDir, "manifest.yaml")); statErr != nil {
		t.Fatalf("manifest was not created after lease release: %v", statErr)
	}
}

func TestCanonicalManifestMutationsRefuseBusyVaultTransaction(t *testing.T) {
	type mutationCase struct {
		name       string
		targetName string
		seed       bool
		run        func(*API, string, string, string) error
	}
	mutations := []mutationCase{
		{
			name:       "create",
			targetName: "busy-vault-create",
			run: func(a *API, name, _, replacement string) error {
				return a.ManifestCreate(name, replacement)
			},
		},
		{
			name:       "edit",
			targetName: "busy-vault-edit",
			seed:       true,
			run: func(a *API, name, _, replacement string) error {
				return a.ManifestEdit(name, replacement)
			},
		},
		{
			name:       "hash-edit",
			targetName: "busy-vault-hash-edit",
			seed:       true,
			run: func(a *API, name, initial, replacement string) error {
				_, err := a.ManifestEditWithHash(name, replacement, ManifestHashContent([]byte(initial)))
				return err
			},
		},
		{
			name:       "delete",
			targetName: "busy-vault-delete",
			seed:       true,
			run: func(a *API, name, _, _ string) error {
				return a.ManifestDelete(name)
			},
		},
	}
	for _, contention := range []string{"vault-flock", "vault-mutex"} {
		for _, mutation := range mutations {
			contention, mutation := contention, mutation
			t.Run(contention+"/"+mutation.name, func(t *testing.T) {
				_, manifestRoot, _ := setupAdoptTestEnv(t, mutation.targetName, "")
				if _, err := NewAPI().SecretsInit(); err != nil {
					t.Fatalf("initialize isolated vault: %v", err)
				}
				initial := "name: " + mutation.targetName + "\nkind: global\ntransport: stdio-bridge\ncommand: initial\ndaemons:\n  - name: default\n    port: 31995\nclient_bindings: []\n"
				replacement := "name: " + mutation.targetName + "\nkind: global\ntransport: stdio-bridge\ncommand: replacement\ndaemons:\n  - name: default\n    port: 31996\nclient_bindings: []\n"
				manifestPath := filepath.Join(manifestRoot, mutation.targetName, "manifest.yaml")
				if mutation.seed {
					if err := NewAPI().ManifestCreateIn(manifestRoot, mutation.targetName, initial); err != nil {
						t.Fatalf("seed manifest: %v", err)
					}
				} else if _, err := os.Stat(manifestPath); !os.IsNotExist(err) {
					t.Fatalf("create target is not absent: %v", err)
				}

				entered := make(chan struct{})
				releaseCh := make(chan struct{})
				holderDone := make(chan error, 1)
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
				holderJoined := false
				joinHolder := func() error {
					if holderJoined {
						return nil
					}
					holderJoined = true
					return <-holderDone
				}
				t.Cleanup(func() {
					release()
					if !holderJoined {
						select {
						case err := <-holderDone:
							holderJoined = true
							if err != nil {
								t.Errorf("release busy-vault holder: %v", err)
							}
						case <-time.After(2 * time.Second):
							t.Errorf("busy-vault holder did not settle")
						}
					}
				})
				go func() {
					if contention == "vault-mutex" {
						vaultMutex.Lock()
						close(entered)
						<-releaseCh
						vaultMutex.Unlock()
						holderDone <- nil
						return
					}
					holderDone <- secrets.WithVaultLock(secrets.DefaultVaultPath(), func() error {
						close(entered)
						<-releaseCh
						return nil
					})
				}()
				select {
				case <-entered:
				case err := <-holderDone:
					holderJoined = true
					t.Fatalf("acquire busy-vault holder: %v", err)
				case <-time.After(2 * time.Second):
					t.Fatal("busy-vault holder did not acquire")
				}

				operationDone := make(chan error, 1)
				go func() { operationDone <- mutation.run(NewAPI(), mutation.targetName, initial, replacement) }()
				var operationErr error
				blocked := false
				select {
				case operationErr = <-operationDone:
				case <-time.After(250 * time.Millisecond):
					blocked = true
				}
				release()
				if blocked {
					select {
					case operationErr = <-operationDone:
					case <-time.After(2 * time.Second):
						t.Fatal("canonical manifest mutation remained blocked after lock release")
					}
				}
				if err := joinHolder(); err != nil {
					t.Fatalf("release busy-vault holder: %v", err)
				}
				if blocked {
					t.Errorf("canonical manifest mutation blocked instead of returning retryable busy failure")
				}

				var leaseFailure *LeaseFailure
				if !errors.As(operationErr, &leaseFailure) || leaseFailure.FailureID != "E_MANIFEST_MUTATION_BUSY" || !leaseFailure.Retryable {
					t.Errorf("mutation error = %T %v, want retryable LeaseFailure E_MANIFEST_MUTATION_BUSY", operationErr, operationErr)
				}
				if mutation.seed {
					got, err := os.ReadFile(manifestPath)
					if err != nil || string(got) != initial {
						t.Errorf("busy mutation changed/removed manifest: got=%q err=%v", got, err)
					}
				} else if _, err := os.Stat(manifestPath); !os.IsNotExist(err) {
					t.Errorf("busy create wrote manifest: %v", err)
				}
			})
		}
	}
}

func TestManifestCreateRejectsYAMLNameMismatch(t *testing.T) {
	tmp := t.TempDir()
	a := NewAPI()
	body := "name: other\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"
	err := a.ManifestCreateIn(tmp, "newsrv", body)
	if err == nil {
		t.Fatal("expected YAML name mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), `manifest yaml name "other" must match requested server "newsrv"`) {
		t.Fatalf("error = %v, want YAML/requested name mismatch", err)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, "newsrv", "manifest.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("mismatched manifest was written, stat err = %v", statErr)
	}
}

func TestManifestDeleteRemovesDir(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, "doomed"), 0755)
	_ = os.WriteFile(filepath.Join(tmp, "doomed", "manifest.yaml"),
		[]byte("name: doomed\nkind: global\ntransport: stdio-bridge\ncommand: x\ndaemons:\n  - name: default\n    port: 9203\n"), 0644)

	a := NewAPI()
	if err := a.ManifestDeleteIn(tmp, "doomed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "doomed")); !os.IsNotExist(err) {
		t.Error("manifest dir not removed")
	}
}

// writeManifestForHashDelete creates a manifest on disk and returns the
// content hash ManifestDeleteInWithHash will recompute for it — i.e. the
// ground-truth hash of the on-disk manifest.yaml bytes.
func writeManifestForHashDelete(t *testing.T, a *API, dir, name, yaml string) string {
	t.Helper()
	if err := a.ManifestCreateIn(dir, name, yaml); err != nil {
		t.Fatalf("create %q: %v", name, err)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, name, "manifest.yaml"))
	if err != nil {
		t.Fatalf("read on-disk manifest %q: %v", name, err)
	}
	return ManifestHashContent(onDisk)
}

// TestManifestDeleteInWithHash is de-adopt plan test T5: the hash-gated,
// fail-closed last-binding manifest delete. It exercises the matching-hash
// delete, the stale-hash refusal (F1 TOCTOU), the fail-closed empty-hash
// refusal (destructive-default polarity — the INVERSE of the edit path's
// skip-on-empty), the path-escape guard, and the absent-manifest idempotent
// no-op (roll-forward resume).
func TestManifestDeleteInWithHash(t *testing.T) {
	const yaml = "name: doomed\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9230\n"

	t.Run("deletes on matching hash", func(t *testing.T) {
		dir := t.TempDir()
		a := &API{}
		hash := writeManifestForHashDelete(t, a, dir, "doomed", yaml)
		if err := a.ManifestDeleteInWithHash(dir, "doomed", hash); err != nil {
			t.Fatalf("delete with matching hash: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "doomed")); !os.IsNotExist(err) {
			t.Error("manifest dir not removed on matching hash")
		}
	})

	t.Run("refuses stale hash after external edit, manifest survives", func(t *testing.T) {
		dir := t.TempDir()
		a := &API{}
		// Plan-time hash, then an operator edits the manifest in the
		// plan->execute window (the exact F1 data-loss window).
		staleHash := writeManifestForHashDelete(t, a, dir, "doomed", yaml)
		path := filepath.Join(dir, "doomed", "manifest.yaml")
		edited := "name: doomed\nkind: workspace-scoped\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9230\n"
		if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
			t.Fatalf("external edit: %v", err)
		}
		err := a.ManifestDeleteInWithHash(dir, "doomed", staleHash)
		if !errors.Is(err, ErrManifestHashMismatch) {
			t.Fatalf("err = %v, want ErrManifestHashMismatch", err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("manifest deleted despite stale hash: %v", statErr)
		}
	})

	t.Run("fail-closed: blank hash on present manifest refuses, survives", func(t *testing.T) {
		dir := t.TempDir()
		a := &API{}
		writeManifestForHashDelete(t, a, dir, "doomed", yaml)
		path := filepath.Join(dir, "doomed", "manifest.yaml")
		err := a.ManifestDeleteInWithHash(dir, "doomed", "")
		if !errors.Is(err, ErrManifestHashRequired) {
			t.Fatalf("err = %v, want ErrManifestHashRequired", err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("manifest deleted on blank hash (fail-closed violated): %v", statErr)
		}
	})

	t.Run("path traversal names refuse, no collateral deletion", func(t *testing.T) {
		dir := t.TempDir()
		a := &API{}
		// A sibling dir a traversal name might target — must survive.
		sentinel := filepath.Join(dir, "keepme")
		if err := os.MkdirAll(sentinel, 0755); err != nil {
			t.Fatalf("mkdir sentinel: %v", err)
		}
		for _, bad := range []string{"..", "../keepme", "../../etc", "name/with/slash", `\abs\path`} {
			if err := a.ManifestDeleteInWithHash(dir, bad, strings.Repeat("a", 64)); err == nil {
				t.Errorf("ManifestDeleteInWithHash(_, %q, _): expected rejection, got nil", bad)
			}
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Errorf("sentinel dir removed by a traversal name: %v", err)
		}
	})

	t.Run("absent manifest with valid non-empty hash is idempotent no-op", func(t *testing.T) {
		dir := t.TempDir()
		a := &API{}
		// Never created — models de-adopt roll-forward resume after a prior
		// run already deleted the manifest. Retried with the (non-empty)
		// provenance hash it must complete, not fail.
		if err := a.ManifestDeleteInWithHash(dir, "gone", strings.Repeat("a", 64)); err != nil {
			t.Fatalf("absent manifest with non-empty hash should be a no-op, got: %v", err)
		}
	})
}

func TestManifestGetIn_ReturnsContentHash(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	// A NON-embedded name: ManifestCreateIn now refuses shipped/embedded names
	// (embed-vs-disk precedence, decision 2026-07-03), and this test only needs
	// any valid name to exercise the hash round-trip. "memnote" used to be
	// "memory" (an embedded name) incidentally.
	name := "memnote"
	// Must satisfy api.ManifestValidate (which ManifestCreateIn gates on):
	// requires kind, transport, command, and at least one daemon.
	yaml := "name: memnote\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9210\n"
	if err := a.ManifestCreateIn(dir, name, yaml); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, hash, err := a.ManifestGetInWithHash(dir, name)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got != yaml {
		t.Errorf("yaml = %q, want %q", got, yaml)
	}
	want := ManifestHashContent([]byte(yaml))
	if hash != want {
		t.Errorf("hash = %q, want %q", hash, want)
	}
}

func TestManifestGetIn_HashChangesOnExternalWrite(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	initial := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9211\n"
	if err := a.ManifestCreateIn(dir, name, initial); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, h1, _ := a.ManifestGetInWithHash(dir, name)
	// External write — different bytes (port change) to simulate another
	// editor touching the file between Load and Save.
	path := filepath.Join(dir, name, "manifest.yaml")
	mutated := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9212\n"
	if err := os.WriteFile(path, []byte(mutated), 0600); err != nil {
		t.Fatalf("external write: %v", err)
	}
	_, h2, _ := a.ManifestGetInWithHash(dir, name)
	if h1 == h2 {
		t.Errorf("hash unchanged after external write: %q", h1)
	}
}

// Test YAML invariant: all strings passed to ManifestCreateIn AND to
// ManifestEditInWithHash (with non-empty expectedHash matching, or empty
// expectedHash — any path that reaches ManifestValidate) must pass
// api.ManifestValidate, which requires name + kind + transport + command
// + at least one daemon. See Task 2 for the same validator gate.
func TestManifestEditIn_RejectsHashMismatch(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	if err := a.ManifestCreateIn(dir, name, "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9220\n"); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, hash, _ := a.ManifestGetInWithHash(dir, name)
	path := filepath.Join(dir, name, "manifest.yaml")
	// External write bypasses validate (direct os.WriteFile); needs to
	// differ from the original bytes so the hash check trips.
	if err := os.WriteFile(path, []byte("name: demo\nkind: workspace-scoped\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9220\n"), 0600); err != nil {
		t.Fatalf("external write: %v", err)
	}
	// Edit yaml never reaches ManifestValidate because the hash-check
	// short-circuits first; still kept well-formed for clarity.
	_, err := a.ManifestEditInWithHash(dir, name, "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9220\n", hash)
	if err == nil {
		t.Fatalf("expected hash-mismatch error, got nil")
	}
	if !errors.Is(err, ErrManifestHashMismatch) {
		t.Errorf("err = %v, want ErrManifestHashMismatch", err)
	}
}

func TestManifestEditIn_AcceptsMatchingHash_ReturnsNewHash(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	orig := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9221\n"
	if err := a.ManifestCreateIn(dir, name, orig); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, hash, _ := a.ManifestGetInWithHash(dir, name)
	// Edit path reaches ManifestValidate — yaml must be well-formed.
	updated := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9221\n"
	newHash, err := a.ManifestEditInWithHash(dir, name, updated, hash)
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	wantHash := ManifestHashContent([]byte(updated))
	if newHash != wantHash {
		t.Errorf("returned hash = %q, want %q", newHash, wantHash)
	}
	got, diskHash, _ := a.ManifestGetInWithHash(dir, name)
	if got != updated {
		t.Errorf("yaml = %q, want %q", got, updated)
	}
	if diskHash != newHash {
		t.Errorf("disk hash = %q does not match returned newHash %q", diskHash, newHash)
	}
}

func TestManifestEditIn_RejectsYAMLNameMismatch(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	orig := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9221\n"
	if err := a.ManifestCreateIn(dir, name, orig); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, hash, _ := a.ManifestGetInWithHash(dir, name)
	mismatched := "name: other\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9221\n"
	_, err := a.ManifestEditInWithHash(dir, name, mismatched, hash)
	if err == nil {
		t.Fatal("expected YAML name mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), `manifest yaml name "other" must match requested server "demo"`) {
		t.Fatalf("error = %v, want YAML/requested name mismatch", err)
	}
	got, _, _ := a.ManifestGetInWithHash(dir, name)
	if got != orig {
		t.Fatalf("target yaml changed on rejected mismatch: %q", got)
	}
}

func TestManifestEditIn_EmptyExpectedHash_SkipsCheck(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	orig := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9222\n"
	if err := a.ManifestCreateIn(dir, name, orig); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Empty expectedHash skips the check but still runs ManifestValidate
	// on the new yaml — must remain well-formed.
	updated := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9222\n"
	if _, err := a.ManifestEditInWithHash(dir, name, updated, ""); err != nil {
		t.Fatalf("empty-hash edit should succeed: %v", err)
	}
}

func TestManifestEditIn_AtomicWrite_TargetUnchangedOnFailure(t *testing.T) {
	dir := t.TempDir()
	a := &API{}
	name := "demo"
	orig := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: npx\ndaemons:\n  - name: default\n    port: 9223\n"
	if err := a.ManifestCreateIn(dir, name, orig); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Inject write failure between tmp-close and rename.
	ManifestSetFailWriteHook(func() bool { return true })
	defer ManifestSetFailWriteHook(nil)
	updated := "name: demo\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9223\n"
	_, err := a.ManifestEditInWithHash(dir, name, updated, "")
	if err == nil {
		t.Fatalf("expected injected failure, got nil")
	}
	// Target content must be UNCHANGED.
	got, _, _ := a.ManifestGetInWithHash(dir, name)
	if got != orig {
		t.Errorf("target yaml changed on failure: %q, want %q", got, orig)
	}
	// No stale tmp file left.
	files, _ := os.ReadDir(filepath.Join(dir, name))
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".tmp") {
			t.Errorf("stale tmp file left: %q", f.Name())
		}
	}
}

// TestManifestCRUD_RejectsPathTraversalNames guards the regression
// where an attacker-controlled (or typo'd) name like "..",
// "../escaped", or an absolute path could escape the manifest root —
// for ManifestDeleteIn that would have meant os.RemoveAll on an
// arbitrary directory. The name validator rejects anything outside
// [a-z0-9][a-z0-9._-]*. It also rejects reserved Windows device names
// (CON/PRN/AUX/NUL/COMn/LPTn, case-insensitive, with-or-without
// extension) and trailing-dot/space aliases that Windows would rewrite.
func TestManifestCRUD_RejectsPathTraversalNames(t *testing.T) {
	a := NewAPI()
	tmp := t.TempDir()

	cases := []string{
		"..",
		"../escaped",
		"../../etc",
		"/abs/path",
		`\abs\path`,
		"name/with/slash",
		"name\\with\\bs",
		"CapitalLetters",
		".leading-dot",
		"-leading-dash",
		"",
		" space",
		"name with spaces",
		// Reserved Windows device names — bare. Lower-case is what
		// validManifestName allows; CON/Con etc. are already rejected
		// by the regex's charset, but the new rejector defends in depth
		// at the post-regex layer.
		"con",
		"prn",
		"aux",
		"nul",
		"com1",
		"com9",
		"lpt1",
		"lpt9",
		// Reserved-with-extension: Windows treats `nul.yaml` as the
		// nul device too (extension is immaterial for these names).
		"con.txt",
		"nul.yaml",
		"aux.json",
		"lpt1.json",
		"com1.dat",
		// Trailing-dot alias: `foo.` is a regex-valid name but Windows
		// rewrites it to `foo`, leading to ambiguous targets.
		"foo.",
	}

	for _, bad := range cases {
		if err := a.ManifestDeleteIn(tmp, bad); err == nil {
			t.Errorf("ManifestDeleteIn(_, %q): expected rejection, got nil", bad)
		}
		if err := a.ManifestCreateIn(tmp, bad, "name: x\nkind: global\ntransport: stdio-bridge\ncommand: x\ndaemons: [{name: default, port: 9999}]\n"); err == nil {
			t.Errorf("ManifestCreateIn(_, %q): expected rejection, got nil", bad)
		}
		if err := a.ManifestEditIn(tmp, bad, "name: x\nkind: global\ntransport: stdio-bridge\ncommand: x\n"); err == nil {
			t.Errorf("ManifestEditIn(_, %q): expected rejection, got nil", bad)
		}
		if _, err := a.ManifestGet(bad); err == nil {
			t.Errorf("ManifestGet(%q): expected rejection, got nil", bad)
		}
		// ManifestGetIn / ManifestGetInWithHash are reachable directly
		// (not just via ManifestGet's wrapper), so they MUST also reject
		// bad names. Otherwise a future caller bypassing the production
		// wrapper would raw-join name into the path and read whatever
		// ../escape resolves to.
		if _, err := a.ManifestGetIn(tmp, bad); err == nil {
			t.Errorf("ManifestGetIn(_, %q): expected rejection, got nil", bad)
		}
		if _, _, err := a.ManifestGetInWithHash(tmp, bad); err == nil {
			t.Errorf("ManifestGetInWithHash(_, %q): expected rejection, got nil", bad)
		}
	}
}

// TestCheckManifestName_AcceptsLegitNamesWithReservedPrefix asserts
// that the new Windows-reserved-name layer does NOT have a
// false-positive on legitimate names whose lower-case form merely
// STARTS with a reserved device name (e.g. `confidence` starts with
// `con`, `nullptr-helper` starts with `nul`). The rule is exact match
// of the part-before-first-dot, not a prefix.
func TestCheckManifestName_AcceptsLegitNamesWithReservedPrefix(t *testing.T) {
	cases := []string{
		"confidence",
		"console-bridge",
		"nullptr-helper",
		"auxiliary",
		"prndaemon",
		"com10", // not in [com0..com9]
		"lpt10",
		// The reserved-name rule is exact-match-on-base; a legit
		// name like `console.txt` (regex-valid) must also pass.
		"console.txt",
	}
	for _, n := range cases {
		if err := checkManifestName(n); err != nil {
			t.Errorf("checkManifestName(%q): expected ok, got %v", n, err)
		}
	}
}

// TestRejectWindowsReservedManifestName_TableDriven exercises the
// helper directly — covers the case-insensitive contract (the helper
// must work even when called with mixed-case input that bypassed the
// regex for some reason) and the trailing-space variant that the
// regex already rejects on the wrapper side.
func TestRejectWindowsReservedManifestName_TableDriven(t *testing.T) {
	bad := []string{
		"con", "CON", "Con",
		"prn", "aux", "nul",
		"com1", "COM9",
		"lpt1", "LPT9",
		"con.txt", "CON.TXT",
		"nul.yaml",
		"aux.json",
		"foo.",
		"foo ",
	}
	for _, n := range bad {
		if err := rejectWindowsReservedManifestName(n); err == nil {
			t.Errorf("rejectWindowsReservedManifestName(%q): expected rejection, got nil", n)
		}
	}
	good := []string{
		"",
		"foo",
		"confidence",
		"console-bridge",
		"nullptr",
		"com10",
		"lpt10",
		"my-server",
	}
	for _, n := range good {
		if err := rejectWindowsReservedManifestName(n); err != nil {
			t.Errorf("rejectWindowsReservedManifestName(%q): expected ok, got %v", n, err)
		}
	}
}

// TestManifestGetIn_RejectsPathTraversal asserts the entry-point guard
// in detail: error matches the same "manifest name" wording the rest
// of the *In family produces, so an attacker-controlled name returns
// the same error envelope regardless of the API surface used.
func TestManifestGetIn_RejectsPathTraversal(t *testing.T) {
	tmp := t.TempDir()
	a := NewAPI()

	bad := "../escape"
	_, err := a.ManifestGetIn(tmp, bad)
	if err == nil {
		t.Fatalf("ManifestGetIn(_, %q): expected rejection, got nil", bad)
	}
	if !strings.Contains(err.Error(), "manifest name") {
		t.Errorf("ManifestGetIn error = %v, want 'manifest name' wording", err)
	}

	_, _, err = a.ManifestGetInWithHash(tmp, bad)
	if err == nil {
		t.Fatalf("ManifestGetInWithHash(_, %q): expected rejection, got nil", bad)
	}
	if !strings.Contains(err.Error(), "manifest name") {
		t.Errorf("ManifestGetInWithHash error = %v, want 'manifest name' wording", err)
	}
}
