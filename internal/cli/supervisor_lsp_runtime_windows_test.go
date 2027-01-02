//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
)

const ordinaryRuntimeFixtureSymbol = "OrdinaryRuntimeRestartFixtureSignal"

func TestOrdinaryLSPRuntimeWindowsSettlesBeforeSamePortSuccessor(t *testing.T) {
	if os.Getenv(cliOrdinaryLSPFixtureGo) == "" && os.Getenv(cliOrdinaryLSPFixtureGopls) == "" {
		t.Skip("set the two MCPHUB_TEST_CAPACITY executable paths to opt in to the real backend")
	}
	goExe, gopls, err := readCLIOrdinaryLSPFixtureTools()
	if err != nil {
		t.Fatal(err)
	}
	proxy := newNativeProjectProxyFixture(t, false)
	state := proxy.state
	setupOrdinaryRuntimeFixtureEnvironment(t, state, goExe)
	registryPath, err := api.DefaultRegistryPath()
	if err != nil || registryPath != filepath.Join(state, cliProjectProxyProfile, "mcp-local-hub", "workspaces.yaml") {
		t.Fatal("ordinary runtime fixture resolved a registry outside its private profile")
	}
	intentPath := filepath.Join(state, "supervisor-intent.json")
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		t.Fatal("ordinary runtime fixture requires the absolute Go test executable")
	}
	const module = "example.test/ordinary-runtime-restart"
	row := seedOrdinaryRuntimeFixture(t, state, registryPath, module, nativeProjectDemandPorts(t)[0])
	descriptor := api.BuildSupervisorDaemonForLSP(row, filepath.Clean(exe))
	descriptor.Env = map[string]string{cliProjectProxyChildEnv: proxy.nonce, cliOrdinaryLSPFixtureMode: "abrupt"}
	if err := api.WriteSupervisorIntent(intentPath, &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{descriptor}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*api.DefaultReconcileTimeout)
	defer cancel()
	fixture := newOrdinaryRuntimeCreatorFixture(t, proxy)

	first := fixture.spawnExact(t, ctx, descriptor)
	_, registryBeforeProof := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	intentBeforeProof, err := api.ReadStateFileInodeAnchored(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	if proxy.accepted.Load() != 0 {
		t.Fatal("original ordinary proxy connected before its fixture permit")
	}
	copied := api.ProjectProxyLaunchV1{Supervisor: proxy.route.launch, TaskName: descriptor.TaskName, CreatorID: first.id}
	requireOtherOrdinaryLSPRuntimeCallerRefused(t, ctx, descriptor.Workspace, copied, first.pid)
	_, registryAfterProof := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	intentAfterProof, err := api.ReadStateFileInodeAnchored(intentPath)
	if err != nil || !bytes.Equal(registryBeforeProof, registryAfterProof) || !bytes.Equal(intentBeforeProof, intentAfterProof) {
		t.Fatal("the copied ordinary locator changed private registry or intent bytes")
	}
	_, listening, err := api.LoopbackPortOwnerPIDContext(ctx, row.Port)
	if err != nil || listening || proxy.accepted.Load() != 1 {
		t.Fatal("the copied ordinary locator did not leave the exact port vacant after a single pipe connection")
	}
	writeOrdinaryRuntimeFixturePermit(t, state, cliProjectProxyPermit, proxy.nonce)
	fixture.awaitExactListener(t, ctx, first, descriptor)
	if proxy.accepted.Load() != 2 {
		t.Fatal("the original ordinary proxy did not use its own authenticated connection before bind")
	}
	requireOrdinaryRuntimeTool(t, ctx, row.Port, module)
	requireOrdinaryRuntimePackageAPI(t, ctx, row.Port, module)
	requireNativeDemandBackendReady(t, fixture.tracker, terminationExpectedTupleForTask(fixture.tracker, descriptor.TaskName))
	oldRow, _ := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	if oldRow.LSPRuntimeEpoch == "" || oldRow.Lifecycle != api.LifecycleActive {
		t.Fatal("ordinary gopls request did not record an active backend epoch")
	}
	receiptOwner := fixture.ordinaryWriter(t, first, oldRow)
	observeOrdinaryRuntimeGoplsMember(t, ctx, first, gopls)()

	// An idle member observation is closed by terminal admission. Hold the
	// original owner's native terminal action so the real exit waiter joins
	// a pending attempt while the old epoch remains charged.
	releaseTerminal := fixture.holdOriginalTerminal(t, ctx, first)
	writeOrdinaryRuntimeFixturePermit(t, state, cliOrdinaryLSPAbruptPermit, proxy.nonce)
	rootDone := make(chan process.CreatorRootExitSnapshot, 1)
	go func() {
		root, _ := first.owner.WaitCreatorRoot()
		rootDone <- root
	}()
	root := receiveAutomaticReservation(t, rootDone)
	if !root.Known || root.OriginalPID != first.pid || root.OriginalStartedAt != first.startedAt.UTC().Format(time.RFC3339Nano) ||
		root.ExitCode != cliOrdinaryLSPAbruptCode {
		t.Fatal("the exact ordinary wrapper did not take the abrupt fixture exit")
	}
	fixture.awaitJoinedTerminal(t, ctx, first)
	_, listening, err = api.LoopbackPortOwnerPIDContext(ctx, row.Port)
	if err != nil || listening {
		t.Fatalf("the exited wrapper's loopback socket is not free: listening=%t err=%v", listening, err)
	}
	retained, registryBefore := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	if retained.LSPRuntimeEpoch != oldRow.LSPRuntimeEpoch ||
		retained.Lifecycle != oldRow.Lifecycle || retained.LSPUnsettledCharge != oldRow.LSPUnsettledCharge ||
		retained.LSPRuntimeProxyOwner == nil || *retained.LSPRuntimeProxyOwner != *oldRow.LSPRuntimeProxyOwner ||
		retained.Port != row.Port {
		t.Fatal("unsettled wrapper exit changed the original backend charge")
	}
	intentBefore, err := api.ReadStateFileInodeAnchored(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	requireOrdinaryRuntimeAdmissionBlocked(t, registryPath, intentPath, descriptor, retained)
	_, registryBlocked := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	intentBlocked, err := api.ReadStateFileInodeAnchored(intentPath)
	if err != nil || !bytes.Equal(registryBlocked, registryBefore) || !bytes.Equal(intentBlocked, intentBefore) {
		t.Fatal("refused startup or port reallocation changed a persisted preimage")
	}
	select {
	case <-fixture.crashes:
		t.Fatal("the Supervisor published exit with original Job settlement still held")
	default:
	}

	releaseTerminal()
	receipt := fixture.requireClosed(t, first)
	settled, _ := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	if settled.LSPRuntimeEpoch != "" || settled.LSPUnsettledCharge != "" ||
		settled.LSPRuntimeProxyOwner != nil || settled.Port != row.Port {
		t.Fatal("the original Job closure did not release the backend epoch without moving its port")
	}

	successorDescriptor := descriptor
	successorDescriptor.Env = map[string]string{cliProjectProxyChildEnv: proxy.nonce, cliOrdinaryLSPFixtureMode: "successor"}
	second := fixture.spawnExact(t, ctx, successorDescriptor)
	fixture.awaitExactListener(t, ctx, second, successorDescriptor)
	requireOrdinaryRuntimeTool(t, ctx, row.Port, module)
	requireOrdinaryRuntimePackageAPI(t, ctx, row.Port, module)
	requireNativeDemandBackendReady(t, fixture.tracker, terminationExpectedTupleForTask(fixture.tracker, successorDescriptor.TaskName))
	secondMembers := observeOrdinaryRuntimeGoplsMember(t, ctx, second, gopls)
	secondMembers()
	replacement, beforeReplay := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	if second == first || second.generation <= first.generation ||
		replacement.Port != row.Port || replacement.LSPRegistrationID != row.LSPRegistrationID ||
		replacement.LSPRuntimeEpoch == "" || replacement.LSPRuntimeEpoch == oldRow.LSPRuntimeEpoch ||
		replacement.Lifecycle != api.LifecycleActive {
		t.Fatal("same-port successor did not acquire a fresh backend epoch")
	}
	fixture.ordinaryWriter(t, second, replacement)
	if err := receiptOwner.SettleOrdinaryCreator(ctx, receipt); !errors.Is(err, api.ErrLSPRuntimeStale) {
		t.Fatalf("the original receipt did not refuse to target its live successor: %v", err)
	}
	_, afterReplay := readOrdinaryRuntimeFixtureRow(t, registryPath, row)
	if !bytes.Equal(beforeReplay, afterReplay) {
		t.Fatal("replay of the original typed receipt changed the successor's registry")
	}
	requireOrdinaryRuntimeTool(t, ctx, row.Port, module)
	writeOrdinaryRuntimeFixturePermit(t, state, cliOrdinaryLSPStopPermit, proxy.nonce)
	fixture.requireClosed(t, second)
}

type ordinaryRuntimeCreatorFixture struct {
	records *daemonCreatorRecords
	tracker *DaemonRuntimeTracker
	spawn   SpawnFunc
	crashes <-chan crashEvent
}

func newOrdinaryRuntimeCreatorFixture(t *testing.T, proxy *nativeProjectProxyFixture) *ordinaryRuntimeCreatorFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(proxy.ctx)
	controller := proxy.controller
	tracker, records := controller.tracker, proxy.records
	workers := &fixtureSpawnWorkers{}
	crashes := make(chan crashEvent, 2)
	t.Cleanup(func() {
		settleNativeReadyFixtureCreators(t, records)
		cancel()
		joined := make(chan struct{})
		go func() {
			workers.workers.Wait()
			close(joined)
		}()
		select {
		case <-joined:
		case <-time.After(api.DefaultReconcileTimeout):
			t.Error("original ordinary creator workers did not settle")
			<-joined
		}
	})
	return &ordinaryRuntimeCreatorFixture{
		records: records, tracker: tracker, crashes: crashes,
		spawn: makeProductionSpawnFnWithCreatorRecords(controller.events, tracker, controller.statePath, nil, "", crashes, ctx, nil, true, workers, records),
	}
}

