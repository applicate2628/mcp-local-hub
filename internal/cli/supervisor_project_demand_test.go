package cli

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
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

func TestAcquireReadyProjectDoesNotActivateOrWaitForDrain(t *testing.T) {
	var demand projectDemand
	descriptor := demandProxyFixture(t, "ready-only", 9131)
	key, ok := projectDemandKeyFor(&descriptor)
	if !ok {
		t.Fatal("invalid project descriptor fixture")
	}
	peer := projectDemandPeer{original: &daemonCreatorOperation{}, generation: 1, pid: 101}
	currentRoute := func() error { return nil }
	refuse := func() {
		t.Helper()
		assertReadyProjectClaimRefused(t, &demand, key, peer, "", currentRoute)
		assertReadyProjectClaimRefused(t, &demand, key, peer, "stale-reference", currentRoute)
	}
	refuse()
	if demand.current(key.taskName) != nil {
		t.Fatal("a missing project acquired a generation")
	}
	seed, activation, err := demand.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || activation == nil {
		t.Fatalf("fixture activation: %v", err)
	}
	refuse()
	if drain := activation.complete(nil, false); drain != nil {
		t.Fatal("fixture lost its initial claim")
	}
	refuse() // A ready phase without a recorded child cannot issue a hold.
	drain := seed.release()
	if drain == nil {
		t.Fatal("fixture did not enter drain")
	}
	defer drain.complete(nil)
	refuse()
	if demand.current(key.taskName) != activation.generation {
		t.Fatal("a rejected claim replaced the draining generation")
	}
}

func TestAcquireReadyProjectJoinsOriginalLiveConsumerAcrossRelease(t *testing.T) {
	var demand projectDemand
	descriptor := demandProxyFixture(t, "original", 9131)
	key, ok := projectDemandKeyFor(&descriptor)
	if !ok {
		t.Fatal("invalid project descriptor fixture")
	}
	peer := projectDemandPeer{original: &daemonCreatorOperation{}, generation: 1, pid: 101}
	currentRoute := func() error {
		if !demand.mu.TryLock() {
			return errors.New("Route checker called under the demand lock")
		}
		demand.mu.Unlock()
		return nil
	}
	seed := readyProjectClaimFixture(t, &demand, descriptor, key, 1)
	firstCtx, disconnectFirst := context.WithCancel(t.Context())
	defer disconnectFirst()
	first, firstRef := openReadyProjectFixture(t, &demand, firstCtx, key, peer, currentRoute)
	second, secondRef := openReadyProjectFixture(t, &demand, t.Context(), key, peer, currentRoute)
	if firstRef == secondRef || first.generation != seed.generation || second.generation != seed.generation {
		t.Fatal("consumer references were shared or created a new generation")
	}
	if seed.release() != nil {
		t.Fatal("the fixture seed released a still-held generation")
	}
	for _, wrongPeer := range []projectDemandPeer{
		{},
		{original: &daemonCreatorOperation{}, generation: peer.generation, pid: peer.pid},
		{original: peer.original, generation: peer.generation + 1, pid: peer.pid},
		{original: peer.original, generation: peer.generation, pid: peer.pid + 1},
	} {
		assertReadyProjectClaimRefused(t, &demand, key, wrongPeer, firstRef, currentRoute)
	}
	ownerChanged := errors.New("original Route peer retired")
	claim, ref, err := demand.acquireReadyProject(t.Context(), key, peer, firstRef, func() error { return ownerChanged })
	if claim != nil || ref != "" || !errors.Is(err, ownerChanged) {
		t.Fatalf("join did not preserve Route recheck refusal: %v", err)
	}
	cancelDuringCheck, cancel := context.WithCancel(t.Context())
	defer cancel()
	claim, ref, err = demand.acquireReadyProject(cancelDuringCheck, key, peer, firstRef, func() error {
		cancel()
		return nil
	})
	if claim != nil || ref != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("connection canceled during Route recheck acquired a hold: %v", err)
	}
	operation, ref, err := demand.acquireReadyProject(t.Context(), key, peer, firstRef, currentRoute)
	if err != nil || operation == nil || ref != "" || operation.kind != projectDemandOperation || operation.generation != first.generation {
		t.Fatalf("join did not retain the original ready generation: %v", err)
	}

	allowRelease := make(chan struct{})
	resumeRelease := sync.OnceFunc(func() { close(allowRelease) })
	defer resumeRelease()
	released := make(chan *projectDemandDrain, 1)
	go func() {
		<-allowRelease
		released <- first.release()
	}()
	disconnectFirst()
	assertReadyProjectClaimRefused(t, &demand, key, peer, firstRef, currentRoute)
	if err := first.wait(t.Context()); err != nil {
		t.Fatalf("the paused release must leave the old membership present: %v", err)
	}
	independent, ref, err := demand.acquireReadyProject(t.Context(), key, peer, secondRef, currentRoute)
	if err != nil || independent == nil || ref != "" || independent.generation != first.generation {
		t.Fatalf("the second live consumer lost access during the first release: %v", err)
	}
	resumeRelease()
	if drain := <-released; drain != nil {
		t.Fatal("closing one consumer drained another consumer's generation")
	}
	assertReadyProjectClaimRefused(t, &demand, key, peer, firstRef, currentRoute)
	if second.release() != nil || independent.release() != nil {
		t.Fatal("releasing the second consumer and its operation drained an accepted sibling operation")
	}
	if err := operation.wait(t.Context()); err != nil || !demand.wanted(key) {
		t.Fatalf("accepted operation lost its hold when both consumers closed: %v", err)
	}
	drain := operation.release()
	if drain == nil || drain.generation != first.generation || operation.release() != nil {
		t.Fatal("last operation did not issue exactly one matching drain")
	}
	drain.complete(nil)

	// The same command, registration and port may be reused by a new child.
	seed = readyProjectClaimFixture(t, &demand, descriptor, key, 2)
	replacement, replacementRef := openReadyProjectFixture(t, &demand, t.Context(), key, peer, currentRoute)
	if replacement.generation == first.generation || replacementRef == firstRef || replacementRef == secondRef {
		t.Fatal("same-port replacement reused old generation custody")
	}
	assertReadyProjectClaimRefused(t, &demand, key, peer, firstRef, currentRoute)
	assertReadyProjectClaimRefused(t, &demand, key, peer, secondRef, currentRoute)
	if seed.release() != nil {
		t.Fatal("replacement fixture leaked its seed into drain")
	}
	drain = replacement.release()
	if drain == nil || drain.generation != replacement.generation || replacement.release() != nil {
		t.Fatal("replacement did not settle through its own drain")
	}
	drain.complete(nil)
	if demand.current(key.taskName) != nil {
		t.Fatal("final drain left generation custody behind")
	}
}

