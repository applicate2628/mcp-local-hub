//go:build windows && serena_qualification && test_state_path_env

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	// Each preparation adds CleanupLimit to its work deadline. Reserve it
	// once inside the original namespace lifetime, including for later
	// preparations that start after the initial setup allowance was used.
	workEnd := deadline.Add(-policy.CleanupLimit)
	if !time.Now().Before(workEnd) {
		t.Fatal("Serena qualification has no work interval before reserved cleanup")
	}
	scopeCtx, cancelScope := context.WithDeadline(context.Background(), deadline)
	t.Cleanup(cancelScope)
	ctx, cancelWork := context.WithDeadline(scopeCtx, workEnd)
	t.Cleanup(cancelWork)
	scope, err := api.OpenSerenaQualificationNamespace(scopeCtx, stateDir)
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

func TestMigrateSerena_MaintenancePreservesRegistryAndSkipsClientPhases(t *testing.T) {
	ctx, stateDir, manifests := migrateSerenaPreparedTestEnv(t)
	seedPreparedSerenaManifestForTest(t, manifests, alreadyMigratedManifestYAML)
	workspace := migrateSerenaPreparedWorkspace(t, stateDir)
	upstream, err := api.NewListenerWithSOExclusiveContext(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	upstreamPort := upstream.Addr().(*net.TCPAddr).Port
	port := upstreamPort - config.NativeHTTPInternalPortOffset
	if err := verifySerenaMaintenancePort(ctx, port); err != nil {
		t.Fatal(err)
	}
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(regPath)
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey: api.WorkspaceKey(workspace), WorkspacePath: workspace,
		Language: api.SerenaLanguageSentinel, Backend: api.SerenaServerName, Port: port,
		TaskName: api.SerenaTaskNameForWorkspace(workspace), RegisteredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := read(regPath)
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	sibling := api.SupervisorDaemon{TaskName: "mcp-local-hub-sibling-main", Server: "sibling", Port: 9133}
	prior := api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{sibling}}
	writeIntent := func(intent api.SupervisorIntentFile) error {
		raw, err := json.Marshal(intent)
		if err != nil {
			return err
		}
		return os.WriteFile(intentPath, raw, 0o600)
	}
	if err := writeIntent(prior); err != nil {
		t.Fatal(err)
	}
	priorBytes := read(intentPath)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	clientBytes := []byte("maintenance fixture: preserve exact client bytes")
	clientPaths := []string{filepath.Join(home, ".claude.json"), filepath.Join(home, ".codex", "config.toml")}
	for _, path := range clientPaths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, clientBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	defer stubStartSupported(t, func() bool { return true })()
	defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
		t.Fatal("maintenance called client reconcile")
		return nil, nil
	})()
	defer stubRestoreReconcile(t, func(*api.MigrateReport) error {
		t.Fatal("maintenance called client restore")
		return nil
	})()
	defer stubReap(t, func(context.Context, io.Writer) error {
		t.Fatal("maintenance called reap")
		return nil
	})()
	steps := []string{}
	defer stubStart(t, func(context.Context, io.Writer) error {
		t.Fatal("maintenance attempted to start the supervisor")
		return nil
	})()
	knownAppliedFailure := errors.New("synthetic close failure after verified publication")
	var publicationErr error = knownAppliedFailure

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallAPI = func() *api.API { return &api.API{} }
	deps.newInstallOperation = func(*api.API) (migrateSerenaInstallOperation, error) {
		return migrateSerenaInstallOperation{
			prepare: func(_ context.Context, _ *config.ServerManifest, opts api.InstallParsedManifestOpts) error {
				steps = append(steps, "prepare")
				if !opts.SerenaMaintenanceAppend || len(opts.Workspaces) != 1 || opts.Workspaces[0].Port != port {
					t.Fatalf("unexpected preparation options: %+v", opts)
				}
				return nil
			},
			install: func(_ context.Context, _ *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error, error) {
				running, _, err := api.SupervisorRunningUnderStateDir(stateDir)
				if !running || err != nil {
					t.Fatalf("missing supervisor exclusion at publication: running=%v err=%v", running, err)
				}
				current, err := api.ReadSupervisorIntent(intentPath)
				if err != nil {
					return "", err, nil
				}
				if current.HasSerenaDaemonForWorkspaceKey(api.WorkspaceKey(workspace)) {
					steps = append(steps, "verify")
					return "", nil, nil
				}
				steps = append(steps, "publish")
				digest := strings.Repeat("a", 64)
				desired := prior
				desired.Version = 2
				desired.SerenaPreparedConsumers = &api.PreparedSerenaConsumersV1{
					Schema: api.PreparedSerenaConsumersSchema, Bindings: []api.PreparedConsumerBindingV1{},
				}
				desired.Daemons = append(desired.Daemons, api.SupervisorDaemon{
					TaskName: api.SerenaTaskNameForWorkspace(workspace), Server: api.SerenaServerName,
					Workspace: workspace, Port: port, RuntimeSpec: &api.DaemonRuntimeSpec{
						SpecVersion: api.SerenaPreparedRuntimeSpecVersion, ExternalPort: port, UpstreamPort: upstreamPort,
						WorkspacePath: workspace, PreparedRuntime: &api.PreparedSerenaRuntimeBinding{
							Schema: api.PreparedSerenaBindingSchema, GenerationID: "fixture-generation",
							RequestIdentitySHA256: digest, RecordSHA256: digest, SourceSHA256: digest,
							InterpreterSHA256: digest, EntrypointSHA256: digest, ResolutionSHA256: digest,
						},
					},
				})
				if err := writeIntent(desired); err != nil {
					return "", err, nil
				}
				if errors.Is(publicationErr, api.ErrSerenaMaintenancePublicationPending) {
					return "", publicationErr, nil
				}
				return intentPath, nil, publicationErr
			},
		}, nil
	}
	address := upstream.Addr().String()
	command := newMigrateSerenaDynamicPoolCmd(deps)
	command.SetArgs([]string{"--no-client-config"})
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(io.Discard)
	incumbent, err := api.AcquireSupervisorLockQuiet(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(incumbent.Release)
	liveErr := command.ExecuteContext(ctx)
	incumbent.Release()
	if liveErr == nil || !strings.Contains(liveErr.Error(), "requires a stopped supervisor") {
		t.Fatalf("held supervisor exclusion did not refuse maintenance: %v", liveErr)
	}
	if err := command.ExecuteContext(ctx); err == nil || !strings.Contains(err.Error(), "requires released port") {
		t.Fatalf("occupied port %s did not refuse maintenance: %v", address, err)
	}
	if len(steps) != 0 || !bytes.Equal(read(intentPath), priorBytes) || !bytes.Equal(read(regPath), before) {
		t.Fatalf("occupied port reached mutation phases: %v", steps)
	}
	if err := upstream.Close(); err != nil {
		t.Fatal(err)
	}
	if err := command.ExecuteContext(ctx); !errors.Is(err, knownAppliedFailure) || !strings.Contains(err.Error(), "committed while the supervisor was stopped") {
		t.Fatalf("postcommit close failure lost its applied outcome: %v", err)
	}
	after := read(intentPath)
	if bytes.Equal(after, priorBytes) {
		t.Fatal("fixture did not publish the intent before reporting a close error")
	}
	if err := command.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(steps, ","); got != "prepare,publish,prepare,verify" {
		t.Fatalf("maintenance retry phases = %s", got)
	}
	if !bytes.Equal(read(intentPath), after) || !strings.Contains(output.String(), "Activation pending") {
		t.Fatal("exact existing maintenance intent was rewritten or activation status was omitted")
	}
	if err := writeIntent(prior); err != nil {
		t.Fatal(err)
	}
	publicationErr = api.ErrSerenaMaintenancePublicationPending
	if err := command.ExecuteContext(ctx); !errors.Is(err, api.ErrSerenaMaintenancePublicationPending) ||
		!strings.Contains(err.Error(), "verify current intent") || strings.Contains(err.Error(), "committed") {
		t.Fatalf("uncertain publication was reported as a completed or rolled-back result: %v", err)
	}
	publicationErr = nil
	if err := writeIntent(prior); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := command.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "committed while the supervisor was stopped. Activation pending.") {
		t.Fatalf("cold maintenance success reported the wrong outcome: %s", output.String())
	}
	if !bytes.Equal(read(regPath), before) {
		t.Fatal("maintenance changed registry bytes")
	}
	for _, path := range clientPaths {
		if !bytes.Equal(read(path), clientBytes) {
			t.Fatalf("maintenance changed client config bytes at %s", path)
		}
	}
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
	ctx, root, path, before, canonical := openSettledSerenaWorkspace(t)
	d := before.Daemons[0]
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