func (f *ordinaryRuntimeCreatorFixture) spawnExact(t *testing.T, ctx context.Context, descriptor api.SupervisorDaemon) *daemonCreatorOperation {
	t.Helper()
	exe, err := os.Executable()
	if err != nil || !samePath(descriptor.Command, exe) || !validCLIProjectProxyFixtureArgv(append([]string{exe}, descriptor.Args...)) ||
		descriptor.Env[cliProjectProxyChildEnv] == "" || descriptor.Env[cliOrdinaryLSPFixtureMode] == "" {
		t.Fatal("ordinary runtime fixture requires closed test child arguments and its challenge")
	}
	probe, stop := context.WithTimeout(ctx, portGateProbeDeadline)
	_, listening, err := api.LoopbackPortOwnerPIDContext(probe, descriptor.Port)
	stop()
	if err != nil || listening {
		t.Fatalf("ordinary runtime fixture port is occupied before launch: %v", err)
	}
	if err := f.spawn(descriptor); err != nil {
		t.Fatalf("start ordinary retained creator: %v", err)
	}
	f.records.mu.Lock()
	var op *daemonCreatorOperation
	if len(f.records.operations) != 0 {
		op = f.records.operations[len(f.records.operations)-1]
	}
	f.records.mu.Unlock()
	actual := terminationExpectedTupleForTask(f.tracker, descriptor.TaskName)
	if op == nil || op.owner == nil || !actual.Valid || actual.PID != op.pid ||
		actual.PIDGeneration != op.generation || actual.StartedAt != op.startedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatal("ordinary launch did not retain the original protected generation")
	}
	return op
}

