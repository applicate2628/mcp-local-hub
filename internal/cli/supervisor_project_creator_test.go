package cli

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
)

type projectCreatorFixture struct {
	base    *automaticReservationFixture
	records *daemonCreatorRecords
	owner   api.SupervisorLockOwner
}

func newProjectCreatorFixture(t *testing.T) *projectCreatorFixture {
	t.Helper()
	base := newAutomaticReservationFixture(t)
	lock, err := api.AcquireSupervisorLock(filepath.Join(filepath.Dir(base.intentPath), "supervisor.lock"))
	if err != nil {
		t.Fatalf("acquire private Supervisor ownership: %v", err)
	}
	t.Cleanup(func() {
		base.controller.projectDemandWorkers.join()
		lock.Release()
	})
	records := &daemonCreatorRecords{projectDemand: &base.controller.projectDemand, removalIntentPath: base.intentPath}
	base.controller.daemonCreators = records
	return &projectCreatorFixture{base: base, records: records, owner: lock.Owner()}
}

type projectCreatorAttempt struct {
	AttemptID string `yaml:"attempt_id"`
	Port      int    `yaml:"port"`
	Phase     string `yaml:"phase"`
	Launch    struct {
		Owner             api.SupervisorLockOwner `yaml:"supervisor"`
		CreatorGeneration uint64                  `yaml:"creator_generation"`
	} `yaml:"launch"`
}

func (f *projectCreatorFixture) attempt(index int) (projectCreatorAttempt, error) {
	var file struct {
		Projects []struct {
			Definition struct {
				Selector string `yaml:"selector"`
			} `yaml:"definition"`
			Published bool                   `yaml:"published"`
			Attempt   *projectCreatorAttempt `yaml:"attempt"`
		} `yaml:"projects"`
	}
	data, err := api.ReadStateFileInodeAnchoredWithAuditSink(f.base.registryPath+".project-demand.yaml", nil)
	if err != nil {
		return projectCreatorAttempt{}, err
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return projectCreatorAttempt{}, err
	}
	var found projectCreatorAttempt
	for _, row := range file.Projects {
		if row.Published {
			return projectCreatorAttempt{}, errors.New("controlled creator published a project binding")
		}
		if row.Definition.Selector == f.base.projects[index].Selector && row.Attempt != nil {
			if found.AttemptID != "" {
				return projectCreatorAttempt{}, errors.New("private registry has multiple attempts for one project")
			}
			found = *row.Attempt
		}
	}
	return found, nil
}

func (f *projectCreatorFixture) latestTicket(index int) *automaticCreatorTicket {
	task := canonicalSupervisorTaskName(f.base.task(index))
	f.records.mu.Lock()
	defer f.records.mu.Unlock()
	for i := len(f.records.operations) - 1; i >= 0; i-- {
		operation := f.records.operations[i]
		if canonicalSupervisorTaskName(operation.task) == task {
			return operation.projectLaunch
		}
	}
	return nil
}

func (f *projectCreatorFixture) open(ctx context.Context, index int, currentRoute func() error, starter startPreparedDaemon) <-chan automaticReservationResult {
	result := make(chan automaticReservationResult, 1)
	go func() {
		request := api.AutomaticProjectRequest{Project: f.base.projects[index]}
		controller := f.base.controller
		start := func(ctx context.Context, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, activation *projectDemandActivation) error {
			return controller.startAutomaticCreator(ctx, f.base.registry, f.owner, reservation, descriptor, activation, starter)
		}
		claim, err := controller.openReservedAutomaticProject(ctx, request, f.base.peer, currentRoute, f.base.registry, f.base.resolver, f.base.command, start)
		result <- automaticReservationResult{claim: claim, err: err}
	}()
	return result
}

