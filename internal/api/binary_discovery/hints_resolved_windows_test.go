//go:build windows

package binary_discovery

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWindowsDefaultHintsBindBeforePythonDirectoryRead(t *testing.T) {
	const pythonTemplate = "${LOCALAPPDATA}\\Programs\\Python"
	const firstDefault = "T:\\msys64\\ucrt64\\bin"
	const literalRoot = "C:\\Profile\\$literal\\Programs\\Python"

	for _, root := range []string{"", literalRoot} {
		var reads []string
		got, err := windowsDefaultHints(func(template string) string {
			switch template {
			case "${SystemRoot}\\System32":
				return "T:\\Windows\\System32"
			case firstDefault:
				return template
			case pythonTemplate:
				return root
			default:
				return ""
			}
		}, func(directory string) ([]os.DirEntry, error) {
			reads = append(reads, directory)
			return fs.ReadDir(fstest.MapFS{
				"Python3Fixture/Scripts/marker": {},
			}, ".")
		})
		if err != nil {
			t.Fatal(err)
		}

		wantHints := []string{firstDefault}
		var wantReads []string
		if root != "" {
			wantReads = []string{root}
			dir := filepath.Join(root, "Python3Fixture")
			wantHints = append(wantHints, dir, filepath.Join(dir, "Scripts"))
		}
		if !slices.Equal(reads, wantReads) || !slices.Equal(got, wantHints) {
			t.Fatalf("resolved root %q: read %q and returned %q; want %q and %q", root, reads, got, wantReads, wantHints)
		}
	}
}

func TestDefaultHintsRelocatedWindowsTools(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MSYS2_ROOT", "")
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	t.Setenv("ProgramFiles", root+"/Tools/")
	t.Setenv("LOCALAPPDATA", root+"/$literal\\")
	t.Setenv("literal", "rewritten")
	t.Setenv("APPDATA", "")
	t.Setenv("USERPROFILE", "relative")
	vs := filepath.Join(root, "Tools", "Microsoft Visual Studio")
	python := filepath.Join(root, "$literal", "Programs", "Python")
	for _, path := range []string{
		filepath.Join(vs, "2026", "BuildTools"),
		filepath.Join(vs, "18", "BuildTools"),
		filepath.Join(vs, "Preview", "BuildTools"),
		filepath.Join(python, "Python39"),
		filepath.Join(python, "Python310"),
		filepath.Join(python, "python314"),
	} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}

	hints := DefaultHints()
	wantFirst := filepath.Join(filepath.VolumeName(root)+"\\", "msys64", "ucrt64", "bin")
	if len(hints) == 0 || hints[0] != wantFirst {
		t.Fatalf("want first hint %q, got %q", wantFirst, hints)
	}
	var got []string
	for _, hint := range hints {
		path := filepath.Clean(os.ExpandEnv(hint))
		if !filepath.IsAbs(path) {
			t.Errorf("non-absolute hint %q", path)
		}
		if strings.HasPrefix(path, filepath.Clean(root)) {
			got = append(got, path)
		}
	}
	want := []string{
		filepath.Join(root, "Tools", "LLVM", "bin"),
		filepath.Join(root, "Tools", "Go", "bin"),
		filepath.Join(vs, "2026", "BuildTools", "VC", "Tools", "Llvm", "x64", "bin"),
		filepath.Join(vs, "18", "BuildTools", "VC", "Tools", "Llvm", "x64", "bin"),
		filepath.Join(root, "$literal", "fnm_multishells"),
		filepath.Join(root, "$literal", "Programs", "fnm"),
		filepath.Join(root, "$literal", "nvm"),
	}
	for _, name := range []string{"python314", "Python310", "Python39"} {
		dir := filepath.Join(python, name)
		want = append(want, dir, filepath.Join(dir, "Scripts"))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWindowsMSYS2OverrideAndDiscovery(t *testing.T) {
	root := filepath.Join(t.TempDir(), "$literal")
	t.Setenv("MSYS2_ROOT", root)
	t.Setenv("literal", "rewritten")
	t.Setenv("SystemRoot", "T:\\Windows")
	var want []string
	for _, sub := range []string{"ucrt64", "mingw64", "clang64"} {
		dir := filepath.Join(root, sub, "bin")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		seedBinary(t, dir, "fixture.exe")
		want = append(want, dir)
	}
	got := ResolvedDefaultHints(func(template string) string {
		if strings.HasPrefix(template, "${MSYS2_ROOT}") || strings.HasPrefix(template, "${SystemRoot}") {
			return os.ExpandEnv(template)
		}
		return ""
	})
	if !slices.Equal(got, want) {
		t.Fatalf("resolved MSYS2 hints %q, want %q", got, want)
	}
	found, err := Discover(t.Context(), []string{"fixture"}, DefaultHints())
	if err != nil || found["fixture"] != filepath.Join(want[0], "fixture.exe") {
		t.Fatalf("MSYS2 discovery returned %q, %v", found, err)
	}
}

func TestWindowsDefaultHintsDistinguishesMissingAndUnreadableRoots(t *testing.T) {
	python := filepath.Join(t.TempDir(), "Python")
	resolve := func(template string) string {
		if template == `${LOCALAPPDATA}\Programs\Python` {
			return python
		}
		return ""
	}
	for _, cause := range []error{os.ErrNotExist, os.ErrPermission} {
		readDir := func(path string) ([]os.DirEntry, error) {
			if path != python {
				t.Fatalf("unexpected directory read: %s", path)
			}
			return nil, &os.PathError{Op: "readdir", Path: path, Err: cause}
		}
		_, err := windowsDefaultHints(resolve, readDir)
		if cause == os.ErrNotExist {
			if err != nil {
				t.Fatalf("ordinary absence: %v", err)
			}
		} else if !errors.Is(err, cause) {
			t.Fatalf("unreadable inventory: %v, want %v", err, cause)
		}
	}
}