func (f *ordinaryRuntimeCreatorFixture) awaitExactListener(t *testing.T, ctx context.Context, op *daemonCreatorOperation, descriptor api.SupervisorDaemon) {
	t.Helper()
	ready, done := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer done()
	for {
		pid, listening, err := api.LoopbackPortOwnerPIDContext(ready, descriptor.Port)
		if err != nil {
			t.Fatal(err)
		}
		if listening {
			identity, err := api.ObserveSupervisorProcessIdentityV1(pid)
			if err != nil || pid != op.pid || identity.CreationTime != op.startedAt.UTC().Format(time.RFC3339Nano) ||
				!samePath(identity.ImagePath, descriptor.Command) {
				t.Fatal("ordinary fixture port is not owned by the exact wrapper")
			}
			return
		}
		if err := waitForNextTargetSettlementProbe(ready); err != nil {
			t.Fatalf("ordinary workspace proxy did not bind: %v", err)
		}
	}
}

func (f *ordinaryRuntimeCreatorFixture) ordinaryWriter(t *testing.T, op *daemonCreatorOperation, row api.WorkspaceEntry) api.LSPRuntimeWriter {
	t.Helper()
	f.records.mu.Lock()
	binding := op.ordinaryLSPRuntime
	pid, birth := op.pid, op.startedAt
	f.records.mu.Unlock()
	if binding == nil || !binding.Registration.Matches(row) || binding.Selector != row.ProjectSelector {
		t.Fatal("original creator does not retain the exact ordinary registration binding")
	}
	expected := api.LSPRuntimeProxyOwner{
		PID: pid, StartedAt: birth.UTC().Format(time.RFC3339Nano), Selector: binding.Selector,
	}
	if row.LSPRuntimeProxyOwner == nil || *row.LSPRuntimeProxyOwner != expected {
		t.Fatal("persisted backend epoch is owned by a different wrapper")
	}
	return binding.writer(pid, birth)
}