func (f *projectCreatorFixture) checkDispatch(t *testing.T, index int, ticket *automaticCreatorTicket) projectCreatorAttempt {
	t.Helper()
	if ticket == nil || ticket.operation == nil || ticket.accounted == nil {
		t.Fatal("fixture creator did not expose its original accounting ticket")
	}
	attempt, err := f.attempt(index)
	if err != nil || attempt.AttemptID == "" || attempt.Phase != "dispatched" ||
		attempt.Launch.Owner != f.owner || attempt.Launch.CreatorGeneration != ticket.operation.id || attempt.Port != ticket.descriptor.Port {
		t.Fatalf("private registry did not dispatch the exact original creator: %v", err)
	}
	return attempt
}

func (f *projectCreatorFixture) startSibling(t *testing.T) projectCreatorAttempt {
	t.Helper()
	var starts atomic.Int32
	result := f.open(t.Context(), 1, func() error { return nil }, func(context.Context, api.SupervisorDaemon, *daemonCreatorOperation) error {
		starts.Add(1)
		// Without native readiness proof, a nil starter result cannot
		// acknowledge a hold, even when its FIFO accounting completes.
		return nil
	})
	if r := receiveAutomaticReservation(t, result); r.claim != nil || r.err == nil || starts.Load() != 1 {
		t.Fatalf("sibling did not progress without granting unproved readiness: %v", r.err)
	}
	ticket := f.latestTicket(1)
	attempt := f.checkDispatch(t, 1, ticket)
	receiveAutomaticReservation(t, ticket.accounted)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.base.controller.waitForControllerBarrier(ctx); err != nil {
		t.Fatalf("sibling's FIFO did not progress while project A was paused: %v", err)
	}
	return attempt
}

func TestProjectCreatorCancellationAtPreparedEntry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		afterEntry bool
	}{
		{name: "before entry"},
		{name: "after entry", afterEntry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newProjectCreatorFixture(t)
				blocked := make(chan *automaticCreatorTicket, 1)
				gate := make(chan struct{})
				resume := sync.OnceFunc(func() { close(gate) })
				defer resume()
				var paused atomic.Bool
				var starts atomic.Int32
				entryErr := errors.New("controlled starter supplied no native creation proof")
				currentRoute := func() error {
					if tc.afterEntry || paused.Load() {
						return nil
					}
					ticket := f.latestTicket(0)
					if ticket == nil {
						return nil
					}
					attempt, err := f.attempt(0)
					if err != nil {
						return err
					}
					if attempt.Phase == "dispatched" && paused.CompareAndSwap(false, true) {
						blocked <- ticket
						<-gate
					}
					return nil
				}
				starter := func(_ context.Context, _ api.SupervisorDaemon, operation *daemonCreatorOperation) error {
					starts.Add(1)
					if tc.afterEntry {
						ticket := f.latestTicket(0)
						if ticket == nil || ticket.operation != operation {
							return errors.New("prepared callback received a different creator ticket")
						}
						blocked <- ticket
						<-gate
					}
					return entryErr
				}
				caller, cancel := context.WithCancel(t.Context())
				defer cancel()
				first := f.open(caller, 0, currentRoute, starter)
				var ticket *automaticCreatorTicket
				select {
				case ticket = <-blocked:
				case r := <-first:
					t.Fatalf("automatic creator returned before the controlled boundary: %v", r.err)
				case <-time.After(5 * time.Second):
					t.Fatal("automatic creator did not reach the controlled boundary")
				}
				a := f.checkDispatch(t, 0, ticket)
				b := f.startSibling(t)
				if a.AttemptID == b.AttemptID || a.Port == b.Port || a.Launch.CreatorGeneration == b.Launch.CreatorGeneration {
					t.Fatal("independent projects shared creator or port custody")
				}
				cancel()
				if r := receiveAutomaticReservation(t, first); r.claim != nil || !errors.Is(r.err, context.Canceled) {
					t.Fatalf("canceled caller retained a claim: %v", r.err)
				}
				resume()
				receiveAutomaticReservation(t, ticket.accounted)
				synctest.Wait()
				if tc.afterEntry {
					f.checkRetainedCreator(t, ticket, a, &starts)
				} else {
					f.checkUnenteredCreator(t, a, &starts)
				}
				if sibling, err := f.attempt(1); err != nil || sibling != b {
					t.Fatalf("canceling project A changed the sibling reservation: %v", err)
				}
				f.base.unchangedOrdinaryStores(t)
			})
		})
	}
}

