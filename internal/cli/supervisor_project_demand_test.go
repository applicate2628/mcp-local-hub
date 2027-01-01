package cli

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestProjectDemandCoalescesAndDrainsLastHold(t *testing.T) {
	var demand projectDemand
	a := projectDemandKey{"clangd-project-root-a", "registration-a"}
	b := projectDemandKey{"clangd-project-root-b", "registration-b"}
	if demand.wanted(a) || demand.wanted(b) {
		t.Fatal("zero-value demand wanted an inactive project")
	}

	var results [2]projectDemandTestResult
	var acquired sync.WaitGroup
	begin := make(chan struct{})
	for i := range results {
		acquired.Go(func() {
			<-begin
			results[i].claim, results[i].activation, results[i].err = demand.acquire(t.Context(), a, projectDemandConsumer)
		})
	}
	close(begin)
	acquired.Wait()
	first, second := results[0], results[1]
	if first.activation == nil {
		first, second = second, first
	}
	if first.err != nil || second.err != nil || first.claim == nil || second.claim == nil ||
		first.activation == nil || second.activation != nil || first.activation.key() != a {
		t.Fatalf("two acquires did not share one activation: %+v %+v", first, second)
	}
	if !demand.wanted(a) || demand.wanted(b) {
		t.Fatal("demand was not exclusive to the selected project during startup")
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := first.claim.wait(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled activation wait = %v", err)
	}
	if drain := first.claim.release(); drain != nil || !demand.wanted(a) {
		t.Fatal("canceling the activation winner affected the second consumer")
	}
	if drain := first.activation.complete(nil, false); drain != nil {
		t.Fatal("activation drained while a consumer still held it")
	}
	if err := second.claim.wait(t.Context()); err != nil {
		t.Fatalf("second consumer failed after first consumer canceled: %v", err)
	}

	operation, activation, err := demand.acquire(t.Context(), a, projectDemandOperation)
	if err != nil || activation != nil || operation == nil {
		t.Fatalf("operation should join the ready generation: activation=%v err=%v", activation, err)
	}
	other, otherActivation, err := demand.acquire(t.Context(), b, projectDemandOperation)
	if err != nil || otherActivation == nil || other == nil || otherActivation.key() != b {
		t.Fatalf("same-named project should activate independently: activation=%v err=%v", otherActivation, err)
	}
	if drain := otherActivation.complete(nil, false); drain != nil {
		t.Fatal("independent project drained before release")
	}
	if drain := second.claim.release(); drain != nil || !demand.wanted(a) {
		t.Fatal("closing the last consumer affected an in-flight operation")
	}
	if err := operation.wait(t.Context()); err != nil {
		t.Fatalf("operation lost readiness: %v", err)
	}
	drain := operation.release()
	if drain == nil || drain.key() != a || operation.release() != nil || demand.wanted(a) || !demand.wanted(b) {
		t.Fatal("last operation should issue one exact-project drain")
	}
	drain.complete(nil)
	otherDrain := other.release()
	if otherDrain == nil || otherDrain.key() != b {
		t.Fatal("independent project did not retain its own drain")
	}
	otherDrain.complete(nil)
}

func TestProjectDemandSerializesDrainAndRejectsStaleGeneration(t *testing.T) {
	var demand projectDemand
	key := projectDemandKey{"clangd-project", "original-registration"}
	replacement := projectDemandKey{key.taskName, "replacement-registration"}
	claim, activation := mustActivateProjectDemand(t, &demand, key)
	if next, start, err := demand.acquire(t.Context(), replacement, projectDemandOperation); err == nil || next != nil || start != nil {
		t.Fatal("replacement acquired a task with a live predecessor")
	}
	drain := claim.release()
	if drain == nil {
		t.Fatal("last release did not start drain")
	}

	waitCtx := &projectDemandTestWaitContext{Context: t.Context(), waiting: make(chan struct{})}
	result := make(chan projectDemandTestResult, 1)
	go func() {
		waitingClaim, start, err := demand.acquire(waitCtx, key, projectDemandOperation)
		result <- projectDemandTestResult{waitingClaim, start, err}
	}()
	select {
	case <-waitCtx.waiting:
	case got := <-result:
		t.Fatalf("acquire returned before drain settled: %+v", got)
	}
	if demand.wanted(key) {
		t.Fatal("a waiter became visible as live demand while draining")
	}
	if next, start, err := demand.acquire(t.Context(), replacement, projectDemandOperation); err == nil || next != nil || start != nil {
		t.Fatal("replacement acquired a task while its predecessor was draining")
	}
	drain.complete(nil)
	got := <-result
	if got.err != nil || got.claim == nil || got.activation == nil || got.activation.key() != key {
		t.Fatalf("acquire after drain did not create a new generation: %+v", got)
	}
	if claim.release() != nil || activation.complete(errors.New("late activation"), true) != nil {
		t.Fatal("old claim or activation issued another drain")
	}
	drain.complete(errors.New("late drain failure"))
	if !demand.wanted(key) || got.activation.complete(nil, false) != nil {
		t.Fatal("stale completion affected the new generation")
	}
	if err := got.claim.wait(t.Context()); err != nil {
		t.Fatalf("new generation wait failed: %v", err)
	}
	newDrain := got.claim.release()
	if newDrain == nil {
		t.Fatal("new generation did not retain drain ownership")
	}
	newDrain.complete(nil)
	replacementClaim, _ := mustActivateProjectDemand(t, &demand, replacement)
	if demand.wanted(key) || !demand.wanted(replacement) {
		t.Fatal("demand should follow the exact replacement registration")
	}
	replacementClaim.release().complete(nil)
}

func TestProjectDemandPreservesStartupAndDrainFailures(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		name := "clean startup failure"
		if uncertain {
			name = "uncertain startup and failed drain"
		}
		t.Run(name, func(t *testing.T) {
			var demand projectDemand
			key := projectDemandKey{"clangd-project", "registration"}
			first, activation, err := demand.acquire(t.Context(), key, projectDemandConsumer)
			if err != nil || first == nil || activation == nil {
				t.Fatalf("first acquire: activation=%v err=%v", activation, err)
			}
			second, duplicate, err := demand.acquire(t.Context(), key, projectDemandOperation)
			if err != nil || second == nil || duplicate != nil {
				t.Fatalf("second acquire: activation=%v err=%v", duplicate, err)
			}
			startupErr := errors.New("startup failed")
			if drain := activation.complete(startupErr, uncertain); drain != nil || demand.wanted(key) {
				t.Fatal("failed startup was wanted or drained before the last release")
			}
			for _, claim := range []*projectDemandClaim{first, second} {
				if err := claim.wait(t.Context()); !errors.Is(err, startupErr) {
					t.Fatalf("claim lost the original startup failure: %v", err)
				}
			}
			if claim, start, err := demand.acquire(t.Context(), key, projectDemandOperation); !errors.Is(err, startupErr) || claim != nil || start != nil {
				t.Fatalf("additional acquire did not preserve the startup failure: %v", err)
			}
			if first.release() != nil {
				t.Fatal("failed startup drained before the last release")
			}
			drain := second.release()
			if !uncertain {
				if drain != nil {
					t.Fatal("clean startup failure unexpectedly required drain")
				}
				fresh, _ := mustActivateProjectDemand(t, &demand, key)
				fresh.release().complete(nil)
				return
			}
			if drain == nil || drain.key() != key {
				t.Fatal("uncertain startup did not retain exact drain ownership")
			}
			drainErr := errors.New("drain unconfirmed")
			drain.complete(drainErr)
			drain.complete(nil)
			if claim, start, err := demand.acquire(t.Context(), key, projectDemandOperation); !errors.Is(err, drainErr) || claim != nil || start != nil {
				t.Fatalf("uncertain drain made the task reusable: %v", err)
			}
		})
	}
}

