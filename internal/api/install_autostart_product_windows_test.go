package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/autostart"
)

func TestBoundGlobalInstallAutostartProjectsOffWithoutProduct(t *testing.T) {
	fake := &fakeInstallAutostartBackend{statusReturn: autostart.StateEnabledStopped}
	installFakeAutostartBackend(t, fake)
	path := SettingsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	before := []byte("gui.autorun_enabled: \"false\"\nother.preference: retained\n")
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&API{}).WithGUIOwnerControl(func(control GUIOwnerControl) error {
		if control.AutorunEnabled == nil || *control.AutorunEnabled {
			return errors.New("fixture did not persist explicit GUI autorun OFF")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	ensureBoundGlobalInstallAutostartOwner(context.Background(), &warnings, true, OwnerModeGUI, InstallWindowsAutostartBinding{Err: errors.New("fixture binding unavailable")})
	if warnings.Len() != 0 || fake.enableCalls != 0 || fake.disableCalls != 1 ||
		len(fake.statusOpts) != 1 || fake.statusReturn != autostart.StateAbsent {
		t.Fatalf("OFF projection: warnings=%q backend=%+v", warnings.String(), fake)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("settings changed: %q %v", after, err)
	}
}

func TestBoundGlobalInstallAutostartDoesNotFallBackOnMissingProduct(t *testing.T) {
	t.Setenv("LOCALAPPDATA", hardenedTempDir(t))
	fake := &fakeInstallAutostartBackend{}
	installFakeAutostartBackend(t, fake)
	var warnings bytes.Buffer
	ensureBoundGlobalInstallAutostartOwner(context.Background(), &warnings, false, OwnerModeGUI, InstallWindowsAutostartBinding{Err: errors.New("fixture binding unavailable")})
	if !strings.Contains(warnings.String(), "E_AUTOSTART_CANONICAL_ENTRYPOINT_UNAVAILABLE: fixture binding unavailable") ||
		fake.enableCalls != 0 || fake.disableCalls != 0 || len(fake.statusOpts) != 0 {
		t.Fatalf("unavailable Product: warnings=%q backend=%+v", warnings.String(), fake)
	}
}

func TestBoundGlobalInstallAutostartPassesHeldProductToEnable(t *testing.T) {
	const product = "C:\\installed\\mcphub-product\\mcphub.exe"
	fake := &fakeInstallAutostartBackend{}
	factory := func() (autostart.Backend, error) { return fake, nil }
	var entered, settled bool
	err := reconcileBoundInstallAutostart(true, autostart.Options{StrictMode: true, OwnerMode: autostart.OwnerModeSupervise}, factory, func(use func(string) error) error {
		entered = true
		err := use(product)
		settled = len(fake.enableOpts) == 1
		return err
	})
	if err != nil || !entered || !settled || fake.enableCalls != 1 || len(fake.statusOpts) != 0 ||
		fake.enableOpts[0] != (autostart.Options{MCPHubPath: product, StrictMode: true, OwnerMode: autostart.OwnerModeSupervise}) {
		t.Fatalf("Product projection: err=%v entered=%v settled=%v backend=%+v", err, entered, settled, fake)
	}
}
