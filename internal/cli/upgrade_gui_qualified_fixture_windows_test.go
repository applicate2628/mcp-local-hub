//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

type windowsCanonicalEntryFixtureInput struct {
	ProductRoot          string `json:"product_root"`
	SourceEpoch          string `json:"source_epoch"`
	ProductVersion       string `json:"product_version"`
	BuildID              string `json:"build_id"`
	ReverseProjection    string `json:"reverse_projection"`
	CanonicalEntrySHA256 string `json:"canonical_entry_sha256"`
	ProductSHA256        string `json:"product_sha256"`
	IdentitySHA256       string `json:"identity_sha256"`
}

type windowsCanonicalEntryFixture struct {
	Input       windowsCanonicalEntryFixtureInput
	Binding     binaryadmission.WindowsCanonicalEntryBuildBindingV1
	Targets     binaryadmission.WindowsCanonicalEntrySetTargetsV1
	Observation binaryadmission.WindowsCanonicalEntryBuildObservationV1
	Original    *binaryadmission.WindowsCanonicalEntrySetV1
}

const (
	canonicalEntryFixtureEnv           = "MCPHUB_CANONICAL_ENTRY_FIXTURE"
	canonicalCommandFixtureEnv         = "MCPHUB_CANONICAL_COMMAND_FIXTURE"
	canonicalPriorCommandFixtureEnv    = "MCPHUB_CANONICAL_PRIOR_COMMAND_FIXTURE"
	canonicalCommandFixtureRequiredEnv = "MCPHUB_CANONICAL_COMMAND_FIXTURE_REQUIRED"
)

func requireQualifiedWindowsEntryFixture(t *testing.T, inputEnv string) {
	t.Helper()
	if !filepath.IsAbs(os.Getenv(inputEnv)) {
		t.Fatalf("upgrade command regression requires the qualified CLI test Product and an absolute %s", inputEnv)
	}
}

