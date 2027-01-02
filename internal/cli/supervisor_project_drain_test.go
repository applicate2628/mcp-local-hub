package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func boundProjectDrainFixture(t *testing.T, terminate terminationOutcomeFunc, launch bool) (*loopStaleExitHarness, *projectDemandDrain, terminationExpectedTuple) {
	t.Helper()
	h, claim, child := boundProjectDrainHeldFixture(t, terminate, launch)
	drain := claim.release()
	if drain == nil {
		t.Fatal("missing last-release ticket")
	}
	return h, drain, child
}

func boundProjectDrainHeldFixture(t *testing.T, terminate terminationOutcomeFunc, launch bool) (*loopStaleExitHarness, *projectDemandClaim, terminationExpectedTuple) {
	t.Helper()
	desc := demandProxyFixture(t, "drain", 9131)
	h := newLoopStaleExitHarness(t, desc.TaskName)
	h.ctrl.terminateOutcome = terminate
	h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{desc}})
	key, ok := projectDemandKeyFor(&desc)
	if !ok {
		t.Fatal("fixture has no bound project identity")
	}
	claim, activation, err := h.ctrl.projectDemand.acquireWithRoute(t.Context(), key, projectDemandOperation, func() error { return nil })
	if err != nil || activation == nil {
		t.Fatalf("fixture project acquisition: %v", err)
	}
	if launch {
		postDemandFixture(t, h, desc, activation)
	}
	if activation.complete(nil, false) != nil {
		t.Fatal("activation drained an operation that still holds the project")
	}
	child := terminationExpectedTupleForTask(h.tracker, key.taskName)
	if child.Valid != launch {
		t.Fatalf("fixture child = %+v, launched = %t", child, launch)
	}
	return h, claim, child
}

func boundProjectTestExit(kind api.SMEvent, child terminationExpectedTuple) api.LoopEvent {
	return api.LoopEvent{Kind: kind, TaskName: child.CanonicalTaskName, Body: map[string]any{
		"pid": child.PID, "pid_generation": child.PIDGeneration, "started_at": child.StartedAt,
	}}
}

func TestBoundProjectDrainWaitsForRealOriginalExit(t *testing.T) {
	terminated := make(chan terminationExpectedTuple, 1)
	h, drain, child := boundProjectDrainFixture(t, func(_ api.SupervisorDaemon, target terminationExpectedTuple) terminationOutcome {
		terminated <- target
		return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: target}
	}, true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- h.ctrl.drainBoundProject(ctx, drain) }()
	select {
	case target := <-terminated:
		if target != child {
			t.Fatalf("termination target = %+v, want %+v", target, child)
		}
	case <-ctx.Done():
		t.Fatal("drain did not dispatch termination")
	}
	if state, _ := h.ctrl.GetSMState(child.CanonicalTaskName); state != api.StExiting {
		t.Fatalf("state after selecting drain = %s", state)
	}
	h.tracker.MarkExited(child.CanonicalTaskName)
	h.post(boundProjectTestExit(evForeignTerminationExit, child))
	select {
	case err := <-finished:
		t.Fatalf("synthetic exit settled the owned drain: %v", err)
	default:
	}
	if h.ctrl.projectDemand.current(child.CanonicalTaskName) != drain.generation {
		t.Fatal("owned generation was released before its real wait event")
	}
	h.post(boundProjectTestExit(evOwnedChildWaitExit, child))
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("exact owned wait did not settle drain")
	}
	if state, _ := h.ctrl.GetSMState(child.CanonicalTaskName); state != api.StIdle || h.spawnCalls.Load() != 1 {
		t.Fatalf("drained task state = %s, launches = %d", state, h.spawnCalls.Load())
	}
	claim, activation, err := h.ctrl.projectDemand.acquire(ctx, drain.key(), projectDemandOperation)
	if err != nil || activation == nil {
		t.Fatalf("new generation was not admitted: %v", err)
	}
	defer func() {
		claim.release()
		activation.complete(errors.New("fixture did not launch a successor"), false)
	}()
	if err := h.ctrl.drainBoundProject(ctx, drain); err == nil {
		t.Fatal("stale drain ticket accepted")
	}
	if h.ctrl.projectDemand.current(child.CanonicalTaskName) != claim.generation || len(terminated) != 0 {
		t.Fatal("stale drain touched the successor")
	}
}

