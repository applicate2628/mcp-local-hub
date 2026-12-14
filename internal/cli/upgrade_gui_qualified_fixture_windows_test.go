//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	gobuildinfo "debug/buildinfo"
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
	Input           windowsCanonicalEntryFixtureInput
	Binding         binaryadmission.WindowsCanonicalEntryBuildBindingV1
	Targets         binaryadmission.WindowsCanonicalEntrySetTargetsV1
	Observation     binaryadmission.WindowsCanonicalEntryBuildObservationV1
	Original        *binaryadmission.WindowsCanonicalEntrySetV1
	current         *binaryadmission.WindowsCanonicalEntrySetV2
	currentTargets  binaryadmission.WindowsCanonicalEntrySetTargetsV2
	currentSnapshot binaryadmission.WindowsCanonicalEntrySetSnapshotV2
}

const canonicalCommandFixtureEnv = "MCPHUB_CANONICAL_COMMAND_FIXTURE"

// Full runs reserve ENTRY for the V1 transaction. Older focused runs
// supply the command fixture in ENTRY only.
func canonicalCommandFixtureInputEnv() string {
	if _, present := os.LookupEnv(canonicalCommandFixtureEnv); present {
		return canonicalCommandFixtureEnv
	}
	return "MCPHUB_CANONICAL_ENTRY_FIXTURE"
}

// The supplied build data must independently agree with the public build
// observer and a native acquisition. The explicit test-Product mode permits
// absent publisher-source metadata; it never relaxes file or binding admission.
func loadWindowsCanonicalEntryFixture(t *testing.T, requiredEnv string) *windowsCanonicalEntryFixture {
	t.Helper()
	return loadQualifiedWindowsEntry(t, requiredEnv, canonicalCommandFixtureInputEnv(), true)
}

// Native replay receives the separately qualified state-isolated Product.
func loadWindowsCanonicalNativeEntryFixture(t *testing.T, ctx context.Context, requiredEnv string) *windowsCanonicalEntryFixture {
	t.Helper()
	fixture := loadQualifiedWindowsEntryWithContext(t, ctx, requiredEnv, "MCPHUB_CANONICAL_NATIVE_ENTRY_FIXTURE", true)
	requireCanonicalGUIReplayStateIsolation(t, ctx, fixture.productPath())
	return fixture
}

// The historical integration publisher consumes an explicitly V1 command
// owner via NewAPIWithIntegrationSerenaPreparation. Its result schema is V1.
func loadWindowsCanonicalEntryFixtureFromEnv(t *testing.T, requiredEnv, inputEnv string) *windowsCanonicalEntryFixture {
	t.Helper()
	return loadQualifiedWindowsEntry(t, requiredEnv, inputEnv, false)
}

// Current native actors are delivered as the stock build's entry_set and
// runtime_payload_sha256 pair. The flat document remains the legacy contract.
func loadQualifiedWindowsEntry(t *testing.T, requiredEnv, inputEnv string, acceptCurrent bool) *windowsCanonicalEntryFixture {
	t.Helper()
	return loadQualifiedWindowsEntryWithContext(t, t.Context(), requiredEnv, inputEnv, acceptCurrent)
}

