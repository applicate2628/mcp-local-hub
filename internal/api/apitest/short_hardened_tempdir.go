package apitest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ShortHardenedTempDir avoids adding the test name to pathname-limited
// fixtures on POSIX. Windows uses the original DACL-hardened allocator.
func ShortHardenedTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return HardenedTempDir(t)
	}
	base := os.Getenv("GOTMPDIR")
	if base == "" {
		base = os.TempDir()
	}
	base, err := filepath.Abs(base)
	if err != nil {
		t.Fatalf("resolve supervisor fixture temp root: %v", err)
	}
	root, err := os.MkdirTemp(base, "mchipc-")
	if err != nil {
		t.Fatalf("create supervisor fixture temp root: %v", err)
	}
	t.Cleanup(func() {
		if err := RemoveTestMainRoot(root); err != nil {
			t.Error(err)
		}
	})
	return HardenedDir(t, filepath.Join(root, "hardened-parent"))
}
