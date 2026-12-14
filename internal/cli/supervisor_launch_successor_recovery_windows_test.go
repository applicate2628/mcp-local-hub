//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/process"
)

const coldMoveTestName = "TestCanonicalSuccessorColdRecoveryAfterUnrecordedMove"
const coldMoveProducerArg = "--canonical-unrecorded-move-producer"
const coldMoveCutExitCode = 86

type canonicalColdMoveRequest struct {
	Nonce, ProductSHA256, SourceEpoch, TestTimeout string
	Parent                                         process.PIDHandleIdentity
}

var currentColdMoveProducer *canonicalColdMoveRequest

// TestMain receives the exact child invocation before any helper or normal
// package bootstrap can allocate state. Its mutable directory is initially absent.
func receiveCanonicalColdMoveProducer(dispatch cliTestHelperDispatch) (bool, error) {
	if !slices.Contains(os.Args[1:], coldMoveProducerArg) {
		return false, nil
	}
	if _, legacy := os.LookupEnv("MCPHUB_TEST_UNRECORDED_CANONICAL_MOVE"); legacy {
		return false, errors.New("ambient cold producer role conflicts with the selected request")
	}
	if dispatch != (cliTestHelperDispatch{}) || os.Getenv(qualifiedUpgradeGUIActorEnv) != "" || len(os.Args) != 9 || os.Args[5] != "--" || os.Args[6] != coldMoveProducerArg || !validLowerHexSHA256(os.Args[8]) {
		return false, errors.New("invalid cold producer dispatch")
	}
	path := os.Args[7]
	root, err := os.Getwd()
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) != root || checkCLITestHelperPath(root, cliTestHelperDirectory) != nil {
		return false, errors.New("cold request is outside its issued directory")
	}
	raw, err := readMigrateIntegrationRequest(path)
	if err != nil || v2TxnFixtureDigest(raw) != os.Args[8] {
		return false, errors.Join(err, errors.New("cold request bytes differ"))
	}
	var request canonicalColdMoveRequest
	if err = decodeMigrateIntegration(raw, &request); err != nil {
		return false, err
	}
	timeout, err := time.ParseDuration(request.TestTimeout)
	expected := []string{"-test.run=^" + coldMoveTestName + "$", "-test.count=1", "-test.v", "-test.timeout=" + request.TestTimeout, "--", coldMoveProducerArg, path, os.Args[8]}
	if err != nil || timeout <= 0 || !slices.Equal(os.Args[1:], expected) || !validLowerHexSHA256(request.Nonce) || !validLowerHexSHA256(request.ProductSHA256) || !validLowerHexSHA256(request.SourceEpoch) || filepath.Base(path) != "request-"+request.Nonce+".json" {
		return false, errors.New("cold invocation identity differs")
	}
	parent, err := process.LookupPIDHandleIdentity(os.Getppid())
	if err != nil || parent.PID != request.Parent.PID || !parent.StartedAt.Equal(request.Parent.StartedAt) || !samePath(parent.ExecutablePath, request.Parent.ExecutablePath) {
		return false, errors.Join(err, errors.New("original cold parent differs"))
	}
	self, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil || !samePath(self.ExecutablePath, parent.ExecutablePath) {
		return false, errors.Join(err, errors.New("cold parent and child require the same command image"))
	}
	if err := v2TxnFixtureAbsent(filepath.Join(root, "case-"+request.Nonce[:12])); err != nil {
		return false, err
	}
	currentColdMoveProducer = &request
	return true, nil
}

