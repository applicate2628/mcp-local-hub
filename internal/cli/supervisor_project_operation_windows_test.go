//go:build windows

package cli

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func TestProjectOperationAdmissionRejectsChangedRouteAndSelectedTermination(t *testing.T) {
	for _, change := range []string{"Route generation", "Route termination", "proxy termination"} {
		t.Run(change, func(t *testing.T) {
			verifyNativeProjectOperationAdmission(t, change)
		})
	}
}

func verifyNativeProjectOperationAdmission(t *testing.T, change string) {
	t.Helper()
	proxy := newNativeProjectProxyFixture(t, false)
	f := proxy.nativeReadyProjectFixture
	c := f.controller
	project := f.projects[0]
	ctx, cancel := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
	defer cancel()
	finishRoute := launchNativeAutomaticProxyRoute(t, ctx, proxy)
	if _, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(proxy.state, nativeAutomaticProxyRoutePort)); err != nil {
		t.Fatalf("wait for the original Route: %v", err)
	}

	f.records.mu.Lock()
	route := f.records.routeAggregateOperation()
	var routeBirth time.Time
	var routeOwner *process.ProvisionalProcess
	var peer projectDemandPeer
	if route != nil && route.owner != nil {
		routeBirth, routeOwner = route.startedAt, route.owner
		peer = projectDemandPeer{original: route, generation: route.generation, pid: route.pid}
	}
	f.records.mu.Unlock()
	if !peer.valid() || routeBirth.IsZero() {
		t.Fatal("the original Route fixture did not record its retained creator identity")
	}
	f.peer = peer
	var afterRouteProof func()
	currentRoute := func() error {
		gen, err := f.records.currentRouteAggregateGeneration(c.tracker, route, peer.pid, routeBirth)
		if err != nil || gen != peer.generation {
			return errAggregatePeerChanged
		}
		if afterRouteProof != nil {
			invalidate := afterRouteProof
			afterRouteProof = nil
			invalidate()
		}
		return nil
	}
	if err := currentRoute(); err != nil {
		t.Fatalf("could not prove the original Route generation: %v", err)
	}

	if err := api.WriteStateFileBytesAtomic(filepath.Join(proxy.state, cliProjectProxyPermit), []byte(proxy.nonce)); err != nil {
		t.Fatal(err)
	}
	opened := receiveAutomaticReservation(t, f.begin(ctx, project, f.start))
	if opened.err != nil || opened.claim == nil {
		t.Fatalf("could not open the original protected proxy: %v", opened.err)
	}
	retain := func(claim *projectDemandClaim) func() {
		released := false
		release := func() {
			if !released {
				released = true
				closeNativeProjectProxyClaim(t, context.WithoutCancel(f.ctx), c, claim)
			}
		}
		t.Cleanup(release)
		return release
	}
	releaseConsumer := retain(opened.claim)
	target := readNativeReadyProject(t, f, opened.claim, 2)
	ticket := receiveAutomaticReservation(t, proxy.accounting)
	if ticket == nil || ticket.operation != target.operation {
		t.Fatal("did not retain the original proxy creator")
	}
	observed, err := c.observeAutomaticCreatorListener(ctx, ticket)
	if err != nil || !matchesProjectDemandChild(observed, target.child) {
		t.Fatalf("could not prove the original proxy listener: %v", err)
	}

	join := func() (*projectDemandClaim, func()) {
		t.Helper()
		binding, err := api.NewProjectOperationBinding("LSP-PROJECT", "/mcp/project/go/"+project.Selector, []byte("{\"id\":1}"))
		if err != nil {
			t.Fatal(err)
		}
		request := api.AutomaticProjectRequest{
			Project: project, Binding: &binding,
			Join: &api.AutomaticProjectTarget{RegistrationID: target.registration, Port: target.descriptor.Port, ConsumerRef: opened.claim.consumerRef},
		}
		demand := &c.projectDemand
		demand.mu.Lock()
		source := demand.automaticOperationSourceLocked(project.Directory, request, peer)
		demand.mu.Unlock()
		claim, err := demand.addAutomaticOperation(ctx, project.Directory, request, peer, source, currentRoute)
		if err != nil {
			t.Fatal(err)
		}
		return claim, retain(claim)
	}
	ready, releaseReady := join()
	if err := c.redeemProjectOperation(ctx, ticket, observed, ready.operationGrant); err != nil {
		t.Fatalf("the original peers could not redeem a live operation: %v", err)
	}
	if err := c.checkProjectOperationCreate(ctx, ticket, observed); err != nil {
		t.Fatalf("the original peers could not authorize creation: %v", err)
	}
	control, releaseControl := join()
	if err := c.redeemProjectOperation(ctx, ticket, observed, control.operationGrant); err != nil {
		t.Fatalf("the original peers could not redeem the send control: %v", err)
	}
	if err := c.admitProjectOperationSend(ctx, ticket, observed, control.operationGrant); err != nil {
		t.Fatalf("the original peers could not authorize send: %v", err)
	}
	releaseControl()
	pending, releasePending := join()

	routeTuple := terminationExpectedTupleForTask(c.tracker, api.BuiltinRouteTaskName)
	if !routeTuple.Valid || routeTuple.PID != peer.pid || routeTuple.PIDGeneration != peer.generation ||
		routeTuple.StartedAt != routeBirth.UTC().Format(time.RFC3339Nano) {
		t.Fatal("the tracker did not retain the original Route tuple")
	}
	if change == "Route generation" {
		afterRouteProof = func() {
			// Keep the original Route process live and change only the
			// tracker generation while its proof is being returned.
			generation := c.tracker.MarkSpawned(route.task, peer.pid, routeBirth)
			if generation <= peer.generation {
				t.Fatal("Route generation did not advance")
			}
		}
		if err := c.checkProjectOperationCreate(ctx, ticket, observed); err == nil || afterRouteProof != nil {
			t.Fatalf("create did not refuse a generation change after Route proof: %v", err)
		}
	} else {
		selected := errors.New("fixture paused after ordinary termination selection")
		var selections int
		terminate := guardForceStopTermination(f.records, func(_ api.SupervisorDaemon, child terminationExpectedTuple) terminationOutcome {
			selections++
			return terminationOutcome{Kind: terminationOutcomeFailed, Expected: child, Cause: selected}
		})
		descriptor, tuple, original := target.descriptor, target.child, target.operation
		if change == "Route termination" {
			descriptor, tuple, original = api.BuildBuiltinRouteDaemon(f.command, api.DefaultMCPFrontPort), routeTuple, route
		}
		afterRouteProof = func() {
			if outcome := terminate(descriptor, tuple); !errors.Is(outcome.Cause, selected) {
				t.Fatal("fixture did not reach the original termination selector")
			}
		}
		if err := c.redeemProjectOperation(ctx, ticket, observed, pending.operationGrant); err == nil || selections != 1 {
			t.Fatalf("redeem did not refuse termination selected after Route proof: %v", err)
		}
		f.records.mu.Lock()
		claimed := original.otherTerminationSelected && original.terminal == nil && !original.root.Known
		f.records.mu.Unlock()
		if !claimed || terminationExpectedTupleForTask(c.tracker, original.task) != tuple {
			t.Fatal("termination selection did not preserve the exact original tracked process")
		}
		if err := c.checkProjectOperationCreate(ctx, ticket, observed); err == nil {
			t.Fatal("selected termination still authorized creation")
		}
	}
	if change == "Route generation" {
		if err := c.redeemProjectOperation(ctx, ticket, observed, pending.operationGrant); err == nil {
			t.Fatal("stale Route still authorized redemption")
		}
	}
	if err := c.admitProjectOperationSend(ctx, ticket, observed, ready.operationGrant); err == nil {
		t.Fatal("invalidated original peer still authorized a send")
	}

	c.projectDemand.mu.Lock()
	unchanged := ready.operationPhase == projectOperationRedeemed &&
		pending.operationPhase == projectOperationGranted && ready.connectionLive() && pending.connectionLive()
	c.projectDemand.mu.Unlock()
	if !unchanged {
		t.Fatal("refusal did not preserve both live operation claims")
	}
	requireNativeProjectProxyListener(t, ctx, target)
	if err := observeAutomaticCreatorIdentity(ctx, routeOwner, f.command, DaemonRuntimeEntry{
		CurrentPID: peer.pid, StartedAt: routeBirth,
	}); err != nil {
		t.Fatalf("observe retained original Route: %v", err)
	}
	releasePending()
	releaseReady()
	releaseConsumer()
	requireNativeReadyProjectClosed(t, f, target)
	f.unchangedOrdinaryStores(t)
	finishRoute()
}
