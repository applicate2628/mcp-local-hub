package cli

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func projectEnrollmentTestBinding(t *testing.T) (api.SupervisorDaemon, api.WorkspaceEntry) {
	t.Helper()
	d, row := projectAcquireTestBinding(t)
	d.ProjectDemandSelector = row.ProjectSelector
	if !api.MatchProjectDemandBinding(row, d) {
		t.Fatal("enrollment fixture does not match projected selector")
	}
	return d, row
}

func TestSupervisorProjectEnrollmentRefreshesOnlyDraftAndJoinsCommittedRuntime(t *testing.T) {
	d, row := projectEnrollmentTestBinding(t)
	draft := row
	draft.ProjectSelector = ""
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		loop := api.NewEventLoop(16)
		var reads, launches atomic.Int32
		readStarted, continueRead := make(chan struct{}), make(chan struct{})
		shared := api.SupervisorDaemon{TaskName: `\shared`, Port: d.Port + 1, Command: "cached"}
		diskShared := shared
		diskShared.Command = "persisted"
		persisted := &api.SupervisorIntentFile{Version: 1, IntentGeneration: 3, Daemons: []api.SupervisorDaemon{d, diskShared}}
		c := &supervisorController{
			ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
			reapIntentReader: func() (*api.SupervisorIntentFile, error) {
				if reads.Add(1) == 1 {
					close(readStarted)
					<-continueRead
				}
				return persisted, nil
			},
			portOwnerFn: func(int) (int, bool, error) {
				if launches.Load() == 0 {
					return 0, false, nil
				}
				return 50001, true, nil
			},
			targetLivenessProbe: func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
				return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
			},
		}
		c.spawn = func(d api.SupervisorDaemon) error {
			launches.Add(1)
			c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
			return nil
		}
		c.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, IntentGeneration: 1})
		loop.RegisterHandler(c.handleLoopEvent)
		go loop.Run(ctx)
		type result struct {
			release func(context.Context) error
			err     error
		}
		finished := make(chan result, 1)
		lookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
		currentRoute := func() error { return nil }
		go func() {
			release, err := c.activateEnrolledProjectWithGuard(ctx, draft, d, lookup, currentRoute, projectAcquireTestGuard)
			finished <- result{release, err}
		}()
		<-readStarted
		c.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, IntentGeneration: 2, Daemons: []api.SupervisorDaemon{shared}})
		if err := c.waitForControllerBarrier(ctx); err != nil {
			t.Fatal(err)
		}
		close(continueRead)
		got := <-finished
		if got.err != nil || got.release == nil || launches.Load() != 1 {
			t.Fatalf("enrollment release=%t err=%v launches=%d", got.release != nil, got.err, launches.Load())
		}
		selected := c.intentCache.CurrentIntent()
		if selected.IntentGeneration != 2 || len(selected.Daemons) != 2 || selected.Daemons[0].Command != shared.Command || !api.SameLSPReallocationDescriptor(selected.Daemons[1], d) {
			t.Fatalf("exact refresh projected unrelated intent: %+v", selected)
		}
		noLaunch := func(context.Context, string, func() error) error {
			return errors.New("joining committed demand attempted launch")
		}
		untrusted := errors.New("current trust revoked")
		if release, err := c.activateEnrolledProjectWithGuard(ctx, row, d, func(context.Context) (api.WorkspaceEntry, error) {
			return api.WorkspaceEntry{}, untrusted
		}, currentRoute, noLaunch); release != nil || !errors.Is(err, untrusted) {
			t.Fatalf("committed demand bypassed current trust: release=%t, err=%v", release != nil, err)
		}
		replaced := d
		replaced.Command += "-replacement"
		if release, err := c.activateEnrolledProjectWithGuard(ctx, row, replaced, lookup, currentRoute, noLaunch); release != nil || err == nil {
			t.Fatalf("committed demand bypassed descriptor identity: release=%t, err=%v", release != nil, err)
		}
		joined, err := c.activateEnrolledProjectWithGuard(ctx, row, d, lookup, currentRoute, noLaunch)
		if err != nil || joined == nil || launches.Load() != 1 || c.intentCache.CurrentIntent() != selected {
			t.Fatalf("committed demand did not join its active generation: release=%t, err=%v, launches=%d", joined != nil, err, launches.Load())
		}
		if err := got.release(ctx); err != nil || c.projectDemand.current(d.TaskName) == nil {
			t.Fatalf("first release retired the committed join's generation: %v", err)
		}
		child := terminationExpectedTupleForTask(c.tracker, d.TaskName)
		c.tracker.MarkExited(d.TaskName)
		loop.Post(boundProjectTestExit(evOwnedChildWaitExit, child))
		if err := c.waitForControllerBarrier(ctx); err != nil {
			t.Fatal(err)
		}
		if err := joined(ctx); err != nil || c.projectDemand.current(d.TaskName) != nil {
			t.Fatalf("operation did not release its exact generation: %v", err)
		}
	})
}