func loadQualifiedWindowsEntryWithContext(t *testing.T, ctx context.Context, requiredEnv, inputEnv string, acceptCurrent bool) *windowsCanonicalEntryFixture {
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
	if err := ctx.Err(); err != nil {
		t.Fatalf("canonical fixture work admission: %v", err)
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	f := &windowsCanonicalEntryFixture{}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	var runtimeSHA string
	_, wrapped := envelope["entry_set"]
	if inputEnv == canonicalCommandFixtureEnv && !wrapped {
		t.Fatalf("%s requires a current command Product fixture", inputEnv)
	}
	if wrapped && acceptCurrent {
		fields, err := canonicalCurrentObject(raw, "entry_set", "runtime_payload_sha256")
		if err != nil {
			t.Fatal(err)
		}
		raw = fields["entry_set"]
		if _, err := canonicalCurrentObject(raw, "product_root", "source_epoch", "product_version", "build_id", "reverse_projection", "canonical_entry_sha256", "product_sha256", "identity_sha256"); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(fields["runtime_payload_sha256"], &runtimeSHA); err != nil || !validLowerHexSHA256(runtimeSHA) {
			t.Fatalf("invalid current fixture runtime payload digest: %v", err)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&f.Input); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatalf("fixture input must be one JSON object: %v", err)
	}
	input := f.Input
	testProduct, testProductSet := os.LookupEnv("MCPHUB_CANONICAL_FIXTURE_TEST_PRODUCT")
	if testProductSet && testProduct != "1" {
		t.Fatal("MCPHUB_CANONICAL_FIXTURE_TEST_PRODUCT must be 1 when supplied")
	}
	if !cleanAbsolutePath(input.ProductRoot) || input.ProductVersion == "" ||
		(input.SourceEpoch == "" && !testProductSet) || (input.SourceEpoch != "" && !validLowerHexSHA256(input.SourceEpoch)) ||
		!validLowerHexSHA256(input.ProductSHA256) || !validLowerHexSHA256(input.IdentitySHA256) {
		t.Fatal("fixture requires an absolute package root, version, file hashes, and source epoch or explicit test-Product mode")
	}
	f.Binding, err = binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(input.BuildID, input.CanonicalEntrySHA256, input.ReverseProjection)
	if err != nil {
		t.Fatal(err)
	}
	if runtimeSHA != "" {
		f.currentTargets, err = binaryadmission.CanonicalEntryTargetsV2(filepath.Join(input.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1))
		if err != nil {
			t.Fatal(err)
		}
		f.current, err = binaryadmission.AdmitWindowsCanonicalEntrySetV2(ctx, f.currentTargets.CanonicalEntryPath, f.Binding)
		if f.current != nil {
			t.Cleanup(func() {
				if err := f.current.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		if err != nil || f.current == nil {
			t.Fatalf("acquire qualified current original bundle: %v", err)
		}
		f.currentSnapshot, err = f.current.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyCurrentQualifiedEntry(input, runtimeSHA, f.currentSnapshot); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f.Targets, err = binaryadmission.CanonicalEntryTargetsV1(filepath.Join(input.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1))
	if err != nil {
		t.Fatal(err)
	}
	f.Observation, err = binaryadmission.CheckWindowsCanonicalEntryBuildV1(ctx, f.Targets.CanonicalEntryPath, f.Binding)
	if err != nil {
		t.Fatal(err)
	}
	expected := f.Observation.EntrySet
	if f.Observation.SourceEpoch != input.SourceEpoch || expected.ProductArtifact.Version != input.ProductVersion ||
		expected.CanonicalEntry.SHA256 != input.CanonicalEntrySHA256 || expected.Product.SHA256 != input.ProductSHA256 || expected.Identity.SHA256 != input.IdentitySHA256 {
		t.Fatal("qualified build differs from supplied epoch, version, or artifact hashes")
	}
	f.Original, err = binaryadmission.AcquireWindowsCanonicalEntrySetV1(ctx, f.Targets, expected)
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

func verifyCurrentQualifiedEntry(input windowsCanonicalEntryFixtureInput, runtimeSHA string, actual binaryadmission.WindowsCanonicalEntrySetSnapshotV2) error {
	identity, err := binaryadmission.ParseWindowsProductIdentityV2(actual.IdentityBytes)
	if err != nil {
		return err
	}
	if identity.SourceEpoch != input.SourceEpoch || actual.ProductArtifact.Version != input.ProductVersion ||
		actual.BuildID != input.BuildID || actual.ReverseProjection != input.ReverseProjection ||
		actual.CanonicalEntry.SHA256 != input.CanonicalEntrySHA256 || actual.Product.SHA256 != input.ProductSHA256 ||
		actual.Identity.SHA256 != input.IdentitySHA256 || actual.RuntimePayload.SHA256 != runtimeSHA {
		return errors.New("qualified current original differs from supplied epoch, version, binding, or artifact hashes")
	}
	return nil
}

func (f *windowsCanonicalEntryFixture) productPath() string {
	if f.current != nil {
		return f.currentTargets.ProductPath
	}
	return f.Targets.ProductPath
}

type qualifiedUpgradeGUICommandFixture struct {
	*upgradeGUICommandC3Fixture
	priorProductPath, candidateDigest string
	current                           bool
	input                             windowsCanonicalEntryCommandInput
	successorStarts, successorReady   int
}

func newQualifiedUpgradeGUICommandFixture(t *testing.T) *qualifiedUpgradeGUICommandFixture {
	t.Helper()
	return newQualifiedUpgradeGUICommandWithPrior(t, false)
}

func newQualifiedUpgradeGUICommandWithPrior(t *testing.T, identical bool) *qualifiedUpgradeGUICommandFixture {
	t.Helper()
	built := loadWindowsCanonicalEntryFixture(t, "MCPHUB_CANONICAL_COMMAND_FIXTURE_REQUIRED")
	executable, err := os.Executable()
	if err != nil || !samePath(executable, built.productPath()) {
		t.Fatalf("command fixture must execute its qualified Product: executable=%q Product=%q error=%v", executable, built.productPath(), err)
	}
	executingInfo, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	productInfo, err := os.Stat(built.productPath())
	if err != nil || !os.SameFile(executingInfo, productInfo) {
		t.Fatalf("command fixture executable is not the supplied Product object: %v", err)
	}
	withNoopSchedulerEnv(t)
	t.Setenv("LOCALAPPDATA", apitest.HardenedTempDir(t))
	t.Setenv("MCPHUB_GUI_TEST_PIDPORT_DIR", "")
	f := &qualifiedUpgradeGUICommandFixture{
		upgradeGUICommandC3Fixture: &upgradeGUICommandC3Fixture{
			stateDir: withTempStateDir(t), candidate: executable,
			target: filepath.Join(apitest.HardenedTempDir(t), "mcphub.exe"), order: new([]string),
		},
		input: windowsCanonicalEntryCommandInput{binding: built.Binding},
	}
	f.current, f.candidateDigest, f.priorProductPath = built.current != nil, built.Input.ProductSHA256, f.target
	prior := built
	if f.current {
		if !identical {
			if os.Getenv("MCPHUB_CANONICAL_PRIOR_COMMAND_FIXTURE") == "" {
				t.Fatal("current upgrade requires a separate qualified prior command-test Product")
			}
			prior = loadQualifiedWindowsEntry(t, "MCPHUB_CANONICAL_COMMAND_FIXTURE_REQUIRED", "MCPHUB_CANONICAL_PRIOR_COMMAND_FIXTURE", true)
			if prior.current == nil || prior.Input.ProductSHA256 == built.Input.ProductSHA256 {
				t.Fatal("current upgrade requires a distinct original command-test Product bundle")
			}
		}
		// Only the Go test image implements the explicitly bounded actor dispatch.
		selfInfo, err := gobuildinfo.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		priorInfo, err := gobuildinfo.ReadFile(prior.productPath())
		if err != nil || !strings.HasSuffix(selfInfo.Path, "/internal/cli.test") || priorInfo.Path != selfInfo.Path {
			t.Fatalf("prior must be the admitted CLI test image for the controlled actors: %v", err)
		}
		targets, err := binaryadmission.CanonicalEntryTargetsV2(f.target)
		if err != nil {
			t.Fatal(err)
		}
		v2TxnSeedPrior(t, t.Context(), prior.currentTargets, targets, prior.currentSnapshot)
		f.priorProductPath = targets.ProductPath
	} else {
		// The historical domain accepts an executable manifestless root Product.
		body := mustReadFile(t, executable)
		if err := os.WriteFile(f.target, body, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.priorBytes, err = os.ReadFile(f.priorProductPath)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(f.priorBytes)) != prior.Input.ProductSHA256 {
		t.Fatalf("private prior differs from the admitted Product: %v", err)
	}
	writeStateSidecarBytes(t, filepath.Join(f.stateDir, "supervisor-intent.json"), []byte(`{"version":1,"updated_at":"2026-09-28T00:00:00Z","daemons":[],"strict_mode":false}`))
	priorFactory := newWindowsProductTxnFn
	t.Cleanup(func() { newWindowsProductTxnFn = priorFactory })
	newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
		f.factoryCalls++
		if req.Context == nil || req.StateDir != f.stateDir || req.Mode != WindowsProductPairModeUpgrade {
			t.Fatal("command transaction lost its context, state, or upgrade mode")
		}
		if built.current != nil {
			targets, err := binaryadmission.CanonicalEntryTargetsV2(f.target)
			if err != nil || req.CanonicalEntryPath != targets.CanonicalEntryPath || req.ProductPath != targets.ProductPath || req.IdentityPath != targets.IdentityPath ||
				req.EntrySet != nil || req.EntryBundle == nil || req.EntryBundle.original == nil || req.EntryBundle.prior == nil {
				t.Fatal("command did not pass its original complete-bundle owners and explicit target paths", err)
			}
		} else {
			targets, err := binaryadmission.CanonicalEntryTargetsV1(f.target)
			if err != nil || req.CanonicalEntryPath != targets.CanonicalEntryPath || req.ProductPath != targets.ProductPath || req.IdentityPath != targets.IdentityPath ||
				req.EntryBundle != nil || req.EntrySet == nil || req.EntrySet.original == nil || req.EntrySet.prior == nil {
				t.Fatal("command did not pass its original complete-set owners and explicit target paths", err)
			}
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
	return f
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
			return &fixtureSupervisorLaunch{order: f.order}, nil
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
	Image    string                    `json:"image"`
	Deadline time.Time                 `json:"deadline"`
	Owner    process.PIDHandleIdentity `json:"owner"`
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
	dir, err := os.Getwd()
	if err != nil || !cleanAbsolutePath(inputPath) || !samePath(filepath.Dir(inputPath), dir) || filepath.Base(inputPath) != "actor.json" ||
		len(os.Args) != 2 || (os.Args[1] != "gui" && os.Args[1] != "tray" && os.Args[1] != "supervise") {
		return errors.New("invalid explicit test actor input or argv")
	}
	raw, err := readMigrateIntegrationRequest(inputPath)
	if err != nil {
		return err
	}
	var input qualifiedUpgradeGUIActorInput
	if err := decodeMigrateIntegration(raw, &input); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil || !cleanAbsolutePath(input.Image) || !samePath(executable, input.Image) || !time.Now().Before(input.Deadline) {
		return errors.New("test actor image or bounded lifetime differs")
	}
	if err := verifyUpgradeGUIActorOwner(input, os.Args[1]); err != nil {
		return err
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

// The test owns the original GUI through a kill-on-close Job. The GUI owns
// its two children the same way. Validate that exact live lineage before
// borrowing the test deadline, including on late admission of a tray/worker.
func verifyUpgradeGUIActorOwner(input qualifiedUpgradeGUIActorInput, role string) (retErr error) {
	parent := os.Getppid()
	if role != "gui" {
		gui, err := process.LookupPIDHandleIdentity(parent)
		if err != nil || !samePath(gui.ExecutablePath, input.Image) {
			return errors.Join(err, errors.New("actor GUI parent image differs"))
		}
		parent, err = retainedGenerationParentPID(parent)
		if err != nil {
			return err
		}
	}
	if parent != input.Owner.PID || !cleanAbsolutePath(input.Owner.ExecutablePath) || input.Owner.StartedAt.IsZero() {
		return errors.New("actor test parent differs")
	}
	owner, err := process.HoldPIDForObservation(parent)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, owner.Close()) }()
	if err := owner.VerifyIdentity(process.PIDIdentityProof{PID: parent, ExecutablePath: input.Owner.ExecutablePath, StartedAt: input.Owner.StartedAt.UTC().Format(time.RFC3339Nano), StartTolerance: time.Nanosecond}); err != nil {
		return errors.Join(err, errors.New("actor test parent generation differs"))
	}
	wait, err := owner.Wait()
	if err != nil || wait.Result != uint32(windows.WAIT_TIMEOUT) {
		return errors.Join(err, errors.New("actor test parent is not live"))
	}
	self, err := process.HoldPIDForJobObservation(os.Getpid())
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, self.Close()) }()
	id, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil {
		return err
	}
	if err := self.VerifyIdentity(process.PIDIdentityProof{PID: id.PID, ExecutablePath: input.Image, StartedAt: id.StartedAt.UTC().Format(time.RFC3339Nano), StartTolerance: time.Nanosecond}); err != nil {
		return err
	}
	inJob, err := self.InAnyJob()
	if err != nil || !inJob {
		return errors.Join(err, errors.New("actor is outside its test Job"))
	}
	return nil
}

func TestQualifiedUpgradeGUIActorLifetime(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		action    string
		errorText string
	}{
		{"issuer deadline", "cutoff", ""},
		{"parent cancellation", "cancel", ""},
		{"expired before dispatch", "expired", "actor image or bounded lifetime differs"},
		{"wrong native generation", "wrong-owner", "actor test parent generation differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadline, finite := t.Deadline()
			if !finite {
				t.Fatal("native GUI fixture requires the test deadline")
			}
			ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-10*time.Second))
			defer cancel()
			input := qualifiedUpgradeGUIActorInput{Image: image, Deadline: deadline, Owner: owner}
			switch tc.action {
			case "cutoff":
				input.Deadline = time.Now().Add(3 * time.Second)
			case "expired":
				input.Deadline = time.Now().Add(-time.Second)
			case "wrong-owner":
				input.Owner.StartedAt = input.Owner.StartedAt.Add(time.Second)
			}
			dir := apitest.HardenedTempDir(t)
			path := filepath.Join(dir, "actor.json")
			if err := writeMigrateIntegrationJSON(path, input); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(image, "gui")
			cmd.Dir = dir
			cmd.Env = integrationEnvironment(withoutCLITestHelperEnvironment(os.Environ()), map[string]string{qualifiedUpgradeGUIActorEnv: path})
			readyPath := filepath.Join(dir, "ready.json")
			watchDone := make(chan struct{})
			if tc.action == "cancel" {
				go func() {
					defer close(watchDone)
					tick := time.NewTicker(20 * time.Millisecond)
					defer tick.Stop()
					for {
						if _, err := os.Stat(readyPath); err == nil {
							cancel()
							return
						}
						select {
						case <-ctx.Done():
							return
						case <-tick.C:
						}
					}
				}()
			} else {
				close(watchDone)
			}
			var stderr bytes.Buffer
			receipt, runErr := process.RunContainedStreamObserved(ctx, cmd, process.ContainedStreamOptions{CleanupTimeout: 10 * time.Second, AbsoluteCleanupDeadline: deadline, StdoutByteLimit: 1 << 20, StderrByteLimit: 1 << 20, Stderr: &stderr}, func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err })
			cancel()
			<-watchDone
			native := receipt.NativeSettlement.Snapshot()
			if !receipt.NativeSettlement.Complete() || !receipt.IOSettlement.Complete() || !receipt.IOSettlement.Stdout.EOF || !receipt.IOSettlement.Stderr.EOF || !native.RootWaitKnown || !native.RootIdentity.Known {
				t.Fatalf("GUI fixture original or streams unresolved: native=%+v IO=%+v: %v", native, receipt.IOSettlement, runErr)
			}
			if tc.errorText != "" {
				if native.RootExitCode != 3 || !strings.Contains(stderr.String(), tc.errorText) || v2TxnFixtureAbsent(readyPath) != nil {
					t.Fatalf("incorrect admission: exit=%d stderr=%q", native.RootExitCode, stderr.String())
				}
				return
			}
			var roles qualifiedUpgradeGUIActorPIDs
			ready, err := os.ReadFile(readyPath)
			if err != nil {
				t.Fatalf("GUI admission before ready: native=%+v stderr=%q error=%v: %v", native, stderr.Bytes(), runErr, err)
			}
			if err := decodeMigrateIntegration(ready, &roles); err != nil || roles.GUI != native.RootIdentity.PID || roles.Tray <= 0 || roles.Supervisor <= 0 || roles.Tray == roles.Supervisor {
				t.Fatal("actual GUI and peers differ", err, roles)
			}
			if tc.action == "cutoff" && (time.Now().Before(input.Deadline) || !migrateIntegrationOriginalSucceeded(receipt) || runErr != nil) {
				t.Fatal("fixture did not join at its own cutoff", native, runErr)
			}
			if tc.action == "cancel" && !errors.Is(runErr, context.Canceled) {
				t.Fatal("fixture lost original cancellation", native, runErr)
			}
			t.Logf("GUI=%d tray=%d supervisor=%d action=%s finalActive=%d nativeClosed=%t stdoutEOF=%t stderrEOF=%t", roles.GUI, roles.Tray, roles.Supervisor, native.TerminalAction, native.FinalActive, native.HandlesClosed, receipt.IOSettlement.Stdout.EOF, receipt.IOSettlement.Stderr.EOF)
		})
	}
}

func startQualifiedUpgradeGUIActors(t *testing.T, f *qualifiedUpgradeGUICommandFixture) *qualifiedUpgradeGUIActors {
	t.Helper()
	root := apitest.HardenedTempDir(t)
	inputPath := filepath.Join(root, "actor.json")
	deadline, finite := t.Deadline()
	if !finite || !time.Now().Before(deadline) {
		t.Fatal("GUI actors require their original test deadline")
	}
	owner, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMigrateIntegrationJSON(inputPath, qualifiedUpgradeGUIActorInput{Image: f.priorProductPath, Deadline: deadline, Owner: owner}); err != nil {
		t.Fatal(err)
	}
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(f.priorProductPath, "gui")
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
	// Resolve the three held generations in one operation-local query.
	details, err := process.LookupProcessIdentitiesContext(ctx, []int{pids.GUI, pids.Tray, pids.Supervisor})
	if err != nil {
		t.Fatalf("query qualified GUI actor generations: %v", err)
	}
	a.held.Identity = upgradeGUIIdentitySnapshot{
		Target:     f.priorProductPath,
		GUI:        qualifiedUpgradeGUIActorIdentity(t, a.held.GUI, details[pids.GUI], pids.GUI, f.priorProductPath, "gui"),
		Tray:       qualifiedUpgradeGUIActorIdentity(t, a.held.Tray, details[pids.Tray], pids.Tray, f.priorProductPath, "tray"),
		Supervisor: qualifiedUpgradeGUIActorIdentity(t, a.held.Supervisor, details[pids.Supervisor], pids.Supervisor, f.priorProductPath, "supervise"),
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

func qualifiedUpgradeGUIActorIdentity(t *testing.T, held interface {
	VerifyIdentity(process.PIDIdentityProof) error
}, detail process.ProcessIdentity, pid int, target, role string) upgradeGUIProcessIdentity {
	t.Helper()
	id, err := heldUpgradeGUIIdentity(held, pid, target, time.Time{}, process.LookupPIDHandleIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if detail.PID != pid || !samePath(detail.ExecutablePath, target) || detail.CreationDateUnix != id.StartedAt.Unix() || supervisorCommandLineSubcommand(detail.CommandLine) != role {
		t.Fatalf("native %s command generation differs: %+v", role, detail)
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
