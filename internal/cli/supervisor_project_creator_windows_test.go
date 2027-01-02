//go:build windows

package cli

import (
	"context"
	"debug/buildinfo"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
)

type nativeAutomaticCreatorWorkers struct {
	fixtureSpawnWorkers
	childClosed chan struct{}
	starts      atomic.Int32
}

func (w *nativeAutomaticCreatorWorkers) childStarted(child *os.Process) {
	w.fixtureSpawnWorkers.childStarted(child)
	w.starts.Add(1)
}

func (w *nativeAutomaticCreatorWorkers) childWaited(child *os.Process) {
	w.fixtureSpawnWorkers.childWaited(child)
	close(w.childClosed)
}

func TestProjectCreatorNativeFastExitWaitsForAccounting(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	dir := filepath.Dir(f.registryPath)
	f.command = nativeAutomaticCreatorFixtureGo(t, dir)
	lock, err := api.AcquireSupervisorLock(filepath.Join(dir, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	events, err := api.OpenSupervisorEventLog(filepath.Join(dir, "supervisor-events.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := events.Close(); err != nil {
			t.Error(err)
		}
	})

	c := f.controller
	ctx, cancel := context.WithTimeout(c.ctx, api.DefaultReconcileTimeout)
	records := &daemonCreatorRecords{projectDemand: &c.projectDemand}
	c.daemonCreators = records
	c.events, c.statePath = events, filepath.Join(dir, "supervisor-state.json")
	crashes := make(chan crashEvent, 1)
	bridgeDone := make(chan struct{})
	handled := make(chan api.LoopEvent, 1)
	task := canonicalSupervisorTaskName(f.task(0))
	c.eventLoop.RegisterHandler(func(e api.LoopEvent) {
		if e.Kind == evOwnedChildWaitExit && e.TaskName == task {
			handled <- e
		}
	})
	go func() {
		defer close(bridgeDone)
		runCrashEventBridge(ctx, crashes, c.eventLoop, events)
	}()
	workers := &nativeAutomaticCreatorWorkers{childClosed: make(chan struct{})}
	accountedAtPublication := make(chan bool, 1)
	workers.beforeEmit = func() {
		records.mu.Lock()
		var ticket *automaticCreatorTicket
		if len(records.operations) == 1 {
			ticket = records.operations[0].projectLaunch
		}
		records.mu.Unlock()
		if ticket == nil {
			accountedAtPublication <- false
			return
		}
		select {
		case <-ticket.accounted:
			accountedAtPublication <- true
		default:
			accountedAtPublication <- false
		}
	}
	allowReturn := make(chan struct{})
	continueStart := sync.OnceFunc(func() { close(allowReturn) })
	settled := false
	t.Cleanup(func() {
		if !settled {
			continueStart()
			cancel()
			c.projectDemandWorkers.join()
			settleFixtureSpawnWorkers(t, &workers.fixtureSpawnWorkers, cancel)
			<-bridgeDone
		}
	})
	prepared := makePreparedDaemonStarter(events, c.tracker, c.statePath, nil, "", crashes, ctx, nil, true, workers, records)

	type launch struct {
		operation   *daemonCreatorOperation
		reservation api.ProjectDemandReservation
		descriptor  api.SupervisorDaemon
	}
	started := make(chan launch, 1)
	var entries atomic.Int32
	result := f.begin(ctx, f.projects[0], func(ctx context.Context, reservation api.ProjectDemandReservation, d api.SupervisorDaemon, activation *projectDemandActivation) error {
		return c.startAutomaticCreator(ctx, f.registry, lock.Owner(), reservation, d, activation, func(ctx context.Context, exact api.SupervisorDaemon, operation *daemonCreatorOperation) error {
			if entries.Add(1) != 1 {
				return errors.New("the native fixture received a duplicate prepared start")
			}
			if !isNativeAutomaticCreatorFixtureCommand(f.command, exact) {
				return errors.New("the prepared test launch must only run the inert Go command")
			}
			if err := prepared(ctx, exact, operation); err != nil {
				return err
			}
			started <- launch{operation, reservation, exact}
			select {
			case <-allowReturn:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})
	var original launch
	select {
	case original = <-started:
	case early := <-result:
		t.Fatalf("opening finished before its native launch: %v", early.err)
	case <-ctx.Done():
		t.Fatalf("test canceled before native launch: %v", ctx.Err())
	}
	receiveAutomaticReservation(t, workers.childClosed)

	records.mu.Lock()
	op := original.operation
	ticket, terminal := op.projectLaunch, op.terminal
	rootExit := op.root
	pid, generation, startedAt := op.pid, op.generation, op.startedAt
	retained, operations := op.owner != nil, len(records.operations)
	records.mu.Unlock()
	if operations != 1 || !retained || ticket == nil || ticket.operation != op || ticket.accounted == nil || terminal == nil || terminal.Closure() == nil {
		t.Fatal("fast exit lacks an exact retained creator, accounting fence, or terminal closure")
	}
	native := terminal.Snapshot()
	job := native.Native
	rootBirth, birthErr := time.Parse(time.RFC3339Nano, native.Root.OriginalStartedAt)
	sameRoot := pid > 0 && rootExit.Known && native.Root.Known &&
		rootExit.OriginalPID == pid && native.Root.OriginalPID == pid &&
		birthErr == nil && !rootBirth.IsZero() && rootExit.OriginalStartedAt == native.Root.OriginalStartedAt
	if !sameRoot || rootExit.ExitCode != 2 || native.Root.ExitCode != 2 ||
		!job.OriginalRootWaitKnown || job.OriginalRootWaitResult != uint32(windows.WAIT_OBJECT_0) {
		t.Fatalf("original root exit was not proved: identity matches=%t, exit code=%d, wait known=%t result=%d",
			sameRoot, native.Root.ExitCode, job.OriginalRootWaitKnown, job.OriginalRootWaitResult)
	}
	// Job totals count lifetime members. The original root and single
	// prepared entry are accounted for independently.
	if !job.InitialAccountingKnown || job.InitialTotal < 1 || !job.FinalAccountingKnown ||
		job.FinalTotal != job.InitialTotal || job.FinalActive != 0 ||
		!native.CurrentMembersExited || !native.HandlesClosed || !job.MemberHandlesClosed {
		t.Fatalf("original Job did not prove closure: initial known=%t total=%d, final known=%t total=%d active=%d, members exited=%t, handles closed=%t member handles closed=%t",
			job.InitialAccountingKnown, job.InitialTotal, job.FinalAccountingKnown, job.FinalTotal, job.FinalActive,
			native.CurrentMembersExited, native.HandlesClosed, job.MemberHandlesClosed)
	}
	select {
	case <-ticket.accounted:
		t.Fatal("prepared child was accounted while its starter was held")
	default:
	}
	entry, found := c.tracker.Get(original.descriptor.TaskName)
	if !found || entry.CurrentPID != pid || entry.PIDGeneration != generation || !entry.StartedAt.Equal(startedAt) ||
		entry.JobProtection == nil || !*entry.JobProtection {
		t.Fatal("native waiter retired the original tracked generation before FIFO accounting")
	}
	stillDispatched := errors.New("exact in-flight attempt observed")
	project := f.projects[0]
	err = f.registry.WithProjectDemandReservation(ctx, project.Directory, project.Selector, project.Language, original.descriptor.LSPRegistrationID,
		func(observed api.ProjectDemandReservation, newlyReserved bool) error {
			if newlyReserved || !observed.SameAttempt(original.reservation) {
				return errors.New("native closure released the reservation before FIFO accounting")
			}
			return stillDispatched
		})
	if !errors.Is(err, stillDispatched) {
		t.Fatalf("did not observe the dispatched attempt before FIFO accounting: %v", err)
	}

	continueStart()
	opened := receiveAutomaticReservation(t, result)
	if opened.claim != nil || !errors.Is(opened.err, errAutomaticCreatorReadinessPending) {
		t.Fatalf("a short-lived child was treated as ready: %v", opened.err)
	}
	exit := receiveAutomaticReservation(t, handled)
	if !receiveAutomaticReservation(t, accountedAtPublication) {
		t.Fatal("native exit publication preceded FIFO accounting")
	}
	want := terminationExpectedTuple{CanonicalTaskName: task, PID: pid, PIDGeneration: generation, StartedAt: startedAt.UTC().Format(time.RFC3339Nano), Valid: true}
	if got := exitTuple(exit); got != want || exit.Body["exit_code"] != 2 {
		t.Fatalf("FIFO did not receive the original exit: identity matches=%t, expected exit code=%t", got == want, exit.Body["exit_code"] == 2)
	}
	c.projectDemandWorkers.join()
	settleFixtureSpawnWorkers(t, &workers.fixtureSpawnWorkers, cancel)
	<-bridgeDone
	settled = true

	records.mu.Lock()
	complete := len(records.operations) == 1 && op.complete && op.waiterDone && op.waiterErr == nil
	records.mu.Unlock()
	if !complete || entries.Load() != 1 {
		t.Fatalf("expected one prepared entry and a confirmed original terminal result: entries=%d complete=%t", entries.Load(), complete)
	}
	var replacement api.ProjectDemandReservation
	if err := f.registry.WithProjectDemandReservation(t.Context(), project.Directory, project.Selector, project.Language, "",
		func(observed api.ProjectDemandReservation, newlyReserved bool) error {
			if !newlyReserved || observed.SameAttempt(original.reservation) {
				return errors.New("native closure retained the original attempt")
			}
			replacement = observed
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.AbandonProjectDemandReservation(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	f.unchangedOrdinaryStores(t)
}

func TestProjectCreatorNativeRefusesTrustRevokedAtEntry(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	dir := filepath.Dir(f.registryPath)
	f.command = nativeAutomaticCreatorFixtureGo(t, dir)
	lock, err := api.AcquireSupervisorLock(filepath.Join(dir, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	events, err := api.OpenSupervisorEventLog(filepath.Join(dir, "supervisor-events.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := events.Close(); err != nil {
			t.Error(err)
		}
	})

	c := f.controller
	ctx, cancel := context.WithTimeout(c.ctx, api.DefaultReconcileTimeout)
	records := &daemonCreatorRecords{projectDemand: &c.projectDemand}
	c.daemonCreators = records
	c.events, c.statePath = events, filepath.Join(dir, "supervisor-state.json")
	crashes := make(chan crashEvent, 1)
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		runCrashEventBridge(ctx, crashes, c.eventLoop, events)
	}()
	workers := &nativeAutomaticCreatorWorkers{childClosed: make(chan struct{})}
	settle := sync.OnceFunc(func() {
		cancel()
		c.projectDemandWorkers.join()
		settleFixtureSpawnWorkers(t, &workers.fixtureSpawnWorkers, cancel)
		<-bridgeDone
	})
	t.Cleanup(settle)
	prepared := makePreparedDaemonStarter(events, c.tracker, c.statePath, nil, "", crashes, ctx, nil, true, workers, records)

	project := f.projects[0]
	type nativeEntry struct {
		operation   *daemonCreatorOperation
		reservation api.ProjectDemandReservation
		refusal     error
		trust       error
	}
	attempted := make(chan nativeEntry, 1)
	var entries atomic.Int32
	result := f.begin(ctx, project, func(ctx context.Context, reservation api.ProjectDemandReservation, d api.SupervisorDaemon, activation *projectDemandActivation) error {
		return c.startAutomaticCreator(ctx, f.registry, lock.Owner(), reservation, d, activation, func(ctx context.Context, exact api.SupervisorDaemon, operation *daemonCreatorOperation) error {
			if entries.Add(1) != 1 || !isNativeAutomaticCreatorFixtureCommand(f.command, exact) {
				return errors.New("unexpected prepared start in the trust revocation fixture")
			}
			// The worker has already checked trust and admitted this ticket.
			// Revoke the project through the real trust owner before native entry.
			if err := api.RemoveDefaultTrustedRoot(project.Directory); err != nil {
				return err
			}
			trustErr := api.CheckProjectDemandTrust(project.Directory)
			if trustErr == nil {
				return errors.New("fixture project remained trusted after revocation")
			}
			nativeErr := prepared(ctx, exact, operation)
			attempted <- nativeEntry{operation: operation, reservation: reservation, refusal: nativeErr, trust: trustErr}
			return nativeErr
		})
	})
	opened := receiveAutomaticReservation(t, result)
	settle()
	if opened.claim != nil || opened.err == nil || errors.Is(opened.err, errAutomaticCreatorReadinessPending) {
		t.Fatalf("native entry did not refuse the revoked request: claim=%t error=%t readiness pending=%t",
			opened.claim != nil, opened.err != nil, errors.Is(opened.err, errAutomaticCreatorReadinessPending))
	}
	var entry nativeEntry
	select {
	case entry = <-attempted:
	default:
		t.Fatal("the request failed before reaching native entry with revoked trust")
	}
	if entry.refusal == nil || !errors.Is(entry.refusal, entry.trust) || !errors.Is(opened.err, entry.trust) {
		t.Fatal("native entry did not report the current trust owner's refusal")
	}

	records.mu.Lock()
	op := entry.operation
	ticket := op.projectLaunch
	noChild := len(records.operations) == 1 && records.operations[0] == op && !op.starting &&
		op.owner == nil && op.pid == 0 && op.generation == 0 && !op.root.Known && op.terminal == nil
	records.mu.Unlock()
	if !noChild || entries.Load() != 1 || workers.starts.Load() != 0 || ticket == nil || ticket.operation != op {
		t.Fatal("revoked native entry did not settle its original operation without creating a child")
	}
	select {
	case <-ticket.accounted:
	default:
		t.Fatal("refused native entry left its accounting fence open")
	}
	if row, _ := c.tracker.Get(f.task(0)); row.CurrentPID != 0 || row.OrphanPID != 0 || row.PIDGeneration != 0 {
		t.Fatal("revoked native entry accounted for a process")
	}

	if err := api.BlessDefaultTrustedRoot(project.Directory); err != nil {
		t.Fatal(err)
	}
	var retry api.ProjectDemandReservation
	if err := f.registry.WithProjectDemandReservation(t.Context(), project.Directory, project.Selector, project.Language, "",
		func(observed api.ProjectDemandReservation, newlyReserved bool) error {
			if !newlyReserved || observed.SameAttempt(entry.reservation) {
				return errors.New("refused native entry left its original reservation in place")
			}
			retry = observed
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.AbandonProjectDemandReservation(t.Context(), retry); err != nil {
		t.Fatal(err)
	}
	f.unchangedOrdinaryStores(t)
}

func isNativeAutomaticCreatorFixtureCommand(command string, d api.SupervisorDaemon) bool {
	return d.Command == command && len(d.Args) >= 2 && d.Args[0] == "daemon" && d.Args[1] == "workspace-proxy"
}

func nativeAutomaticCreatorFixtureGo(t *testing.T, dir string) string {
	t.Helper()
	root := runtime.GOROOT()
	command := filepath.Join(root, "bin", "go.exe")
	if !filepath.IsAbs(command) {
		t.Fatal("the fixture requires an absolute Go distribution root")
	}
	info, err := buildinfo.ReadFile(command)
	if err != nil || info.Path != "cmd/go" {
		t.Fatalf("the fixture requires the Go command executable: %v", err)
	}
	telemetry := filepath.Join(dir, "go-telemetry")
	if err := os.Mkdir(telemetry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"APPDATA": dir, "LOCALAPPDATA": dir, "TEMP": dir, "TMP": dir,
		"GOROOT": root, "GOTOOLCHAIN": "local", "GOENV": "off", "GOFLAGS": "",
		"GOCACHE": filepath.Join(dir, "go-build"), "GOPATH": filepath.Join(dir, "go-path"),
		"GOPROXY": "off", "GOSUMDB": "off", "GOWORK": "off",
		"TEST_TELEMETRY_DIR": telemetry, "GO_TELEMETRY_CHILD": "", "GO_TELEMETRY_CHILD_UPLOAD": "",
	} {
		t.Setenv(key, value)
	}
	return command
}
