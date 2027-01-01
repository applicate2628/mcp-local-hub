//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func TestProjectCreatorReadySharesListenerAndReactivates(t *testing.T) {
	f := newNativeReadyProjectFixture(t)
	c := f.controller
	project := f.projects[0]
	type hold struct {
		claim   *projectDemandClaim
		release func(context.Context) error
		cancel  context.CancelFunc
	}
	open := func(expectedRegistration string) hold {
		t.Helper()
		connection, stop := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
		t.Cleanup(stop)
		claim, err := c.openReservedAutomaticProject(connection, api.AutomaticProjectRequest{
			Project: project, ExpectedRegistrationID: expectedRegistration,
		}, f.peer, func() error { return nil }, f.registry, f.resolver, f.command, f.start)
		if err != nil || claim == nil {
			t.Fatalf("prepared listener did not produce a ready consumer hold: %v", err)
		}
		return hold{claim: claim, release: c.projectDemandRelease(claim), cancel: stop}
	}
	release := func(held hold) {
		t.Helper()
		held.cancel()
		wait, done := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
		defer done()
		if err := held.release(wait); err != nil {
			t.Fatalf("release native listener hold: %v", err)
		}
	}

	first := open("")
	initial := readNativeReadyProject(t, f, first.claim, 1)
	requireProjectDemandFixtureReply(t, f.ctx, initial.descriptor, initial.child)
	second := open(initial.registration)
	if second.claim == first.claim || second.claim.generation != first.claim.generation || f.starts.Load() != 1 {
		t.Fatal("two consumer holds did not share one prepared generation")
	}
	release(first)
	if f.terminations.Load() != 0 {
		t.Fatal("releasing one of two consumers terminated the listener")
	}
	requireProjectDemandFixtureReply(t, f.ctx, initial.descriptor, initial.child)
	release(second)
	requireNativeReadyProjectClosed(t, f, initial)
	if f.terminations.Load() != 1 {
		t.Fatal("last consumer did not terminate the first original listener exactly once")
	}

	reopened := open(initial.registration)
	current := readNativeReadyProject(t, f, reopened.claim, 2)
	if f.starts.Load() != 2 || current.registration != initial.registration ||
		current.attempt == initial.attempt || current.operation == initial.operation ||
		current.child.PIDGeneration <= initial.child.PIDGeneration || reopened.claim.generation == first.claim.generation {
		t.Fatal("reactivation did not keep the registration and acquire a fresh attempt and creator")
	}
	requireProjectDemandFixtureReply(t, f.ctx, current.descriptor, current.child)
	release(reopened)
	requireNativeReadyProjectClosed(t, f, current)
	if f.terminations.Load() != 2 {
		t.Fatal("reactivated listener did not terminate exactly once")
	}
	if dormant, _ := c.tracker.Get(f.task(1)); dormant.CurrentPID != 0 || dormant.PIDGeneration != 0 {
		t.Fatal("the second project acquired a process without demand")
	}
	f.unchangedOrdinaryStores(t)
}

type nativeReadyProject struct {
	descriptor   api.SupervisorDaemon
	operation    *daemonCreatorOperation
	child        terminationExpectedTuple
	registration string
	attempt      string
}

