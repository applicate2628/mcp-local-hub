package winvolume

import (
	"path/filepath"
	"strings"
	"syscall"
)

// Win32Path preserves short and device paths and expands long absolute DOS
// and UNC names for direct Win32 calls that lack os package normalization.
func Win32Path(path string) string {
	return win32Path(path, false)
}

// StatePath also accounts for paths relative to the working directory.
// A short suffix may still exceed the native limit once resolved.
func StatePath(path string) string {
	return win32Path(path, true)
}

func nativeDevicePath(path string) bool {
	return strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`)
}

func win32Path(path string, allowRelative bool) string {
	// Match the short-path cutoff in Go's os/path_windows.go.
	const longPathThreshold = 248
	absolute := filepath.IsAbs(path)
	if path == "" || nativeDevicePath(path) || (!absolute && !allowRelative) ||
		(absolute && len(path) < longPathThreshold) {
		return path
	}
	full, err := syscall.FullPath(path)
	if err != nil || (len(path) < longPathThreshold && len(full) < longPathThreshold) {
		return path
	}
	if nativeDevicePath(full) {
		return full
	}
	if strings.HasPrefix(full, `\\`) {
		return `\\?\UNC\` + full[2:]
	}
	return `\\?\` + full
}