func openSettledSerenaWorkspace(t *testing.T) (context.Context, string, string, api.SupervisorIntentFile, string) {
	t.Helper()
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
	return ctx, root, path, before, canonical
}

func TestSerenaMaintenanceWithRealPreparation(t *testing.T) {
	ctx, root, manifests := migrateSerenaPreparedTestEnv(t)
	catalog, err := api.NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	manifest := seedSerenaManifest(t, manifests, catalog)
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	seedMaintenanceRegistration(t, root, regPath, catalog)
	home, err := os.UserHomeDir()
	if err != nil || home != filepath.Join(root, "home") {
		t.Fatal("isolated client home required")
	}
	for _, file := range maintenanceClientFiles(home) {
		if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(file, []byte("preserve these exact client bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	verifyStoppedMaintenance(t, ctx, root, manifest, regPath, false, 1)
}

func maintenanceClientFiles(home string) []string {
	return []string{filepath.Join(home, ".claude.json"), filepath.Join(home, ".codex", "config.toml")}
}

func TestSerenaMaintenanceAfterPublisherExit(t *testing.T) {
	ctx, root, path, before, _ := openSettledSerenaWorkspace(t)
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "manifests", "serena", "manifest.yaml")
	verifyStoppedMaintenance(t, ctx, root, manifest, regPath, true, 1)

	// Model a separate registration after publication. The next maintenance
	// call must append only the missing row, without preparing again.
	catalog, err := api.NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	second := seedMaintenanceRegistration(t, root, regPath, catalog)
	verifyStoppedMaintenance(t, ctx, root, manifest, regPath, false, 2)
	after, err := api.ReadSupervisorIntentIfPresentObserved(ctx, path)
	if err != nil || after == nil || len(after.Daemons) != 2 || after.IntentGeneration != before.IntentGeneration+1 {
		t.Fatalf("mixed maintenance publication: %v", err)
	}
	if after.SerenaPreparedConsumers == nil || len(after.SerenaPreparedConsumers.Bindings) != 0 {
		t.Fatal("maintenance activated a consumer")
	}
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	registered, ok := reg.GetSerena(api.WorkspaceKey(second))
	if !ok {
		t.Fatal("missing second registration")
	}
	prior := before.Daemons[0]
	first, ok := reg.GetSerena(api.WorkspaceKey(prior.Workspace))
	if !ok || first.Port != prior.Port {
		t.Fatal("original registered endpoint changed")
	}
	var original, added bool
	for _, row := range after.Daemons {
		switch row.TaskName {
		case prior.TaskName:
			original = reflect.DeepEqual(row, prior)
		case api.SerenaTaskNameForWorkspace(second):
			added = row.Workspace == second && row.Port == registered.Port && row.RuntimeSpec != nil && reflect.DeepEqual(row.RuntimeSpec.PreparedRuntime, prior.RuntimeSpec.PreparedRuntime)
		}
	}
	if !original || !added {
		t.Fatal("mixed publication replaced the original workspace or its Ready generation")
	}
	// Explicit activation is distinct from maintenance. Probe the actual
	// wrapper on the persisted client port, never a newly allocated port.
	if err = prepareHeadlessSerenaProfile(root); err != nil {
		t.Fatal(err)
	}
	activateMaintenanceEndpoint(t, ctx, root, prior)
	terminal, err := api.ReadSupervisorIntentIfPresentObserved(ctx, path)
	if err != nil || terminal == nil || terminal.SerenaPreparedConsumers == nil || len(terminal.SerenaPreparedConsumers.Bindings) != 1 ||
		!reflect.DeepEqual(terminal.Daemons, after.Daemons) {
		t.Fatalf("activation changed the selected descriptors or lost terminal evidence: %v", err)
	}
	row := terminal.SerenaPreparedConsumers.Bindings[0]
	if row.GenerationID != prior.RuntimeSpec.PreparedRuntime.GenerationID || row.ReadyRecordSHA256 != prior.RuntimeSpec.PreparedRuntime.RecordSHA256 || row.TaskName != prior.TaskName || row.StartDisposition != "terminal" || row.NativeBinding == nil || row.ClosureReceiptSHA256 == nil || row.Validate() != nil {
		t.Fatal("missing original workspace consumer settlement")
	}
	if err := verifySerenaMaintenancePort(ctx, prior.Port); err != nil {
		t.Fatal(err)
	}
	if running, err := defaultMigrateSerenaSupervisorRunning(); err != nil || running {
		t.Fatalf("unexpected supervisor after maintenance: %v", err)
	}
}

func verifyStoppedMaintenance(t *testing.T, ctx context.Context, root, manifest, regPath string, repeat bool, expectedRows int) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil || home != filepath.Join(root, "home") {
		t.Fatal("original private client home required")
	}
	intent := filepath.Join(root, "supervisor-intent.json")
	files := append(maintenanceClientFiles(home), regPath, manifest)
	deps := defaultMigrateSerenaRunDeps()
	want := "intent committed"
	if repeat {
		files = append(files, intent)
		want = "intent verified"
	}
	if repeat || expectedRows > 1 {
		deps.newInstallAPI = func() *api.API { return api.NewAPIWithSerenaPreparation(&coldConsumerAssembly{t: t}) }
	}
	for _, file := range files {
		before, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			after, err := os.Stat(file)
			got, readErr := os.ReadFile(file)
			if err != nil || readErr != nil || !os.SameFile(before, after) || !bytes.Equal(original, got) || !before.ModTime().Equal(after.ModTime()) {
				t.Errorf("maintenance replaced or changed %s", filepath.Base(file))
			}
		}()
	}
	defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
		t.Fatal("client migration entered")
		return nil, nil
	})()
	defer stubReap(t, func(context.Context, io.Writer) error { t.Fatal("supervisor stop entered"); return nil })()
	defer stubStart(t, func(context.Context, io.Writer) error { t.Fatal("automatic activation entered"); return nil })()
	cmd := newMigrateSerenaDynamicPoolCmd(deps)
	cmd.SetArgs([]string{"--no-client-config"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	if err = cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("maintenance: %v", err)
	}
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "Activation pending") {
		t.Fatal("missing verified publication outcome")
	}
	result, err := api.ReadSupervisorIntentIfPresentObserved(ctx, intent)
	if err != nil || result == nil || len(result.Daemons) != expectedRows || result.Daemons[0].RuntimeSpec == nil || result.Daemons[0].RuntimeSpec.PreparedRuntime == nil {
		t.Fatalf("real prepared intent missing: %v", err)
	}
}