func readyProjectClaimFixture(t *testing.T, d *projectDemand, desc api.SupervisorDaemon, key projectDemandKey, generation int) *projectDemandClaim {
	t.Helper()
	seed, activation, err := d.acquire(t.Context(), key, projectDemandConsumer)
	if err != nil || activation == nil || seed == nil {
		t.Fatalf("fixture did not acquire a new activation: %v", err)
	}
	d.recordLaunch(&desc, terminationExpectedTuple{
		Valid: true, CanonicalTaskName: key.taskName, PID: 201, PIDGeneration: generation,
		StartedAt: "2027-01-01T00:00:00Z",
	})
	if drain := activation.complete(nil, false); drain != nil || !seed.generation.child.Valid {
		t.Fatal("fixture did not record the ready child")
	}
	return seed
}

func openReadyProjectFixture(t *testing.T, d *projectDemand, ctx context.Context, key projectDemandKey, peer projectDemandPeer, currentRoute func() error) (*projectDemandClaim, string) {
	t.Helper()
	claim, ref, err := d.acquireReadyProject(ctx, key, peer, "", currentRoute)
	if err != nil || claim == nil || ref == "" || claim.kind != projectDemandConsumer {
		t.Fatalf("fixture did not open a ready consumer: %v", err)
	}
	return claim, ref
}

func assertReadyProjectClaimRefused(t *testing.T, d *projectDemand, key projectDemandKey, peer projectDemandPeer, ref string, currentRoute func() error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	claim, issued, err := d.acquireReadyProject(ctx, key, peer, ref, currentRoute)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || claim != nil || issued != "" {
		t.Fatalf("invalid ready project claim was not refused: %v", err)
	}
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
