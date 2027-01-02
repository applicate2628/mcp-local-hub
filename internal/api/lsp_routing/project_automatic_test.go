package lsp_routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

func TestPrepareAutomaticProjectCallNormalizesAndRechecksCurrentBoundaries(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	base := t.TempDir()
	const outsideName, projectName, nestedName = "former-fixture", "active-fixture", "future-child"
	project := filepath.Join(base, projectName)
	locator := filepath.Join(project, "src")
	outside := filepath.Join(base, outsideName, nestedName)
	nested := filepath.Join(project, nestedName)
	for _, path := range []string{
		filepath.Join(project, "go.mod"), filepath.Join(locator, "main.go"),
		filepath.Join(outside, "outside.rs"), filepath.Join(nested, "lib.go"),
	} {
		writeFile(t, path)
	}
	root := mustCanonical(t, project)
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	registryPath := makeRegistryWithLSP(t, apitest.HardenedTempDir(t), []api.WorkspaceEntry{
		{WorkspaceKey: "fixture-sibling", WorkspacePath: mustCanonical(t, outside), Language: "rust", Port: 9243},
	})
	resolver := NewReadOnlyWorkspaceResolver(api.NewRegistry(registryPath), registryPath, testLanguages())
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hover","arguments":{"file":"src/main.go","files":["future-child/lib.go"]}}}`)
	ctx := t.Context()

	gotRoot, payload, err := resolver.PrepareAutomaticProjectCall(ctx, locator, selector, "go", body)
	if err != nil || gotRoot != root {
		t.Fatalf("automatic preparation root=%q err=%v, want %q", gotRoot, err, root)
	}
	var call struct {
		Params struct {
			Arguments struct {
				File  string
				Files []string
			}
		}
	}
	if err := json.Unmarshal(payload, &call); err != nil {
		t.Fatal(err)
	}
	args := call.Params.Arguments
	if args.File != filepath.Join(root, "src", "main.go") ||
		!slices.Equal(args.Files, []string{filepath.Join(root, nestedName, "lib.go")}) {
		t.Fatalf("wrong normalized arguments: %+v", args)
	}

	// Give the child to another registration without changing the registry
	// metadata used by the ordinary cached observer.
	before, err := os.Stat(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte(outsideName)) != 1 || len(outsideName) != len(projectName) {
		t.Fatal("fixture must replace one workspace path without changing size")
	}
	rowPath := bytes.ReplaceAll(raw, []byte(outsideName), []byte(projectName))
	if err := os.WriteFile(registryPath, rowPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(registryPath, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("registry fixture did not preserve identity, size and modification time")
	}
	if cachedRoot, err := resolver.PrepareProjectEnrollment(ctx, locator, selector, "go", body); err != nil || cachedRoot != root {
		t.Fatalf("ordinary observation did not retain the cached root: %q, %v", cachedRoot, err)
	}
	if gotRoot, payload, err := resolver.PrepareAutomaticProjectCall(ctx, locator, selector, "go", body); gotRoot != "" || payload != nil || !errors.Is(err, errProjectEnrollmentPath) {
		t.Fatalf("automatic preparation did not reject the newly registered child: %q, %v, %v", gotRoot, payload, err)
	}
	if err := api.RemoveDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	trustErr := api.CheckProjectDemandTrust(root)
	if gotRoot, payload, err := resolver.PrepareAutomaticProjectCall(ctx, locator, selector, "go", body); gotRoot != "" || payload != nil || trustErr == nil || !errors.Is(err, trustErr) {
		t.Fatalf("automatic preparation did not reject revoked trust: %q, %v, %v", gotRoot, payload, err)
	}
}
