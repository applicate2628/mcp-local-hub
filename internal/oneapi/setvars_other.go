//go:build !windows

package oneapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// findSetvars locates the Intel oneAPI setvars.sh at the install root
// (DetectRoot() + "/setvars.sh"). Returns ("", false) when no oneAPI install
// is found or the script is missing.
func findSetvars() (string, bool) {
	root, ok := DetectRoot()
	if !ok {
		return "", false
	}
	setvars := filepath.Join(root, "setvars.sh")
	if fileExists(setvars) {
		return setvars, true
	}
	return "", false
}

// captureSetvarsEnv sources setvars.sh in a bash subshell and dumps the
// resulting environment via `env`. `source` (a bash builtin, hence `bash -c`
// not `sh -c`) is required so the variables land in the shell that then runs
// `env` — executing setvars.sh in a child would lose them. `--force` defeats
// setvars' SETVARS_COMPLETED re-entry guard. The setvars path is passed as a
// positional argument and referenced as "$1" so unusual POSIX path characters
// are not interpolated into shell source code. env output is the standard
// newline-delimited KEY=VALUE form, parsed the same way the Windows `set` dump
// is, for portability across GNU and BSD `env`.
//
// Returns (env, true) on success; (nil, false) when bash is unavailable, the
// command fails, or its output has no parseable KEY=VALUE lines.
func captureSetvarsEnv(setvars string) ([]string, bool) {
	cmd := exec.Command("bash", "-c", `source "$1" --force >/dev/null 2>&1 && env`, "bash", setvars)
	out, err := captureSetvarsOutput(cmd)
	if err != nil {
		return nil, false
	}
	env := parseEnvLines(out)
	if len(env) == 0 {
		return nil, false
	}
	return env, true
}

// parseEnvLines parses newline-delimited `env` output into a "KEY=VALUE"
// slice. Lines without '=' (or with an empty KEY) are skipped. Only the FIRST
// '=' splits the key, so a value containing '=' is kept verbatim. (A value
// containing an embedded newline — vanishingly rare in an oneAPI env — would be
// split; the Windows side has the same property with its `set` dump.)
func parseEnvLines(out []byte) []string {
	var env []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		key, _, hasEq := strings.Cut(line, "=")
		if !hasEq || key == "" {
			continue
		}
		env = append(env, line)
	}
	return env
}

// fileExists reports whether path names an existing regular file (not a
// directory). Used to confirm setvars.sh before invoking.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}