func seedMaintenanceRegistration(t *testing.T, root, regPath, catalog string) string {
	t.Helper()
	ws, err := api.CanonicalWorkspacePath(migrateSerenaPreparedWorkspace(t, root))
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	source, err := config.ParseManifest(strings.NewReader(catalog))
	if err != nil {
		t.Fatal(err)
	}
	template := api.EffectiveSerenaDaemonTemplate(source)
	port, err := reg.AllocateSerenaPort(*template.PortPool)
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.PutSerena(api.WorkspaceEntry{WorkspaceKey: api.WorkspaceKey(ws), WorkspacePath: ws, Language: api.SerenaLanguageSentinel, Backend: api.SerenaServerName, Port: port, TaskName: api.SerenaTaskNameForWorkspace(ws), RegisteredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err = reg.Save(); err != nil {
		t.Fatal(err)
	}

	return ws
}

func activateMaintenanceEndpoint(t *testing.T, ctx context.Context, root string, d api.SupervisorDaemon) {
	t.Helper()
	a := api.NewAPIWithSerenaPreparation(&coldConsumerAssembly{t: t})
	start, cancelStart, err := api.PreparedSerenaStartContext(ctx, time.Duration(api.EffectiveStartupBindDeadlineSeconds(d))*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelStart()
	launch, err := a.ObservePreparedSerenaLaunch(start, d.TaskName)
	if err != nil {
		t.Fatal(err)
	}
	service, stop := context.WithCancel(ctx)
	listening := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- runPreparedSerenaWrapperObserved(service, start, a, launch, d, filepath.Join(root, "maintenance.log"), func(bound net.Addr) { listening <- bound })
	}()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("workspace wrapper settlement: %v", err)
			}
		case <-ctx.Done():
			t.Errorf("workspace wrapper did not return within the original fixture deadline: %v", ctx.Err())
		}
	}()
	select {
	case err := <-done:
		t.Fatalf("workspace wrapper returned before activation: %v", err)
	case <-start.Done():
		t.Fatal(start.Err())
	case addr := <-listening:
		tcp, ok := addr.(*net.TCPAddr)
		if !ok || tcp.Port != d.Port || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) {
			t.Fatal("wrapper did not acquire the exact original endpoint")
		}
	}
	r := api.ProbeMCPStartupReadinessContext(start, d.Port)
	if r.State != api.MCPReadinessReady || r.ToolCount == 0 {
		t.Fatalf("workspace MCP readiness: %s %s", r.Stage, r.FailureID)
	}
}

