package winvolume

import (
	"path/filepath"
	"strings"
	"syscall"
)

// Win32Path preserves short and device paths and expands long absolute DOS
// and UNC names for direct Win32 calls that lack os package normalization.
func Win32Path(path string) string {
	// Match Go's short-path cutoff in os/path_windows.go. Its native full
	// path resolver normalizes long DOS/UNC paths before extended syntax.
	const longPathThreshold = 248
	if len(path) < longPathThreshold || !filepath.IsAbs(path) ||
		strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`) {
		return path
	}
	full, err := syscall.FullPath(path)
	if err != nil {
		return path
	}
	if strings.HasPrefix(full, `\\`) {
		return `\\?\UNC\` + full[2:]
	}
	return `\\?\` + full
}