func readNativeReadyProject(t *testing.T, f *nativeReadyProjectFixture, claim *projectDemandClaim, wantOperations int) nativeReadyProject {
	t.Helper()
	g := claim.generation
	ledger := &f.controller.projectDemand
	ledger.mu.Lock()
	ticket, child := g.creator, g.child
	_, held := g.consumers[claim]
	ready := ledger.byTask[g.key.taskName] == g && held && g.phase == projectDemandReady && g.startErr == nil && !g.exited
	ledger.mu.Unlock()
	if !ready || ticket == nil || ticket.operation == nil || !child.Valid {
		t.Fatal("consumer was returned before its exact generation was ready")
	}
	select {
	case <-ticket.accounted:
	default:
		t.Fatal("consumer was returned before its creator was accounted")
	}
	f.records.mu.Lock()
	original := len(f.records.operations) == wantOperations && f.records.operations[wantOperations-1] == ticket.operation &&
		ticket.operation.owner != nil && ticket.operation.terminal == nil
	f.records.mu.Unlock()
	if !original {
		t.Fatal("ready generation did not retain the original native creator")
	}
	state, _ := f.controller.GetSMState(g.key.taskName)
	entry, _ := f.controller.tracker.Get(g.key.taskName)
	if state != api.StRunning || !matchesProjectDemandChild(entry, child) || entry.JobProtection == nil || !*entry.JobProtection {
		t.Fatal("FIFO did not publish readiness for the exact protected child")
	}
	d := ticket.descriptor
	stored := readNativeReadyRegistry(t, f.automaticReservationFixture)
	if stored.Registration != d.LSPRegistrationID || stored.Attempt == nil ||
		stored.Attempt.ID == "" || stored.Attempt.Phase != "confirmed" || stored.Attempt.Port != d.Port ||
		stored.Attempt.Launch.Creator != ticket.operation.id {
		t.Fatal("consumer was returned before the exact registry attempt was confirmed")
	}
	return nativeReadyProject{d, ticket.operation, child, stored.Registration, stored.Attempt.ID}
}

func requireNativeReadyProjectClosed(t *testing.T, f *nativeReadyProjectFixture, ready nativeReadyProject) {
	t.Helper()
	if received := receiveAutomaticReservation(t, f.fifoExits); received != ready.child {
		t.Fatal("FIFO did not receive the original child exit")
	}
	f.records.mu.Lock()
	terminal, err := ready.operation.terminal, ready.operation.terminalErr
	f.records.mu.Unlock()
	if err != nil || terminal == nil || terminal.Closure() == nil {
		t.Fatal("last release lacks the original creator's native closure")
	}
	native := terminal.Snapshot()
	job := native.Native
	if !native.Root.Known || native.Root.OriginalPID != ready.child.PID || native.Root.OriginalStartedAt != ready.child.StartedAt ||
		!native.CurrentMembersExited || !native.HandlesClosed || !job.MemberHandlesClosed ||
		!job.InitialAccountingKnown || job.InitialTotal < 1 || !job.FinalAccountingKnown ||
		job.FinalActive != 0 || job.FinalTotal != job.InitialTotal {
		t.Fatal("original Job did not account for a completed wait and zero remaining processes")
	}
	probe, done := context.WithTimeout(t.Context(), portGateProbeDeadline)
	defer done()
	if _, listening, err := api.LoopbackPortOwnerPIDContext(probe, ready.descriptor.Port); err != nil || listening {
		t.Fatalf("released listener port was not vacant: listening=%t err=%v", listening, err)
	}
	stored := readNativeReadyRegistry(t, f.automaticReservationFixture)
	if stored.Registration != ready.registration || stored.Attempt != nil {
		t.Fatal("last release did not preserve the definition and clear its attempt")
	}
}

type nativeReadyStoredProject struct {
	Registration string
	Attempt      *nativeReadyStoredAttempt
}

type nativeReadyStoredAttempt struct {
	ID     string `yaml:"attempt_id"`
	Phase  string `yaml:"phase"`
	Port   int    `yaml:"port"`
	Launch struct {
		Creator uint64 `yaml:"creator_generation"`
	} `yaml:"launch"`
}

