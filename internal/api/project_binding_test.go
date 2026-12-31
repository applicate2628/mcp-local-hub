package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
		WorkspaceEntry{WorkspaceKey: aKey, WorkspacePath: a, ProjectSelector: aSelector, Language: "cpp", Port: 9311},
		WorkspaceEntry{WorkspaceKey: bKey, WorkspacePath: b, ProjectSelector: bSelector, Language: "cpp", Port: 9312},
		WorkspaceEntry{WorkspaceKey: aKey, WorkspacePath: a, ProjectSelector: aSelector, Language: "go", Port: 9313},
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
	o := projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, ProjectSelector: selector, Language: "go"})
	entry, err := ResolveProjectBinding(o, selector, "go")
	if err != nil || entry.WorkspacePath != root || entry.WorkspaceKey != key {
		t.Fatalf("canonical row with aliased selector: entry=%+v err=%v", entry, err)
	}

	o = projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: WorkspaceKey(legacyRoot), WorkspacePath: legacyRoot, ProjectSelector: selector, Language: "go"})
	if entry, err := ResolveProjectBinding(o, selector, "go"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("unresolved legacy row was treated as a canonical registration: entry=%+v err=%v", entry, err)
	}
}

func TestProjectBindingRejectsReplacedRootAndStaleRegistry(t *testing.T) {
	base := t.TempDir()
	root := projectBindingFixtureDir(t, filepath.Join(base, "project"))
	selector := projectBindingFixtureSelector(t, root)
	row := WorkspaceEntry{WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, ProjectSelector: selector, Language: "cpp"}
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
	if entry, err := ResolveProjectBinding(o, replacement, "cpp"); entry != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("replacement inherited the old registration: entry=%+v err=%v", entry, err)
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
	o := projectBindingFixtureRegistry(t, WorkspaceEntry{WorkspaceKey: WorkspaceKey(before), WorkspacePath: before, ProjectSelector: original, Language: "go"})
	if entry, err := ResolveProjectBinding(o, original, "go"); entry == nil || err != nil {
		t.Fatalf("prime registry snapshot: entry=%+v err=%v", entry, err)
	}
	o.registry.Workspaces = []WorkspaceEntry{{WorkspaceKey: WorkspaceKey(after), WorkspacePath: after, ProjectSelector: replacement, Language: "go"}}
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
	row := WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, ProjectSelector: selector, Language: "cpp"}
	for _, tc := range []struct {
		name string
		rows []WorkspaceEntry
		want error
	}{
		{"duplicate", []WorkspaceEntry{row, row}, errProjectBindingAmbiguous},
		{"same-key-other-language", []WorkspaceEntry{row, {WorkspaceKey: key, WorkspacePath: other, Language: "go"}}, errProjectBindingWorkspaceKey},
		{"same-key-missing-root", []WorkspaceEntry{row, {WorkspaceKey: key, WorkspacePath: filepath.Join(base, "missing"), Language: "go"}}, errProjectBindingWorkspaceKey},
		{"inconsistent-key", []WorkspaceEntry{{WorkspaceKey: WorkspaceKey(other), WorkspacePath: root, ProjectSelector: selector, Language: "cpp"}}, errProjectBindingWorkspaceKey},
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

func TestWorkspaceProjectSelectorLeavesExistingJSONUnchanged(t *testing.T) {
	root := projectBindingFixtureDir(t, t.TempDir())
	row := WorkspaceEntry{WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, Language: "go"}
	before, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	row.ProjectSelector = projectBindingFixtureSelector(t, root)
	after, err := json.Marshal(row)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("stored project proof changed the existing JSON shape: err=%v", err)
	}
}

