//go:build !windows

package api

import (
	"path/filepath"
	"strings"
)

// ResolveProjectOriginDirectory observes the local directory of a client locator.
func ResolveProjectOriginDirectory(directory string) (string, error) {
	if !filepath.IsAbs(directory) || strings.HasPrefix(directory, "//") || strings.ContainsRune(directory, 0) {
		return "", errProjectBindingRoot
	}
	return CanonicalWorkspacePath(directory)
}

// ResolveRegisteredProjectDirectory observes the physical directory of a
// stored registration, which can name an alias to a markerless ancestor.
func ResolveRegisteredProjectDirectory(_, registered string) (string, error) {
	return ResolveProjectOriginDirectory(registered)
}
