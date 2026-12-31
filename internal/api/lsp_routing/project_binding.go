package lsp_routing

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
)

// ResolveProjectBinding shares the injected observer with ordinary LSP
// routing, including the read-only observer on the standalone listener.
func (r *WorkspaceResolver) ResolveProjectBinding(selector, language string) (*api.WorkspaceEntry, error) {
	return api.ResolveProjectBinding(r.observer, selector, language)
}

// NormalizeProjectToolCall confines every supplied path to the selected
// registration. Marker discovery cannot promote a child project into a scoped
// request, and a child registration also owns its subtree without a marker.
func (r *WorkspaceResolver) NormalizeProjectToolCall(body []byte, ws *api.WorkspaceEntry) ([]byte, error) {
	var root string
	var rootInfo os.FileInfo
	var registeredRoots map[string]bool
	return rewriteProjectToolArguments(body, func(path string) (string, error) {
		if root == "" {
			var err error
			root, err = api.CanonicalWorkspacePath(ws.WorkspacePath)
			if err != nil {
				return "", fmt.Errorf("bound LSP project root is unavailable")
			}
			rootInfo, err = os.Stat(root)
			if err != nil {
				return "", fmt.Errorf("bound LSP project root is unavailable")
			}
			registeredRoots, err = r.nestedProjectRegistrations(root, ws.Language)
			if err != nil {
				return "", err
			}
		}
		return r.normalizeProjectPath(root, rootInfo, ws.Language, path, registeredRoots)
	})
}

func (r *WorkspaceResolver) nestedProjectRegistrations(root, language string) (map[string]bool, error) {
	view, state, err := r.observer.ObserveView()
	if err != nil || state != "" {
		return nil, fmt.Errorf("LSP registrations are unavailable")
	}
	nested := make(map[string]bool)
	for i := 0; i < view.LSPCount(); i++ {
		row, _ := view.LSPCandidate(i)
		if row.Language != language || !filepath.IsAbs(row.WorkspacePath) {
			continue
		}
		if rel, confined := projectPathRelative(root, row.WorkspacePath); !confined || rel == "." {
			continue
		}
		candidate, err := api.CanonicalWorkspacePath(row.WorkspacePath)
		if err != nil {
			continue
		}
		if rel, confined := projectPathRelative(root, candidate); confined && rel != "." {
			nested[filepath.ToSlash(rel)] = true
		}
	}
	return nested, nil
}

func (r *WorkspaceResolver) normalizeProjectPath(root string, rootInfo os.FileInfo, language, path string, registeredRoots map[string]bool) (string, error) {
	if path == "" || strings.ContainsRune(path, 0) || isWindowsUNCPath(path) {
		return "", ErrInvalidPath
	}
	if !filepath.IsAbs(path) {
		if !filepath.IsLocal(path) {
			return "", ErrInvalidPath
		}
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	if _, confined := projectPathRelative(root, path); !confined {
		return "", fmt.Errorf("LSP path is outside the bound project")
	}
	resolved, ancestor, err := resolveProjectPath(path)
	if err != nil {
		return "", fmt.Errorf("LSP path cannot be resolved in the bound project")
	}
	resolvedRel, confined := projectPathRelative(root, resolved)
	if !confined {
		return "", fmt.Errorf("LSP path is outside the bound project")
	}
	for dir := ancestor; ; dir = filepath.Dir(dir) {
		rel, confined := projectPathRelative(root, dir)
		if !confined {
			return "", fmt.Errorf("LSP path is outside the bound project")
		}
		if rel == "." {
			info, err := os.Stat(dir)
			if err != nil || !os.SameFile(rootInfo, info) {
				return "", fmt.Errorf("LSP path is outside the bound project")
			}
			return filepath.Join(root, resolvedRel), nil
		}
		if registeredRoots[filepath.ToSlash(rel)] || r.hasProjectMarker(dir, language) || markerExists(filepath.Join(dir, gitMarker)) {
			return "", fmt.Errorf("LSP path belongs to a nested project")
		}
	}
}

func projectPathRelative(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

// resolveProjectPath preserves an unresolved suffix for new files. Resolve
// the nearest existing ancestor before reattaching that suffix so that a
// symlink crossing the project boundary is caught even for nonexistent files.
func resolveProjectPath(path string) (resolved, ancestor string, err error) {
	suffix := ""
	for current := path; ; current = filepath.Dir(current) {
		_, statErr := os.Lstat(current)
		if statErr == nil {
			canonical, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", "", err
			}
			info, err := os.Stat(canonical)
			if err != nil {
				return "", "", err
			}
			if !info.IsDir() {
				if suffix != "" {
					return "", "", ErrInvalidPath
				}
				return canonical, filepath.Dir(canonical), nil
			}
			return filepath.Join(canonical, suffix), canonical, nil
		}
		if !errors.Is(statErr, fs.ErrNotExist) || filepath.Dir(current) == current {
			return "", "", statErr
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
	}
}