func (f *ordinaryRuntimeCreatorFixture) requireClosed(t *testing.T, op *daemonCreatorOperation) *process.CreatorSettlement {
	t.Helper()
	exit := receiveAutomaticReservation(t, f.crashes)
	f.records.mu.Lock()
	terminal, terminalErr := op.terminal, op.terminalErr
	f.records.mu.Unlock()
	if exit.PID != op.pid || exit.PIDGeneration != op.generation || !exit.StartedAt.Equal(op.startedAt) ||
		terminalErr != nil || terminal == nil || terminal.Closure() == nil {
		t.Fatal("the Supervisor did not publish the original child after native Job closure")
	}
	snapshot := terminal.Snapshot()
	if !snapshot.Root.Known || snapshot.Root.OriginalPID != op.pid || snapshot.Root.OriginalStartedAt != op.startedAt.UTC().Format(time.RFC3339Nano) ||
		!snapshot.HandlesClosed || !snapshot.CurrentMembersExited || !snapshot.Native.FinalAccountingKnown || snapshot.Native.FinalActive != 0 {
		t.Fatal("ordinary runtime release lacks the original Job's zero-member closure proof")
	}
	return terminal.Closure()
}

func (f *ordinaryRuntimeCreatorFixture) holdOriginalTerminal(t *testing.T, ctx context.Context, op *daemonCreatorOperation) func() {
	t.Helper()
	wait, cancel := context.WithCancel(ctx)
	entered, released, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	go func() {
		defer close(finished)
		_, _ = f.records.completeTerminal(wait, op, func(ctx context.Context) (*process.CreatorTerminalResult, error) {
			close(entered)
			select {
			case <-released:
			case <-ctx.Done():
			}
			native, stop := context.WithTimeout(ctx, daemonCreatorTerminalObservationBudget)
			defer stop()
			return op.owner.CompleteCreatorAfterExit(native, true)
		})
	}()
	t.Cleanup(func() {
		// If the assertion failed before release, the real owner's
		// canceled-before-entry outcome lets fixture teardown take custody.
		cancel()
		select {
		case <-finished:
		case <-time.After(daemonCreatorTerminalObservationBudget):
			t.Error("held original terminal action did not finish")
			<-finished
		}
	})
	select {
	case <-entered:
		return release
	case <-finished:
		t.Fatal("original terminal attempt completed before entering the fixture hold")
	case <-wait.Done():
		t.Fatal("original terminal attempt never reached the fixture hold")
	}
	return release
}

func (f *ordinaryRuntimeCreatorFixture) awaitJoinedTerminal(t *testing.T, ctx context.Context, op *daemonCreatorOperation) {
	t.Helper()
	probe, stop := context.WithTimeout(ctx, daemonCreatorTerminalObservationBudget)
	defer stop()
	for {
		f.records.mu.Lock()
		attempt := op.terminalAttempt
		joined := attempt != nil && attempt.observedWaiter
		closed := op.terminal != nil || op.waiterDone
		f.records.mu.Unlock()
		if closed {
			t.Fatal("ordinary waiter finished while its original terminal action was held")
		}
		if joined {
			return
		}
		if err := waitForNextTargetSettlementProbe(probe); err != nil {
			t.Fatal("ordinary exit waiter did not join the held original terminal action")
		}
	}
}

