package lsp_routing

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
)

var (
	errProjectOriginRegistry     = errors.New("project registrations are unavailable")
	errProjectOriginBoundary     = errors.New("project directory boundary cannot be verified")
	errProjectOriginAmbiguous    = errors.New("project directory has ambiguous language registrations")
	errProjectOriginIdentity     = errors.New("project directory identity cannot be verified")
	errProjectEnrollmentMarker   = errors.New("the selected project has no marker for the requested LSP language")
	errProjectEnrollmentOccupied = errors.New("an existing or inconsistent language registration claims this project; check the Hub's registrations")
	errProjectEnrollmentPath     = errors.New("first-use tool arguments cannot be confined to the selected project")
)

// ResolveProjectDirectory discovers a local project from an existing working
// directory. It proves the closest root and current trust before language
// selection. An absent registry is valid for this discovery step.
func (r *WorkspaceResolver) ResolveProjectDirectory(ctx context.Context, directory string) (root, selector string, err error) {
	root, selector, _, err = r.resolveProjectDirectory(ctx, directory, false)
	return root, selector, err
}

func (r *WorkspaceResolver) resolveProjectDirectory(ctx context.Context, directory string, fresh bool) (root, selector string, view api.RegistrySnapshotView, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", view, err
	}
	if r == nil {
		return "", "", view, errProjectOriginRegistry
	}
	dir, err := api.ResolveProjectOriginDirectory(directory)
	if err != nil {
		return "", "", view, ErrInvalidPath
	}
	if fresh {
		view, err = r.observer.ObserveFreshProjectDiscoveryView()
	} else {
		view, err = r.observer.ObserveProjectDiscoveryView()
	}
	if err != nil {
		return "", "", view, errProjectOriginRegistry
	}
	root, err = r.projectBindingRootFromView(dir, nil, view, true)
	if err != nil {
		if errors.Is(err, ErrWorkspaceNotFound) || errors.Is(err, errProjectOriginAmbiguous) || errors.Is(err, api.ErrProjectOriginAlias) {
			return "", "", view, err
		}
		return "", "", view, errProjectOriginBoundary
	}
	selector, err = api.ProjectBindingSelector(root)
	if err != nil {
		return "", "", view, errProjectOriginIdentity
	}
	if err := api.CheckProjectDemandTrust(root); err != nil {
		return "", "", view, err
	}
	if current, err := api.ProjectBindingSelector(root); err != nil || current != selector {
		return "", "", view, errProjectOriginIdentity
	}
	if err := ctx.Err(); err != nil {
		return "", "", view, err
	}
	return root, selector, view, nil
}

// PrepareProjectEnrollment qualifies a real tool call against an absent LSP
// registration. The caller must serialize and recheck any later mutation.
func (r *WorkspaceResolver) PrepareProjectEnrollment(ctx context.Context, directory, selector, language string, body []byte) (string, error) {
	root, _, err := r.prepareUnregisteredProjectCall(ctx, directory, selector, language, body, false)
	return root, err
}

// PrepareAutomaticProjectCall checks current trust and the original project
// boundary, then returns the payload confined to that project. A fresh
// observation excludes ordinary registrations that would claim the call.
func (r *WorkspaceResolver) PrepareAutomaticProjectCall(ctx context.Context, directory, selector, language string, body []byte) (root string, normalized []byte, err error) {
	return r.prepareUnregisteredProjectCall(ctx, directory, selector, language, body, true)
}

func (r *WorkspaceResolver) prepareUnregisteredProjectCall(ctx context.Context, directory, selector, language string, body []byte, fresh bool) (string, []byte, error) {
	root, view, err := r.checkProjectEnrollmentRoot(ctx, directory, selector, language, fresh)
	if err != nil {
		return "", nil, err
	}
	nested, err := projectEnrollmentRegistryBoundaries(view, root, selector, language)
	if err != nil {
		return "", nil, err
	}
	// Keep boundaries from the same observation that proved this registration
	// absent. Every known language can establish a nested project boundary.
	markers := map[string]bool{gitMarker: true}
	for _, configured := range r.markers {
		for _, marker := range configured {
			markers[marker] = true
		}
	}
	checkMarker := func(dir string) (bool, error) {
		for marker := range markers {
			if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
				return true, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return false, errProjectEnrollmentPath
			}
		}
		return false, nil
	}
	observeNested := func(_, _ string) (map[string]bool, error) { return nested, nil }
	project := api.WorkspaceEntry{WorkspacePath: root, Language: language}
	normalized, err := r.normalizeProjectToolCall(body, &project, observeNested, checkMarker)
	if err != nil {
		return "", nil, errProjectEnrollmentPath
	}
	if current, err := api.ProjectBindingSelector(root); err != nil || current != selector {
		return "", nil, errProjectOriginIdentity
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	return root, normalized, nil
}