func TestBoundProjectDrainRefusesUnconfirmedTargets(t *testing.T) {
	for _, name := range []string{"unconfirmed startup", "removed descriptor", "replacement child", "canceled before dispatch"} {
		t.Run(name, func(t *testing.T) {
			terminated := make(chan terminationExpectedTuple, 1)
			h, drain, child := boundProjectDrainFixture(t, func(_ api.SupervisorDaemon, target terminationExpectedTuple) terminationOutcome {
				terminated <- target
				return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: target}
			}, name != "unconfirmed startup")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			task := drain.key().taskName
			var cause string
			switch name {
			case "unconfirmed startup":
				cause = "no confirmed child identity"
			case "removed descriptor":
				h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1})
				cause = "descriptor changed or is being removed"
			case "replacement child":
				h.tracker.MarkSpawned(task, child.PID, time.Now().UTC())
				cause = "child generation changed"
			case "canceled before dispatch":
				cancel()
				cause = context.Canceled.Error()
			}
			err := h.ctrl.drainBoundProject(ctx, drain)
			h.sync()
			if err == nil || !strings.Contains(err.Error(), cause) || len(terminated) != 0 {
				t.Fatalf("expected %q before termination, got %v with %d effects", cause, err, len(terminated))
			}
			if _, _, err := h.ctrl.projectDemand.acquire(t.Context(), drain.key(), projectDemandOperation); err == nil || !strings.Contains(err.Error(), cause) {
				t.Fatalf("uncertain generation did not fence new demand: %v", err)
			}
			if name != "replacement child" {
				return
			}
			successor := terminationExpectedTupleForTask(h.tracker, task)
			wrong := child
			wrong.StartedAt = "different birth time"
			h.post(boundProjectTestExit(evOwnedChildWaitExit, wrong))
			if h.ctrl.projectDemand.current(task) != drain.generation {
				t.Fatal("inexact late exit retired the retained drain")
			}
			h.post(boundProjectTestExit(evOwnedChildWaitExit, child))
			if h.ctrl.projectDemand.current(task) != nil || terminationExpectedTupleForTask(h.tracker, task) != successor {
				t.Fatal("exact old exit did not clear old custody while preserving successor identity")
			}
		})
	}
}

func TestBoundProjectDrainAutomaticUsesOnlyOriginalChildAndDescriptor(t *testing.T) {
	for _, name := range []string{"no ordinary intent", "replacement child", "wrong automatic descriptor", "pending removal"} {
		t.Run(name, func(t *testing.T) {
			type selection struct {
				desc  api.SupervisorDaemon
				child terminationExpectedTuple
			}
			selected := make(chan selection, 1)
			h, drain, child := boundProjectDrainFixture(t, func(desc api.SupervisorDaemon, expected terminationExpectedTuple) terminationOutcome {
				selected <- selection{desc, expected}
				return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: expected}
			}, true)
			task := child.CanonicalTaskName
			original, _ := h.ctrl.intentCache.LookupCanonical(task)
			if original == nil {
				t.Fatal("fixture has no descriptor for the original synthetic child")
			}
			captured := *original
			var refusal string
			switch name {
			case "no ordinary intent":
				h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1})
				if current, _ := h.ctrl.intentCache.LookupCanonical(task); current != nil {
					t.Fatal("fixture unexpectedly retained an ordinary intent row")
				}
			case "replacement child":
				h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1})
				h.tracker.MarkSpawned(task, child.PID, time.Now().UTC())
				refusal = "child generation changed"
			case "wrong automatic descriptor":
				// Leave the matching ordinary row in place to detect fallback.
				captured.Command += "-different"
				refusal = "descriptor changed or is being removed"
			case "pending removal":
				h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1})
				h.ctrl.pendingReap.Store(task, original)
				refusal = "descriptor changed or is being removed"
			}
			demand := &h.ctrl.projectDemand
			demand.mu.Lock()
			drain.generation.automatic = &projectDemandAutomaticBinding{descriptor: captured}
			demand.mu.Unlock()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if refusal != "" {
				err := h.ctrl.drainBoundProject(ctx, drain)
				h.sync()
				if err == nil || !strings.Contains(err.Error(), refusal) || len(selected) != 0 {
					t.Fatalf("expected %q with no termination selection, got %v with %d selections", refusal, err, len(selected))
				}
				return
			}

			finished := make(chan error, 1)
			go func() { finished <- h.ctrl.drainBoundProject(ctx, drain) }()
			select {
			case target := <-selected:
				key, ok := projectDemandKeyFor(&target.desc)
				if target.child != child || !ok || key != drain.key() || target.desc.Command != captured.Command {
					t.Fatal("drain did not select the exact original automatic child and descriptor")
				}
			case err := <-finished:
				t.Fatalf("automatic drain completed before selecting termination: %v", err)
			case <-ctx.Done():
				t.Fatal("automatic drain did not select termination")
			}
			h.tracker.MarkExited(task)
			h.post(boundProjectTestExit(evOwnedChildWaitExit, child))
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("exact automatic wait did not settle drain")
			}
			if err := h.ctrl.drainBoundProject(ctx, drain); err == nil || len(selected) != 0 {
				t.Fatal("stale automatic drain selected another termination")
			}
		})
	}
}