func TestProjectBindingsRequireProofPerLanguageInOneGeneration(t *testing.T) {
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	key := WorkspaceKey(root)
	goRow := WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, Language: "go", ProjectSelector: selector, Port: 9314}
	cppRow := WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, Language: "cpp", Port: 9315}
	o := projectBindingFixtureRegistry(t, goRow, cppRow)
	old, state, err := o.ObserveView()
	if state != "" || err != nil {
		t.Fatalf("observe original registry: state=%q err=%v", state, err)
	}
	if rows, err := ResolveProjectBindingsInView(old, selector, nil); err != nil || len(rows) != 1 || rows["go"].Port != 9314 {
		t.Fatalf("language-independent selection includes an unproved row: rows=%+v err=%v", rows, err)
	}
	if rows, err := ResolveProjectBindingsInView(old, selector, []string{"go", "cpp"}); rows != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("unbound language granted authority: rows=%+v err=%v", rows, err)
	}
	cppRow.ProjectSelector = selector
	o.registry.Workspaces = []WorkspaceEntry{goRow, cppRow}
	if err := o.registry.Save(); err != nil {
		t.Fatal(err)
	}
	if rows, err := ResolveProjectBindings(o, selector, []string{"go", "cpp"}); err != nil || len(rows) != 2 || rows["cpp"].Port != 9315 {
		t.Fatalf("new generation: rows=%+v err=%v", rows, err)
	}
	if rows, err := ResolveProjectBindingsInView(old, selector, []string{"go", "cpp"}); rows != nil || !errors.Is(err, errProjectBindingNotFound) {
		t.Fatalf("retained view mixed registry generations: rows=%+v err=%v", rows, err)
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

func TestExplicitProjectRegistrationRejectsUnprovedProxyState(t *testing.T) {
	for _, mode := range []string{"gui", "legacy-cli", "supervised-cli"} {
		for _, prior := range []string{"unbound-row", "orphan-descriptor", "orphan-scheduler-task"} {
			t.Run(mode+"/"+prior, func(t *testing.T) {
				h := newRegisterHarness(t)
				defer h.restore()
				base := t.TempDir()
				root := projectBindingFixtureDir(t, filepath.Join(base, "project"))
				oldReceiverSelector := projectBindingFixtureSelector(t, root)
				key := WorkspaceKey(root)
				row := WorkspaceEntry{
					WorkspaceKey: key, WorkspacePath: root, Language: "python",
					Backend: "mcp-language-server", Port: 9231,
					TaskName:  LSPTaskNameForWorkspaceLanguage(key, "python"),
					Lifecycle: LifecycleActive,
				}
				reg := NewRegistry(h.regPath)
				if prior == "unbound-row" {
					if err := reg.PutLSP(row); err != nil {
						t.Fatal(err)
					}
					if err := reg.Save(); err != nil {
						t.Fatal(err)
					}
				}
				intentPath, err := DefaultSupervisorIntentPath()
				if err != nil {
					t.Fatal(err)
				}
				if prior == "orphan-scheduler-task" {
					h.fakeSch.tasks[row.TaskName] = true
					h.fakeSch.xml[row.TaskName] = []byte("<Task/>")
				} else {
					writeSupervisorIntentForRegisterTest(t, intentPath, &SupervisorIntentFile{
						Version: 1,
						Daemons: []SupervisorDaemon{BuildSupervisorDaemonForLSP(row, testCanonicalMcphubPathOverride)},
					})
				}
				intentBefore, _ := os.ReadFile(intentPath)
				if err := os.Rename(root, filepath.Join(base, "original-object")); err != nil {
					t.Fatal(err)
				}
				projectBindingFixtureDir(t, root)
				newSelector := projectBindingFixtureSelector(t, root)
				if newSelector == oldReceiverSelector {
					t.Fatal("fixture did not replace the directory object")
				}
				readinessCalls := 0
				proxyReadinessFn = func(port int, _ time.Duration) error {
					if port != row.Port {
						return errors.New("no synthetic receiver on the new port")
					}
					readinessCalls++
					return nil
				}
				origReconcile, origProbe := registerSupervisorReconcileFn, stopPortPIDProbe
				t.Cleanup(func() { registerSupervisorReconcileFn, stopPortPIDProbe = origReconcile, origProbe })
				reconciles := 0
				registerSupervisorReconcileFn = func(_ context.Context, _ bool) (ReconcileResponse, error) {
					// The unchanged running descriptor is a legitimate no-op.
					reconciles++
					return ReconcileResponse{}, nil
				}
				stopPortPIDProbe = func(port int) (int, bool, error) {
					return 123456, port == row.Port, nil
				}
				a := NewAPI()
				var callErr error
				if mode == "gui" {
					_, callErr = a.RegisterLSPProject(context.Background(), key, root, "python")
				} else {
					_, callErr = a.Register(root, []string{"python"}, RegisterOpts{Writer: io.Discard, SupervisedProxy: mode == "supervised-cli"})
				}
				if err := reg.Load(); err != nil {
					t.Fatal(err)
				}
				current, present := reg.Get(key, "python")
				wantError := errOrphanProjectRegistration
				if prior == "unbound-row" {
					wantError = errUnverifiedProjectRegistration
				}
				if !errors.Is(callErr, wantError) || (present != (prior == "unbound-row")) || (present && current.ProjectSelector != "") {
					t.Fatalf("unproved state changed or was accepted: present=%v bound=%v err=%v", present, current.ProjectSelector != "", callErr)
				}
				intentAfter, _ := os.ReadFile(intentPath)
				if !bytes.Equal(intentBefore, intentAfter) || readinessCalls != 0 || reconciles != 0 ||
					h.fakeSch.createCount != 0 || len(h.fakeSch.deleteNames) != 0 || h.fakeSch.runCount != 0 || countEntries(h.fakeClients) != 0 {
					t.Fatal("registration refusal touched a proxy, task, intent or client")
				}
			})
		}
	}
}