func readNativeReadyRegistry(t *testing.T, f *automaticReservationFixture) nativeReadyStoredProject {
	t.Helper()
	var state struct {
		Projects []struct {
			Published  bool `yaml:"published"`
			Definition struct {
				Selector     string `yaml:"selector"`
				Language     string `yaml:"language"`
				Registration string `yaml:"registration_id"`
			} `yaml:"definition"`
			Attempt *nativeReadyStoredAttempt `yaml:"attempt"`
		} `yaml:"projects"`
	}
	if err := yaml.Unmarshal(readAutomaticReservationFile(t, f.registryPath+".project-demand.yaml"), &state); err != nil {
		t.Fatal("automatic registry could not be decoded for readback")
	}
	if len(state.Projects) != 1 || !state.Projects[0].Published ||
		state.Projects[0].Definition.Selector != f.projects[0].Selector ||
		state.Projects[0].Definition.Language != f.projects[0].Language {
		t.Fatal("automatic registry did not publish exactly the requested project")
	}
	row := state.Projects[0]
	return nativeReadyStoredProject{Registration: row.Definition.Registration, Attempt: row.Attempt}
}

func requireProjectDemandFixtureReply(t *testing.T, ctx context.Context, d api.SupervisorDaemon, child terminationExpectedTuple) {
	t.Helper()
	probe, done := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer done()
	pid, listening, err := api.LoopbackPortOwnerPIDContext(probe, d.Port)
	identity, identityErr := api.ObserveSupervisorProcessIdentityV1(child.PID)
	if err != nil || !listening || pid != child.PID || identityErr != nil ||
		identity.CreationTime != child.StartedAt || !strings.EqualFold(filepath.Clean(identity.ImagePath), filepath.Clean(d.Command)) {
		t.Fatal("loopback listener does not belong to the original protected process")
	}
	address := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(d.Port)) + "/fixture"
	request, err := http.NewRequestWithContext(probe, http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("request to the original fixture listener: %v", err)
	}
	const reply = "project-demand-listener\n"
	body, readErr := io.ReadAll(io.LimitReader(response.Body, int64(len(reply)+1)))
	if err := errors.Join(readErr, response.Body.Close()); err != nil || response.StatusCode != http.StatusOK || string(body) != reply {
		t.Fatalf("wrong response from fixture listener: code=%d err=%v", response.StatusCode, err)
	}
}

type nativeReadyProjectFixture struct {
	*automaticReservationFixture
	ctx          context.Context
	lock         *api.SupervisorLock
	records      *daemonCreatorRecords
	start        automaticReservationStart
	prepared     startPreparedDaemon
	starts       atomic.Int32
	terminations atomic.Int32
	fifoExits    <-chan terminationExpectedTuple
}

func newNativeReadyProjectFixture(t *testing.T) *nativeReadyProjectFixture {
	t.Helper()
	return newNativeReadyProjectFixtureWithCommand(t, func(_ *automaticReservationFixture, dir string) string {
		return buildProjectDemandListenerFixture(t, dir)
	})
}

