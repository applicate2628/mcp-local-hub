package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/clients"
)

type projectBindingError string

func (e projectBindingError) Error() string { return string(e) }

// ErrProjectOriginAlias marks a registered alias whose physical directory
// could not be verified.
var ErrProjectOriginAlias = errors.New("cannot verify the registered project directory alias; register its physical directory")

const (
	errProjectBindingSelector            projectBindingError = "invalid project binding selector"
	errProjectBindingRoot                projectBindingError = "project binding root unavailable"
	errProjectBindingIdentityUnavailable projectBindingError = "filesystem directory identity and creation time required for project binding"
	errProjectBindingRegistry            projectBindingError = "project binding registry unavailable"
	errProjectBindingNotFound            projectBindingError = "no registered project matches the binding"
	errProjectBindingAmbiguous           projectBindingError = "project binding registration is ambiguous"
	errOrphanProjectRegistration         projectBindingError = "a managed LSP proxy or task exists without a registration; clear it through its owner before registering again"
	errUnverifiedProjectRegistration     projectBindingError = "existing LSP registration has no verified project directory; unregister the language and register it again"
	errRegisteredProjectChanged          projectBindingError = "registered project directory changed; unregister the old project before registering this directory"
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

// ResolveProjectBinding resolves one exact language. An empty language picks
// the first proved registration in registry order for workspace identity only.
func ResolveProjectBinding(observer *RegistrySnapshotObserver, selector, language string) (*WorkspaceEntry, error) {
	var requested []string
	if language != "" {
		requested = []string{language}
	}
	view, err := observeProjectBindingRegistry(observer, selector)
	if err != nil {
		return nil, err
	}
	rows, err := resolveProjectBindingRows(view, selector, requested)
	if err != nil {
		return nil, err
	}
	return &rows[0], nil
}

// ResolveProjectBindings resolves all requested languages in one registry
// generation. Any missing registration fails the whole lookup. An empty
// language list returns all proved registrations for the project.
func ResolveProjectBindings(observer *RegistrySnapshotObserver, selector string, languages []string) (map[string]WorkspaceEntry, error) {
	view, err := observeProjectBindingRegistry(observer, selector)
	if err != nil {
		return nil, err
	}
	return ResolveProjectBindingsInView(view, selector, languages)
}

// ResolveProjectBindingsInView uses a retained generation for a lookup whose
// discovery and final resolution both depend on the registry.
func ResolveProjectBindingsInView(view RegistrySnapshotView, selector string, languages []string) (map[string]WorkspaceEntry, error) {
	if !validProjectBindingSelector(selector) {
		return nil, errProjectBindingSelector
	}
	if view.generation == nil {
		return nil, errProjectBindingRegistry
	}
	rows, err := resolveProjectBindingRows(view, selector, languages)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]WorkspaceEntry, len(rows))
	for _, row := range rows {
		selected[row.Language] = row
	}
	return selected, nil
}

func validProjectBindingSelector(selector string) bool {
	if len(selector) != sha256.Size*2 || selector != strings.ToLower(selector) {
		return false
	}
	_, err := hex.DecodeString(selector)
	return err == nil
}

func observeProjectBindingRegistry(observer *RegistrySnapshotObserver, selector string) (RegistrySnapshotView, error) {
	if !validProjectBindingSelector(selector) {
		return RegistrySnapshotView{}, errProjectBindingSelector
	}
	if observer == nil {
		return RegistrySnapshotView{}, errProjectBindingRegistry
	}
	view, state, err := observer.ObserveView()
	if err != nil || state != "" {
		return RegistrySnapshotView{}, errProjectBindingRegistry
	}
	return view, nil
}

