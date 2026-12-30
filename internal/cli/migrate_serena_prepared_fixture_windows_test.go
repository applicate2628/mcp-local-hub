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
