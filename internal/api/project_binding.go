package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/clients"
)

type projectBindingError string

func (e projectBindingError) Error() string { return string(e) }

const (
	errProjectBindingSelector            projectBindingError = "invalid project binding selector"
	errProjectBindingRoot                projectBindingError = "project binding root unavailable"
	errProjectBindingIdentityUnavailable projectBindingError = "filesystem directory identity and creation time required for project binding"
	errProjectBindingRegistry            projectBindingError = "project binding registry unavailable"
	errProjectBindingNotFound            projectBindingError = "no registered project matches the binding"
	errProjectBindingAmbiguous           projectBindingError = "project binding registration is ambiguous"
	errProjectBindingWorkspaceKey        projectBindingError = "project binding workspace key is inconsistent or ambiguous"
)

// The path hint routes without touching unrelated project filesystems. It
// occupies eight bytes of the 32-byte selector; the other 24 bytes are from
// SHA-256 over both the full canonical path identity and directory object ID.
const projectBindingPathHintSize = 16

type projectBindingRoot struct {
	path     string
	selector string
	err      error
}

// ProjectBindingSelector returns a path-free selector for the current project
// directory object. Source or configuration file edits do not change it.
func ProjectBindingSelector(root string) (string, error) {
	binding := observeProjectBindingRoot(root)
	return binding.selector, binding.err
}

// NewProjectBindingObserver uses the same registry and read-only posture as
// the standalone router, including its process-local diagnostic sink.
func NewProjectBindingObserver() (*RegistrySnapshotObserver, error) {
	path, err := DefaultRegistryPath()
	if err != nil {
		return nil, errProjectBindingRegistry
	}
	registry := NewRegistry(path)
	registry.SetAuditSink(RouteReadOnlyStderrSink)
	return NewRegistrySnapshotObserver(registry, path, true), nil
}

// ResolveProjectBinding resolves a selector against one registry generation.
// A nonempty language selects one exact registered row. An empty language
// accepts registrations for several languages of the same project; callers
// using that mode should use only the returned workspace identity fields.
func ResolveProjectBinding(observer *RegistrySnapshotObserver, selector, language string) (*WorkspaceEntry, error) {
	if len(selector) != sha256.Size*2 || selector != strings.ToLower(selector) {
		return nil, errProjectBindingSelector
	}
	if _, err := hex.DecodeString(selector); err != nil {
		return nil, errProjectBindingSelector
	}
	view, state, err := observer.ObserveView()
	if err != nil || state != "" {
		return nil, errProjectBindingRegistry
	}

	roots := make(map[string]projectBindingRoot)
	rootFor := func(path string) projectBindingRoot {
		root, checked := roots[path]
		if !checked {
			root = observeProjectBindingRoot(path)
			roots[path] = root
		}
		return root
	}

	var selected RegistrySnapshotCandidate
	var target projectBindingRoot
	languages := make(map[string]bool)
	keys := make(map[string]bool)
	hint := selector[:projectBindingPathHintSize]
	for i := 0; i < view.LSPCount(); i++ {
		candidate, _ := view.LSPCandidate(i)
		if candidate.Language == "" || (language != "" && candidate.Language != language) {
			continue
		}
		if !strings.HasPrefix(projectBindingPathIdentity(candidate.WorkspacePath), hint) {
			continue
		}
		root := rootFor(candidate.WorkspacePath)
		if errors.Is(root.err, errProjectBindingIdentityUnavailable) {
			return nil, errProjectBindingIdentityUnavailable
		}
		if root.selector != selector {
			continue
		}
		if languages[candidate.Language] {
			return nil, errProjectBindingAmbiguous
		}
		canonicalKey := WorkspaceKey(root.path)
		if candidate.WorkspaceKey != canonicalKey {
			legacyPath, err := CanonicalWorkspacePathLegacyCompat(candidate.WorkspacePath)
			if err != nil || candidate.WorkspaceKey != WorkspaceKey(legacyPath) {
				return nil, errProjectBindingWorkspaceKey
			}
		}
		if target.selector == "" {
			selected, target = candidate, root
		}
		languages[candidate.Language] = true
		keys[canonicalKey] = true
		keys[candidate.WorkspaceKey] = true
	}
	if target.selector == "" {
		return nil, errProjectBindingNotFound
	}

	// The workspace key is shorter than the selector. Check that every use of
	// the selected key(s), even in another language, names the same project.
	pathIdentity := projectBindingPathIdentity(target.path)
	for i := 0; i < view.LSPCount(); i++ {
		candidate, _ := view.LSPCandidate(i)
		if keys[candidate.WorkspaceKey] && (projectBindingPathIdentity(candidate.WorkspacePath) != pathIdentity ||
			rootFor(candidate.WorkspacePath).selector != selector) {
			return nil, errProjectBindingWorkspaceKey
		}
	}
	// The registry view cannot protect the filesystem. Recheck the directory
	// behind the winning registration before handing its canonical path out.
	current := observeProjectBindingRoot(selected.WorkspacePath)
	if current.err != nil {
		return nil, current.err
	}
	if current.path != target.path || current.selector != target.selector {
		return nil, errProjectBindingRoot
	}
	entry, ok := view.Materialize(selected)
	if !ok {
		return nil, errProjectBindingRegistry
	}
	entry.WorkspacePath = target.path
	return &entry, nil
}

func observeProjectBindingRoot(root string) projectBindingRoot {
	if !filepath.IsAbs(root) {
		return projectBindingRoot{err: errProjectBindingRoot}
	}
	path, err := CanonicalWorkspacePath(root)
	if err != nil {
		return projectBindingRoot{err: errProjectBindingRoot}
	}
	objectIdentity, err := projectBindingDirectoryIdentity(path)
	if errors.Is(err, errProjectBindingIdentityUnavailable) {
		return projectBindingRoot{err: errProjectBindingIdentityUnavailable}
	}
	if err != nil {
		return projectBindingRoot{err: errProjectBindingRoot}
	}
	selector, err := projectBindingSelectorForIdentity(path, objectIdentity)
	return projectBindingRoot{path: path, selector: selector, err: err}
}

// projectBindingSelectorForIdentity also lets a caller holding the original
// directory verify the selector without reopening that directory by path.
func projectBindingSelectorForIdentity(path, objectIdentity string) (string, error) {
	pathIdentity := projectBindingPathIdentity(path)
	if pathIdentity == "" || objectIdentity == "" {
		return "", errProjectBindingRoot
	}
	digest := sha256.Sum256([]byte("project-binding-v1\x00" + pathIdentity + "\x00" + objectIdentity))
	selector := pathIdentity[:projectBindingPathHintSize] + hex.EncodeToString(digest[projectBindingPathHintSize/2:])
	return selector, nil
}

func projectBindingPathIdentity(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	identity, _ := clients.CodexProjectIdentitySHA256ForRoot(filepath.Clean(path))
	return identity
}