func TestSupervisorProjectEnrollmentFailureWaitsForOwnedExitOrMarksUncertain(t *testing.T) {
	d, row := projectEnrollmentTestBinding(t)
	draft := row
	draft.ProjectSelector = ""
	for _, proven := range []bool{true, false} {
		name := "unconfirmed termination"
		if proven {
			name = "exact wait exit"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				waiter, cancelWaiter := context.WithCancel(ctx)
				defer cancelWaiter()
				probeStarted, finishProbe := make(chan struct{}), make(chan struct{})
				terminate := make(chan terminationExpectedTuple, 1)
				loop := api.NewEventLoop(16)
				persisted := &api.SupervisorIntentFile{Version: 1, IntentGeneration: 2, Daemons: []api.SupervisorDaemon{d}}
				c := &supervisorController{
					ctx: ctx, eventLoop: loop, intentCache: newIntentCache(), tracker: NewDaemonRuntimeTracker(),
					portOwnerFn:      func(int) (int, bool, error) { return 0, false, nil },
					reapIntentReader: func() (*api.SupervisorIntentFile, error) { return persisted, nil },
					targetLivenessProbe: func(context.Context, api.SupervisorDaemon, DaemonRuntimeEntry, time.Time) supervisorLivenessVerdict {
						close(probeStarted)
						<-finishProbe
						return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortOwnerMismatch}
					},
					terminateOutcome: func(_ api.SupervisorDaemon, target terminationExpectedTuple) terminationOutcome {
						terminate <- target
						if proven {
							return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: target}
						}
						return terminationOutcome{Kind: terminationOutcomeFailed, Expected: target}
					},
				}
				c.spawn = func(d api.SupervisorDaemon) error {
					c.tracker.MarkSpawned(d.TaskName, 50001, time.Now().UTC())
					return nil
				}
				c.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, IntentGeneration: 1})
				loop.RegisterHandler(c.handleLoopEvent)
				go loop.Run(ctx)
				finished := make(chan error, 1)
				go func() {
					lookup := func(context.Context) (api.WorkspaceEntry, error) { return row, nil }
					release, err := c.activateEnrolledProjectWithGuard(waiter, draft, d, lookup, func() error { return nil }, projectAcquireTestGuard)
					if release != nil {
						err = errors.Join(err, errors.New("canceled enrollment acquired an operation"))
					}
					finished <- err
				}()
				<-probeStarted
				cancelWaiter()
				synctest.Wait()
				returnedEarly := len(finished) != 0
				close(finishProbe)
				if returnedEarly {
					t.Fatal("activation admitted compensation during startup")
				}
				child := <-terminate
				if proven {
					synctest.Wait()
					if len(finished) != 0 {
						t.Fatal("termination result admitted compensation before child exit")
					}
					c.tracker.MarkExited(d.TaskName)
					loop.Post(boundProjectTestExit(evOwnedChildWaitExit, child))
				}
				err := <-finished
				if !errors.Is(err, context.Canceled) || errors.Is(err, api.ErrProjectEnrollmentActivationUncertain) == proven ||
					(c.projectDemand.current(d.TaskName) == nil) != proven {
					t.Fatalf("activation terminal err=%v, retained generation=%t", err, c.projectDemand.current(d.TaskName) != nil)
				}
			})
		})
	}
}
