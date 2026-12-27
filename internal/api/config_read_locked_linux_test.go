package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"

	"mcp-local-hub/internal/clients"
)

func TestReadExistingLockedConfigPOSIX(t *testing.T) {
	dir, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	const data = "label = \"fixture\"\n"
	const limit = int64(len(data))
	path := filepath.Join(dir, "config.toml")
	lockPath := path + ".lock"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("absent_lock_is_not_created", func(t *testing.T) {
		got, err := readExistingLockedConfigPOSIX(t.Context(), path, limit)
		if got != nil || !errors.Is(err, os.ErrNotExist) || errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
			t.Fatalf("missing lock: got %q, err %v", got, err)
		}
		if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("lock after refusal: %v; want not-exist", err)
		}
	})

	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	holdWriter := func(t *testing.T) {
		t.Helper()
		writer := flock.New(lockPath, flock.SetFlag(os.O_RDWR))
		if ok, err := writer.TryLock(); err != nil || !ok {
			t.Fatalf("try existing writer lock: ok=%t err=%v", ok, err)
		}
		t.Cleanup(func() {
			if err := writer.Unlock(); err != nil {
				t.Errorf("release writer: %v", err)
			}
		})
	}

	t.Run("exclusive_writer", func(t *testing.T) {
		holdWriter(t)
		got, err := readExistingLockedConfigPOSIX(t.Context(), path, limit)
		if got != nil || !errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
			t.Fatalf("contended lock: got %q, err %v", got, err)
		}
	})
	t.Run("visit_while_shared_lock", func(t *testing.T) {
		refusal := errors.New("fixture visitor refused")
		var borrowed []byte
		visits := 0
		err := withExistingLockedConfigPOSIX(t.Context(), path, limit, func(raw []byte) error {
			visits++
			borrowed = raw
			if string(raw) != data {
				return errors.New("visitor did not receive the exact fixture image")
			}
			writer := flock.New(lockPath, flock.SetFlag(os.O_RDWR))
			got, err := writer.TryLock()
			if got {
				return errors.Join(errors.New("shared lock already released inside the visitor"), err, writer.Unlock())
			}
			if err != nil {
				return err
			}
			return refusal
		})
		if visits != 1 || !errors.Is(err, refusal) || errors.Is(err, clients.ErrConfigLockReleaseUnconfirmed) {
			t.Fatalf("visit did not settle with its original refusal: count=%d err=%v", visits, err)
		}
		for _, b := range borrowed {
			if b != 0 {
				t.Fatal("borrowed fixture image survived the visitor")
			}
		}
		holdWriter(t)
	})
	t.Run("at_capacity", func(t *testing.T) {
		got, err := readExistingLockedConfigPOSIX(t.Context(), path, limit)
		if err != nil || string(got) != data {
			t.Fatalf("at capacity: got %q, err %v", got, err)
		}
		holdWriter(t)
		if disk, err := os.ReadFile(path); err != nil || string(disk) != data {
			t.Fatalf("config after read: got %q, err %v", disk, err)
		}
	})
}