func readQualifiedWindowsEntryFixture(t *testing.T, requiredEnv, inputEnv string) []byte {
	t.Helper()
	required, requireSet := os.LookupEnv(requiredEnv)
	if requireSet && required != "1" {
		t.Fatalf("%s must be 1 when supplied", requiredEnv)
	}
	inputPath, inputSet := os.LookupEnv(inputEnv)
	if !inputSet && !requireSet {
		t.Skip("requires an explicitly supplied qualified Windows canonical entry fixture")
	}
	if !filepath.IsAbs(inputPath) {
		t.Fatalf("%s requires an absolute fixture input file", inputEnv)
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func qualifiedWindowsEntryBinding(t *testing.T, input windowsCanonicalEntryFixtureInput) binaryadmission.WindowsCanonicalEntryBuildBindingV1 {
	t.Helper()
	testProduct, testProductSet := os.LookupEnv("MCPHUB_CANONICAL_FIXTURE_TEST_PRODUCT")
	if testProductSet && testProduct != "1" {
		t.Fatal("MCPHUB_CANONICAL_FIXTURE_TEST_PRODUCT must be 1 when supplied")
	}
	if !cleanAbsolutePath(input.ProductRoot) || input.ProductVersion == "" ||
		(input.SourceEpoch == "" && !testProductSet) || (input.SourceEpoch != "" && !validLowerHexSHA256(input.SourceEpoch)) ||
		!validLowerHexSHA256(input.ProductSHA256) || !validLowerHexSHA256(input.IdentitySHA256) {
		t.Fatal("fixture requires an absolute package root, version, file hashes, and source epoch or explicit test-Product mode")
	}
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(input.BuildID, input.CanonicalEntrySHA256, input.ReverseProjection)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

// The flat document remains the V1 fixture contract used by legacy callers.
func loadWindowsCanonicalEntryFixture(t *testing.T, requiredEnv string) *windowsCanonicalEntryFixture {
	t.Helper()
	raw := readQualifiedWindowsEntryFixture(t, requiredEnv, canonicalEntryFixtureEnv)
	f := &windowsCanonicalEntryFixture{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&f.Input); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatalf("fixture input must be one JSON object: %v", err)
	}
	input := f.Input
	f.Binding = qualifiedWindowsEntryBinding(t, input)
	var err error
	f.Targets, err = binaryadmission.CanonicalEntryTargetsV1(filepath.Join(input.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1))
	if err != nil {
		t.Fatal(err)
	}
	f.Observation, err = binaryadmission.CheckWindowsCanonicalEntryBuildV1(t.Context(), f.Targets.CanonicalEntryPath, f.Binding)
	if err != nil {
		t.Fatal(err)
	}
	expected := f.Observation.EntrySet
	if f.Observation.SourceEpoch != input.SourceEpoch || expected.ProductArtifact.Version != input.ProductVersion ||
		expected.CanonicalEntry.SHA256 != input.CanonicalEntrySHA256 || expected.Product.SHA256 != input.ProductSHA256 || expected.Identity.SHA256 != input.IdentitySHA256 {
		t.Fatal("qualified build differs from supplied epoch, version, or artifact hashes")
	}
	f.Original, err = binaryadmission.AcquireWindowsCanonicalEntrySetV1(t.Context(), f.Targets, expected)
	if f.Original != nil {
		t.Cleanup(func() {
			if err := f.Original.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil || f.Original == nil {
		t.Fatalf("acquire qualified original canonical entry set: %v", err)
	}
	return f
}

type qualifiedUpgradeGUICommandFixture struct {
	*upgradeGUICommandC3Fixture
	input                           windowsCanonicalEntryCommandInput
	candidateDigest                 string
	successorStarts, successorReady int
}

func newQualifiedUpgradeGUICommandFixture(t *testing.T) *qualifiedUpgradeGUICommandFixture {
	t.Helper()
	built := loadWindowsCanonicalEntryFixture(t, canonicalCommandFixtureRequiredEnv)
	f := newQualifiedUpgradeCommandTestEnvironment(t, built.Targets.ProductPath, built.Binding)
	executable := f.candidate
	var err error
	// A historical root Product must be executable: native held-process checks
	// cannot be exercised by the old synthetic parser-only PE fixture.
	f.priorBytes, err = os.ReadFile(executable)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(f.priorBytes)) != built.Input.ProductSHA256 {
		t.Fatalf("read original test Product bytes: %v", err)
	}
	if err := os.WriteFile(f.target, f.priorBytes, 0o700); err != nil {
		t.Fatal(err)
	}
	targets, err := binaryadmission.CanonicalEntryTargetsV1(f.target)
	if err != nil {
		t.Fatal(err)
	}
	f.candidateDigest = built.Input.ProductSHA256
	useQualifiedUpgradeCommandTransaction(t, f, targets.ProductPath, targets.IdentityPath, false)
	return f
}

func useQualifiedUpgradeCommandTransaction(t *testing.T, f *qualifiedUpgradeGUICommandFixture, productPath, identityPath string, current bool) {
	t.Helper()
	writeStateSidecarBytes(t, filepath.Join(f.stateDir, "supervisor-intent.json"), []byte(`{"version":1,"updated_at":"2026-09-28T00:00:00Z","daemons":[],"strict_mode":false}`))
	priorFactory := newWindowsProductTxnFn
	t.Cleanup(func() { newWindowsProductTxnFn = priorFactory })
	newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
		f.factoryCalls++
		if req.Context == nil || req.StateDir != f.stateDir || req.Mode != WindowsProductPairModeUpgrade ||
			req.CanonicalEntryPath != f.target || req.ProductPath != productPath || req.IdentityPath != identityPath {
			t.Fatal("command did not pass its explicit transaction targets")
		}
		if current {
			if req.EntrySet != nil || req.EntryBundle == nil || req.EntryBundle.original == nil || req.EntryBundle.prior == nil {
				t.Fatal("command did not pass its original and prior V2 bundle owners")
			}
		} else if req.EntryBundle != nil || req.EntrySet == nil || req.EntrySet.original == nil || req.EntrySet.prior == nil {
			t.Fatal("command did not pass its original and prior V1 entry-set owners")
		}
		f.tasks = &productPairTaskFake{order: f.order}
		deps := WindowsProductTxnDeps{
			StartSupervisor: req.StartSupervisor, WaitSupervisorReady: req.WaitSupervisorReady,
			RestartPrior: req.RestartPrior, SettleSuccessor: req.SettleSuccessor,
			PublishCommitted: windowsProductEventPublisher(req.StateDir),
		}
		if f.fault != nil {
			deps.Fault = func(stage WindowsProductStage) error {
				if stage == WindowsProductStageProductPromoted {
					return f.fault
				}
				return nil
			}
		}
		f.txn = &WindowsProductTxn{Opts: WindowsProductTxnOpts{JournalAllowance: productJournalFixtureAllowance(),
			Context: req.Context, StateDir: req.StateDir, ProductPath: req.ProductPath,
			CanonicalEntryPath: req.CanonicalEntryPath, IdentityPath: req.IdentityPath, EntrySet: req.EntrySet, EntryBundle: req.EntryBundle,
			LegacyWindowlessPath: req.LegacyWindowlessPath, StagedProduct: req.StagedProduct,
			Mode: req.Mode, ReplacementAuthority: req.ReplacementAuthority, Tasks: f.tasks, Deps: deps,
		}}
		return f.txn, nil
	}
}

func requireExecutingCommandProduct(t *testing.T, productPath string) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil || !samePath(executable, productPath) {
		t.Fatalf("command fixture must execute its qualified Product: executable=%q Product=%q error=%v", executable, productPath, err)
	}
	executingInfo, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	productInfo, err := os.Stat(productPath)
	if err != nil || !os.SameFile(executingInfo, productInfo) {
		t.Fatalf("command fixture executable is not the supplied Product object: %v", err)
	}

	return executable
}

func newQualifiedUpgradeCommandTestEnvironment(t *testing.T, productPath string, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) *qualifiedUpgradeGUICommandFixture {
	t.Helper()
	executable := requireExecutingCommandProduct(t, productPath)
	withNoopSchedulerEnv(t)
	t.Setenv("LOCALAPPDATA", apitest.HardenedTempDir(t))
	t.Setenv("MCPHUB_GUI_TEST_PIDPORT_DIR", "")
	return &qualifiedUpgradeGUICommandFixture{
		upgradeGUICommandC3Fixture: &upgradeGUICommandC3Fixture{
			stateDir: withTempStateDir(t), candidate: executable,
			target: filepath.Join(apitest.HardenedTempDir(t), "mcphub.exe"), order: new([]string),
		},
		input: windowsCanonicalEntryCommandInput{binding: binding},
	}
}

type qualifiedCurrentWindowsEntry struct {
	binding  binaryadmission.WindowsCanonicalEntryBuildBindingV1
	targets  binaryadmission.WindowsCanonicalEntrySetTargetsV2
	owner    *binaryadmission.WindowsCanonicalEntrySetV2
	snapshot binaryadmission.WindowsCanonicalEntrySetSnapshotV2
}

func parseCurrentWindowsEntryFixture(raw []byte) (windowsCanonicalEntryFixtureInput, string, error) {
	var input windowsCanonicalEntryFixtureInput
	fields, err := canonicalCurrentObject(raw, "entry_set", "runtime_payload_sha256")
	if err != nil {
		return input, "", err
	}
	entry := fields["entry_set"]
	if _, err := canonicalCurrentObject(entry, "product_root", "source_epoch", "product_version", "build_id", "reverse_projection", "canonical_entry_sha256", "product_sha256", "identity_sha256"); err != nil {
		return input, "", err
	}
	if err := json.Unmarshal(entry, &input); err != nil {
		return input, "", err
	}
	var runtimeSHA string
	if err := json.Unmarshal(fields["runtime_payload_sha256"], &runtimeSHA); err != nil {
		return input, "", err
	}
	if !validLowerHexSHA256(runtimeSHA) {
		return input, "", errors.New("invalid current fixture runtime payload digest")
	}
	return input, runtimeSHA, nil
}

func TestCurrentWindowsEntryFixtureRequiresExactEnvelope(t *testing.T) {
	digest := strings.Repeat("a", 64)
	entry := "{\"product_root\":\"package\",\"source_epoch\":\"epoch\",\"product_version\":\"1.0.0\"," +
		"\"build_id\":\"build\",\"reverse_projection\":\"reverse\",\"canonical_entry_sha256\":\"launcher\"," +
		"\"product_sha256\":\"product\",\"identity_sha256\":\"identity\"}"
	wrap := func(body, hash string) string {
		return fmt.Sprintf("{\"entry_set\":%s,\"runtime_payload_sha256\":%q}", body, hash)
	}
	valid := wrap(entry, digest)
	input, got, err := parseCurrentWindowsEntryFixture([]byte(valid))
	if err != nil || got != digest || input.ProductSHA256 != "product" {
		t.Fatalf("exact envelope lost input: %+v, %q, %v", input, got, err)
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"flat legacy", entry},
		{"unknown outer field", "{\"unknown\":true," + valid[1:]},
		{"duplicate outer field", "{\"entry_set\":" + entry + "," + valid[1:]},
		{"null entry", wrap("null", digest)},
		{"unknown entry field", wrap("{\"unknown\":true,"+entry[1:], digest)},
		{"duplicate entry field", wrap("{\"build_id\":\"other\","+entry[1:], digest)},
		{"missing entry field", wrap(strings.Replace(entry, "\"source_epoch\":\"epoch\",", "", 1), digest)},
		{"noncanonical runtime hash", wrap(entry, strings.ToUpper(digest))},
		{"trailing object", valid + "{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseCurrentWindowsEntryFixture([]byte(tc.raw)); err == nil {
				t.Fatal("invalid current fixture document accepted")
			}
		})
	}
}

