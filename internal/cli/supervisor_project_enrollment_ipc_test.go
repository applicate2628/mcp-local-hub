package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
)

func TestProjectEnrollmentRefusesChangedNearestBoundary(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	t.Run("nearer marker", func(t *testing.T) { testChangedEnrollmentBoundary(t, false) })
	t.Run("nearer registry row with unchanged metadata", func(t *testing.T) { testChangedEnrollmentBoundary(t, true) })
}

func testChangedEnrollmentBoundary(t *testing.T, replaceRegistryRow bool) {
	t.Helper()
	parent := t.TempDir()
	const distant, nearer = "first-use-distant", "first-use-nearest"
	nested := filepath.Join(parent, nearer)
	directory := filepath.Join(nested, "src")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMarker := func(root, module string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+module+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeMarker(parent, "fixture.test/outer")
	if err := api.BlessDefaultTrustedRoot(parent); err != nil {
		t.Fatal(err)
	}
	root, err := api.CanonicalWorkspacePath(parent)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(apitest.HardenedDir(t, t.TempDir()), "workspaces.yaml")
	reg := api.NewRegistry(path)
	if replaceRegistryRow {
		other := filepath.Join(parent, distant)
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := reg.PutLSP(api.WorkspaceEntry{
			WorkspaceKey: "boundary-fixture", WorkspacePath: other, Language: "rust", Port: 9001,
		}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	resolver := lsp_routing.NewReadOnlyWorkspaceResolver(reg, path, []config.LanguageSpec{
		{Name: "go", ProjectMarkers: []string{"go.mod"}},
	})
	ctx := t.Context()
	in := api.ProjectDemandEnrollment{Directory: directory, Selector: selector, Language: "go"}
	if got, err := resolver.CheckProjectEnrollmentRoot(ctx, in.Directory, in.Selector, in.Language); err != nil || got != root {
		t.Fatalf("outer project did not qualify in preflight: root=%q err=%v", got, err)
	}
	runtime := &projectEnrollmentRuntime{resolver: resolver, verify: func(context.Context) error { return nil }}
	checked := false
	err = api.WithTrustedProjectLaunch(ctx, root, func() error {
		unlock, acquired, err := reg.TryLock()
		if err != nil || !acquired {
			t.Fatalf("fixture registry lock: acquired=%v err=%v", acquired, err)
		}
		defer func() {
			if err := unlock(); err != nil {
				t.Error(err)
			}
		}()

		return runtime.verifyProject(ctx, in, func(context.Context) error {
			checked = true
			// The outer marker and physical root both remain valid. Only the
			// exact origin's nearest project has changed since preflight.
			if replaceRegistryRow {
				rewriteEnrollmentRegistryPathKeepingMetadata(t, path, distant, nearer)
				if got, _, err := resolver.ResolveProjectDirectory(ctx, directory); err != nil || got != root {
					t.Fatalf("metadata fast path did not retain the old observation: root=%q err=%v", got, err)
				}
			} else {
				writeMarker(nested, "fixture.test/nested")
			}
			return nil
		})
	})
	if !checked || err == nil || errors.Is(err, api.ErrSupervisorControlGenerationChanged) {
		t.Fatalf("changed project boundary was not refused as an ordinary error: %v", err)
	}
	want, err := api.CanonicalWorkspacePath(nested)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolver.ResolveProjectDirectory(ctx, directory); err != nil || got != want {
		t.Fatalf("new nearest boundary was not observed: root=%q err=%v", got, err)
	}
}

func rewriteEnrollmentRegistryPathKeepingMetadata(t *testing.T, path, from, to string) {
	t.Helper()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(from) != len(to) || bytes.Count(raw, []byte(from)) != 1 {
		t.Fatal("fixture must change only the registry path while preserving its size")
	}
	if err := os.WriteFile(path, bytes.ReplaceAll(raw, []byte(from), []byte(to)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() {
		t.Fatal("fixture must preserve registry identity, size and modification time")
	}
}

func TestProjectEnrollmentRevalidatesOwnerPeerAndMarker(t *testing.T) {
	t.Cleanup(api.SetDaemonStateRootForTest(t.TempDir()))
	directory := t.TempDir()
	if err := api.BlessDefaultTrustedRoot(directory); err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(directory)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "workspaces.yaml")
	resolver := lsp_routing.NewReadOnlyWorkspaceResolver(api.NewRegistry(path), path, []config.LanguageSpec{
		{Name: "go", ProjectMarkers: []string{"go.mod"}},
	})
	in := api.ProjectDemandEnrollment{Directory: directory, Selector: selector, Language: "go"}
	proofLost := errors.New("fixture proof lost")
	for _, scenario := range []string{"valid", "owner retired", "route replaced", "caller canceled", "marker removed"} {
		t.Run(scenario, func(t *testing.T) {
			marker := filepath.Join(directory, "go.mod")
			if err := os.WriteFile(marker, []byte("module fixture.test/enrollment\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runtime := &projectEnrollmentRuntime{resolver: resolver, verify: func(context.Context) error {
				if scenario == "owner retired" {
					return proofLost
				}
				return nil
			}}
			err := runtime.verifyProject(ctx, in, func(context.Context) error {
				switch scenario {
				case "route replaced":
					return proofLost
				case "caller canceled":
					cancel()
					return ctx.Err()
				case "marker removed":
					if err := os.Remove(marker); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			})
			switch scenario {
			case "valid":
				if err != nil {
					t.Fatal(err)
				}
			case "owner retired", "route replaced":
				if !errors.Is(err, proofLost) || !errors.Is(err, api.ErrSupervisorControlGenerationChanged) {
					t.Fatalf("lost ownership was not classified: %v", err)
				}
			case "caller canceled":
				if !errors.Is(err, context.Canceled) || errors.Is(err, api.ErrSupervisorControlGenerationChanged) {
					t.Fatalf("caller cancellation was misclassified: %v", err)
				}
			case "marker removed":
				if err == nil || errors.Is(err, api.ErrSupervisorControlGenerationChanged) {
					t.Fatalf("marker loss was misclassified: %v", err)
				}
			}
		})
	}
}