func TestBoundProjectDrainReportsAutomaticSettlementFailure(t *testing.T) {
	for _, name := range []string{"exit before release", "exit during drain", "exit after canceled drain"} {
		t.Run(name, func(t *testing.T) {
			settlementErr := errors.New("fixture: original reservation settlement failed")
			partialExit := errors.New("fixture: original termination was committed")
			terminated := make(chan terminationExpectedTuple, 1)
			h, claim, child := boundProjectDrainHeldFixture(t, func(_ api.SupervisorDaemon, target terminationExpectedTuple) terminationOutcome {
				terminated <- target
				return terminationOutcome{Kind: terminationOutcomeCommitted, Expected: target, Cause: partialExit}
			}, true)
			task := child.CanonicalTaskName
			original, _ := h.ctrl.intentCache.LookupCanonical(task)
			if original == nil {
				t.Fatal("fixture is missing the original descriptor")
			}
			h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1})
			g := claim.generation
			ticket := &automaticCreatorTicket{activation: &projectDemandActivation{generation: g}}
			g.owner.mu.Lock()
			g.automatic = &projectDemandAutomaticBinding{descriptor: *original}
			g.creator = ticket
			g.owner.mu.Unlock()
			postExit := func() {
				// The creator records its result before publishing the exact wait.
				ticket.closureErr = settlementErr
				h.tracker.MarkExited(task)
				h.post(boundProjectTestExit(evOwnedChildWaitExit, child))
			}
			if name == "exit before release" {
				postExit()
			}
			drain := claim.release()
			if drain == nil {
				t.Fatal("last automatic release dropped its settlement obligation")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if name == "exit before release" {
				if err := h.ctrl.drainBoundProject(ctx, drain); !errors.Is(err, settlementErr) || len(terminated) != 0 {
					t.Fatalf("already-observed exit = %v with %d termination selections", err, len(terminated))
				}
			} else {
				finished := make(chan error, 1)
				go func() { finished <- h.ctrl.drainBoundProject(ctx, drain) }()
				select {
				case got := <-terminated:
					if got != child {
						t.Fatal("drain selected a different child")
					}
				case <-ctx.Done():
					t.Fatal("drain did not reach the original child")
				}
				want := settlementErr
				lateExit := name == "exit after canceled drain"
				if lateExit {
					cancel()
					want = context.Canceled
				} else {
					postExit()
				}
				select {
				case err := <-finished:
					if !errors.Is(err, want) || (!lateExit && !errors.Is(err, partialExit)) {
						t.Fatalf("drain lost an original outcome: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("drain did not return")
				}
				if lateExit {
					postExit()
				}
			}
			g.owner.mu.Lock()
			retained := g.owner.byTask[task] == g && g.phase == projectDemandDrainFailed
			failure := g.drainErr
			g.owner.mu.Unlock()
			if !retained || !errors.Is(failure, settlementErr) {
				t.Fatalf("failed settlement lost its generation fence or cause: %v", failure)
			}
		})
	}
}