func TestW10_POSIXCodexOwnedReadBridge(t *testing.T) {
	dir, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", dir)
	client, err := clients.NewCodexCLI()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if client.ConfigPath() != path {
		t.Fatal("Codex adapter is not bound to the test fixture")
	}

	const name = "serena-mcphub"
	data := []byte(`[mcp_servers.serena-mcphub]
url = "http://127.0.0.1:9137/mcp"
enabled = false
startup_timeout_sec = 10
tool_timeout_sec = 45
`)
	var decoded struct {
		Servers map[string]struct {
			URL     string `toml:"url"`
			Enabled *bool  `toml:"enabled"`
		} `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	entry, ok := decoded.Servers[name]
	if !ok || entry.Enabled == nil || *entry.Enabled {
		t.Fatal("fixture must supply the explicitly disabled physical entry")
	}
	wantTarget, err := clients.ManagedRegistrationTargetFingerprint(clients.MCPEntry{URL: entry.URL}, false)
	if err != nil {
		t.Fatal(err)
	}

	lockPath := path + ".lock"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readGlobalCodexManagedRegistrationSnapshotPOSIX(t.Context(), client, name, int64(len(data))+1)
	if err != nil {
		t.Fatal(err)
	}
	if got.ClientID != client.Name() || !got.Exists || got.EnabledState != clients.ManagedRegistrationDisabled ||
		got.Transport != clients.ManagedRegistrationTransportHTTP || got.IdentityState != clients.ManagedRegistrationIdentityManagedHTTP ||
		got.TargetIdentitySHA256 != wantTarget || !managedRegistrationBackupDigestMatches(data, got.ConfigSHA256.String()) {
		t.Fatalf("bridge snapshot does not describe the decoded fixture: %+v", got)
	}

	writer := flock.New(lockPath, flock.SetFlag(os.O_RDWR))
	if ok, err := writer.TryLock(); err != nil || !ok {
		t.Fatalf("existing lock unavailable after bridge returned: ok=%t err=%v", ok, err)
	}
	if err := writer.Unlock(); err != nil {
		t.Fatalf("release fixture writer: %v", err)
	}
}

func TestExistingSupervisorIntentObservationPreservesOwner(t *testing.T) {
	root := filepath.Join(hardenedTempDir(t), "state")
	t.Cleanup(SetDaemonStateRootForTest(root))
	ctx := t.Context()
	noVisit := func(*SupervisorIntentFile, string) error {
		t.Error("refused intent observation reached its visitor")
		return nil
	}
	if err := withExistingSupervisorIntentObservation(ctx, root, noVisit); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) {
		t.Fatalf("missing state root: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("intent observation created the state root or could not confirm its absence: %v", err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, supervisorIntentFileLeaf)
	lockPath := supervisorIntentLockPath(path)
	const task = "mcp-local-hub-fixture-main"
	data := []byte(`{"version":1,"intent_generation":7,"owner_mode":"supervise","stops":{"mcp-local-hub-fixture-main":{"desired":"stopped"}},"legacy_stop_watermarks":{"mcp-local-hub-fixture-old":{"desired":"stopped"}}}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := withExistingSupervisorIntentObservation(ctx, root, noVisit); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) {
		t.Fatalf("missing intent lock: %v", err)
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("intent observation created its lock or could not confirm its absence: %v", err)
	}
	release, err := lockSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := withExistingSupervisorIntentObservation(ctx, root, noVisit); !errors.Is(err, errExistingLedgeredStateReadBusy) {
		t.Errorf("observation through the ordinary intent owner: %v, want busy", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	visited := false
	err = withExistingSupervisorIntentObservation(ctx, root, func(intent *SupervisorIntentFile, digest string) error {
		visited = true
		if intent.IntentGeneration != 7 || intent.OwnerMode != OwnerModeSupervise || digest != stateFileReadObservationDigest(data) ||
			intent.Stops[task].Desired != IntentDesiredStopped || intent.LegacyStopWatermarks["mcp-local-hub-fixture-old"].Desired != IntentDesiredStopped {
			t.Error("held observation did not return the original generation, owner and raw stop records")
		}
		writer := flock.New(lockPath, flock.SetFlag(os.O_RDONLY))
		if ok, err := writer.TryLock(); ok {
			return errors.Join(errors.New("the original intent lock was not held during the observation"), err, writer.Unlock())
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil || !visited {
		t.Fatalf("existing intent observation did not settle: visited=%v err=%v", visited, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(data) {
		t.Fatalf("intent observation changed the existing bytes: %v", err)
	}
	// Legacy readers may infer the owner mode; the observation requires it
	// to have been persisted explicitly, even for a known generation.
	unsettled := []byte(`{"version":1,"intent_generation":7}`)
	if err := os.WriteFile(path, unsettled, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := withExistingSupervisorIntentObservation(ctx, root, noVisit); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) {
		t.Fatalf("implicit owner mode qualified as a settled intent: %v", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(unsettled) {
		t.Fatalf("intent observation repaired the ambiguous file: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, hubMcpLogFileLeaf)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("intent observation created an audit log or could not confirm its absence: %v", err)
	}
}