// An original process enters the ordinary transaction, moves the prior identity,
// and deliberately exits before the following journal write. The parent reopens
// the physical objects only after the producer's process and handles have exited.
func TestCanonicalSuccessorColdRecoveryAfterUnrecordedMove(t *testing.T) {
	command := loadWindowsCanonicalEntryFixture(t, "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED")
	if command.current == nil {
		t.Skip("the current recovery journal requires a qualified current command Product")
	}
	executing, err := binaryadmission.AcquireExecutingWindowsCanonicalEntrySetV2(t.Context(), command.Binding)
	if executing != nil {
		t.Cleanup(func() {
			if err := executing.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil || executing == nil {
		t.Fatal("qualify the executing command Product", err)
	}
	if request := currentColdMoveProducer; request != nil {
		if command.Input.ProductSHA256 != request.ProductSHA256 || command.Input.SourceEpoch != request.SourceEpoch || !samePath(command.productPath(), request.Parent.ExecutablePath) {
			t.Fatal("cold command fixture differs from the original parent")
		}
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		caseRoot := filepath.Join(dir, "case-"+request.Nonce[:12])
		if err := os.Mkdir(caseRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		state, entry := setCanonicalColdFixtureNamespace(t, apitest.HardenedDir(t, caseRoot))
		identity, err := process.LookupPIDHandleIdentity(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		if err := writeMigrateIntegrationJSON(filepath.Join(dir, "result-"+request.Nonce+".json"), identity); err != nil {
			t.Fatal(err)
		}
		breakQualifiedUpgradeAfterMove(t, state, entry)
		t.Fatal("original producer returned without the controlled post-move exit")
	}
	root := apitest.HardenedTempDir(t)
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the original producer requires a bounded test deadline")
	}
	workDeadline := deadline.Add(-10 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), workDeadline)
	defer cancel()
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	parentIdentity, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	request := canonicalColdMoveRequest{Nonce: hex.EncodeToString(token[:]), ProductSHA256: command.Input.ProductSHA256, SourceEpoch: command.Input.SourceEpoch, TestTimeout: time.Until(workDeadline).String(), Parent: parentIdentity}
	path := filepath.Join(root, "request-"+request.Nonce+".json")
	if err := writeMigrateIntegrationJSON(path, request); err != nil {
		t.Fatal(err)
	}
	requestSHA := v2TxnFixtureDigest(mustReadFile(t, path))
	cmd := exec.Command(command.productPath(), "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v", "-test.timeout="+request.TestTimeout, "--", coldMoveProducerArg, path, requestSHA)
	cmd.Dir = root
	cmd.Env = withoutCLITestHelperEnvironment(os.Environ())
	// The obsolete role flag has no effect on the ordinary parent.
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
		key, _, found := strings.Cut(entry, "=")
		return found && strings.EqualFold(key, "MCPHUB_TEST_UNRECORDED_CANONICAL_MOVE")
	})
	receipt, stdout, stderr, err := runCanonicalColdOriginal(t, ctx, deadline, cmd)
	native := receipt.NativeSettlement.Snapshot()
	streams := receipt.IOSettlement
	var cut *process.ContainedRunError
	if !errors.As(err, &cut) || cut.Stage != process.ContainedStageExit || cut.ExitCode == nil || *cut.ExitCode != coldMoveCutExitCode ||
		cut.Cause == nil || cut.CleanupCause != nil || receipt.Stage != process.ContainedStageExit ||
		!receipt.StartAttempted || !receipt.RootIdentity.Known || !receipt.RootWaitKnown || receipt.RootExitCode != coldMoveCutExitCode ||
		receipt.RootExitError != nil || receipt.CleanupError != nil || !errors.Is(receipt.PrimaryError, cut.Cause) ||
		!native.RootIdentity.Known || native.RootIdentity.NativeBirthFILETIME == 0 || native.NoChildKnown ||
		!native.RootWaitKnown || native.RootExitCode != coldMoveCutExitCode || native.TerminalAction != "not-requested" ||
		!bytes.Contains(stdout, []byte("withheld the native move result")) {
		t.Fatalf("original producer: native=%+v IO=%+v stdout=%q stderr=%q: %v", native, streams, stdout, stderr, err)
	}
	var child process.PIDHandleIdentity
	if err := decodeMigrateIntegration(mustReadFile(t, filepath.Join(root, "result-"+request.Nonce+".json")), &child); err != nil || child.PID != native.RootIdentity.PID || child.StartedAt.UTC().Format(time.RFC3339Nano) != native.RootIdentity.StartedAt || !samePath(child.ExecutablePath, parentIdentity.ExecutablePath) {
		t.Fatal("producer result differs from original Job member", err)
	}
	t.Logf("original PID=%d birth=%d exit=%d membersExited=%t active=%d handlesClosed=%t stdout=%d/EOF/%s stderr=%d/EOF/%s", child.PID, native.RootIdentity.NativeBirthFILETIME, native.RootExitCode, native.MembersExited, native.FinalActive, native.HandlesClosed, streams.Stdout.Bytes, v2TxnFixtureDigest(stdout), streams.Stderr.Bytes, v2TxnFixtureDigest(stderr))
	state, entry := setCanonicalColdFixtureNamespace(t, filepath.Join(root, "case-"+request.Nonce[:12]))
	guiOwner, err := gui.ReadGUIOwnerRecord(filepath.Join(state, gui.PidportFileLeaf))
	if err != nil {
		t.Fatal("read the original producer's terminal GUI record", err)
	}
	if _, terminal, err := guiOwner.ReservationEndpoint(); err != nil || !terminal || guiOwner.PID != child.PID || !guiOwner.StartTime.Equal(child.StartedAt) {
		t.Fatal("terminal GUI record differs from the settled native producer", err)
	}
	journalPath := filepath.Join(state, WindowsProductRecoveryFileLeafV3)
	raw := mustReadFile(t, journalPath)
	j, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil || j.EntryBundle == nil || j.EntryBundle.Bundle.Retained == nil || len(j.EntryBundle.Moves) != 1 {
		t.Fatal("cold original did not retain the selective plan and one move intent", err)
	}
	if j.Quiescence == nil || j.QuiescenceReceiptSHA256 == "" || j.PriorFleetReaped ||
		j.Quiescence.Supervisor.State != windowsProductSupervisorKnownAbsent ||
		j.Quiescence.GUIOwner != windowsProductGUIOwnerConfirmedAbsent || !j.Quiescence.SupervisorLockReleased {
		t.Fatal("cold original moved without its observed quiescence receipt")
	}
	m := j.EntryBundle.Moves[0]
	row := currentEntryMember(j.EntryBundle, m.Member)
	if !m.Prior || m.Attempted || m.Applied || m.Readback || row == nil || row.Prior == nil || row.PriorAsideRelative == nil || *row.PriorAsideRelative != m.DestinationRelative {
		t.Fatal("durable intent is not the interrupted prior original")
	}
	parent := filepath.Dir(entry)
	from, to := filepath.Join(parent, filepath.FromSlash(m.SourceRelative)), filepath.Join(parent, filepath.FromSlash(m.DestinationRelative))
	if err := v2TxnFixtureAbsent(from); err != nil {
		t.Fatal(err)
	}
	if v2TxnFixtureIdentity(t, to) != row.Prior.NativeIdentity || v2TxnFixtureDigest(mustReadFile(t, to)) != row.Prior.File.SHA256 {
		t.Fatal("actual moved original differs from the surviving intent")
	}
	if filepath.Dir(j.Tasks.StoreRoot) != state || len(j.Tasks.Backups) != 0 {
		t.Fatal("task descriptor is not private and empty")
	}
	storeInfo, err := os.Lstat(j.Tasks.StoreRoot)
	if err != nil || !storeInfo.IsDir() {
		t.Fatal("the original process lost its native retained task store", err)
	}
	productBefore := v2TxnFixtureIdentity(t, j.Product.Target)
	entryBefore := v2TxnFixtureIdentity(t, entry)
	req, err := windowsCanonicalEntryRecoveryRequestForDomain(t.Context(), state, entry, j.LegacyWindowless.Target, true, productJournalFixtureAllowance(), nil)
	if err != nil {
		t.Fatal(err)
	}
	bindWindowsProductSuccessorQuiescence(&req, executing)
	var taskOrder []string
	req.Deps.ReopenEntryBundleTasks = func(_ context.Context, desc WindowsProductPairTaskRecovery, targets binaryadmission.WindowsCanonicalEntrySetTargetsV2) (WindowsProductTaskTxn, error) {
		if targets.CanonicalEntryPath != entry || desc.StoreRoot != j.Tasks.StoreRoot || len(desc.Backups) != 0 {
			return nil, errors.New("unexpected cold fixture task inputs")
		}
		physical, err := reopenWindowsProductPairTaskStore(state, desc, true)
		if err != nil {
			return nil, err
		}
		return &qualifiedUpgradeFixtureTasks{productPairTaskFake: &productPairTaskFake{order: &taskOrder}, store: physical}, nil
	}
	req.ExpectedJournalSHA256 = strings.Repeat("0", 64)
	if _, err := reconcileWiredWindowsProductRecovery(req); !errors.Is(err, ErrWindowsProductRecoveryIdentity) || !bytes.Equal(raw, mustReadFile(t, journalPath)) || len(taskOrder) != 0 {
		t.Fatal("unmatched journal digest affected the original", err)
	}
	req.ExpectedJournalSHA256 = v2TxnFixtureDigest(raw)
	if err := validateWiredWindowsProductPendingRecovery(req, j); err != nil {
		t.Fatal("readonly cold admission", err)
	}
	settled, err := reconcileWiredWindowsProductRecovery(req)
	if err != nil || settled == nil || settled.TransactionID != j.TransactionID || settled.Outcome != WindowsProductPairRecoverySettledRollback {
		t.Fatal("cold receiver did not roll back its own transaction", err)
	}
	for _, path := range []string{to, j.Tasks.StoreRoot, journalPath, j.Receipts.V2.Path, j.Receipts.V3.Path} {
		if err := v2TxnFixtureAbsent(path); err != nil {
			t.Fatal(err)
		}
	}
	if v2TxnFixtureIdentity(t, from) != row.Prior.NativeIdentity || v2TxnFixtureDigest(mustReadFile(t, from)) != row.Prior.File.SHA256 || v2TxnFixtureIdentity(t, j.Product.Target) != productBefore || v2TxnFixtureIdentity(t, entry) != entryBefore {
		t.Fatal("rollback did not restore the original file and retain the Product and entry identities")
	}
	if strings.Join(taskOrder, ",") != "tasks-restore" {
		t.Fatal("unexpected isolated Task Scheduler operations", taskOrder)
	}
	req.ExpectedJournalSHA256 = ""
	if again, err := reconcileWiredWindowsProductRecovery(req); err != nil || again != nil || len(taskOrder) != 1 {
		t.Fatal("repeat recovery was not empty", err)
	}
	t.Logf("cold rollback transaction %s, durable intent SHA-256 %s, original member %s", j.TransactionID, v2TxnFixtureDigest(raw), m.Member)
}

func runCanonicalColdOriginal(t *testing.T, ctx context.Context, deadline time.Time, cmd *exec.Cmd) (process.ContainedStreamReceiptV1, []byte, []byte, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	opts := process.ContainedStreamOptions{CleanupTimeout: 10 * time.Second, AbsoluteCleanupDeadline: deadline, StdoutByteLimit: 1 << 20, StderrByteLimit: 1 << 20, Stderr: &stderr}
	receipt, err := process.RunContainedStreamObserved(ctx, cmd, opts, func(r io.Reader) error {
		_, err := io.Copy(&stdout, r)
		return err
	})
	streams := receipt.IOSettlement
	if !receipt.StartAttempted && receipt.NativeSettlement == nil && streams.Complete() {
		t.Fatalf("original failed before process creation at %s: %v", receipt.Stage, err)
	}
	if !receipt.NativeSettlement.Complete() || !streams.Complete() {
		t.Errorf("original settlement unresolved: native=%+v IO=%+v: %v", receipt.NativeSettlement.Snapshot(), streams, err)
		// Preserve uncertain native ownership and borrowed sinks until this
		// original test's finite deadline; avoid racing an unfinished writer.
		time.Sleep(time.Until(deadline))
		runtime.KeepAlive(receipt)
		t.Fatal("original cold producer settlement deadline reached")
	}
	if !streams.Stdout.WorkerStarted || !streams.Stdout.EOF || !streams.Stderr.WorkerStarted || !streams.Stderr.EOF ||
		streams.Stdout.Bytes != int64(stdout.Len()) || streams.Stderr.Bytes != int64(stderr.Len()) {
		t.Fatalf("original streams: %+v, run error %v", streams, err)
	}
	return receipt, stdout.Bytes(), stderr.Bytes(), err
}

func TestCanonicalColdMoveProducerAdmission(t *testing.T) {
	dir := apitest.HardenedTempDir(t)
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := process.LookupPIDHandleIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	owner.StartedAt = owner.StartedAt.Add(time.Second)
	nonce := strings.Repeat("a", 64)
	request := canonicalColdMoveRequest{Nonce: nonce, SourceEpoch: nonce, ProductSHA256: nonce, Parent: owner, TestTimeout: "1m"}
	path := filepath.Join(dir, "request-"+nonce+".json")
	if err := writeMigrateIntegrationJSON(path, request); err != nil {
		t.Fatal(err)
	}
	digest := v2TxnFixtureDigest(mustReadFile(t, path))
	args := []string{"-test.run=^" + coldMoveTestName + "$", "-test.count=1", "-test.v", "-test.timeout=1m", "--", coldMoveProducerArg, path, digest}
	for _, tc := range []struct {
		name    string
		args    []string
		legacy  bool
		exit    int
		message string
	}{
		{"ordinary with obsolete role", []string{"-test.run=^$"}, true, 0, ""},
		{"conflicting explicit request", args, true, 3, "ambient cold producer role conflicts"},
		{"changed request", append(slices.Clone(args[:7]), strings.Repeat("b", 64)), false, 3, "cold request bytes differ"},
		{"wrong native parent generation", args, false, 3, "original cold parent differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(image, tc.args...)
			cmd.Dir, cmd.Env = dir, withoutCLITestHelperEnvironment(os.Environ())
			if tc.legacy {
				cmd.Env = integrationEnvironment(cmd.Env, map[string]string{"MCPHUB_TEST_UNRECORDED_CANONICAL_MOVE": "1"})
			}
			deadline, ok := t.Deadline()
			if !ok {
				t.Fatal("cold admission requires the original test deadline")
			}
			ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-10*time.Second))
			defer cancel()
			receipt, stdout, stderr, err := runCanonicalColdOriginal(t, ctx, deadline, cmd)
			native := receipt.NativeSettlement.Snapshot()
			if !native.RootWaitKnown || native.RootExitCode != tc.exit || !bytes.Contains(stderr, []byte(tc.message)) || (tc.exit == 0 && (err != nil || !migrateIntegrationOriginalSucceeded(receipt))) {
				t.Fatalf("original native=%+v stdout=%q stderr=%q error=%v", native, stdout, stderr, err)
			}
			if err := v2TxnFixtureAbsent(filepath.Join(dir, "case-"+nonce[:12])); err != nil {
				t.Fatal("unbound request changed the fixture", err)
			}
		})
	}
}

