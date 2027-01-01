//go:build windows

package oneapirun

import (
	"path/filepath"
	"strings"
)

// defaultPathExt is the PATHEXT fallback used when the child env carries no
// PATHEXT entry. Matches the cmd.exe default set of executable extensions.
const defaultPathExt = ".COM;.EXE;.BAT;.CMD"

// commandExtensions returns the executable-extension probe list for a bare
// command name on Windows, read from the CHILD env's PATHEXT (so a host that
// customizes PATHEXT — e.g. adds .PS1 — is honored, and the value the child
// would actually see drives resolution). An already-suffixed command is
// tried as-is before appending a PATHEXT extension.
//
// If command already ends in one of the PATHEXT extensions (case-insensitive),
// ONLY the bare-name probe is returned so we never produce "icx-cl.exe.EXE".
func commandExtensions(command string, env []string) []string {
	pathExt, ok := envValue(env, "PATHEXT")
	if !ok || strings.TrimSpace(pathExt) == "" {
		pathExt = defaultPathExt
	}

	var exts []string
	for _, e := range strings.Split(pathExt, ";") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		exts = append(exts, e)
	}

	// If the command already has one of these extensions, the bare name is
	// the only correct probe — appending another extension would never match.
	for _, e := range exts {
		if strings.HasSuffix(strings.ToUpper(command), strings.ToUpper(e)) {
			return []string{""}
		}
	}

	// Give os/exec an already-suffixed file so it cannot apply the parent
	// PATHEXT to an extensionless candidate after this lookup.
	if filepath.Ext(command) == "" {
		return exts
	}
	return append([]string{""}, exts...)
}
