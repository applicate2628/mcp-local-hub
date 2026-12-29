package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const createFixture = "name: create-fixture\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"

func TestManifestCreateShortWriteAllowsRetry(t *testing.T) {
	root := t.TempDir()
	a := NewAPI()
	a.manifestStorage = &manifestCreateStorage{write: func(f *os.File, raw []byte) (int, error) {
		return f.Write(raw[:8])
	}, publish: publishManifestNoReplace, remove: os.Remove}
	err := a.ManifestCreateIn(root, "create-fixture", createFixture)
	var published *ManifestCreatedError
	if !errors.Is(err, io.ErrShortWrite) || errors.As(err, &published) {
		t.Fatalf("short write trial: %v", err)
	}
	dir := filepath.Join(root, "create-fixture")
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("failed write left %v: %v", entries, err)
	}
	if err := NewAPI().ManifestCreateIn(root, "create-fixture", createFixture); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "manifest.yaml")); err != nil || string(raw) != createFixture {
		t.Fatalf("retry content mismatch: %v", err)
	}
}

func TestManifestCreateNoReplaceAfterValidation(t *testing.T) {
	root := t.TempDir()
	a := NewAPI()
	a.manifestStorage = &manifestCreateStorage{write: (*os.File).Write, remove: os.Remove, publish: func(source, target string) (bool, error) {
		if err := os.WriteFile(target, []byte("winner"), 0644); err != nil {
			t.Fatal(err)
		}
		return publishManifestNoReplace(source, target)
	}}
	err := a.ManifestCreateIn(root, "create-fixture", createFixture)
	var published *ManifestCreatedError
	if !errors.Is(err, ErrManifestNameExists) || errors.As(err, &published) {
		t.Fatalf("collision: %v", err)
	}
	dir := filepath.Join(root, "create-fixture")
	if raw, err := os.ReadFile(filepath.Join(dir, "manifest.yaml")); err != nil || string(raw) != "winner" {
		t.Fatalf("winner changed: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("publish refusal left %v: %v", entries, err)
	}
}

// Model the post-link cleanup failure on every platform. A Windows move
// already consumed the source, so emulate a remaining name for this fixture.
func injectManifestCleanupFailure(t *testing.T, a *API) error {
	t.Helper()
	fault := errors.New("staging cleanup refused")
	a.manifestStorage = &manifestCreateStorage{write: (*os.File).Write, publish: func(src, dst string) (bool, error) {
		consumed, err := publishManifestNoReplace(src, dst)
		if err != nil {
			return consumed, err
		}
		if consumed {
			if err := os.WriteFile(src, []byte("temporary fixture"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return false, nil
	}, remove: func(string) error { return fault }}
	return fault
}

func TestManifestCreatePreservesCleanupAndReleaseFailure(t *testing.T) {
	_, root, _ := setupAdoptTestEnv(t, "create-fixture", "")
	a := NewAPI()
	cleanupErr := injectManifestCleanupFailure(t, a)
	lease := &failingCreateLease{err: errors.New("lease release refused")}
	hash, err := a.manifestCreateWithLeaseOwner("create-fixture", createFixture, lease)
	var published *ManifestCreatedError
	if !errors.As(err, &published) || !errors.Is(err, cleanupErr) || !errors.Is(err, lease.err) || lease.releases != 1 {
		t.Fatalf("missing settlement evidence: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, "create-fixture", "manifest.yaml")); err != nil || string(raw) != createFixture || hash != ManifestHashContent(raw) {
		t.Fatalf("publication or revision lost: hash=%q err=%v", hash, err)
	}
}

func TestExecuteAdoptManifestPublicationPreservesRecovery(t *testing.T) {
	const entry = "adopt-manifest-cleanup"
	codex, cursor, root, _ := seedTwoPresentClients(t, entry)
	a := NewAPI()
	if _, err := a.SecretsInit(); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{filepath.Clean(codex): mustReadFileForAdoptTest(t, codex), filepath.Clean(cursor): mustReadFileForAdoptTest(t, cursor)}
	plan, err := a.BuildAdoptPlan(AdoptOpts{EntryName: entry, Client: "codex-cli", ManifestName: entry, Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts()), Clients: []string{"codex-cli", "cursor"}, ScanOpts: ScanOpts{CodexConfigPath: codex, CursorConfigPath: cursor}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.SecretRoutedKeys) == 0 {
		t.Fatal("fixture must route vault keys")
	}
	cleanupErr := injectManifestCleanupFailure(t, a)
	err = a.ExecuteAdoptWithOpts(plan, io.Discard, ExecuteAdoptOpts{installFn: func(_ context.Context, _ *API, _ InstallOpts) error {
		t.Fatal("install after unconfirmed settlement")
		return nil
	}})
	var stage *AdoptStageError
	if !errors.As(err, &stage) || stage.Stage != "manifest-write" || stage.CommitState != "committed_unverified" || !errors.Is(err, cleanupErr) {
		t.Fatalf("publication not retained: %v", err)
	}
	assertPreservedProvenance(t, entry, plan, root, before)
	for path, want := range before {
		if !bytes.Equal(mustReadFileForAdoptTest(t, path), want) {
			t.Fatal("client changed after publication error")
		}
	}
}