func TestProjectCreatorKeepsAccountingPendingWhileLiveFIFOIsPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newProjectCreatorFixture(t)
		controller := f.base.controller
		starterEntered := make(chan *daemonCreatorOperation, 1)
		starterReturned := make(chan struct{})
		allowStarterReturn := make(chan struct{})
		returnStarter := sync.OnceFunc(func() { close(allowStarterReturn) })
		defer returnStarter()
		startErr := errors.New("controlled starter completed without native creation proof")
		result := f.open(t.Context(), 0, func() error { return nil }, func(ctx context.Context, _ api.SupervisorDaemon, op *daemonCreatorOperation) error {
			defer close(starterReturned)
			starterEntered <- op
			select {
			case <-allowStarterReturn:
				return startErr
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		operation := receiveAutomaticReservation(t, starterEntered)
		ticket := f.latestTicket(0)
		if ticket == nil || ticket.operation != operation || !ticket.starterEntered.Load() {
			t.Fatal("controlled starter did not enter after original FIFO admission")
		}
		dispatched := f.checkDispatch(t, 0, ticket)

		pausedBarrier := make(chan struct{})
		fifoPaused, allowFIFO := make(chan struct{}), make(chan struct{})
		resumeFIFO := sync.OnceFunc(func() { close(allowFIFO) })
		defer resumeFIFO()
		finishHandled := make(chan bool, 1)
		controller.eventLoop.RegisterHandler(func(event api.LoopEvent) {
			if event.Kind == evControllerBarrier && event.Body[controllerBarrierResultBodyKey] == pausedBarrier {
				close(fifoPaused)
				select {
				case <-allowFIFO:
				case <-controller.ctx.Done():
				}
			}
			if event.Kind == evAutomaticCreatorFinish {
				request, _ := event.Body[automaticCreatorLoopBodyKey].(*automaticCreatorLoopRequest)
				if request != nil && request.ticket == ticket {
					finishHandled <- request.claimed.Load() == projectDemandLaunchClaimed
				}
			}
		})
		if err := controller.eventLoop.PostCtx(t.Context(), api.LoopEvent{
			Kind: evControllerBarrier, Body: map[string]any{controllerBarrierResultBodyKey: pausedBarrier},
		}); err != nil {
			t.Fatal(err)
		}
		receiveAutomaticReservation(t, fifoPaused)
		returnStarter()
		receiveAutomaticReservation(t, starterReturned)
		synctest.Wait()
		// Only the bubble clock advances. Keep the FIFO parked through the
		// former finish timeout while the controller lifetime is still live.
		<-time.After(api.DefaultReconcileTimeout + time.Second)
		synctest.Wait()
		if controller.ctx.Err() != nil {
			t.Fatal("fixture controller stopped before FIFO accounting")
		}
		select {
		case <-ticket.accounted:
			t.Fatal("accounting ticket closed while its live FIFO was still paused")
		default:
		}
		if len(result) != 0 {
			t.Fatal("opening completed before FIFO accounting")
		}
		if f.checkDispatch(t, 0, ticket) != dispatched {
			t.Fatal("waiting for FIFO accounting changed the exact dispatch")
		}

		resumeFIFO()
		if !receiveAutomaticReservation(t, finishHandled) {
			t.Fatal("resumed FIFO did not claim the original finish request")
		}
		receiveAutomaticReservation(t, ticket.accounted)
		if outcome := receiveAutomaticReservation(t, result); outcome.claim != nil || !errors.Is(outcome.err, startErr) {
			t.Fatalf("accounted creator did not retain its original start failure: %v", outcome.err)
		}
		if f.checkDispatch(t, 0, ticket) != dispatched {
			t.Fatal("accounting replaced an uncertain dispatch without creator closure")
		}
		f.base.unchangedOrdinaryStores(t)
	})
}

