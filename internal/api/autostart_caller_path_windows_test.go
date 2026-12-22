//go:build windows

package api

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/autostart"
)

func TestGlobalInstallAutostartUsesCanonicalProductEntrypoint(t *testing.T) {
	canonical := filepath.Join(t.TempDir(), MCPHubBinaryName())
	if err := os.WriteFile(canonical, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetTestCanonicalMcphubPath(canonical))
	fb := &fakeInstallAutostartBackend{statusReturn: autostart.StateDrifted}
	installFakeAutostartBackend(t, fb)
	NewAPI().ensureGlobalInstallAutostartOwner(context.Background(), io.Discard, false, OwnerModeGUI)
	want := canonical
	// Windows Enable owns the create-only admission and observes an incumbent
	// itself. A preliminary Status grants no replacement authority.
	if len(fb.statusOpts) != 0 || len(fb.enableOpts) != 1 || fb.enableOpts[0].MCPHubPath != want {
		t.Fatalf("status=%v enable=%v want=%q", fb.statusOpts, fb.enableOpts, want)
	}
}
