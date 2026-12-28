package api

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func projectBindingFixtureDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	canonical, err := CanonicalWorkspacePath(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func projectBindingFixtureSelector(t *testing.T, root string) string {
	t.Helper()
	selector, err := ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(selector) != 64 || selector != strings.ToLower(selector) {
		t.Fatalf("unexpected selector %q", selector)
	}
	return selector
}

func projectBindingFixtureRegistry(t *testing.T, rows ...WorkspaceEntry) *RegistrySnapshotObserver {
	t.Helper()
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	registry := NewRegistry(path)
	registry.SetAuditSink(func(string, string, map[string]any) error { return nil })
	registry.Workspaces = rows
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	return NewRegistrySnapshotObserver(registry, path, true)
}

func TestProjectBindingResolvesExactLanguageAndCanonicalRoot(t *testing.T) {
	base := t.TempDir()
	a := projectBindingFixtureDir(t, filepath.Join(base, "first", "same"))
	b := projectBindingFixtureDir(t, filepath.Join(base, "second", "same"))
	aSelector := projectBindingFixtureSelector(t, a)
	bSelector := projectBindingFixtureSelector(t, b)
	if aSelector == bSelector {
		t.Fatal("same-named roots share a selector")
	}
	alias := a + string(filepath.Separator) + "."
	if runtime.GOOS == "windows" {
		alias = strings.ToUpper(filepath.ToSlash(alias))
	}
	if got := projectBindingFixtureSelector(t, alias); got != aSelector {
		t.Fatalf("alias selector %q, want %q", got, aSelector)
	}
	if err := os.WriteFile(filepath.Join(a, "source.cpp"), []byte("int specimen;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	alteredTime := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(a, alteredTime, alteredTime); err != nil {
		t.Fatal(err)
	}
	if got := projectBindingFixtureSelector(t, a); got != aSelector {
		t.Fatalf("source edit or directory mtime change changed selector to %q", got)
	}

	aKey, bKey := WorkspaceKey(a), WorkspaceKey(b)
	o := projectBindingFixtureRegistry(t,
		WorkspaceEntry{WorkspaceKey: aKey, WorkspacePath: a, Language: "cpp", Port: 9311},
		WorkspaceEntry{WorkspaceKey: bKey, WorkspacePath: b, Language: "cpp", Port: 9312},
		WorkspaceEntry{WorkspaceKey: aKey, WorkspacePath: a, Language: "go", Port: 9313},
		WorkspaceEntry{WorkspaceKey: WorkspaceKey(filepath.Join(base, "missing")), WorkspacePath: filepath.Join(base, "missing"), Language: "cpp"},
	)
	for _, tc := range []struct {
		selector, language string
		root, key          string
		port               int
	}{
		{aSelector, "cpp", a, aKey, 9311},
		{bSelector, "cpp", b, bKey, 9312},
		{aSelector, "go", a, aKey, 9313},
		{aSelector, "", a, aKey, 0},
	} {
		entry, err := ResolveProjectBinding(o, tc.selector, tc.language)
		if err != nil || entry.WorkspacePath != tc.root || entry.WorkspaceKey != tc.key || (tc.port != 0 && entry.Port != tc.port) {
			t.Fatalf("resolve with language %q: entry=%+v err=%v", tc.language, entry, err)
		}
	}
	for _, language := range []string{"CPP", " cpp", "python"} {
		if entry, err := ResolveProjectBinding(o, aSelector, language); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
			t.Fatalf("unexpected language match %q: entry=%+v err=%v", language, entry, err)
		}
	}
}

func TestProjectBindingSelectorAcceptsSymlinkAlias(t *testing.T) {
	base := t.TempDir()
	root := projectBindingFixtureDir(t, filepath.Join(base, "real"))
	link := filepath.Join(base, "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("symlink support unavailable: %v", err)
	}
	legacyRoot, err := CanonicalWorkspacePathLegacyCompat(link)
	if err != nil {
		t.Fatal(err)
	}
	selector := projectBindingFixtureSelector(t, root)
	if got := projectBindingFixtureSelector(t, link); got != selector {
		t.Fatalf("symlink received a distinct selector %q", got)
	}
	key := WorkspaceKey(root)
	o := projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, Language: "go"})
	entry, err := ResolveProjectBinding(o, selector, "go")
	if err != nil || entry.WorkspacePath != root || entry.WorkspaceKey != key {
		t.Fatalf("canonical row with aliased selector: entry=%+v err=%v", entry, err)
	}

	o = projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: WorkspaceKey(legacyRoot), WorkspacePath: legacyRoot, Language: "go"})
	if entry, err := ResolveProjectBinding(o, selector, "go"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("unresolved legacy row was treated as a canonical registration: entry=%+v err=%v", entry, err)
	}
}