func newNativeReadyProjectFixtureWithCommand(t *testing.T, command func(*automaticReservationFixture, string) string) *nativeReadyProjectFixture {
	t.Helper()
	regular := newAutomaticReservationFixture(t)
	dir := filepath.Dir(regular.intentPath)
	regular.command = command(regular, dir)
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

	c := regular.controller
	ctx, cancel := context.WithCancel(c.ctx)
	records := &daemonCreatorRecords{projectDemand: &c.projectDemand}
	c.daemonCreators = records
	c.events, c.statePath = events, filepath.Join(dir, "supervisor-state.json")
	crashes := make(chan crashEvent, 2)
	bridgeDone := make(chan struct{})
	task := canonicalSupervisorTaskName(regular.task(0))
	fifoExits := make(chan terminationExpectedTuple, 2)
	// The reservation fixture registers c.handleLoopEvent first. Observe
	// actual waits after that FIFO handler consumes them.
	c.eventLoop.RegisterHandler(func(e api.LoopEvent) {
		if e.Kind == evOwnedChildWaitExit && e.TaskName == task {
			fifoExits <- exitTuple(e)
		}
	})
	go func() {
		defer close(bridgeDone)
		runCrashEventBridge(ctx, crashes, c.eventLoop, events)
	}()
	workers := &fixtureSpawnWorkers{}
	t.Cleanup(func() {
		c.projectDemandWorkers.join()
		settleNativeReadyFixtureCreators(t, records)
		settleFixtureSpawnWorkers(t, workers, cancel)
		<-bridgeDone
	})
	f := &nativeReadyProjectFixture{automaticReservationFixture: regular, ctx: ctx, lock: lock, records: records, fifoExits: fifoExits}

	c.portOwnerFn = func(port int) (int, bool, error) {
		probe, done := context.WithTimeout(ctx, portGateProbeDeadline)
		defer done()
		return api.LoopbackPortOwnerPIDContext(probe, port)
	}
	probe := defaultSupervisorLivenessProbe()
	c.targetLivenessProbe = func(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		return targetSettlementLivenessWithContext(ctx, d, entry, now, probe, api.LoopbackPortOwnerPIDContext)
	}
	terminate := guardForceStopTermination(records, makeProductionTerminationOutcomeFn(events, nil, c.tracker, c.statePath))
	c.terminateOutcome = func(d api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
		if !expected.Valid || expected.CanonicalTaskName != task || !isNativeAutomaticCreatorFixtureCommand(f.command, d) {
			return terminationOutcome{Kind: terminationOutcomeFailed, Expected: expected, Cause: errors.New("termination was outside the listener fixture")}
		}
		f.terminations.Add(1)
		return terminate(d, expected)
	}
	c.terminate = func(d api.SupervisorDaemon) error {
		return c.terminateOutcome(d, terminationExpectedTupleForTask(c.tracker, d.TaskName)).legacyError()
	}
	prepared := makePreparedDaemonStarter(events, c.tracker, c.statePath, nil, "", crashes, ctx, nil, true, workers, records)
	f.prepared = prepared
	project := f.projects[0]
	f.start = func(ctx context.Context, r api.ProjectDemandReservation, d api.SupervisorDaemon, activation *projectDemandActivation) error {
		return c.startAutomaticCreator(ctx, f.registry, lock.Owner(), r, d, activation, func(ctx context.Context, exact api.SupervisorDaemon, operation *daemonCreatorOperation) error {
			if !isNativeAutomaticCreatorFixtureCommand(f.command, exact) || exact.Workspace != project.Directory ||
				canonicalSupervisorTaskName(exact.TaskName) != task {
				return errors.New("prepared launch was outside the listener fixture")
			}
			if f.starts.Add(1) > 2 {
				return errors.New("listener fixture received an unexpected replacement launch")
			}
			return prepared(ctx, exact, operation)
		})
	}
	return f
}

func settleNativeReadyFixtureCreators(t *testing.T, records *daemonCreatorRecords) {
	t.Helper()
	records.mu.Lock()
	operations := append([]*daemonCreatorOperation(nil), records.operations...)
	records.mu.Unlock()
	for _, operation := range operations {
		records.mu.Lock()
		owner := operation.owner
		closed := operation.terminal != nil && operation.terminal.Closure() != nil
		startupReleased := operation.startupReceipt && operation.startupDisposition.StartupResourcesReleased
		records.mu.Unlock()
		if owner == nil || closed || startupReleased {
			continue
		}
		cleanup, cancel := context.WithTimeout(context.Background(), daemonCreatorTerminalObservationBudget)
		terminal, err := records.completeTerminal(cleanup, operation, owner.TerminateCreatorAndWait)
		cancel()
		if err != nil || terminal == nil || terminal.Closure() == nil {
			t.Error("fixture could not settle original native creator resources")
		}
	}
}

func buildProjectDemandListenerFixture(t *testing.T, dir string) string {
	t.Helper()
	goCommand := nativeAutomaticCreatorFixtureGo(t, dir)
	source, err := filepath.Abs(filepath.Join("testdata", "project-demand-listener", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "project-demand-listener.exe")
	build, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(build, goCommand, "build", "-p=2", "-trimpath", "-o", output, source)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GO111MODULE=off", "GOOS=windows", "GOARCH="+runtime.GOARCH)
	process.NoConsole(cmd)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(fmt.Errorf("build isolated fixture listener: %w: %s", err, log))
	}
	return output
}