func (f *projectCreatorFixture) checkUnenteredCreator(t *testing.T, original projectCreatorAttempt, starts *atomic.Int32) {
	t.Helper()
	attempt, err := f.attempt(0)
	ticket := f.latestTicket(0)
	f.records.mu.Lock()
	settledStart := ticket != nil && !ticket.operation.starting && ticket.operation.owner == nil && !ticket.operation.preparedEntered
	f.records.mu.Unlock()
	if err != nil || attempt != (projectCreatorAttempt{}) || starts.Load() != 0 || !settledStart ||
		f.base.controller.projectDemand.current(f.base.task(0)) != nil {
		t.Fatalf("known pre-entry refusal did not settle the exact creator and reservation: starts=%d err=%v", starts.Load(), err)
	}
	retryErr := errors.New("retry entered the controlled starter without native creation proof")
	retry := f.open(t.Context(), 0, func() error { return nil }, func(context.Context, api.SupervisorDaemon, *daemonCreatorOperation) error {
		starts.Add(1)
		return retryErr
	})
	if r := receiveAutomaticReservation(t, retry); r.claim != nil || !errors.Is(r.err, retryErr) || starts.Load() != 1 {
		t.Fatalf("settled reservation did not permit a fresh creator: %v", r.err)
	}
	replacement := f.latestTicket(0)
	current := f.checkDispatch(t, 0, replacement)
	receiveAutomaticReservation(t, replacement.accounted)
	if replacement == ticket || current.AttemptID == original.AttemptID || current.Launch.CreatorGeneration == original.Launch.CreatorGeneration {
		t.Fatal("retry reused settled creator or attempt identity")
	}
}

func (f *projectCreatorFixture) checkRetainedCreator(t *testing.T, ticket *automaticCreatorTicket, original projectCreatorAttempt, starts *atomic.Int32) {
	t.Helper()
	if current := f.checkDispatch(t, 0, ticket); current != original || starts.Load() != 1 {
		t.Fatal("cancellation after prepared entry changed the exact reserved creator")
	}
	retry := f.open(t.Context(), 0, func() error { return nil }, func(context.Context, api.SupervisorDaemon, *daemonCreatorOperation) error {
		starts.Add(1)
		return errors.New("uncertain creator was replayed")
	})
	if r := receiveAutomaticReservation(t, retry); r.claim != nil || r.err == nil || starts.Load() != 1 || f.latestTicket(0) != ticket {
		t.Fatalf("uncertain creator allowed another start or hold: %v", r.err)
	}
	ledger := &f.base.controller.projectDemand
	task := canonicalSupervisorTaskName(f.base.task(0))
	type generationSnapshot struct {
		generation *projectDemandGeneration
		phase      projectDemandPhase
		child      terminationExpectedTuple
		claims     int
	}
	snapshot := func() generationSnapshot {
		ledger.mu.Lock()
		defer ledger.mu.Unlock()
		g := ledger.byTask[task]
		if g == nil {
			return generationSnapshot{}
		}
		return generationSnapshot{g, g.phase, g.child, len(g.consumers) + len(g.operations)}
	}
	before := snapshot()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = f.base.controller.finishAutomaticCreator(ctx, ticket, errors.New("late duplicate controlled result"))
	if ctx.Err() != nil || snapshot() != before || f.latestTicket(0) != ticket ||
		f.checkDispatch(t, 0, ticket) != original {
		t.Fatal("late completion affected a settled FIFO ticket or its retained reservation")
	}
}
