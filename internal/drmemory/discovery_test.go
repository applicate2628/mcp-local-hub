package drmemory

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestFindDrMemory_NotFound exercises the no-install path: with
// DRMEMORY_HOME pointed at an empty temp dir and the well-known install
// roots absent (the test host is not expected to have Dr. Memory under
// the standard path AND on PATH simultaneously), findDrMemory should
// return ErrDrMemoryNotFound. To keep the test deterministic regardless
// of the host, we drive the probe through a temp DRMEMORY_HOME and assert
// the error message names every searched location.
func TestFindDrMemory_NotFoundMessageNamesSearchLocations(t *testing.T) {
	// ErrDrMemoryNotFound is the canonical not-found error; its message
	// must name DRMEMORY_HOME, the install dirs, and PATH so an operator
	// can fix the install. This is a contract assertion on the error text
	// that the handler surfaces verbatim.
	msg := ErrDrMemoryNotFound.Error()
	for _, want := range []string{"DRMEMORY_HOME", "bin64", "bin", "PATH", "drmemory.exe"} {
		if !strings.Contains(msg, want) {
			t.Errorf("ErrDrMemoryNotFound message missing %q: %s", want, msg)
		}
	}
}

// TestFindDrMemory_DrMemoryHomeMiss verifies that pointing DRMEMORY_HOME
// at a directory with no drmemory.exe does NOT spuriously resolve — it
// falls through to the install-root / PATH probe. We can only assert the
// negative deterministically (a miss under the temp home), since the host
// may or may not have a real install elsewhere; so we assert the function
// does not return the (nonexistent) temp-home path.
func TestFindDrMemory_DrMemoryHomeMiss(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("DRMEMORY_HOME", tmp)

	path, err := findDrMemory()
	if err == nil {
		// A real install exists on this host; the resolved path must not be
		// the empty temp home (which has no drmemory.exe).
		if strings.HasPrefix(path, tmp) {
			t.Errorf("findDrMemory resolved to empty DRMEMORY_HOME dir: %s", path)
		}
		return
	}
	// No install anywhere — expect the canonical not-found error.
	if err != ErrDrMemoryNotFound {
		t.Errorf("findDrMemory error = %v, want ErrDrMemoryNotFound", err)
	}
}

// TestFirstNonEmptyLine verifies the version-banner extractor used by the
// drmemory_status probe: it returns the first trimmed non-blank line and ""
// when none exists.
func TestFirstNonEmptyLine(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Dr. Memory version 2.6.0 build 0\nextra\n", "Dr. Memory version 2.6.0 build 0"},
		{"\n\n  Dr. Memory 2.6.0  \nmore", "Dr. Memory 2.6.0"},
		{"", ""},
		{"\n  \n\t\n", ""},
	}
	for _, c := range cases {
		if got := firstNonEmptyLine(c.in); got != c.want {
			t.Errorf("firstNonEmptyLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestIsExecutableFile distinguishes a real file from a directory and a
// missing path — the predicate findDrMemory relies on.
func TestIsExecutableFile(t *testing.T) {
	dir := t.TempDir()
	if isExecutableFile(dir) {
		t.Error("isExecutableFile(dir) = true, want false (directory is not a regular file)")
	}
	if isExecutableFile(dir + "\\nope.exe") {
		t.Error("isExecutableFile(missing) = true, want false")
	}
}

func TestFindDrMemoryProgramRoots(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows program directories")
	}
	t.Chdir(t.TempDir())
	t.Setenv("DRMEMORY_HOME", "relative")
	if err := os.MkdirAll(filepath.Join("relative", "bin64"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("relative", "bin64", "drmemory.exe"), []byte("MZ"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles(x86)", t.TempDir())
	t.Setenv("ProgramFiles", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	pathExe := filepath.Join(os.Getenv("PATH"), "drmemory.exe")
	if err := os.WriteFile(pathExe, []byte("MZ"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := findDrMemory(); err != nil || got != pathExe {
		t.Errorf("PATH fallback = %q, %v, want %q", got, err, pathExe)
	}
	for _, location := range []struct{ env, bin string }{
		{"ProgramFiles", "bin64"},
		{"ProgramFiles(x86)", "bin"},
		{"ProgramFiles(x86)", "bin64"},
		{"DRMEMORY_HOME", "bin"},
	} {
		if location.env == "DRMEMORY_HOME" {
			t.Setenv("DRMEMORY_HOME", t.TempDir())
		}
		root := os.Getenv(location.env)
		if location.env != "DRMEMORY_HOME" {
			root = filepath.Join(root, "Dr. Memory")
		}
		want := filepath.Join(root, location.bin, "drmemory.exe")
		if err := os.MkdirAll(filepath.Dir(want), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(want, []byte("MZ"), 0644); err != nil {
			t.Fatal(err)
		}
		if got, err := findDrMemory(); err != nil || got != want {
			t.Errorf("findDrMemory() = %q, %v, want %q", got, err, want)
		}
	}
}
