package lsp_routing

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/process"
)

func testLanguages() []config.LanguageSpec {
	return []config.LanguageSpec{
		{Name: "go", Backend: "gopls-mcp", ProjectMarkers: []string{"go.mod"}},
		{Name: "rust", Backend: "mcp-language-server", ProjectMarkers: []string{"Cargo.toml"}},
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustCanonical(t *testing.T, path string) string {
	t.Helper()
	canon, err := api.CanonicalWorkspacePath(path)
	if err != nil {
		t.Fatalf("CanonicalWorkspacePath(%q): %v", path, err)
	}
	return canon
}

func makeRegistryWithLSP(t *testing.T, dir string, entries []api.WorkspaceEntry) string {
	t.Helper()
	regPath := filepath.Join(dir, "workspaces.yaml")
	reg := api.NewRegistry(regPath)
	for _, e := range entries {
		if err := reg.PutLSP(e); err != nil {
			t.Fatalf("PutLSP: %v", err)
		}
	}
	if err := reg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	return regPath
}

func TestPrepareProjectEnrollmentRequiresTrustedRootMarkerAndConfinedCall(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	inner := filepath.Join(outer, "nested")
	dir := filepath.Join(inner, "src")
	writeFile(t, filepath.Join(outer, "go.mod"))
	writeFile(t, filepath.Join(inner, ".git"))
	writeFile(t, filepath.Join(dir, "lib.rs"))
	root := mustCanonical(t, inner)
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	valid := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"src/lib.rs"}}}`)
	assertRefused := func(language string, body []byte, want error) {
		t.Helper()
		got, err := r.PrepareProjectEnrollment(t.Context(), dir, selector, language, body)
		if got != "" || err == nil || (want != nil && !errors.Is(err, want)) || strings.Contains(err.Error(), outer) || strings.Contains(err.Error(), "secret.rs") {
			t.Fatalf("enrollment eligibility = (%q, %v), want path-free refusal %v", got, err, want)
		}
	}
	assertRefused("rust", valid, nil)
	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	assertRefused("go", valid, errProjectEnrollmentMarker)
	assertRefused("rust", valid, errProjectEnrollmentMarker)
	writeFile(t, filepath.Join(inner, "Cargo.toml"))
	if got, err := r.PrepareProjectEnrollment(t.Context(), dir, selector, "rust", valid); err != nil || got != root {
		t.Fatalf("eligible enrollment = (%q, %v), want %q", got, err, root)
	}
	outside := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"../secret.rs"}}}`)
	assertRefused("rust", outside, errProjectEnrollmentPath)
	nested := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"another/lib.rs"}}}`)
	writeFile(t, filepath.Join(inner, "another", "go.mod"))
	assertRefused("rust", nested, errProjectEnrollmentPath)
	if got, err := r.CheckProjectEnrollmentRoot(t.Context(), dir, strings.Repeat("0", 64), "rust"); got != "" || !errors.Is(err, errProjectOriginIdentity) {
		t.Fatalf("stale selector check = (%q, %v)", got, err)
	}
	if err := api.RemoveDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	if got, err := r.CheckProjectEnrollmentRoot(t.Context(), dir, selector, "rust"); got != "" || err == nil {
		t.Fatalf("revoked trust check = (%q, %v)", got, err)
	}
	for _, name := range []string{path, path + ".lock"} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("enrollment preflight created registry state: %v", err)
		}
	}
}

func TestPrepareProjectEnrollmentRefusesOccupiedOrUncertainLanguage(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	project := filepath.Join(outer, "current")
	outside := t.TempDir()
	writeFile(t, filepath.Join(project, "go.mod"))
	root := mustCanonical(t, project)
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(project); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"main.go"}}}`)
	key := api.WorkspaceKey(root)
	for _, tc := range []struct {
		name string
		row  api.WorkspaceEntry
	}{
		{"unbound same root", api.WorkspaceEntry{WorkspaceKey: key, WorkspacePath: root, Language: "go"}},
		{"conflicting key", api.WorkspaceEntry{WorkspaceKey: key, WorkspacePath: outside, Language: "go"}},
		{"conflicting selector", api.WorkspaceEntry{WorkspacePath: outside, ProjectSelector: selector, Language: "go"}},
		{"malformed same language", api.WorkspaceEntry{WorkspaceKey: key, WorkspacePath: "relative", Language: " go "}},
		{"conflicting other language key", api.WorkspaceEntry{WorkspaceKey: key, WorkspacePath: outside, Language: "rust"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{tc.row})
			r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
			if got, err := r.PrepareProjectEnrollment(t.Context(), root, selector, "go", body); got != "" || !errors.Is(err, errProjectEnrollmentOccupied) {
				t.Fatalf("occupied enrollment = (%q, %v)", got, err)
			}
			if got, err := r.CheckProjectEnrollmentRoot(t.Context(), root, selector, "go"); err != nil || got != root {
				t.Fatalf("root recheck depends on row absence: (%q, %v)", got, err)
			}
		})
	}
	path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{
		{WorkspaceKey: api.WorkspaceKey(outside), WorkspacePath: outside, Language: "go"},
		{WorkspaceKey: key, WorkspacePath: root, Language: "rust"},
	})
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	if got, err := r.PrepareProjectEnrollment(t.Context(), root, selector, "go", body); err != nil || got != root {
		t.Fatalf("unrelated registrations blocked enrollment: (%q, %v)", got, err)
	}
	if err := api.WriteStateFileBytesLockHeld(path, []byte("workspaces: [\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := r.PrepareProjectEnrollment(t.Context(), root, selector, "go", body); got != "" || !errors.Is(err, errProjectOriginRegistry) {
		t.Fatalf("enrollment accepted retained registry state: (%q, %v)", got, err)
	}
}

