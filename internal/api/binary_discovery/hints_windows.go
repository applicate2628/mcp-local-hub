//go:build windows

package binary_discovery

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mcp-local-hub/internal/toolchain"
)

// DefaultHints returns Windows hint templates for Discover. Resolve roots
// before reading directories, but let Discover expand each template just once.
func DefaultHints() []string {
	return windowsDefaultHints(nil, os.ReadDir)
}

// ResolvedDefaultHints resolves the ordered default catalogue before any
// dynamic directory inspection. The resolver supplies literal directories.
// An empty result omits that hint and prevents inspecting that root.
func ResolvedDefaultHints(resolve func(string) string) []string {
	if resolve == nil {
		return nil
	}
	return windowsDefaultHints(resolve, os.ReadDir)
}

func windowsDefaultHints(resolve func(string) string, readDir func(string) ([]os.DirEntry, error)) []string {
	hints := toolchain.MSYS2BinHints(resolve)
	legacy := resolve == nil
	if legacy {
		resolve = toolchain.ExpandWindowsHint
	}
	emit := func(template, dir string) {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return
		}
		if legacy {
			dir = template
		}
		hints = append(hints, dir)
	}

	add := func(template string) { emit(template, resolve(template)) }

	add(`${ProgramFiles}\LLVM\bin`)
	add(`${ProgramFiles}\Go\bin`)
	const studio = `${ProgramFiles}\Microsoft Visual Studio`
	studioRoot := resolve(studio)
	for _, release := range windowsInstallDirs(studioRoot, "", readDir) {
		suffix := filepath.Join(release, `BuildTools\VC\Tools\Llvm\x64\bin`)
		emit(filepath.Join(studio, suffix), filepath.Join(studioRoot, suffix))
	}

	for _, template := range []string{
		`${USERPROFILE}\.cargo\bin`,
		`${USERPROFILE}\go\bin`,
		`${USERPROFILE}\.local\bin`,
		`${LOCALAPPDATA}\fnm_multishells`,
		`${LOCALAPPDATA}\Programs\fnm`,
		`${LOCALAPPDATA}\nvm`,
		`${APPDATA}\npm`,
	} {
		add(template)
	}

	const python = `${LOCALAPPDATA}\Programs\Python`
	pythonRoot := resolve(python)
	for _, name := range windowsInstallDirs(pythonRoot, "Python3", readDir) {
		template, dir := filepath.Join(python, name), filepath.Join(pythonRoot, name)
		emit(template, dir)
		emit(filepath.Join(template, "Scripts"), filepath.Join(dir, "Scripts"))
	}
	return hints
}

// windowsInstallDirs inspects one level only. Prefer the highest numeric
// release, retaining Python3 suffix layouts after the plain installations.
func windowsInstallDirs(root, prefix string, readDir func(string) ([]os.DirEntry, error)) []string {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil
	}
	entries, err := readDir(root)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || len(name) < len(prefix) || !strings.EqualFold(name[:len(prefix)], prefix) {
			continue
		}
		// Names become template components. Never interpret a directory
		// entry as another environment variable.
		if strings.Contains(name, "$") {
			continue
		}
		if prefix == "" && strings.Trim(name, "0123456789") != "" {
			continue
		}
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		x, y := a[len(prefix):], b[len(prefix):]
		xDigits := len(strings.Trim(x, "0123456789")) == 0
		yDigits := len(strings.Trim(y, "0123456789")) == 0
		if xDigits && yDigits {
			if n := cmp.Compare(len(y), len(x)); n != 0 {
				return n
			}
			return strings.Compare(b, a)
		}
		if xDigits {
			return -1
		}
		if yDigits {
			return 1
		}
		return strings.Compare(a, b)
	})
	return names
}
