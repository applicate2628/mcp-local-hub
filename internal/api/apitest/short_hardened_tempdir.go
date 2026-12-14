package apitest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// SupervisorIPCFixtureStateDir returns the hardened state directory for
// supervisor IPC tests. POSIX needs a short directory to fit the socket address;
// Windows keeps the ordinary isolated state directory for named-pipe tests.
func SupervisorIPCFixtureStateDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return HardenedTempDir(t)
	}
	return ShortHardenedTempDir(t)
}

// ShortHardenedTempDir creates an owned state directory without embedding the
// test name in its path. Use it for IPC fixtures with a constrained socket path.
func ShortHardenedTempDir(t *testing.T) string {
	t.Helper()
	parent, err := filepath.Abs(os.TempDir())
	if err != nil {
		t.Fatalf("resolve isolated IPC temp parent: %v", err)
	}
	dir, err := os.MkdirTemp(parent, "sr-")
	if err != nil {
		t.Fatalf("create isolated IPC state directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove isolated IPC state directory: %v", err)
		}
	})
	return HardenedDir(t, dir)
}