// The first real installation establishes runtime-spec support before the
// Supervisor starts. No lock bypass or migration lifecycle stub is used.
func TestSerenaPreparedRemovalThroughSupervisor(t *testing.T) {
	ctx, dir, manifests := migrateSerenaPreparedTestEnv(t)
	catalog, err := api.NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	seedSerenaManifest(t, manifests, catalog)
	source, digest, err := loadSerenaManifestForMigrateFn()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := api.BuildInMemorySerenaDynamicPoolManifest(source)
	if err != nil {
		t.Fatal(err)
	}
	workspace := func() string {
		ws, err := api.CanonicalWorkspacePath(migrateSerenaPreparedWorkspace(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	keep, drop := workspace(), workspace()
	seedSerenaWorkspace(t, keep)
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	row, ok := reg.GetSerena(api.WorkspaceKey(keep))
	if !ok {
		t.Fatal("kept workspace missing")
	}
	installer := defaultMigrateSerenaRunDeps().newInstallAPI()
	var log bytes.Buffer
	opts := api.InstallParsedManifestOpts{ManifestHash: digest, Writer: &log, Workspaces: []api.WorkspaceEntry{row}}
	prepare := func() func(context.Context) {
		p, err := installer.PrepareSerenaParsedInstall(ctx, manifest, opts)
		if err != nil || p == nil {
			t.Fatalf("prepare: %v", err)
		}
		return func(callCtx context.Context) {
			log.Reset()
			path, installErr, cleanupErr := installPreparedMigrateSerena(callCtx, installer, p, manifest, opts)
			if installErr != nil || cleanupErr != nil || path != filepath.Join(dir, "supervisor-intent.json") {
				t.Fatalf("prepared install: %v; cleanup: %v", installErr, cleanupErr)
			}
			if strings.Contains(log.String(), "cleanup incomplete") || strings.Contains(log.String(), "close removed-target captures") {
				t.Fatalf("unconfirmed cleanup: %s", log.String())
			}
		}
	}
	prepare()(ctx)
	read := func() *api.SupervisorIntentFile {
		got, err := api.ReadSupervisorIntentIfPresentObserved(ctx, filepath.Join(dir, "supervisor-intent.json"))
		if err != nil || got == nil || !got.HasRuntimeSpecRow() {
			t.Fatalf("expected only the prepared survivor: %v", err)
		}
		// Reconcile may seed its own built-in Route. Only that validated
		// role may accompany the one prepared workspace.
		route, err := api.UniqueBuiltinRouteDaemon(got)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if route != nil {
			want++
		}
		survivor := got.FindSupervisorDaemonByTaskName(api.SerenaTaskNameForWorkspace(keep))
		if len(got.Daemons) != want || survivor == nil || survivor.RuntimeSpec == nil || got.FindSupervisorDaemonByTaskName(api.SerenaTaskNameForWorkspace(drop)) != nil {
			t.Fatal("expected the prepared survivor and no removed workspace")
		}
		return got
	}
	prior := read()
	snapshot := read()
	runOriginalCompletionPipe(t, "prepared", dir, &preparedRemovalCase{prior: prior, droppedWorkspace: drop, prepare: prepare})
	task := api.SerenaTaskNameForWorkspace(keep)
	if !reflect.DeepEqual(read().FindSupervisorDaemonByTaskName(task), snapshot.FindSupervisorDaemonByTaskName(task)) {
		t.Fatal("prepared survivor descriptor changed during removal")
	}
}