func observeOrdinaryRuntimeGoplsMember(t *testing.T, ctx context.Context, op *daemonCreatorOperation, gopls string) func() {
	t.Helper()
	observe, cancel := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	source, err := op.owner.OriginalMemberSource(observe)
	if err != nil {
		t.Fatalf("ordinary original member source is unavailable (%s)", ordinaryJobObservationStatus(err, op.pid))
	}
	members, observeErr := source.ObserveOriginalMembers(observe)
	for changes := 0; observeErr != nil; changes++ {
		if members == nil {
			t.Fatalf("ordinary Job acquisition produced no observation (%s, earlier cohort changes=%d)", ordinaryJobObservationStatus(observeErr, op.pid), changes)
		}
		closed, closeErr := members.CloseObserved()
		if closeErr != nil || closed == nil || closed.Validate(source) != nil {
			t.Fatal("failed ordinary Job acquisition did not prove release of its query resources")
		}
		view := members.Snapshot()
		if members.ClosedMembershipChange(source) != closed {
			t.Fatalf("ordinary Job acquisition failed (%s, complete=%t, primary error=%t, active=%d/%d, total=%d/%d, rows=%d)",
				ordinaryJobObservationStatus(observeErr, op.pid), view.Complete, view.PrimaryError != nil, view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows))
		}
		t.Logf("ordinary Job acquisition observed a cohort change and released its query resources (%s, active=%d/%d, total=%d/%d, rows=%d)",
			ordinaryJobObservationStatus(observeErr, op.pid), view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows))
		if err := waitForNextTargetSettlementProbe(observe); err != nil {
			t.Fatalf("ordinary Job acquisition exhausted its wait after %d proved cohort changes (%s)", changes+1, ordinaryJobObservationStatus(err, op.pid))
		}
		members, observeErr = source.ObserveOriginalMembers(observe)
	}
	if members == nil {
		t.Fatal("ordinary Job acquisition succeeded without an observation")
	}
	closeMembers := sync.OnceFunc(func() {
		closed, closeErr := members.CloseObserved()
		if closeErr != nil || closed == nil || closed.Validate(source) != nil {
			t.Error("ordinary Job member observation could not release its query resources")
		}
	})
	t.Cleanup(closeMembers)
	view := members.Snapshot()
	if err := members.ValidateSource(observe, source); err != nil {
		t.Fatalf("ordinary Job source revalidation failed (%s, active=%d/%d, total=%d/%d, rows=%d)",
			ordinaryJobObservationStatus(err, op.pid), view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows))
	}
	if !view.Complete || view.PreActive != view.PostActive || view.PreTotal != view.PostTotal || view.PostActive != uint32(len(view.Rows)) {
		t.Fatalf("ordinary Job acquisition returned an incomplete cohort (complete=%t, active=%d/%d, total=%d/%d, rows=%d)",
			view.Complete, view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows))
	}
	if err := members.MatchOwnerPID(observe, uint32(op.pid)); err != nil {
		t.Fatalf("ordinary Job wrapper membership failed (%s, active=%d, total=%d)",
			ordinaryJobObservationStatus(err, op.pid), view.PostActive, view.PostTotal)
	}
	var liveMembers, unreadable, goplsImages, goplsIdentities int
	var lastReadErr, lastMatchErr error
	for _, row := range view.Rows {
		if row.PID == uint32(op.pid) || !row.MembershipDefined || !row.IsMember || !row.LiveDefined || !row.Live {
			continue
		}
		liveMembers++
		current, err := process.ObservePIDHandleIdentity(observe, int(row.PID))
		if err != nil || current.ConfirmedAbsent {
			unreadable++
			if err != nil {
				lastReadErr = err
			}
			continue
		}
		path := current.Identity.ExecutablePath
		if !samePath(path, gopls) {
			continue
		}
		goplsImages++
		birth := windows.Filetime{HighDateTime: uint32(row.NativeBirthFILETIME >> 32), LowDateTime: uint32(row.NativeBirthFILETIME)}
		digest := sha256.Sum256([]byte(path))
		if !current.Identity.StartedAt.Equal(time.Unix(0, birth.Nanoseconds()).UTC()) || hex.EncodeToString(digest[:]) != row.ImagePathSHA256 {
			continue
		}
		goplsIdentities++
		lastMatchErr = members.MatchOwnerPID(observe, row.PID)
		if lastMatchErr == nil {
			return closeMembers
		}
	}
	t.Fatalf("gopls membership proof failed (other live members=%d, unreadable or exited=%d, gopls images=%d, exact gopls identities=%d, last read error=%s, last membership error=%s)",
		liveMembers, unreadable, goplsImages, goplsIdentities, ordinaryJobObservationStatus(lastReadErr, 0), ordinaryJobObservationStatus(lastMatchErr, op.pid))
	return closeMembers
}