func TestPrepareProjectEnrollmentAllowsSeparateNestedRegistrations(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	project := filepath.Join(outer, "current")
	goChild := filepath.Join(project, "go-child")
	rustChild := filepath.Join(project, "rust-child")
	writeFile(t, filepath.Join(outer, "go.mod"))
	writeFile(t, filepath.Join(project, "go.mod"))
	writeFile(t, filepath.Join(goChild, "main.go"))
	writeFile(t, filepath.Join(rustChild, "lib.rs"))
	root := mustCanonical(t, project)
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	parentRow := mustCanonical(t, outer)
	goRow := mustCanonical(t, goChild)
	rustRow := mustCanonical(t, rustChild)
	path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{
		{WorkspaceKey: api.WorkspaceKey(parentRow), WorkspacePath: parentRow, Language: "go", Port: 9201},
		{WorkspaceKey: api.WorkspaceKey(goRow), WorkspacePath: goRow, Language: "go", Port: 9202},
		{WorkspaceKey: api.WorkspaceKey(rustRow), WorkspacePath: rustRow, Language: "rust", Port: 9203},
		{WorkspacePath: "unrelated-malformed-row", Language: " go "},
	})
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	ctx := t.Context()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"main.go"}}}`)
	if got, err := r.PrepareProjectEnrollment(ctx, root, selector, "go", body); err != nil || got != root {
		t.Fatalf("separate project registrations blocked enrollment: (%q, %v)", got, err)
	}
	for _, body := range [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"go-child/main.go"}}}`),
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"rust-child/lib.rs"}}}`),
	} {
		if got, err := r.PrepareProjectEnrollment(ctx, root, selector, "go", body); got != "" || !errors.Is(err, errProjectEnrollmentPath) {
			t.Fatalf("tool call crossed a registered nested boundary: (%q, %v)", got, err)
		}
	}
}

func TestResolveProjectDirectoryChecksNearestRootAndLiveTrust(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	inner := filepath.Join(outer, "nested")
	dir := filepath.Join(inner, "src")
	writeFile(t, filepath.Join(outer, "go.mod"))
	writeFile(t, filepath.Join(inner, "Cargo.toml"))
	writeFile(t, filepath.Join(dir, "lib.rs"))
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	ctx := t.Context()
	if root, selector, err := r.ResolveProjectDirectory(ctx, dir); err == nil || root != "" || selector != "" || strings.Contains(err.Error(), dir) {
		t.Fatalf("untrusted discovery = (%q, %q, %v)", root, selector, err)
	}
	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	root, selector, err := r.ResolveProjectDirectory(ctx, dir)
	if err != nil || root != mustCanonical(t, inner) || selector == "" {
		t.Fatalf("directory discovery = (%q, %q, %v), want nested Rust project", root, selector, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("discovery created registry state: %v", err)
	}
	row := api.WorkspaceEntry{WorkspacePath: root, WorkspaceKey: api.WorkspaceKey(root), ProjectSelector: selector,
		Language: "rust", Backend: "mcp-language-server", Port: 9201, LSPRegistrationID: "registered-rust"}
	row.TaskName = api.LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
	registry := api.NewRegistry(path)
	registry.Workspaces = []api.WorkspaceEntry{row}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	registered, err := r.ResolveProjectDemand(ctx, selector, "rust")
	if err != nil || registered == nil || registered.LSPRegistrationID != row.LSPRegistrationID {
		t.Fatalf("demand resolution = (%+v, %v)", registered, err)
	}
	if registered, err := r.ResolveProjectDemand(ctx, selector, "go"); err == nil || registered != nil {
		t.Fatalf("borrowed outer language for nested project: (%+v, %v)", registered, err)
	}
	if err := api.RemoveDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	if got, id, err := r.ResolveProjectDirectory(ctx, dir); err == nil || got != "" || id != "" {
		t.Fatalf("discovery after revocation = (%q, %q, %v)", got, id, err)
	}
	if registered, err := r.ResolveProjectDemand(ctx, selector, "rust"); err == nil || registered != nil {
		t.Fatalf("demand resolution after revocation = (%+v, %v)", registered, err)
	}

	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(inner, inner+"-previous"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(inner, "Cargo.toml"))
	writeFile(t, filepath.Join(dir, "lib.rs"))
	root, id, err := r.ResolveProjectDirectory(ctx, dir)
	if err != nil || root != mustCanonical(t, inner) || id == "" || id == selector {
		t.Fatalf("replaced project discovery = (%q, %q, %v)", root, id, err)
	}
	for _, stale := range []string{selector, id} {
		if registered, err := r.ResolveProjectDemand(ctx, stale, "rust"); err == nil || registered != nil {
			t.Fatalf("replacement borrowed a preceding registration: (%+v, %v)", registered, err)
		}
	}
}

func TestResolveProjectDirectoryRefusesRegistryFailuresAndAmbiguity(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	project := t.TempDir()
	writeFile(t, filepath.Join(project, "go.mod"))
	root := mustCanonical(t, project)
	if err := api.BlessDefaultTrustedRoot(project); err != nil {
		t.Fatal(err)
	}
	path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{{WorkspacePath: root,
		WorkspaceKey: api.WorkspaceKey(root), Language: "go", Backend: "gopls-mcp", Port: 9201}})
	registry := api.NewRegistry(path)
	r := NewReadOnlyWorkspaceResolver(registry, path, testLanguages())
	assertRefused := func(r *WorkspaceResolver, dir string, want error) {
		t.Helper()
		got, selector, err := r.ResolveProjectDirectory(t.Context(), dir)
		if got != "" || selector != "" || !errors.Is(err, want) || strings.Contains(err.Error(), project) {
			t.Fatalf("discovery refusal = (%q, %q, %v), want %v", got, selector, err, want)
		}
	}
	assertRefused(NewWorkspaceResolverWithObserver(nil, testLanguages()), project, errProjectOriginRegistry)
	assertRefused(NewReadOnlyWorkspaceResolver(nil, path, testLanguages()), project, errProjectOriginRegistry)
	assertRefused(r, "relative", ErrInvalidPath)
	assertRefused(r, `\\server.invalid\share\project`, ErrInvalidPath)
	assertRefused(r, `\\?\C:\project`, ErrInvalidPath)
	assertRefused(r, filepath.Join(project, "go.mod"), ErrInvalidPath)
	if _, _, err := r.ResolveProjectDirectory(t.Context(), project); err != nil {
		t.Fatalf("prime registry observation: %v", err)
	}
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	registry.Workspaces = append(registry.Workspaces, registry.Workspaces[0])
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	assertRefused(r, project, errProjectOriginAmbiguous)
	if err := api.WriteStateFileBytesLockHeld(path, []byte("workspaces: [\n")); err != nil {
		t.Fatal(err)
	}
	assertRefused(r, project, errProjectOriginRegistry)
}

func TestResolveProjectDirectoryReturnsCanonicalWindowsCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows directory spelling")
	}
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	base := t.TempDir()
	project := filepath.Join(base, "MixedCaseProject")
	writeFile(t, filepath.Join(project, "go.mod"))
	writeFile(t, filepath.Join(project, "SourceFiles", "main.go"))
	if err := api.BlessDefaultTrustedRoot(project); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	want := mustCanonical(t, project)
	callerRoot := filepath.Join(base, "mixedcaseproject")
	if filepath.Base(callerRoot) == filepath.Base(want) {
		t.Fatal("fixture did not vary the project component's case")
	}
	got, selector, err := r.ResolveProjectDirectory(t.Context(), filepath.Join(callerRoot, "sourcefiles"))
	if err != nil || got != want || selector == "" {
		t.Fatalf("discovery = (%q, %q, %v), want exact root %q", got, selector, err, want)
	}
}

func TestResolveProjectDirectoryUsesPOSIXLegacyAliasBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows origin rejects reparse paths")
	}
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	inner := filepath.Join(outer, "nested-without-markers")
	writeFile(t, filepath.Join(outer, "go.mod"))
	writeFile(t, filepath.Join(inner, "src", "lib.rs"))
	alias := filepath.Join(t.TempDir(), "previous-registration-path")
	if err := os.Symlink(inner, alias); err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{{
		WorkspacePath: alias, WorkspaceKey: api.WorkspaceKey(alias), Language: "rust", Backend: "mcp-language-server", Port: 9201,
	}})
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	got, selector, err := r.ResolveProjectDirectory(t.Context(), filepath.Join(inner, "src"))
	want := mustCanonical(t, inner)
	if err != nil || got != want || selector == "" {
		t.Fatalf("discovery = (%q, %q, %v), want markerless registered root %q", got, selector, err, want)
	}
}

func TestResolveProjectDirectoryUsesWindowsLegacyJunctionBoundary(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction coverage")
	}
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	outer := t.TempDir()
	inner := filepath.Join(outer, "nested-without-markers")
	dir := filepath.Join(inner, "src")
	writeFile(t, filepath.Join(outer, "go.mod"))
	writeFile(t, filepath.Join(dir, "lib.rs"))
	alias := filepath.Join(t.TempDir(), "previous-registration-path")
	cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", alias, inner)
	process.NoConsole(cmd)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create private junction: %v: %s", err, strings.TrimSpace(string(output)))
	}
	t.Cleanup(func() {
		if err := os.Remove(alias); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove private junction: %v", err)
		}
	})
	want := mustCanonical(t, inner)
	innerInfo, err := os.Stat(inner)
	if err != nil {
		t.Fatal(err)
	}
	if aliasInfo, err := os.Stat(alias); err != nil || !os.SameFile(aliasInfo, innerInfo) {
		t.Fatalf("junction does not identify the intended physical child: %v", err)
	}
	if err := api.BlessDefaultTrustedRoot(outer); err != nil {
		t.Fatal(err)
	}
	path := makeRegistryWithLSP(t, t.TempDir(), []api.WorkspaceEntry{{
		WorkspacePath: alias, WorkspaceKey: api.WorkspaceKey(alias), Language: "rust", Backend: "mcp-language-server", Port: 9201,
	}})
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, testLanguages())
	got, selector, err := r.ResolveProjectDirectory(t.Context(), dir)
	if err != nil || got != want || selector == "" {
		t.Fatalf("discovery = (%q, %q, %v), want markerless registered root %q", got, selector, err, want)
	}
	if root, id, err := r.ResolveProjectDirectory(t.Context(), filepath.Join(alias, "src")); root != "" || id != "" || !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("discovery from junction = (%q, %q, %v), want invalid path", root, id, err)
	}
}

func TestResolveByPath_SameMtimeRegistryReplacementObservedWithin32Lookups(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "go-project")
	writeFile(t, filepath.Join(project, "go.mod"))
	file := filepath.Join(project, "main.go")
	writeFile(t, file)
	canon := mustCanonical(t, project)
	regPath := makeRegistryWithLSP(t, root, []api.WorkspaceEntry{{
		WorkspaceKey: api.WorkspaceKey(canon), WorkspacePath: canon,
		Language: "go", Backend: "gopls-mcp", Port: 9201,
	}})
	fixedMtime := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(regPath, fixedMtime, fixedMtime); err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(regPath)
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())
	seed, err := resolver.ResolveByPath(file, "go")
	if err != nil || !seed.Registered || seed.Entry.Port != 9201 {
		t.Fatalf("seed = %+v, err %v", seed, err)
	}
	updated := api.NewRegistry(regPath)
	if err := updated.PutLSP(api.WorkspaceEntry{
		WorkspaceKey: api.WorkspaceKey(canon), WorkspacePath: canon,
		Language: "go", Backend: "gopls-mcp", Port: 9202,
	}); err != nil {
		t.Fatal(err)
	}
	if err := updated.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(regPath, fixedMtime, fixedMtime); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 32; i++ {
		got, err := resolver.ResolveByPath(file, "go")
		if err == nil && got.Registered && got.Entry.Port == 9202 {
			return
		}
	}
	t.Fatal("updated LSP registration was not observed within 32 lookups with equal mtime")
}

func TestRegisteredWorkspace_SameIdentitySizeMtimeEditObservedWithin32Lookups(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "go-project")
	writeFile(t, filepath.Join(project, "go.mod"))
	canon := mustCanonical(t, project)
	key := api.WorkspaceKey(canon)
	regPath := makeRegistryWithLSP(t, root, []api.WorkspaceEntry{{
		WorkspaceKey: key, WorkspacePath: canon, Language: "go", Port: 9201,
		ClientEntries: map[string]string{"codex": "original"}, Languages: []string{"go"},
	}})
	fixed := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(regPath, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	resolver := NewReadOnlyWorkspaceResolver(api.NewRegistry(regPath), regPath, testLanguages())
	seed, ok := resolver.RegisteredWorkspace(key, "go")
	if !ok || seed.Port != 9201 {
		t.Fatalf("seed = %+v, present %v", seed, ok)
	}
	seed.ClientEntries["codex"] = "mutated"
	seed.Languages[0] = "rust"
	stable, ok := resolver.RegisteredWorkspace(key, "go")
	if !ok || stable.ClientEntries["codex"] != "original" || stable.Languages[0] != "go" {
		t.Fatalf("returned nested fields mutated the cache: %+v", stable)
	}
	beforeInfo, err := os.Stat(regPath)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatal(err)
	}
	after := strings.Replace(string(before), "port: 9201", "port: 9202", 1)
	if after == string(before) || len(after) != len(before) {
		t.Fatal("test fixture did not produce an equal-sized content change")
	}
	if err := os.WriteFile(regPath, []byte(after), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(regPath, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) || beforeInfo.Size() != afterInfo.Size() || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatal("test fixture metadata changed")
	}
	for i := 0; i < 32; i++ {
		entry, present := resolver.RegisteredWorkspace(key, "go")
		if present && entry.Port == 9202 {
			return
		}
	}
	t.Fatal("same-identity LSP edit was not observed in 32 lookups")
}

func TestRegisteredWorkspace_DoesNotCloneUnrelatedNestedRows(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "go-project")
	writeFile(t, filepath.Join(project, "go.mod"))
	canon := mustCanonical(t, project)
	key := api.WorkspaceKey(canon)
	rows := []api.WorkspaceEntry{{WorkspaceKey: key, WorkspacePath: canon, Language: "go", Port: 9201}}
	for i := 0; i < 256; i++ {
		rows = append(rows, api.WorkspaceEntry{
			WorkspaceKey:  fmt.Sprintf("other-%03d", i),
			WorkspacePath: filepath.Join(root, fmt.Sprintf("other-%03d", i)),
			Language:      "go", Port: 9300 + i,
			ClientEntries: map[string]string{"codex": "unrelated"}, Languages: []string{"go"},
		})
	}
	regPath := makeRegistryWithLSP(t, root, rows)
	r := NewReadOnlyWorkspaceResolver(api.NewRegistry(regPath), regPath, testLanguages())
	if got, ok := r.RegisteredWorkspace(key, "go"); !ok || got.Port != 9201 {
		t.Fatalf("seed = %+v, present %v", got, ok)
	}
	allocs := testing.AllocsPerRun(64, func() {
		got, ok := r.RegisteredWorkspace(key, "go")
		if !ok || got.Port != 9201 {
			panic("selected LSP row changed")
		}
	})
	if allocs >= 100 {
		t.Fatalf("single-row lookup allocated %.0f times with 256 unrelated nested rows", allocs)
	}
}

func TestResolveByPath_GoMarkerReturnsCanonicalRootWithoutRegistration(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "go-project")
	writeFile(t, filepath.Join(project, "go.mod"))
	file := filepath.Join(project, "cmd", "app", "main.go")
	writeFile(t, file)

	regPath := makeRegistryWithLSP(t, root, nil)
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())

	got, err := resolver.ResolveByPath(file, "go")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if got.WorkspaceRoot != mustCanonical(t, project) {
		t.Fatalf("WorkspaceRoot = %q, want %q", got.WorkspaceRoot, mustCanonical(t, project))
	}
	if got.Registered {
		t.Fatalf("Registered = true, want false for registry miss")
	}
	if got.Entry != nil {
		t.Fatalf("Entry = %+v, want nil on registry miss", got.Entry)
	}
}

func TestResolveByPath_NestedLanguageMarkerWins(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "mono")
	child := filepath.Join(parent, "services", "api")
	writeFile(t, filepath.Join(parent, "go.mod"))
	writeFile(t, filepath.Join(child, "go.mod"))
	file := filepath.Join(child, "pkg", "handler.go")
	writeFile(t, file)

	resolver := NewWorkspaceResolver(nil, "", testLanguages())
	got, err := resolver.ResolveByPath(file, "go")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if got.WorkspaceRoot != mustCanonical(t, child) {
		t.Fatalf("WorkspaceRoot = %q, want nearest marker root %q", got.WorkspaceRoot, mustCanonical(t, child))
	}
}

func TestResolveByPath_RustCargoTomlMatchesExistingRegistration(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "rust-project")
	writeFile(t, filepath.Join(project, "Cargo.toml"))
	file := filepath.Join(project, "src", "lib.rs")
	writeFile(t, file)
	canon := mustCanonical(t, project)

	regPath := makeRegistryWithLSP(t, root, []api.WorkspaceEntry{
		{WorkspaceKey: api.WorkspaceKey(canon), WorkspacePath: canon, Language: "rust", Backend: "mcp-language-server", Port: 9207},
	})
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())

	got, err := resolver.ResolveByPath(file, "rust")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if !got.Registered {
		t.Fatalf("Registered = false, want true")
	}
	if got.Entry == nil {
		t.Fatal("Entry = nil, want matching rust row")
	}
	if got.Entry.Language != "rust" || got.Entry.Port != 9207 {
		t.Fatalf("Entry = %+v, want rust port 9207", got.Entry)
	}
}

func TestResolveByPath_MatchesLegacySymlinkWorkspaceKey(t *testing.T) {
	root := t.TempDir()
	realProject := filepath.Join(root, "real-project")
	writeFile(t, filepath.Join(realProject, "go.mod"))
	file := filepath.Join(realProject, "cmd", "app", "main.go")
	writeFile(t, file)
	aliasProject := filepath.Join(root, "alias-project")
	if err := os.Symlink(realProject, aliasProject); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	aliasFile := filepath.Join(aliasProject, "cmd", "app", "main.go")
	legacyPath, err := api.CanonicalWorkspacePathLegacyCompat(aliasProject)
	if err != nil {
		t.Fatalf("CanonicalWorkspacePathLegacyCompat: %v", err)
	}
	legacyKey := api.WorkspaceKey(legacyPath)
	canon := mustCanonical(t, aliasProject)
	if legacyKey == api.WorkspaceKey(canon) {
		t.Skip("legacy and symlink-resolved workspace keys are identical")
	}

	regPath := makeRegistryWithLSP(t, root, []api.WorkspaceEntry{
		{
			WorkspaceKey:  legacyKey,
			WorkspacePath: legacyPath,
			Language:      "go",
			Backend:       "gopls-mcp",
			Port:          9221,
			TaskName:      "mcp-local-hub-lsp-" + legacyKey + "-go",
		},
	})
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())

	got, err := resolver.ResolveByPath(aliasFile, "go")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if !got.Registered {
		t.Fatal("Registered = false, want true via legacy symlink key")
	}
	if got.Entry == nil {
		t.Fatal("Entry = nil, want legacy registry row")
	}
	if got.Entry.WorkspaceKey != legacyKey || got.Entry.Port != 9221 {
		t.Fatalf("Entry = %+v, want legacy key %s port 9221", got.Entry, legacyKey)
	}
	if got.WorkspaceKey != legacyKey {
		t.Fatalf("WorkspaceKey = %q, want matched legacy key %q", got.WorkspaceKey, legacyKey)
	}
}

func TestResolveByPath_RegisteredMatchIsLanguageSpecific(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "mixed-project")
	writeFile(t, filepath.Join(project, "Cargo.toml"))
	file := filepath.Join(project, "src", "lib.rs")
	writeFile(t, file)
	canon := mustCanonical(t, project)

	regPath := makeRegistryWithLSP(t, root, []api.WorkspaceEntry{
		{WorkspaceKey: api.WorkspaceKey(canon), WorkspacePath: canon, Language: "go", Backend: "gopls-mcp", Port: 9201},
	})
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())

	got, err := resolver.ResolveByPath(file, "rust")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if got.Registered {
		t.Fatalf("Registered = true, want false because only go is registered")
	}
	if got.Entry != nil {
		t.Fatalf("Entry = %+v, want nil for language-specific miss", got.Entry)
	}
}

func TestResolveByPath_GitFallbackWhenNoLanguageMarkerExists(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "plain-git")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	file := filepath.Join(project, "src", "main.go")
	writeFile(t, file)

	resolver := NewWorkspaceResolver(nil, "", testLanguages())
	got, err := resolver.ResolveByPath(file, "go")
	if err != nil {
		t.Fatalf("ResolveByPath: %v", err)
	}
	if got.WorkspaceRoot != mustCanonical(t, project) {
		t.Fatalf("WorkspaceRoot = %q, want git fallback root %q", got.WorkspaceRoot, mustCanonical(t, project))
	}
}

func TestResolveByPath_NoMarkerOrGitReturnsWorkspaceNotFound(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "loose", "main.go")
	writeFile(t, file)

	resolver := NewWorkspaceResolver(nil, "", testLanguages())
	got, err := resolver.ResolveByPath(file, "go")
	if !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("err = %v, want ErrWorkspaceNotFound", err)
	}
	if got != nil {
		t.Fatalf("result = %+v, want nil on not found", got)
	}
}

func TestResolveByPath_RefreshesRegistryOnMtimeAdvance(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "reload-project")
	writeFile(t, filepath.Join(project, "go.mod"))
	file := filepath.Join(project, "main.go")
	writeFile(t, file)
	canon := mustCanonical(t, project)

	regPath := makeRegistryWithLSP(t, root, nil)
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())

	first, err := resolver.ResolveByPath(file, "go")
	if err != nil {
		t.Fatalf("first ResolveByPath: %v", err)
	}
	if first.Registered {
		t.Fatal("first Registered = true, want false before registry row")
	}

	if err := reg.PutLSP(api.WorkspaceEntry{
		WorkspaceKey:  api.WorkspaceKey(canon),
		WorkspacePath: canon,
		Language:      "go",
		Backend:       "gopls-mcp",
		Port:          9203,
	}); err != nil {
		t.Fatalf("PutLSP: %v", err)
	}
	if err := reg.Save(); err != nil {
		t.Fatalf("Save updated registry: %v", err)
	}
	nextMtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(regPath, nextMtime, nextMtime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	second, err := resolver.ResolveByPath(file, "go")
	if err != nil {
		t.Fatalf("second ResolveByPath: %v", err)
	}
	if !second.Registered {
		t.Fatal("second Registered = false, want true after registry reload")
	}
	if second.Entry == nil || second.Entry.Port != 9203 {
		t.Fatalf("second Entry = %+v, want port 9203", second.Entry)
	}
}

// TestNewReadOnlyWorkspaceResolver_NeverBlocksOnConcurrentExclusiveLock is the
// LSP twin of serena_routing's identically-named test — the P2-3 falsifying
// test (adversarial cross-family review of Increment 1). See that package's
// doc comment for the full safety argument. This test holds the registry's
// exclusive lock externally (simulating a concurrent GUI mutation) and proves
// a read-only LSP observer lookup completes without taking that lock.
//
// Mutation-proven: constructing via NewWorkspaceResolver (the locked path)
// instead of NewReadOnlyWorkspaceResolver reproduces the pre-fix blocking
// behavior — see TestNewWorkspaceResolver_BlocksOnConcurrentExclusiveLock
// immediately below for the contrasting, intentional production behavior.
func TestNewReadOnlyWorkspaceResolver_NeverBlocksOnConcurrentExclusiveLock(t *testing.T) {
	root := t.TempDir()
	regPath := filepath.Join(root, "workspaces.yaml")
	seedReg := api.NewRegistry(regPath)
	if err := seedReg.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}

	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewReadOnlyWorkspaceResolver(reg, regPath, testLanguages())
	writeFile(t, filepath.Join(root, "anything", "go.mod"))
	loose := filepath.Join(root, "anything", "main.go")
	writeFile(t, loose)
	if _, err := resolver.ResolveByPath(loose, "go"); err != nil && !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("prime resolve: %v", err)
	}

	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(regPath, future, future); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	holderReg := api.NewRegistry(regPath)
	unlock, err := holderReg.Lock()
	if err != nil {
		t.Fatalf("acquire holder lock: %v", err)
	}
	defer unlock()

	done := make(chan struct{})
	go func() {
		_, _ = resolver.ResolveByPath(loose, "go")
		close(done)
	}()
	select {
	case <-done:
		// Correct: the read-only resolver never contended for the lock.
	case <-time.After(3 * time.Second):
		t.Fatal("read-only LSP resolver blocked on a concurrently-held exclusive registry lock — its observer must read without that lock")
	}
}

// TestNewWorkspaceResolver_BlocksOnConcurrentExclusiveLock pins the
// CONTRASTING, intentional production behavior: the ordinary (non-read-only)
// LSP constructor selects the GUI observer mode; its ObserveView takes the
// registry's exclusive lock for a required content read. Mirrors the
// serena_routing package's identically-named lock-mode test.
func TestNewWorkspaceResolver_BlocksOnConcurrentExclusiveLock(t *testing.T) {
	root := t.TempDir()
	regPath := filepath.Join(root, "workspaces.yaml")
	seedReg := api.NewRegistry(regPath)
	if err := seedReg.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}

	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolver := NewWorkspaceResolver(reg, regPath, testLanguages())
	writeFile(t, filepath.Join(root, "anything", "go.mod"))
	loose := filepath.Join(root, "anything", "main.go")
	writeFile(t, loose)
	if _, err := resolver.ResolveByPath(loose, "go"); err != nil && !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("prime resolve: %v", err)
	}

	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(regPath, future, future); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	holderReg := api.NewRegistry(regPath)
	unlock, err := holderReg.Lock()
	if err != nil {
		t.Fatalf("acquire holder lock: %v", err)
	}

	done := make(chan struct{})
	go func() {
		_, _ = resolver.ResolveByPath(loose, "go")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("production LSP resolver did NOT block on a concurrently-held exclusive registry lock — expected it to wait")
	case <-time.After(300 * time.Millisecond):
		// Correct: still blocked after a short wait.
	}
	unlock()
	select {
	case <-done:
		// Correct: unblocks once the holder releases.
	case <-time.After(3 * time.Second):
		t.Fatal("production LSP resolver never unblocked after the holder released the lock")
	}
}