// CheckProjectEnrollmentRoot rechecks the trusted physical boundary and its
// language marker against fresh registry bytes without taking the registry or
// trust lock. The registration owner handles any row that now exists.
func (r *WorkspaceResolver) CheckProjectEnrollmentRoot(ctx context.Context, directory, selector, language string) (string, error) {
	root, _, err := r.checkProjectEnrollmentRoot(ctx, directory, selector, language, true)
	return root, err
}

func (r *WorkspaceResolver) checkProjectEnrollmentRoot(ctx context.Context, directory, selector, language string, fresh bool) (string, api.RegistrySnapshotView, error) {
	root, current, view, err := r.resolveProjectDirectory(ctx, directory, fresh)
	if err != nil {
		return "", view, err
	}
	if current != selector {
		return "", view, errProjectOriginIdentity
	}
	if !r.HasProjectMarker(root, language) {
		return "", view, errProjectEnrollmentMarker
	}
	if current, err := api.ProjectBindingSelector(root); err != nil || current != selector {
		return "", view, errProjectOriginIdentity
	}
	if err := ctx.Err(); err != nil {
		return "", view, err
	}
	return root, view, nil
}

func projectEnrollmentRegistryBoundaries(view api.RegistrySnapshotView, root, selector, language string) (map[string]bool, error) {
	legacyRoot, err := api.CanonicalWorkspacePathLegacyCompat(root)
	if err != nil {
		return nil, errProjectOriginIdentity
	}
	key, legacyKey := api.WorkspaceKey(root), api.WorkspaceKey(legacyRoot)
	nested := make(map[string]bool)
	for i := 0; i < view.LSPCount(); i++ {
		row, _ := view.LSPCandidate(i)
		physical, err := api.ResolveRegisteredProjectDirectory(root, row.WorkspacePath)
		rel, inside := projectPathRelative(root, physical)
		sameRoot := err == nil && inside && rel == "."
		lexicalRel, lexicalInside := projectPathRelative(root, row.WorkspacePath)
		keyMatches := strings.EqualFold(strings.TrimSpace(row.WorkspaceKey), key) || strings.EqualFold(strings.TrimSpace(row.WorkspaceKey), legacyKey)
		selectorMatches := strings.EqualFold(strings.TrimSpace(row.ProjectSelector), selector)
		if sameRoot || keyMatches || selectorMatches || (lexicalInside && lexicalRel == ".") {
			rowLanguage := strings.TrimSpace(row.Language)
			if !sameRoot || rowLanguage == "" || strings.EqualFold(rowLanguage, language) || (row.ProjectSelector != "" && row.ProjectSelector != selector) {
				return nil, errProjectEnrollmentOccupied
			}
		}
		if err == nil && inside && !sameRoot {
			nested[filepath.ToSlash(rel)] = true
		}
	}
	return nested, nil
}

// ResolveProjectDemand qualifies an existing exact language registration
// through this resolver's observer and the API's demand checks.
func (r *WorkspaceResolver) ResolveProjectDemand(ctx context.Context, selector, language string) (*api.WorkspaceEntry, error) {
	if r == nil {
		return nil, errProjectOriginRegistry
	}
	row, err := r.observer.ResolveProjectDemandBinding(ctx, selector, language)
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ResolveProjectBinding shares the injected observer with ordinary LSP
// routing, including the read-only observer on the standalone listener.
func (r *WorkspaceResolver) ResolveProjectBinding(selector, language string) (*api.WorkspaceEntry, error) {
	return api.ResolveProjectBinding(r.observer, selector, language)
}

// NormalizeProjectToolCall confines every supplied path to the selected
// registration. Marker discovery cannot promote a child project into a scoped
// request, and a child registration also owns its subtree without a marker.
func (r *WorkspaceResolver) NormalizeProjectToolCall(body []byte, ws *api.WorkspaceEntry) ([]byte, error) {
	checkMarker := func(dir string) (bool, error) {
		return r.hasProjectMarker(dir, ws.Language) || markerExists(filepath.Join(dir, gitMarker)), nil
	}
	return r.normalizeProjectToolCall(body, ws, r.nestedProjectRegistrations, checkMarker)
}

func (r *WorkspaceResolver) normalizeProjectToolCall(body []byte, ws *api.WorkspaceEntry, observeNested func(string, string) (map[string]bool, error), checkMarker func(string) (bool, error)) ([]byte, error) {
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
			registeredRoots, err = observeNested(root, ws.Language)
			if err != nil {
				return "", err
			}
		}
		return r.normalizeProjectPath(root, rootInfo, path, registeredRoots, checkMarker)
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

func (r *WorkspaceResolver) normalizeProjectPath(root string, rootInfo os.FileInfo, path string, registeredRoots map[string]bool, checkMarker func(string) (bool, error)) (string, error) {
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
		marked := registeredRoots[filepath.ToSlash(rel)]
		if !marked {
			marked, err = checkMarker(dir)
			if err != nil {
				return "", err
			}
		}
		if marked {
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