func TestProjectBindingRejectsReplacedRootAndStaleRegistry(t *testing.T) {
	base := t.TempDir()
	root := projectBindingFixtureDir(t, filepath.Join(base, "project"))
	row := WorkspaceEntry{WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, Language: "cpp"}
	selector := projectBindingFixtureSelector(t, root)
	o := projectBindingFixtureRegistry(t, row)
	if entry, err := ResolveProjectBinding(o, selector, "cpp"); entry == nil || err != nil {
		t.Fatalf("prime registry snapshot: entry=%+v err=%v", entry, err)
	}

	if err := os.Rename(root, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if entry, err := ResolveProjectBinding(o, selector, "cpp"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("stale root: entry=%+v err=%v", entry, err)
	}
	projectBindingFixtureDir(t, root)
	replacement := projectBindingFixtureSelector(t, root)
	if replacement == selector {
		t.Fatal("same-path replacement received the stale selector")
	}
	if entry, err := ResolveProjectBinding(o, selector, "cpp"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("replaced root: entry=%+v err=%v", entry, err)
	}
	if entry, err := ResolveProjectBinding(o, replacement, "cpp"); entry == nil || err != nil {
		t.Fatalf("current directory before corrupting the registry: entry=%+v err=%v", entry, err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	projectBindingFixtureDir(t, root)
	if entry, err := ResolveProjectBinding(o, replacement, "cpp"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("removed and recreated root: entry=%+v err=%v", entry, err)
	}
	replacement = projectBindingFixtureSelector(t, root)

	if err := WriteStateFileBytesLockHeld(o.path, []byte("workspaces: [")); err != nil {
		t.Fatal(err)
	}
	if entry, err := ResolveProjectBinding(o, replacement, "cpp"); entry != nil || !errors.Is(err, errProjectBindingRegistry) || strings.Contains(err.Error(), o.path) {
		t.Fatalf("corrupt registry accepted its last published entry or disclosed its path: entry=%+v err=%v", entry, err)
	}
	if err := os.Remove(o.path); err != nil {
		t.Fatal(err)
	}
	if entry, err := ResolveProjectBinding(o, replacement, "cpp"); entry != nil || !errors.Is(err, errProjectBindingRegistry) {
		t.Fatalf("missing registry: entry=%+v err=%v", entry, err)
	}
}

func TestProjectBindingRegistryGenerationIsNotAStickySelection(t *testing.T) {
	base := t.TempDir()
	before := projectBindingFixtureDir(t, filepath.Join(base, "first"))
	after := projectBindingFixtureDir(t, filepath.Join(base, "other"))
	original := projectBindingFixtureSelector(t, before)
	replacement := projectBindingFixtureSelector(t, after)
	o := projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: WorkspaceKey(before), WorkspacePath: before, Language: "go"})
	if entry, err := ResolveProjectBinding(o, original, "go"); entry == nil || err != nil {
		t.Fatalf("prime registry snapshot: entry=%+v err=%v", entry, err)
	}
	o.registry.Workspaces = []WorkspaceEntry{{WorkspaceKey: WorkspaceKey(after), WorkspacePath: after, Language: "go"}}
	if err := o.registry.Save(); err != nil {
		t.Fatal(err)
	}
	if entry, err := ResolveProjectBinding(o, original, "go"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("obsolete generation matched: entry=%+v err=%v", entry, err)
	}
	if entry, err := ResolveProjectBinding(o, replacement, "go"); entry == nil || err != nil || entry.WorkspacePath != after {
		t.Fatalf("replacement generation: entry=%+v err=%v", entry, err)
	}
}

func TestProjectBindingRejectsConflictingRegistration(t *testing.T) {
	base := t.TempDir()
	root := projectBindingFixtureDir(t, filepath.Join(base, "registered"))
	other := projectBindingFixtureDir(t, filepath.Join(base, "other"))
	key, selector := WorkspaceKey(root), projectBindingFixtureSelector(t, root)
	row := WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, Language: "cpp"}
	for _, tc := range []struct {
		name string
		rows []WorkspaceEntry
		want error
	}{
		{"duplicate", []WorkspaceEntry{row, row}, errProjectBindingAmbiguous},
		{"same-key-other-language", []WorkspaceEntry{row, {WorkspaceKey: key, WorkspacePath: other, Language: "go"}}, errProjectBindingWorkspaceKey},
		{"same-key-missing-root", []WorkspaceEntry{row, {WorkspaceKey: key, WorkspacePath: filepath.Join(base, "missing"), Language: "go"}}, errProjectBindingWorkspaceKey},
		{"inconsistent-key", []WorkspaceEntry{{WorkspaceKey: WorkspaceKey(other), WorkspacePath: root, Language: "cpp"}}, errProjectBindingWorkspaceKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := projectBindingFixtureRegistry(t, tc.rows...)
			for _, language := range []string{"cpp", ""} {
				entry, err := ResolveProjectBinding(o, selector, language)
				if entry != nil || !errors.Is(err, tc.want) {
					t.Fatalf("language=%q entry=%+v err=%v, want %v", language, entry, err, tc.want)
				}
			}
		})
	}
}

func TestProjectBindingRejectsInvalidInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"", "relative", path, path + ".missing"} {
		if selector, err := ProjectBindingSelector(root); selector != "" || !errors.Is(err, errProjectBindingRoot) || strings.Contains(err.Error(), path) {
			t.Fatalf("invalid root: selector=%q err=%v", selector, err)
		}
	}
	for _, selector := range []string{"", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if entry, err := ResolveProjectBinding(nil, selector, "cpp"); entry != nil || !errors.Is(err, errProjectBindingSelector) {
			t.Fatalf("invalid selector: entry=%+v err=%v", entry, err)
		}
	}
	if entry, err := ResolveProjectBinding(nil, strings.Repeat("0", 64), "cpp"); entry != nil || !errors.Is(err, errProjectBindingRegistry) {
		t.Fatalf("nil observer accepted: entry=%+v err=%v", entry, err)
	}
}
