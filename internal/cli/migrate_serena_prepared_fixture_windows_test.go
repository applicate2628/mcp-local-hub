//go:build windows && serena_qualification && test_state_path_env

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/config"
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
		t.Fatal("SERENA_QUALIFICATION_REQUIRED: the runner must supply an existing private run root and set MCPHUB_STATE_DIR_OVERRIDE to its direct child")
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
	ctx, stateDir = openSerenaPublisherFixture(t)
	requireEmptySerenaQualificationState(t, stateDir)
	manifestDir = migrateSerenaTestEnvWithRoots(t, stateDir, stateDir, false)
	return ctx, stateDir, manifestDir
}

// Both phases retain the original qualification directory and Product
// through cleanup. Only the publisher may initialize an empty state.
func openSerenaPublisherFixture(t *testing.T) (ctx context.Context, stateDir string) {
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
	return ctx, stateDir
}

// Exercise the same register, IPC and repeat assertions using an admitted
// publisher and the separate, held Product of the exact same source epoch.
// The runner separately requires TestWorkspaceRegisterSerena_ProductSelfAdmission.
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

// Keep production environment and launch observation. Refuse and record
// even a discarded attempt to enter the package preparation pipeline.
type coldConsumerAssembly struct {
	serenaPreparationAssembly
	t *testing.T
}

func (a *coldConsumerAssembly) PrepareInputs(context.Context, *config.ServerManifest, string, []string, *api.SerenaPreparationPolicyV2) (api.SerenaPreparationInputs, error) {
	a.t.Error("cold recovery attempted a new installation")
	return api.SerenaPreparationInputs{}, errors.New("cold consumer cannot prepare an installation")
}

// Run in a second qualification process after the original publisher and
// its entire Job have exited. Never seed, prepare, or install in this phase.
func TestSerenaColdWorkspaceConsumer(t *testing.T) {
	ctx, root := openSerenaPublisherFixture(t)
	path := filepath.Join(root, "supervisor-intent.json")
	want := os.Getenv("MCPHUB_SERENA_COLD_INTENT_SHA256")
	if !validLowerHexSHA256(want) {
		t.Fatal("missing settled publisher intent digest")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		t.Fatal("missing original publisher intent")
	}
	raw, reader, err := api.ReadStateFileInodeAnchoredObserved(ctx, path, info.Size())
	if err == nil && reader != nil {
		err = reader.Validate(ctx, path, info.Size(), raw, want)
	}
	if err != nil || reader == nil || preparedQualificationSHA(raw) != want {
		t.Fatalf("publisher intent drift: %v", err)
	}
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("XDG_STATE_HOME", root)
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", "")
	neutralizeClientConfigPathEnv(t, home)
	var before api.SupervisorIntentFile
	if err := json.Unmarshal(raw, &before); err != nil || before.SerenaPreparedConsumers == nil || len(before.Daemons) != 1 {
		t.Fatalf("expected one retained workspace intent: %v", err)
	}
	d := before.Daemons[0]
	canonical, err := api.CanonicalWorkspacePath(d.Workspace)
	parent, parentErr := api.CanonicalWorkspacePath(root)
	if err != nil || parentErr != nil || canonical != d.Workspace || filepath.Dir(canonical) != parent || d.TaskName != api.SerenaTaskNameForWorkspace(canonical) || d.RuntimeSpec == nil || d.RuntimeSpec.PreparedRuntime == nil {
		t.Fatal("workspace is not the original prepared direct child")
	}
	rows := before.SerenaPreparedConsumers.Bindings
	if len(rows) != 1 || rows[0].TaskName != d.TaskName || rows[0].Disposition != "current" || rows[0].StartDisposition != "terminal" || rows[0].NativeBinding == nil || rows[0].ClosureReceiptSHA256 == nil || rows[0].Validate() != nil {
		t.Fatal("original workspace did not settle")
	}
	cold := api.NewAPIWithSerenaPreparation(&coldConsumerAssembly{t: t})
	if owner, err := cold.PreparedSerenaConsumerOwner(); owner != nil || err == nil {
		t.Fatal("expected a fresh process without a prepared owner")
	}
	if err := exerciseObservedSerenaConsumer(ctx, cold, canonical, root, "cold-consumer.log"); err != nil {
		t.Fatalf("cold workspace consumer: %v", err)
	}
	after, err := api.ReadSupervisorIntentIfPresentObserved(ctx, path)
	if err != nil || after == nil || after.SerenaPreparedConsumers == nil {
		t.Fatalf("missing terminal workspace intent: %v", err)
	}
	if !reflect.DeepEqual(after.Daemons, before.Daemons) || after.IntentGeneration <= before.IntentGeneration || len(after.SerenaPreparedConsumers.Bindings) != 2 {
		t.Fatal("cold launch changed the installed descriptor or failed to record its own binding")
	}
	old, next := after.SerenaPreparedConsumers.Bindings[0], after.SerenaPreparedConsumers.Bindings[1]
	if next.OperationID == rows[0].OperationID {
		old, next = next, old
	}
	prior := rows[0]
	prior.Disposition = "rollback"
	if !reflect.DeepEqual(old, prior) || next.OperationID == prior.OperationID || next.StartDisposition != "terminal" || next.Disposition != "current" || next.NativeBinding == nil || next.ClosureReceiptSHA256 == nil || next.Validate() != nil || next.TaskName != d.TaskName || next.GenerationID != prior.GenerationID || next.ReadyRecordSHA256 != prior.ReadyRecordSHA256 || next.DescriptorSHA256 != prior.DescriptorSHA256 || *next.ClosureReceiptSHA256 == *prior.ClosureReceiptSHA256 || (next.NativeBinding.PID == prior.NativeBinding.PID && next.NativeBinding.NativeBirthFILETIME == prior.NativeBinding.NativeBirthFILETIME) {
		t.Fatal("new consumer did not independently settle on the same Ready generation")
	}
}