func qualifiedCurrentWindowsEntryContext(t *testing.T) context.Context {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		t.Fatal("qualified current Windows entry fixture requires a runner deadline")
	}
	// The retained owner verifies in Cleanup, after testing cancels t.Context().
	// Register cancellation before admission so owner cleanup runs first.
	ctx, cancel := context.WithDeadline(context.WithoutCancel(t.Context()), deadline)
	t.Cleanup(cancel)
	return ctx
}

func TestQualifiedCurrentWindowsEntryContextSurvivesCleanup(t *testing.T) {
	var fixtureCtx context.Context
	if !t.Run("owner cleanup", func(t *testing.T) {
		testCtx := t.Context()
		fixtureCtx = qualifiedCurrentWindowsEntryContext(t)
		t.Cleanup(func() {
			if err := testCtx.Err(); !errors.Is(err, context.Canceled) {
				t.Errorf("test context should already be canceled during cleanup: %v", err)
			}
			if err := fixtureCtx.Err(); err != nil {
				t.Errorf("fixture context ended before owner cleanup: %v", err)
			}
			want, testBounded := t.Deadline()
			got, fixtureBounded := fixtureCtx.Deadline()
			if !testBounded || !fixtureBounded || !got.Equal(want) {
				t.Errorf("fixture deadline = %v (bounded=%v), want runner deadline %v (bounded=%v)", got, fixtureBounded, want, testBounded)
			}
		})
	}) {
		return
	}
	if err := fixtureCtx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("fixture context was not canceled after owner cleanup: %v", err)
	}
}