func ordinaryJobObservationStatus(err error, originalRootPID int) string {
	var status string
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		status = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		status = "deadline exceeded"
	case errors.Is(err, process.ErrOriginalMemberObservationBusy):
		status = "observation busy"
	}
	role, heldState := process.OriginalJobMemberImageFailure(err, originalRootPID)
	if status != "" && role == "" && heldState == "" {
		return status
	}
	if stage, code, hasCode := process.PIDHandleObservationFailure(err); stage != "" {
		if hasCode {
			stage += " code " + strconv.FormatUint(uint64(code), 10)
		}
		if role != "" {
			stage += ", role=" + role
		}
		if heldState != "" {
			stage += ", same held handle=" + heldState
		}
		if status != "" {
			stage += ", " + status
		}
		return stage
	}
	// Native errors can contain private observation values. Report only fixed categories.
	switch err.Error() {
	case "original Job membership changed during acquisition":
		return "cohort changed during acquisition"
	case "original Job accounting changed", "original Job member set changed", "original membership changed during revalidation":
		return "cohort changed during revalidation"
	case "same held original member identity changed":
		return "held identity changed"
	case "TCP owner is not a retained live original member":
		return "target is outside retained live membership"
	default:
		return "unclassified"
	}
}

func setupOrdinaryRuntimeFixtureEnvironment(t *testing.T, state, goExe string) {
	t.Helper()
	temp := os.TempDir()
	profile := apitest.HardenedDir(t, filepath.Join(state, cliProjectProxyProfile))
	apitest.HardenedDir(t, filepath.Join(profile, "mcp-local-hub"))
	nativeAutomaticCreatorFixtureGo(t, profile)
	// The child checks that the state root is below the test runner's
	// private temp directory before starting the real command.
	for key, value := range map[string]string{
		"MCPHUB_STATE_DIR_OVERRIDE": state, "TEMP": temp, "TMP": temp, "TMPDIR": temp,
		"USERPROFILE": profile, "GOROOT": filepath.Dir(filepath.Dir(goExe)), "GOTMPDIR": profile,
		"GOPACKAGESDRIVER": "off", "GONOPROXY": "none", "GOPRIVATE": "", "GOVCS": "*:off",
	} {
		t.Setenv(key, value)
	}
}

