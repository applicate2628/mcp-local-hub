//go:build !windows

package lsp_routing

import (
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
)

func canonicalProjectOriginDirectory(directory string) (string, error) {
	if !filepath.IsAbs(directory) || strings.HasPrefix(directory, "//") || strings.ContainsRune(directory, 0) {
		return "", ErrInvalidPath
	}
	return api.CanonicalWorkspacePath(directory)
}

func projectOriginRegistrationDirectory(_, registered string) (string, error) {
	// A historical registration can name an alias to a markerless ancestor.
	return canonicalProjectOriginDirectory(registered)
}
