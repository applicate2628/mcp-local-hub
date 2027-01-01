package winvolume

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWin32PathLongRelativeStateName(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	dir := strings.Repeat("d", 90)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{180, 149} {
		path := filepath.Join(dir, strings.Repeat("p", n)+".yaml")
		absolute := filepath.Join(root, path)
		if err := os.WriteFile(path, []byte("state"), 0600); err != nil {
			t.Fatal(err)
		}
		got := StatePath(path)
		if Win32Path(path) != path {
			t.Fatal("product name policy changed")
		}
		if got != Win32Path(absolute) {
			t.Errorf("relative length %d did not select the long native name", len(path))
		}
		if b, err := os.ReadFile(got); err != nil || string(b) != "state" {
			t.Fatalf("native state file: %v", err)
		}
	}
}