func seedOrdinaryRuntimeFixture(t *testing.T, state, registryPath, module string, port int) api.WorkspaceEntry {
	t.Helper()
	project := filepath.Join(state, "a")
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module "+module+"\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "package fixture\n\nconst " + ordinaryRuntimeFixtureSymbol + " = 1\n"
	if err := os.WriteFile(filepath.Join(project, "fixture.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := api.ResolveProjectOriginDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	row := api.WorkspaceEntry{
		WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: selector,
		Language: "go", Backend: "gopls-mcp", Port: port, LSPRegistrationID: "ordinary-restart-fixture",
		Lifecycle: api.LifecycleConfigured,
	}
	row.TaskName = api.LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
	reg := api.NewRegistry(registryPath)
	unlock, err := reg.Lock()
	if err != nil {
		t.Fatal(err)
	}
	err = reg.PutLSP(row)
	if err == nil {
		err = reg.Save()
	}
	if err := errors.Join(err, unlock()); err != nil {
		t.Fatal(err)
	}
	return row
}

func readOrdinaryRuntimeFixtureRow(t *testing.T, path string, requested api.WorkspaceEntry) (api.WorkspaceEntry, []byte) {
	t.Helper()
	reg := api.NewRegistry(path)
	unlock, err := reg.Lock()
	if err != nil {
		t.Fatal(err)
	}
	loadErr := reg.Load()
	raw, readErr := api.ReadStateFileInodeAnchored(path)
	if err := errors.Join(loadErr, readErr, unlock()); err != nil {
		t.Fatal(err)
	}
	row, found := reg.Get(requested.WorkspaceKey, requested.Language)
	if !found || len(reg.Workspaces) != 1 || row.LSPRegistrationID != requested.LSPRegistrationID ||
		row.ProjectSelector != requested.ProjectSelector || row.WorkspacePath != requested.WorkspacePath {
		t.Fatal("ordinary runtime fixture registration changed")
	}
	return row, raw
}

func requireOrdinaryRuntimeAdmissionBlocked(t *testing.T, registryPath, intentPath string, descriptor api.SupervisorDaemon, row api.WorkspaceEntry) {
	t.Helper()
	err := func() (err error) {
		reg := api.NewRegistry(registryPath)
		unlock, err := reg.Lock()
		if err != nil {
			return err
		}
		defer api.ReleaseAndJoin(&err, unlock, "verify blocked ordinary proxy startup")
		if err := reg.Load(); err != nil {
			return err
		}
		entry, found := reg.Get(row.WorkspaceKey, row.Language)
		if !found || entry.LSPRuntimeEpoch != row.LSPRuntimeEpoch {
			return errors.New("retained runtime epoch changed before restart admission")
		}
		_, err = reg.AdmitLSPProxyStartupLocked(entry)
		return err
	}()
	if !errors.Is(err, api.ErrLSPRuntimeAdmissionBlocked) {
		t.Fatalf("startup did not refuse the owned pre-closure epoch: %v", err)
	}
	port, err := api.ReallocateDynamicPoolPort(registryPath, intentPath, descriptor)
	if port != 0 || !errors.Is(err, api.ErrLSPRuntimeAdmissionBlocked) {
		t.Fatalf("port reallocation did not refuse the same owned epoch: %v", err)
	}
}

func writeOrdinaryRuntimeFixturePermit(t *testing.T, state, name, nonce string) {
	t.Helper()
	if err := api.WriteStateFileBytesAtomic(filepath.Join(state, name), []byte(nonce)); err != nil {
		t.Fatal(err)
	}
}

func requireOrdinaryRuntimeTool(t *testing.T, ctx context.Context, port int, module string) {
	t.Helper()
	requireOrdinaryRuntimeToolText(t, ctx, port, "go_workspace", map[string]any{}, "(module "+module+")")
}

func requireOrdinaryRuntimePackageAPI(t *testing.T, ctx context.Context, port int, module string) {
	t.Helper()
	requireOrdinaryRuntimeToolText(t, ctx, port, "go_package_api", map[string]any{
		"packagePaths": []string{module},
	}, ordinaryRuntimeFixtureSymbol)
}

func requireOrdinaryRuntimeToolText(t *testing.T, ctx context.Context, port int, tool string, arguments map[string]any, expectedText string) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	address := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/mcp"
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": arguments},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(wait, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, api.SupervisorIPCResponseMaxBytes))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("ordinary %s did not return a response: status=%d err=%v", tool, resp.StatusCode, err)
	}
	var rpc daemon.JSONRPCResponse
	if err := json.Unmarshal(raw, &rpc); err != nil || rpc.Error != nil || string(rpc.ID) != "1" {
		t.Fatalf("ordinary %s did not return the expected successful RPC", tool)
	}
	var result struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	if err := json.Unmarshal(rpc.Result, &result); err == nil && !result.IsError {
		for _, content := range result.Content {
			if content.Type == "text" && strings.Contains(content.Text, expectedText) {
				return
			}
		}
	}
	t.Fatalf("ordinary %s did not return the expected fixture text", tool)
}
