package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

func acquireTestProductFence(ctx context.Context, current, gui bool) (string, *api.UpgradeFenceLease, error) {
	dir, acquire, err := prepareWindowsProductUpgradeFence(current, gui)
	if err != nil {
		return "", nil, err
	}
	lease, err := acquire(ctx)
	if err != nil {
		return "", nil, err
	}
	return dir, lease, nil
}

func TestWindowsProductUpgradeFenceRechecksSavedMode(t *testing.T) {
	for _, mode := range []string{"true", "false"} {
		dir := apitest.HardenedTempDir(t)
		restore := api.SetDaemonStateRootForTest(dir)
		t.Cleanup(restore)
		t.Setenv("LOCALAPPDATA", t.TempDir())
		a := api.NewAPI()
		const key = "gui_server.hub_endpoint_enabled"
		if err := a.SettingsSet(key, mode); err != nil {
			t.Fatal(err)
		}
		_, acquire, err := prepareWindowsProductUpgradeFence(true, false)
		if err != nil {
			t.Fatal(err)
		}
		changed := "true"
		if mode == "true" {
			changed = "false"
		}
		if err := a.SettingsSet(key, changed); err != nil {
			t.Fatal(err)
		}
		if l, err := acquire(t.Context()); l != nil || err == nil {
			t.Fatal("admitted stale mode", err)
		}
		next, ok, err := api.TryAcquireUpgradeFence(t.Context(), dir)
		if err != nil || !ok || next == nil {
			t.Fatal("released fence not reusable", err)
		}
		if err := next.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWindowsProductUpgradeFenceSelection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		current, gui  bool
		gate          string
		bound, refuse bool
	}{
		{"ordinary ON", true, false, "true", true, false},
		{"ordinary OFF", true, false, "false", false, false},
		{"unreadable mode", true, false, "broken", false, true},
		{"GUI", true, true, "true", false, false},
		{"legacy", false, false, "true", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := apitest.HardenedTempDir(t)
			t.Cleanup(api.SetDaemonStateRootForTest(dir))
			t.Setenv("LOCALAPPDATA", t.TempDir())
			if err := api.WriteStateFileBytesAtomic(api.SettingsPath(), []byte("gui_server.hub_endpoint_enabled: "+tc.gate+"\n")); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(dir, api.UpgradeTransactionLockFileLeaf)
			if err := os.WriteFile(lock, []byte("not a marker"), 0600); err != nil {
				t.Fatal(err)
			}
			got, lease, err := acquireTestProductFence(t.Context(), tc.current, tc.gui)
			if lease != nil {
				if closeErr := lease.Release(); closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			if tc.bound || tc.refuse {
				if err == nil || lease != nil || got != "" {
					t.Fatal("unqualified legacy fallback", err)
				}
			} else if err != nil || lease == nil || got != dir {
				t.Fatal("changed ordinary acquisition", err)
			}
			if raw, err := os.ReadFile(lock); err != nil || string(raw) != "not a marker" {
				t.Fatal("marker was modified", err)
			}
			if tc.bound {
				if err := os.Truncate(lock, 0); err != nil {
					t.Fatal(err)
				}
				got, l, e := acquireTestProductFence(t.Context(), true, false)
				if e != nil || l == nil || got != dir {
					t.Fatal("enabled acquisition", e)
				}
				if e := l.Release(); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestWindowsProductUpgradeFenceCancelled(t *testing.T) {
	dir := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(dir))
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if err := api.NewAPI().SettingsSet("gui_server.hub_endpoint_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, l, err := acquireTestProductFence(ctx, true, false); l != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, api.UpgradeTransactionLockFileLeaf)); !os.IsNotExist(err) {
		t.Fatal("cancelled acquisition left a lock", err)
	}
}