func resolveProjectBindingRows(view RegistrySnapshotView, selector string, languages []string) ([]WorkspaceEntry, error) {
	requested := make(map[string]bool, len(languages))
	for _, language := range languages {
		requested[language] = true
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

	var selected []RegistrySnapshotCandidate
	var target projectBindingRoot
	matched := make(map[string]bool)
	keys := make(map[string]bool)
	hint := selector[:projectBindingPathHintSize]
	for i := 0; i < view.LSPCount(); i++ {
		candidate, _ := view.LSPCandidate(i)
		if candidate.ProjectSelector != selector || candidate.Language == "" ||
			(len(requested) > 0 && !requested[candidate.Language]) ||
			!strings.HasPrefix(projectBindingPathIdentity(candidate.WorkspacePath), hint) {
			continue
		}
		root := rootFor(candidate.WorkspacePath)
		if errors.Is(root.err, errProjectBindingIdentityUnavailable) {
			return nil, errProjectBindingIdentityUnavailable
		}
		if root.selector != selector {
			continue
		}
		if matched[candidate.Language] {
			return nil, errProjectBindingAmbiguous
		}
		canonicalKey := WorkspaceKey(root.path)
		if candidate.WorkspaceKey != canonicalKey {
			legacyPath, err := CanonicalWorkspacePathLegacyCompat(candidate.WorkspacePath)
			if err != nil || candidate.WorkspaceKey != WorkspaceKey(legacyPath) {
				return nil, errProjectBindingWorkspaceKey
			}
		}
		if len(selected) == 0 {
			target = root
		}
		selected = append(selected, candidate)
		matched[candidate.Language] = true
		keys[canonicalKey] = true
		keys[candidate.WorkspaceKey] = true
	}
	if len(selected) == 0 || (len(requested) > 0 && len(matched) != len(requested)) {
		return nil, errProjectBindingNotFound
	}

	// An unbound sibling may share the project key, but can neither lend
	// authority to a selection nor make the same key/language ambiguous.
	pathIdentity := projectBindingPathIdentity(target.path)
	type registryKey struct{ workspace, language string }
	seen := make(map[registryKey]bool)
	for i := 0; i < view.LSPCount(); i++ {
		candidate, _ := view.LSPCandidate(i)
		if !keys[candidate.WorkspaceKey] {
			continue
		}
		if projectBindingPathIdentity(candidate.WorkspacePath) != pathIdentity ||
			(candidate.ProjectSelector != "" && candidate.ProjectSelector != selector) ||
			rootFor(candidate.WorkspacePath).selector != selector {
			return nil, errProjectBindingWorkspaceKey
		}
		key := registryKey{candidate.WorkspaceKey, candidate.Language}
		if seen[key] {
			return nil, errProjectBindingAmbiguous
		}
		seen[key] = true
	}
	// A retained registry view does not pin the filesystem. Recheck the
	// directory behind each selected path before returning any entries.
	checked := make(map[string]bool)
	rows := make([]WorkspaceEntry, 0, len(selected))
	for _, candidate := range selected {
		if !checked[candidate.WorkspacePath] {
			if err := verifyProjectBindingRoot(candidate.WorkspacePath, selector); err != nil {
				return nil, err
			}
			checked[candidate.WorkspacePath] = true
		}
		entry, ok := view.Materialize(candidate)
		if !ok {
			return nil, errProjectBindingRegistry
		}
		entry.WorkspacePath = target.path
		rows = append(rows, entry)
	}
	return rows, nil
}

func verifyProjectBindingRoot(path, selector string) error {
	if selector == "" {
		return nil
	}
	root := observeProjectBindingRoot(path)
	if root.err != nil {
		return root.err
	}
	if root.selector != selector {
		return errProjectBindingRoot
	}
	return nil
}

// A filesystem without persistent directory identity can still serve unscoped
// calls. Only an explicit registration attempts to establish a new binding.
func explicitLSPProjectSelector(path string) (string, error) {
	selector, err := ProjectBindingSelector(path)
	if errors.Is(err, errProjectBindingIdentityUnavailable) {
		return "", nil
	}
	return selector, err
}

// checkLSPRegistrationProject runs with the current registry loaded under its
// transaction lock, before reusing a workspace key or publishing a row.
func (r *Registry) checkLSPRegistrationProject(key, path, expected string) error {
	for _, row := range r.Workspaces {
		if row.WorkspaceKey != key || row.Language == SerenaLanguageSentinel || row.ProjectSelector == "" {
			continue
		}
		if expected != "" && row.ProjectSelector != expected {
			return errRegisteredProjectChanged
		}
		expected = row.ProjectSelector
		if err := registrationStoredWorkspaceMatches(row.TaskName, row.WorkspacePath, path); err != nil {
			return errRegisteredProjectChanged
		}
	}
	if err := verifyProjectBindingRoot(path, expected); err != nil {
		return errors.Join(errRegisteredProjectChanged, err)
	}
	return nil
}

// An existing row without directory provenance must go through explicit
// unregister before it may acquire scoped authority. Path and readiness do
// not identify the directory object originally served by a live proxy.
func (r *Registry) checkLSPProjectEnrollment(key, language, selector string) error {
	if selector != "" {
		if row, ok := r.Get(key, language); ok && row.ProjectSelector == "" {
			return errUnverifiedProjectRegistration
		}
	}
	return nil
}

func (r *Registry) checkLSPRegistrationContinuation(entry WorkspaceEntry) error {
	current, ok := r.Get(entry.WorkspaceKey, entry.Language)
	if !ok {
		return fmt.Errorf("registry entry disappeared before client updates for %s/%s", entry.WorkspaceKey, entry.Language)
	}
	if current.ProjectSelector != entry.ProjectSelector {
		return errRegisteredProjectChanged
	}
	return r.checkLSPRegistrationProject(entry.WorkspaceKey, entry.WorkspacePath, entry.ProjectSelector)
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