func TestProjectDemandSettlesActivationAfterAllCallersCancel(t *testing.T) {
	var demand projectDemand
	key := projectDemandKey{"clangd-project", "registration"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	claim, activation, err := demand.acquire(ctx, key, projectDemandOperation)
	if err != nil || claim == nil || activation == nil {
		t.Fatalf("first acquire: activation=%v err=%v", activation, err)
	}
	cancel()
	if err := claim.wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait after cancellation = %v", err)
	}
	if claim.release() != nil || demand.wanted(key) {
		t.Fatal("last release during startup exposed live demand or drained early")
	}
	drain := activation.complete(nil, false)
	if drain == nil || drain.key() != key || demand.wanted(key) {
		t.Fatal("late successful activation did not issue its orphan drain")
	}
	drain.complete(nil)
}

type projectDemandTestResult struct {
	claim      *projectDemandClaim
	activation *projectDemandActivation
	err        error
}

type projectDemandTestWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *projectDemandTestWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func mustActivateProjectDemand(t *testing.T, demand *projectDemand, key projectDemandKey) (*projectDemandClaim, *projectDemandActivation) {
	t.Helper()
	claim, activation, err := demand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || claim == nil || activation == nil || activation.key() != key {
		t.Fatalf("first acquire: activation=%v err=%v", activation, err)
	}
	if drain := activation.complete(nil, false); drain != nil {
		t.Fatal("project drained before its first claim released")
	}
	if err := claim.wait(t.Context()); err != nil {
		t.Fatalf("ready activation returned error: %v", err)
	}
	return claim, activation
}