func loadQualifiedCurrentWindowsEntry(t *testing.T, inputEnv string) qualifiedCurrentWindowsEntry {
	t.Helper()
	raw := readQualifiedWindowsEntryFixture(t, canonicalCommandFixtureRequiredEnv, inputEnv)
	input, runtimeSHA, err := parseCurrentWindowsEntryFixture(raw)
	if err != nil {
		t.Fatalf("%s: %v", inputEnv, err)
	}
	binding := qualifiedWindowsEntryBinding(t, input)
	targets, err := binaryadmission.CanonicalEntryTargetsV2(filepath.Join(input.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := binaryadmission.AdmitWindowsCanonicalEntrySetV2(qualifiedCurrentWindowsEntryContext(t), targets.CanonicalEntryPath, binding)
	if owner != nil {
		t.Cleanup(func() {
			if err := owner.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil || owner == nil {
		t.Fatalf("%s: acquire qualified current bundle: %v", inputEnv, err)
	}
	actual, err := owner.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := binaryadmission.ParseWindowsProductIdentityV2(actual.IdentityBytes)
	if err != nil {
		t.Fatal(err)
	}
	if identity.SourceEpoch != input.SourceEpoch || actual.ProductArtifact.Version != input.ProductVersion ||
		actual.BuildID != input.BuildID || actual.ReverseProjection != input.ReverseProjection ||
		actual.CanonicalEntry.SHA256 != input.CanonicalEntrySHA256 || actual.Product.SHA256 != input.ProductSHA256 ||
		actual.Identity.SHA256 != input.IdentitySHA256 || actual.RuntimePayload.SHA256 != runtimeSHA {
		t.Fatalf("%s: qualified current bundle differs from supplied epoch, version, binding, or artifact hashes", inputEnv)
	}
	return qualifiedCurrentWindowsEntry{binding: binding, targets: targets, owner: owner, snapshot: actual}
}

// The focused command can receive V4 in its dedicated fixture variables.
// Existing V1 readers and the flat ENTRY fixture retain their own contract.
func newQualifiedUnreadableIntentFixture(t *testing.T) (*qualifiedUpgradeGUICommandFixture, func()) {
	t.Helper()
	if _, currentSet := os.LookupEnv(canonicalCommandFixtureEnv); !currentSet {
		if _, priorSet := os.LookupEnv(canonicalPriorCommandFixtureEnv); priorSet {
			t.Fatalf("%s requires %s", canonicalPriorCommandFixtureEnv, canonicalCommandFixtureEnv)
		}
		requireQualifiedWindowsEntryFixture(t, canonicalEntryFixtureEnv)
		f := newQualifiedUpgradeGUICommandFixture(t)
		return f, func() {
			t.Helper()
			assertWindowsProductBackendHoldBytes(t, f.target, f.priorBytes)
		}
	}

	return newQualifiedCurrentUpgradeCommandFixture(t)
}

func newQualifiedCurrentUpgradeCommandFixture(t *testing.T) (*qualifiedUpgradeGUICommandFixture, func()) {
	t.Helper()
	_, currentSet := os.LookupEnv(canonicalCommandFixtureEnv)
	_, priorSet := os.LookupEnv(canonicalPriorCommandFixtureEnv)
	if currentSet || priorSet {
		requireQualifiedWindowsEntryFixture(t, canonicalCommandFixtureEnv)
		requireQualifiedWindowsEntryFixture(t, canonicalPriorCommandFixtureEnv)
	}
	current := loadQualifiedCurrentWindowsEntry(t, canonicalCommandFixtureEnv)
	prior := loadQualifiedCurrentWindowsEntry(t, canonicalPriorCommandFixtureEnv)
	if prior.snapshot.Product.SHA256 == current.snapshot.Product.SHA256 {
		t.Fatal("current upgrade requires a distinct prior command-test Product bundle")
	}
	f := newQualifiedUpgradeCommandTestEnvironment(t, current.targets.ProductPath, current.binding)
	f.candidateDigest = current.snapshot.Product.SHA256
	currentRegistry, err := windowsProductUsesCurrentRegistry()
	if err != nil || !currentRegistry {
		t.Fatalf("current command fixture lacks its compiled Product registry: %v", err)
	}
	selfInfo, err := buildinfo.ReadFile(f.candidate)
	if err != nil || !strings.HasSuffix(selfInfo.Path, "/internal/cli.test") {
		t.Fatalf("current command fixture requires the executing CLI test image: %v", err)
	}
	priorInfo, err := buildinfo.ReadFile(prior.targets.ProductPath)
	if err != nil || priorInfo.Path != selfInfo.Path {
		t.Fatalf("prior must be the admitted CLI test image: %v", err)
	}

	targets, err := binaryadmission.CanonicalEntryTargetsV2(f.target)
	if err != nil {
		t.Fatal(err)
	}
	identities := v2TxnSeedPrior(t, prior.targets, targets, prior.snapshot)
	stagedPrior, err := binaryadmission.AdmitWindowsCanonicalEntrySetV2(t.Context(), targets.CanonicalEntryPath, prior.binding)
	if err != nil || stagedPrior == nil {
		if stagedPrior != nil {
			err = errors.Join(err, stagedPrior.Close())
		}
		t.Fatalf("admit private prior command-test bundle: %v", err)
	}
	expected, snapshotErr := stagedPrior.Snapshot()
	if err := errors.Join(snapshotErr, stagedPrior.Close()); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := errors.Join(current.owner.VerifyUnchanged(), prior.owner.VerifyUnchanged()); err != nil {
			t.Errorf("qualified command fixture changed: %v", err)
		}
	})
	return f, func() {
		t.Helper()
		for path, identity := range identities {
			if v2TxnFixtureIdentity(t, path) != identity {
				t.Fatalf("prior bundle member identity changed: %s", path)
			}
		}
		after, err := binaryadmission.AcquireWindowsCanonicalEntrySetV2(t.Context(), targets, expected)
		if after != nil {
			err = errors.Join(err, after.Close())
		}
		if err != nil || after == nil {
			t.Fatalf("private prior bundle changed: %v", err)
		}
		v2TxnAssertFixtureRoot(t, filepath.Dir(f.target), targets)
	}
}

// These command tests exercise native file/previous-process admission and the
// caller's ordering. Successor creation/control is an explicit test backend;
// its native implementation has separate process-owner integration tests.
func useQualifiedUpgradeCommandSuccessorBackend(t *testing.T, f *qualifiedUpgradeGUICommandFixture) {
	t.Helper()
	priorRunner := runInstallUpgradeWindowsFn
	t.Cleanup(func() { runInstallUpgradeWindowsFn = priorRunner })
	runInstallUpgradeWindowsFn = func(ctx context.Context, opts UpgradeOpts) error {
		if opts.WindowsProduct == nil || opts.WindowsProduct != f.txn || opts.priorRuntime == nil {
			t.Fatal("command runner lost the native transaction or prior runtime")
		}
		start := func(path string) (SupervisorLaunch, error) {
			if path != f.txn.Opts.ProductPath {
				t.Fatal("successor backend received a path other than the canonical Product")
			}
			f.successorStarts++
			return &fixtureSupervisorLaunch{order: f.order, verifyIndependent: func(context.Context) error { return nil }}, nil
		}
		ready := func(_ context.Context, path string, product binaryadmission.WindowsArtifact) error {
			if path != f.txn.Opts.ProductPath || product.SHA256 != f.candidateDigest {
				t.Fatal("successor readiness backend received a different Product")
			}
			f.successorReady++
			return nil
		}
		opts.WindowsProduct.Opts.Deps.StartSupervisor = start
		opts.WindowsProduct.Opts.Deps.WaitSupervisorReady = ready
		if prepared := opts.WindowsProduct.prepared; prepared != nil {
			prepared.deps.StartSupervisor = start
			prepared.deps.WaitSupervisorReady = ready
		}
		return RunInstallUpgrade(ctx, opts)
	}
}

const qualifiedUpgradeGUIActorEnv = "MCPHUB_CANONICAL_COMMAND_ACTOR"

type qualifiedUpgradeGUIActorInput struct {
	Image    string    `json:"image"`
	Deadline time.Time `json:"deadline"`
}

type qualifiedUpgradeGUIActorPIDs struct {
	GUI, Tray, Supervisor int
}

// A Go test executable has no Cobra main. This test-only dispatch gives the
// controlled actors their actual gui/tray/supervise argv, before TestMain can
// interpret them as a test-suite invocation. It is absent from production.
func init() {
	if input, present := os.LookupEnv(qualifiedUpgradeGUIActorEnv); present {
		if err := runQualifiedUpgradeGUIActor(input); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "qualified command actor:", err)
			os.Exit(3)
		}
		os.Exit(0)
	}
}

func runQualifiedUpgradeGUIActor(inputPath string) error {
	if !cleanAbsolutePath(inputPath) || len(os.Args) != 2 || (os.Args[1] != "gui" && os.Args[1] != "tray" && os.Args[1] != "supervise") {
		return errors.New("invalid explicit test actor input or argv")
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		return err
	}
	var input qualifiedUpgradeGUIActorInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil || !cleanAbsolutePath(input.Image) || !samePath(executable, input.Image) || time.Until(input.Deadline) <= 0 || time.Until(input.Deadline) > 2*time.Minute {
		return errors.New("test actor image or bounded lifetime differs")
	}
	ctx, cancel := context.WithDeadline(context.Background(), input.Deadline)
	defer cancel()
	if os.Args[1] != "gui" {
		<-ctx.Done()
		return nil
	}
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		return err
	}
	var children []*exec.Cmd
	defer func() {
		_ = job.Close()
		for _, child := range children {
			_, _ = child.Process.Wait()
		}
	}()
	pids := qualifiedUpgradeGUIActorPIDs{GUI: os.Getpid()}
	for _, role := range []string{"tray", "supervise"} {
		child := exec.Command(executable, role)
		child.Env, child.Dir = os.Environ(), filepath.Dir(inputPath)
		pid, err := process.StartWithJob(job, child)
		if err != nil {
			return err
		}
		children = append(children, child)
		if role == "tray" {
			pids.Tray = pid
		} else {
			pids.Supervisor = pid
		}
	}
	ready, err := json.Marshal(pids)
	if err != nil {
		return err
	}
	readyPath := filepath.Join(filepath.Dir(inputPath), "ready.json")
	if err := os.WriteFile(readyPath+".tmp", ready, 0o600); err != nil {
		return err
	}
	if err := os.Rename(readyPath+".tmp", readyPath); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

type qualifiedUpgradeGUIActors struct {
	held       *upgradeGUIHeldTopology
	supervisor process.HeldPIDObservation
}

func startQualifiedUpgradeGUIActors(t *testing.T, f *qualifiedUpgradeGUICommandFixture, productPath string) *qualifiedUpgradeGUIActors {
	t.Helper()
	root := t.TempDir()
	inputPath := filepath.Join(root, "actor.json")
	raw, err := json.Marshal(qualifiedUpgradeGUIActorInput{Image: productPath, Deadline: time.Now().Add(90 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(productPath, "gui")
	child.Env = append(os.Environ(), qualifiedUpgradeGUIActorEnv+"="+inputPath)
	child.Dir = root
	if _, err := process.StartWithJob(job, child); err != nil {
		_ = job.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	var state *os.ProcessState
	var waitErr error
	go func() {
		state, waitErr = child.Process.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		if err := job.Close(); err != nil {
			t.Error(err)
		}
		select {
		case <-done:
			if waitErr != nil {
				t.Error(waitErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("contained GUI actor did not exit after its owned Job closed")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var pids qualifiedUpgradeGUIActorPIDs
	for {
		raw, err := os.ReadFile(filepath.Join(root, "ready.json"))
		if err == nil {
			if err := json.Unmarshal(raw, &pids); err != nil {
				t.Fatal(err)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-done:
			t.Fatalf("GUI actor exited before admission: state=%v error=%v", state, waitErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	if pids.GUI != child.Process.Pid || pids.Tray <= 0 || pids.Supervisor <= 0 {
		t.Fatal("actor ready record differs from its creator-owned GUI process")
	}
	a := &qualifiedUpgradeGUIActors{held: &upgradeGUIHeldTopology{StateDir: f.stateDir}}
	t.Cleanup(func() {
		if err := a.held.Close(); err != nil {
			t.Error(err)
		}
	})
	a.held.GUI, err = process.HoldPIDForTermination(pids.GUI)
	if err != nil {
		t.Fatal(err)
	}
	a.held.Tray, err = process.HoldPIDForTermination(pids.Tray)
	if err != nil {
		t.Fatal(err)
	}
	a.supervisor, err = process.HoldPIDForObservation(pids.Supervisor)
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	a.held.Supervisor, ok = a.supervisor.(process.HeldPIDJobObservation)
	if !ok {
		_ = a.supervisor.Close()
		t.Fatal("native supervisor observation lacks Job membership evidence")
	}
	a.held.Identity = upgradeGUIIdentitySnapshot{
		Target:     productPath,
		GUI:        qualifiedUpgradeGUIActorIdentity(t, ctx, a.held.GUI, pids.GUI, productPath, "gui"),
		Tray:       qualifiedUpgradeGUIActorIdentity(t, ctx, a.held.Tray, pids.Tray, productPath, "tray"),
		Supervisor: qualifiedUpgradeGUIActorIdentity(t, ctx, a.held.Supervisor, pids.Supervisor, productPath, "supervise"),
	}
	a.held.Identity.SupervisorInAnyJob, err = a.held.Supervisor.InAnyJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := validateUpgradeGUIOwnedPairIdentitySnapshot(a.held.Identity); err != nil {
		t.Fatal(err)
	}
	a.held.SupervisorOwner = api.SupervisorLockOwner{PID: pids.Supervisor, StartedAt: a.held.Identity.Supervisor.StartedAt.Format(time.RFC3339Nano)}
	return a
}

func qualifiedUpgradeGUIActorIdentity(t *testing.T, ctx context.Context, held interface {
	VerifyIdentity(process.PIDIdentityProof) error
}, pid int, target, role string) upgradeGUIProcessIdentity {
	t.Helper()
	id, err := heldUpgradeGUIIdentity(held, pid, target, time.Time{}, process.LookupPIDHandleIdentity)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := process.LookupProcessIdentityContext(ctx, pid)
	if err != nil || !samePath(detail.ExecutablePath, target) || detail.CreationDateUnix != id.StartedAt.Unix() || supervisorCommandLineSubcommand(detail.CommandLine) != role {
		t.Fatalf("native %s command generation differs: %v", role, err)
	}
	sameUser, err := process.ProcessOwnerSIDMatchesCurrent(pid)
	if err != nil || !sameUser {
		t.Fatalf("native %s user differs: %v", role, err)
	}
	parent, err := retainedGenerationParentPID(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := held.VerifyIdentity(process.PIDIdentityProof{PID: pid, ExecutablePath: id.ExecutablePath, CommandLine: detail.CommandLine, StartedAt: id.StartedAt.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	return upgradeGUIProcessIdentity{PID: pid, Role: supervisorCommandLineSubcommand(detail.CommandLine), Image: id.ExecutablePath, StartedAt: id.StartedAt, ParentPID: parent, SameUser: sameUser}
}

func (a *qualifiedUpgradeGUIActors) stop(t *testing.T) {
	t.Helper()
	committed, err := a.held.GUI.Terminate()
	if err != nil || !committed {
		t.Fatalf("terminate exact owned GUI generation: committed=%v error=%v", committed, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tray, ok := a.held.Tray.(process.HeldPIDExitWaiter)
	if !ok {
		t.Fatal("native tray hold lacks original exit observation")
	}
	if result, err := tray.WaitExit(ctx); err != nil || !result.Exited {
		t.Fatalf("GUI Job did not settle its original tray: %+v %v", result, err)
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		result, err := a.supervisor.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if result.Result == windows.WAIT_OBJECT_0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("GUI Job did not settle its original supervisor", ctx.Err())
		case <-tick.C:
		}
	}
	if err := a.held.Close(); err != nil {
		t.Fatal(err)
	}
}
