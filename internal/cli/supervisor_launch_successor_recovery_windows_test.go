//go:build windows

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
)

// An original process moves the prior identity and deliberately fails the
// following journal write. The parent reopens the physical objects from the
// surviving intent only after the producer's process and handles have exited.
func TestCanonicalSuccessorColdRecoveryAfterUnrecordedMove(t *testing.T) {
	const producer = "MCPHUB_TEST_UNRECORDED_CANONICAL_MOVE"
	if os.Getenv(producer) == "1" {
		root, err := os.Getwd()
		if err != nil || filepath.Base(root) != "hardened-parent" || !strings.HasPrefix(filepath.Base(filepath.Dir(filepath.Dir(root))), t.Name()) {
			t.Fatal("cold fixture producer requires its parent's private test directory", err)
		}
		state, entry := setCanonicalColdFixtureNamespace(t, root)
		breakQualifiedUpgradeAfterMove(t, state, entry)
		return
	}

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
	root := apitest.HardenedTempDir(t)
	state, entry := setCanonicalColdFixtureNamespace(t, root)
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the original producer requires a bounded test deadline")
	}
	cmd := exec.CommandContext(t.Context(), command.productPath(), "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v", "-test.timeout="+time.Until(deadline).String())
	cmd.Dir = root
	cmd.Env = append(os.Environ(), producer+"=1")
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal("start original move producer", err)
	}
	t.Logf("original move producer PID %d: %s", cmd.ProcessState.Pid(), output)
	if err != nil || !bytes.Contains(output, []byte("withheld the native move result")) {
		t.Fatal("original producer did not stop at the selected write", err)
	}
	journalPath := filepath.Join(state, WindowsProductRecoveryFileLeafV3)
	raw := mustReadFile(t, journalPath)
	j, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil || j.EntryBundle == nil || j.EntryBundle.Bundle.Retained == nil || len(j.EntryBundle.Moves) != 1 {
		t.Fatal("cold original did not retain the selective plan and one move intent", err)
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
	fixture := loadWindowsCanonicalNativeEntryFixture(t, "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED")
	if fixture.current == nil {
		t.Fatal("current native Product required")
	}
	if err := api.WriteStateFileAtomic(api.SettingsPath(), map[string]string{api.GUIRunDesiredKey: api.GUIRunStopped, api.GUIStopCauseKey: "cli-quit"}); err != nil {
		t.Fatal(err)
	}
	if err := api.WriteSupervisorIntent(filepath.Join(state, "supervisor-intent.json"), &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{}}); err != nil {
		t.Fatal(err)
	}
	txn, _ := newStagedQualifiedUpgradeTxn(t, t.Context(), fixture, state, entry, "different-identity")
	cut := errors.New("withheld the native move result")
	txn.Opts.Deps.WriteRecoveryJournal = func(name string, data []byte) error {
		j, err := decodeWindowsProductRecoveryJournalV3(data)
		if err != nil {
			return err
		}
		if j.EntryBundle != nil && len(j.EntryBundle.Moves) == 1 {
			m := j.EntryBundle.Moves[0]
			if m.Prior && m.Applied && m.Readback && m.NativeStatusKnown {
				return cut
			}
		}
		return api.WriteStateFileBytesAtomic(name, data)
	}
	if err := txn.Prepare(); err != nil {
		t.Fatal(err)
	}
	if err := txn.promoteCurrentEntryBundle(t.Context()); !errors.Is(err, cut) {
		t.Fatal("did not interrupt after the real move", err)
	}
	t.Log(cut)
}
