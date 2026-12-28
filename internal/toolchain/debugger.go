// Package toolchain detects the directory holding the native debugger binaries
// (gdb / lldb) so the supervisor can put it on the PATH of the gdb / lldb MCP
// daemons.
//
// WHY this exists: the GDB-MCP server decides a debugger is "available" with a
// BARE PATH probe (`subprocess.run(['gdb', '--version'])`) and ignores any
// explicit gdb_path / lldb_path until that probe passes. But an MCP daemon does
// NOT reliably inherit the interactive user PATH — a supervisor launched by the
// Task-Scheduler logon task gets a reduced environment that can be missing the
// MSYS2 `…\ucrt64\bin` dir where gdb/lldb live — so the daemon reports
// "debugger not available" even though the binaries are installed and on the
// operator's own PATH. mcphub's native lldb-bridge worked around this with a
// hardcoded absolute path; this package replaces that hardcode with detection
// and also gives the GDB-MCP daemon the dir it needs.
//
// Detection is FILESYSTEM-PROBED (os.Stat), never PATH-resolved, precisely so it
// still works when the supervisor's own PATH is the thing that's missing the
// dir. Returns empty (a clean no-op) when nothing is found — e.g. POSIX hosts
// where gdb/lldb are already on the system PATH, or a host with no MSYS2 install.
package toolchain

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// OverrideEnvVar lets an operator point at the debugger bin dir(s) explicitly
// (os.PathListSeparator-separated), overriding / supplementing detection — for a
// non-standard MSYS2 install, a Linux toolchain dir, or a custom LLVM build.
const OverrideEnvVar = "MCPHUB_DEBUGGER_TOOLCHAIN_DIR"

// debuggerExeNames are the binaries whose presence qualifies a candidate bin dir.
func debuggerExeNames() []string {
	if runtime.GOOS == "windows" {
		return []string{"gdb.exe", "lldb.exe"}
	}
	return []string{"gdb", "lldb"}
}

// msys2Subenvs are the MSYS2 sub-environments probed on Windows, in preference
// order. ucrt64 is first (the UCRT-based toolchain that matches MSVC's Universal
// C Runtime and is the project's default debug toolchain).
var msys2Subenvs = []string{"ucrt64", "clang64", "mingw64"}

// ExpandWindowsHint binds ordinary environment templates once. Normalize
// separator spelling at the root, before adding a suffix could turn a
// drive-relative value into an absolute candidate. Qualified callers supply
// their own resolver and never use this expansion.
func ExpandWindowsHint(template string) string {
	expanded := os.Expand(template, func(key string) string {
		root := filepath.FromSlash(os.Getenv(key))
		if !filepath.IsAbs(root) || strings.ContainsRune(root, 0) {
			return ""
		}
		for part := range strings.SplitSeq(root, `\`) {
			if part == "." || part == ".." {
				return ""
			}
		}
		return root
	})
	return filepath.Clean(expanded)
}

// MSYS2BinHints returns Windows tool directories in catalogue order. A nil
// resolver requests environment templates for later expansion by Discover.
// A supplied resolver binds each root before use, returning literal paths.
func MSYS2BinHints(resolve func(string) string) []string {
	return msys2BinHints(resolve, []string{"ucrt64", "mingw64", "clang64"})
}

func msys2BinHints(resolve func(string) string, subenvs []string) []string {
	templates := resolve == nil
	if templates {
		resolve = ExpandWindowsHint
	}
	var dirs []string
	for _, sub := range subenvs {
		template := filepath.Join("${MSYS2_ROOT}", sub, "bin")
		dir := resolve(template)
		if filepath.IsAbs(dir) && filepath.Clean(dir) == dir {
			if templates {
				dir = template
			}
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) != 0 {
		return dirs
	}

	// SystemDrive is drive-relative (e.g. C:). Take the volume of the
	// qualified Windows directory to avoid any drive's working directory.
	system := resolve(`${SystemRoot}\System32`)
	volume := filepath.VolumeName(system)
	if !filepath.IsAbs(system) || filepath.Clean(system) != system || len(volume) != 2 || volume[1] != ':' {
		return nil
	}
	for _, sub := range subenvs {
		dir := filepath.Join(volume+`\`, "msys64", sub, "bin")
		if qualified := resolve(dir); qualified != "" {
			dirs = append(dirs, qualified)
		}
	}
	return dirs
}

// DebuggerDirs returns the directories to prepend to the gdb / lldb daemon PATH
// so a bare `gdb` / `lldb` resolves. Order: the explicit override env first,
// then (Windows) the MSYS2 sub-environments that actually contain a debugger.
// Every returned dir is confirmed on disk to hold gdb or lldb. Empty when
// nothing is detected — the caller treats empty as a clean no-op.
func DebuggerDirs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" {
			return
		}
		key := dir
		if runtime.GOOS == "windows" {
			key = strings.ToLower(dir)
		}
		if seen[key] {
			return
		}
		if dirHasAnyDebugger(dir) {
			seen[key] = true
			out = append(out, dir)
		}
	}

	// 1. Explicit operator override (cross-platform; wins on order).
	if v := os.Getenv(OverrideEnvVar); v != "" {
		for _, d := range filepath.SplitList(v) {
			add(d)
		}
	}

	// 2. Windows MSYS2 detection. MSYS2_ROOT overrides the conventional location.
	if runtime.GOOS == "windows" {
		for _, dir := range msys2BinHints(ExpandWindowsHint, msys2Subenvs) {
			add(dir)
		}
	}
	return out
}

// dirHasAnyDebugger reports whether dir contains gdb or lldb (a regular file).
func dirHasAnyDebugger(dir string) bool {
	for _, name := range debuggerExeNames() {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

// DefaultLldbPath returns an absolute lldb path for the lldb-bridge — the first
// detected debugger dir's lldb — replacing a previously hardcoded absolute path.
// Falls back to the bare "lldb" / "lldb.exe" (system-PATH resolution) only when
// nothing is detected, preserving the prior bare-name behavior on POSIX.
func DefaultLldbPath() string {
	exe := "lldb"
	if runtime.GOOS == "windows" {
		exe = "lldb.exe"
	}
	for _, dir := range DebuggerDirs() {
		cand := filepath.Join(dir, exe)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return exe
}

// DefaultGdbPath returns an absolute gdb path for the native gdb-bridge — the
// first detected debugger dir's gdb. It is the gdb mirror of DefaultLldbPath and
// exists for the same reason: the native gdb MCP daemon must spawn gdb by an
// absolute path because an MCP daemon launched from the Task-Scheduler logon task
// gets a reduced environment that can be missing the MSYS2 `…\ucrt64\bin` dir
// where gdb lives. Falls back to the bare "gdb" / "gdb.exe" (system-PATH
// resolution) only when nothing is detected, preserving the prior bare-name
// behavior on POSIX hosts where gdb is already on the system PATH.
func DefaultGdbPath() string {
	exe := "gdb"
	if runtime.GOOS == "windows" {
		exe = "gdb.exe"
	}
	for _, dir := range DebuggerDirs() {
		cand := filepath.Join(dir, exe)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return exe
}