func setCanonicalColdFixtureNamespace(t *testing.T, root string) (state, entry string) {
	t.Helper()
	neutralizeClientConfigPathEnv(t, apitest.HardenedDir(t, filepath.Join(root, "home")))
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("MCPHUB_E2E_SCHEDULER", "none")
	state = apitest.HardenedDir(t, filepath.Join(root, "mcp-local-hub"))
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	api.EnableSupervisorIPCTestPipeIsolation()
	if !strings.Contains(api.SupervisorIPCAddress(state), "-test-") || filepath.Dir(api.SettingsPath()) != state {
		t.Fatal("cold fixture namespace is not isolated")
	}
	return state, filepath.Join(apitest.HardenedDir(t, filepath.Join(root, "product")), binaryadmission.WindowsCanonicalEntryRelativePathV1)
}

func breakQualifiedUpgradeAfterMove(t *testing.T, state, entry string) {
	t.Helper()
	fixture := loadWindowsCanonicalNativeEntryFixture(t, t.Context(), "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED")
	if fixture.current == nil || currentColdMoveProducer == nil || fixture.Input.SourceEpoch != currentColdMoveProducer.SourceEpoch {
		t.Fatal("current native Product and command must share the issued source epoch")
	}
	if err := api.WriteSupervisorIntent(filepath.Join(state, "supervisor-intent.json"), &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{}}); err != nil {
		t.Fatal(err)
	}
	guiOwner, err := gui.AcquireSingleInstanceAt(filepath.Join(state, gui.PidportFileLeaf), 9125)
	if err != nil {
		t.Fatal(err)
	}
	guiReleased := false
	t.Cleanup(func() {
		if !guiReleased {
			if err := guiOwner.ReleaseErr(); err != nil {
				t.Error(err)
			}
		}
	})
	lifecycle := guiOwner.OwnerLifecycle()
	if lifecycle == nil {
		t.Fatal("original GUI acquisition did not retain its lifecycle")
	}
	if err := lifecycle.TerminalSettle(); err != nil {
		t.Fatal(err)
	}
	guiReleased = true
	if err := guiOwner.ReleaseErr(); err != nil {
		t.Fatal(err)
	}
	if err := api.WriteStateFileAtomic(api.SettingsPath(), map[string]string{api.GUIRunDesiredKey: api.GUIRunStopped, api.GUIStopCauseKey: "cli-quit"}); err != nil {
		t.Fatal(err)
	}
	txn, _ := newStagedQualifiedUpgradeTxn(t, t.Context(), fixture, state, entry, "different-identity")
	preflight, err := inspectWindowsProductPreflight(txn)
	if err != nil {
		t.Fatal("inspect the actual staged and prior members", err)
	}
	observation, err := observeWindowsProductPairQuiescence(t.Context(), state, txn.Opts.ProductPath, txn.Opts.FrozenPorts)
	if err != nil || observation.Supervisor.State != windowsProductSupervisorKnownAbsent {
		t.Fatal("observe the private cold fixture's quiescence", err)
	}
	txn.Opts.PreSettlement = &observation
	txn.Opts.ReplacementAuthority.Disposition = preflight.Disposition
	txn.Opts.Deps.WriteRecoveryJournal = func(name string, data []byte) error {
		j, err := decodeWindowsProductRecoveryJournalV3(data)
		if err != nil {
			return err
		}
		if j.EntryBundle != nil && len(j.EntryBundle.Moves) == 1 {
			m := j.EntryBundle.Moves[0]
			if m.Prior && m.Applied && m.Readback && m.NativeStatusKnown {
				t.Log("withheld the native move result")
				os.Exit(coldMoveCutExitCode)
			}
		}
		return api.WriteStateFileBytesAtomic(name, data)
	}
	if err := txn.Prepare(); err != nil {
		t.Fatal(err)
	}
	receipt, err := mintWindowsProductQuiescenceReceipt(txn.Opts.ProductPath, txn.Opts.LegacyWindowlessPath, preflight, observation, nil)
	if err != nil {
		t.Fatal("bind the actual quiescence observation", err)
	}
	txn.Opts.ReplacementAuthority.Quiescence = &receipt
	_, err = txn.Run(t.Context())
	t.Fatal("ordinary transaction did not reach the controlled post-move exit", err)
}
