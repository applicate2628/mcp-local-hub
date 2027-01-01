package vtune

import (
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mcp-local-hub/internal/oneapi"
)

// ErrVTuneNotFound is returned by the default path probe when no vtune.exe
// can be located via %VTUNE_PROFILER_DIR%, the known oneAPI install
// locations, or PATH. The message names every place that was searched so
// the operator can fix their install or set the env var.
var ErrVTuneNotFound = errors.New(
	"vtune not found: looked under %VTUNE_PROFILER_DIR%\\bin64, " +
		"oneAPI roots (ONEAPI_ROOT or Intel\\oneAPI under %ProgramFiles(x86)% or %ProgramFiles%)" +
		` with vtune\<latest or version>\bin64, and PATH. ` +
		"Install Intel VTune Profiler (part of the Intel oneAPI Base Toolkit) or set " +
		"VTUNE_PROFILER_DIR to its install root (the dir whose bin64 holds vtune.exe)")

// findVTune locates vtune.exe. Probe order:
//  1. %VTUNE_PROFILER_DIR%\bin64\vtune.exe
//  2. each known oneAPI vtune root: <root>\latest\bin64\vtune.exe, then
//     <root>\<version>\bin64\vtune.exe for each versioned sibling (newest first)
//  3. PATH (exec.LookPath)
//
// It returns the first existing executable. This is the DEFAULT
// implementation wired into the server's findExe seam; tests inject a fake
// that returns a fixed path (or an error) so they never depend on a real
// VTune install.
func findVTune() (string, error) {
	// 1. VTUNE_PROFILER_DIR explicit override. setvars.bat exports this to
	//    the VTune install root (the dir whose bin64 holds vtune.exe).
	if dir := os.Getenv("VTUNE_PROFILER_DIR"); filepath.IsAbs(dir) {
		candidate := filepath.Join(dir, "bin64", "vtune.exe")
		if isExecutableFile(candidate) {
			return candidate, nil
		}
	}

	// 2. Known oneAPI vtune roots: "latest" first, then versioned dirs.
	for _, base := range oneapi.RootProbePaths() {
		if !filepath.IsAbs(base) {
			continue
		}
		root := filepath.Join(base, "vtune")
		latest := filepath.Join(root, "latest", "bin64", "vtune.exe")
		if isExecutableFile(latest) {
			return latest, nil
		}
		for _, ver := range versionedSubdirs(root) {
			candidate := filepath.Join(root, ver, "bin64", "vtune.exe")
			if isExecutableFile(candidate) {
				return candidate, nil
			}
		}
	}

	// 3. PATH fallback.
	if path, err := exec.LookPath("vtune.exe"); err == nil {
		return path, nil
	}
	if path, err := exec.LookPath("vtune"); err == nil {
		return path, nil
	}

	return "", ErrVTuneNotFound
}

// Intel installation folders use dotted numbers (e.g. 2026.2 or 2026.2.0).
// "latest" is handled first by the caller. Ignore unrelated sibling folders.
func versionedSubdirs(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	versionDir := regexp.MustCompile(`^[0-9]+([.][0-9]+)+$`)
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && versionDir.MatchString(e.Name()) {
			dirs = append(dirs, e.Name())
		}
	}
	// Compare digit counts before text so .10 beats .9 without integer overflow.
	slices.SortStableFunc(dirs, func(a, b string) int {
		return slices.CompareFunc(strings.Split(b, "."), strings.Split(a, "."), func(x, y string) int {
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if n := cmp.Compare(len(x), len(y)); n != 0 {
				return n
			}
			return strings.Compare(x, y)
		})
	})
	return dirs
}

// isExecutableFile reports whether path exists and is a regular file (not a
// directory). VTune's launcher is a plain .exe; a Stat that resolves to a
// regular file is sufficient on Windows where the .exe extension already
// implies executability.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}
