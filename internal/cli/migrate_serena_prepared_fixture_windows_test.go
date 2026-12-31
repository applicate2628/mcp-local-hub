//go:build windows && serena_qualification && test_state_path_env

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
)

// Capture the runner's state directory before CLI TestMain installs its own
// package-wide default. Each invocation selects one case or timeout subtest.
var serenaQualificationRunnerStateDir = os.Getenv("MCPHUB_STATE_DIR_OVERRIDE")

func requireSerenaQualificationStateDir(t *testing.T) string {
	t.Helper()
	runRoot := os.Getenv("MCPHUB_SERENA_QUALIFICATION_RUN_ROOT")
	stateDir := serenaQualificationRunnerStateDir
	volume := filepath.VolumeName(runRoot)
	if !cleanAbsolutePath(runRoot) || len(volume) != 2 || volume[1] != ':' || runRoot == volume+string(filepath.Separator) ||
		!cleanAbsolutePath(stateDir) || filepath.Dir(stateDir) != runRoot {
		t.Fatal("SERENA_QUALIFICATION_REQUIRED: the runner must supply an existing private run root and set MCPHUB_STATE_DIR_OVERRIDE to its empty direct child")
	}
	return stateDir
}

// Call only with the private namespace open, while its native no-follow
// handles retain the supplied directory. The runner retires the case.
func requireEmptySerenaQualificationState(t *testing.T, stateDir string) {
	t.Helper()
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("inventory retained Serena qualification state: %v", err)
	}
	if len(entries) != 0 {
		t.Fatal("SERENA_QUALIFICATION_REQUIRED: the retained state directory must be empty for this case")
	}
}

// The publisher and the ordinary runtime Product serve distinct roles. The
// existing qualified entry loader retains the admitted Product for the case.
func migrateSerenaPreparedTestEnv(t *testing.T) (ctx context.Context, stateDir, manifestDir string) {
	t.Helper()
	stateDir = requireSerenaQualificationStateDir(t)
	if err := validateSerenaQualificationWorkingDirectoryBudget(stateDir); err != nil {
		t.Fatal(err)
	}
	source, err := buildinfo.CurrentPublisherSource()
	if err != nil {
		t.Fatalf("SERENA_QUALIFICATION_REQUIRED: executing publisher: %v", err)
	}
	// The shared loader permits a missing optional input for its callers. This
	// required case fails explicitly before invoking it with a missing input.
	if !cleanAbsolutePath(os.Getenv(canonicalCommandFixtureEnv)) {
		t.Fatalf("SERENA_QUALIFICATION_REQUIRED: %s must name the qualified current Windows entry fixture", canonicalCommandFixtureEnv)
	}
	product := loadQualifiedCurrentWindowsEntry(t, canonicalCommandFixtureEnv)
	identity, err := binaryadmission.ParseWindowsProductIdentityV2(product.snapshot.IdentityBytes)
	if err != nil {
		t.Fatalf("read admitted Serena runtime Product identity: %v", err)
	}
	if err := source.Validate(identity.SourceEpoch); err != nil {
		t.Fatalf("SERENA_QUALIFICATION_REQUIRED: runtime Product and publisher source epochs differ: %v", err)
	}
	if err := product.owner.VerifyUnchanged(); err != nil {
		t.Fatalf("verify admitted Serena runtime Product: %v", err)
	}
	t.Cleanup(func() {
		if err := product.owner.VerifyUnchanged(); err != nil {
			t.Errorf("verify retained Serena runtime Product at teardown: %v", err)
		}
	})

	bindMigrateSerenaTestState(t, stateDir)
	t.Cleanup(api.SetTestCanonicalMcphubPath(product.targets.ProductPath))
	// The namespace closes before this context is canceled and before the
	// Product and state-directory bindings are restored. testing.T.Context is
	// canceled before Cleanup and cannot serve as the retained scope context.
	policy := api.DefaultSerenaPreparationPolicy()
	deadline := time.Now().Add(policy.WorkLimit + policy.CleanupLimit + time.Minute)
	if testDeadline, ok := t.Deadline(); ok && testDeadline.Before(deadline) {
		deadline = testDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	t.Cleanup(cancel)
	scope, err := api.OpenSerenaQualificationNamespace(ctx, stateDir)
	if err != nil {
		t.Fatalf("open private Serena qualification namespace: %v", err)
	}
	t.Cleanup(func() {
		if err := scope.Close(); err != nil {
			t.Errorf("close private Serena qualification namespace: %v", err)
		}
	})
	requireEmptySerenaQualificationState(t, stateDir)
	manifestDir = migrateSerenaTestEnvWithRoots(t, stateDir, stateDir, false)
	return ctx, stateDir, manifestDir
}

// Exercise the same register, IPC and repeat assertions using an admitted
// publisher and the separate, held Product of the exact same source epoch.
// This does not stand in for native Product self-admission.
func TestWorkspaceRegisterSerena_SourceQualifiedPublisherToTerminalFrame(t *testing.T) {
	_, root, manifests := migrateSerenaPreparedTestEnv(t)
	manifest, err := api.NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	seedSerenaManifest(t, manifests, manifest)
	product, err := api.RuntimeMcphubExecutable()
	if err != nil {
		t.Fatal(err)
	}
	runWorkspaceRegisterSerenaPrepared(t, product, root)
}

func migrateSerenaPreparedWorkspace(t *testing.T, stateDir string) string {
	t.Helper()
	workspace, err := os.MkdirTemp(stateDir, "w-")
	if err != nil {
		t.Fatalf("create workspace in retained Serena qualification state: %v", err)
	}
	return workspace
}

// Include the longest Hub-selected child CWD, the trailing separator Windows
// may append, and its terminating NUL in the CreateProcessW MAX_PATH budget.
func validateSerenaQualificationWorkingDirectoryBudget(stateDir string) error {
	packageSHA := strings.Repeat("0", 64)
	qualificationID := "qualification-" + strings.Repeat("0", 64)
	qualificationDir := filepath.Join(stateDir, packageSHA, "qualifications", qualificationID)
	units := len(utf16.Encode([]rune(qualificationDir))) + 2
	if units > 260 {
		return fmt.Errorf("SERENA_QUALIFICATION_CWD_TOO_LONG: longest child working directory needs %d UTF-16 code units including trailing separator and NUL; use a shorter qualification run root (limit 260)", units)
	}
	return nil
}
