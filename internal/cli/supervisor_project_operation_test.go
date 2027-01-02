package cli

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"mcp-local-hub/internal/api"
)

type projectOperationFixture struct {
	demand         *projectDemand
	ticket         *automaticCreatorTicket
	peer           projectDemandPeer
	root           string
	request        api.AutomaticProjectRequest
	cancelConsumer context.CancelFunc
}

func newProjectOperationFixture(t *testing.T) *projectOperationFixture {
	t.Helper()
	root := t.TempDir()
	descriptor := api.BuildSupervisorDaemonForLSP(api.WorkspaceEntry{
		WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, Language: "go", Port: 41001, LSPRegistrationID: "fixture-registration",
	}, "fixture.exe")
	descriptor.ProjectDemandSelector = "fixture-selector"
	demand := &projectDemand{}
	key := projectDemandKey{taskName: descriptor.TaskName, descriptorDigest: "fixture-descriptor"}
	activation := demand.beginGenerationLocked(key, &projectDemandAutomaticBinding{descriptor: descriptor})
	g := activation.generation
	ticket := &automaticCreatorTicket{
		activation: activation, descriptor: descriptor, operation: &daemonCreatorOperation{},
		registry: api.NewRegistry(filepath.Join(root, "workspaces.yaml")),
	}
	ticket.proxyRequired.Store(true)
	ticket.proxyBound.Store(true)
	g.creator, g.creatorReady = ticket, true
	g.child = terminationExpectedTuple{CanonicalTaskName: descriptor.TaskName, PID: 10, PIDGeneration: 1, Valid: true}
	peer := projectDemandPeer{original: &daemonCreatorOperation{}, generation: 1, pid: 11}
	consumerCtx, cancelConsumer := context.WithCancel(t.Context())
	t.Cleanup(cancelConsumer)
	const consumerRef = "fixture-consumer"
	g.addRouteConsumer(consumerCtx, peer, consumerRef, consumerCtx.Done(), func() error { return nil })
	activation.completeLocked(nil, false)
	binding, err := api.NewProjectOperationBinding("LSP-PROJECT", "/mcp/project/go/fixture-selector", []byte(`{"id":1}`))
	if err != nil {
		t.Fatal(err)
	}
	return &projectOperationFixture{
		demand: demand, ticket: ticket, peer: peer, root: root, cancelConsumer: cancelConsumer,
		request: api.AutomaticProjectRequest{
			Project: api.ProjectDemandEnrollment{Directory: root, Selector: descriptor.ProjectDemandSelector, Language: "go"},
			Join:    &api.AutomaticProjectTarget{RegistrationID: descriptor.LSPRegistrationID, Port: descriptor.Port, ConsumerRef: consumerRef},
			Binding: &binding,
		},
	}
}

func (f *projectOperationFixture) source() projectOperationSource {
	f.demand.mu.Lock()
	defer f.demand.mu.Unlock()
	return f.demand.automaticOperationSourceLocked(f.root, f.request, f.peer)
}

func (f *projectOperationFixture) join(t *testing.T, ctx context.Context) *projectDemandClaim {
	t.Helper()
	claim, err := f.demand.addAutomaticOperation(ctx, f.root, f.request, f.peer, f.source(), func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

// These tests exercise claim transitions in isolation. The Windows test
// exercises the controller's retained creator and Route proof as well.
func (d *projectDemand) testProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, grant api.ProjectOperationGrant, stage projectOperationStage) error {
	return d.selectProjectOperation(ctx, ticket, grant, stage, func(claim *projectDemandClaim) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.finishProjectOperationLocked(ctx, ticket, grant, stage, claim)
	})
}

func (d *projectDemand) testRedeemProjectOperation(ctx context.Context, ticket *automaticCreatorTicket, grant api.ProjectOperationGrant) error {
	return d.testProjectOperation(ctx, ticket, grant, projectOperationRedeem)
}

func (d *projectDemand) testCheckProjectOperationCreate(ctx context.Context, ticket *automaticCreatorTicket) error {
	return d.testProjectOperation(ctx, ticket, api.ProjectOperationGrant{}, projectOperationCheckCreate)
}

func (d *projectDemand) testAdmitProjectOperationSend(ctx context.Context, ticket *automaticCreatorTicket, grant api.ProjectOperationGrant) error {
	return d.testProjectOperation(ctx, ticket, grant, projectOperationAdmitSend)
}

func TestProjectOperationGrantBindsBodyAndRevokesOnRelease(t *testing.T) {
	f := newProjectOperationFixture(t)
	ctx := t.Context()
	claim := f.join(t, ctx)
	grant := claim.operationGrant
	altered := grant
	var err error
	altered.Binding, err = api.NewProjectOperationBinding(grant.Binding.Method, grant.Binding.Path, []byte(`{"id":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.demand.testRedeemProjectOperation(ctx, f.ticket, altered) == nil || f.demand.testAdmitProjectOperationSend(ctx, f.ticket, grant) == nil ||
		f.demand.testCheckProjectOperationCreate(ctx, f.ticket) == nil {
		t.Fatal("altered or unredeemed grant authorized use")
	}
	if err := f.demand.testRedeemProjectOperation(ctx, f.ticket, grant); err != nil {
		t.Fatal(err)
	}
	if err := f.demand.testCheckProjectOperationCreate(ctx, f.ticket); err != nil {
		t.Fatal(err)
	}
	if claim.release() != nil || f.demand.testCheckProjectOperationCreate(ctx, f.ticket) == nil ||
		f.demand.testAdmitProjectOperationSend(ctx, f.ticket, grant) == nil {
		t.Fatal("releasing the operation left its grant live or disturbed the consumer")
	}
}

func TestProjectOperationJoinRejectsStaleConsumer(t *testing.T) {
	f := newProjectOperationFixture(t)
	source := f.source()
	if source.consumer == nil {
		t.Fatal("ready generation did not find its exact consumer")
	}
	f.cancelConsumer()
	if claim, err := f.demand.addAutomaticOperation(t.Context(), f.root, f.request, f.peer, source, func() error { return nil }); err == nil || claim != nil {
		t.Fatal("consumer EOF allowed a join from a previously valid snapshot")
	}
}

func TestProjectOperationSingleRedemptionAndSend(t *testing.T) {
	f := newProjectOperationFixture(t)
	ctx := t.Context()
	grant := f.join(t, ctx).operationGrant
	checkConcurrent := func(action func() error) {
		t.Helper()
		var ready, done sync.WaitGroup
		var succeeded atomic.Int32
		start := make(chan struct{})
		ready.Add(2)
		for range 2 {
			done.Go(func() {
				ready.Done()
				<-start
				if action() == nil {
					succeeded.Add(1)
				}
			})
		}
		ready.Wait()
		close(start)
		done.Wait()
		if got := succeeded.Load(); got != 1 {
			t.Fatalf("concurrent admissions succeeded %d times, want 1", got)
		}
	}
	checkConcurrent(func() error { return f.demand.testRedeemProjectOperation(ctx, f.ticket, grant) })
	checkConcurrent(func() error { return f.demand.testAdmitProjectOperationSend(ctx, f.ticket, grant) })
	if f.demand.testCheckProjectOperationCreate(ctx, f.ticket) == nil {
		t.Fatal("a sent grant continued to authorize backend creation")
	}
}

func TestProjectOperationCreationUsesAnotherLiveCaller(t *testing.T) {
	f := newProjectOperationFixture(t)
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	provingRoute, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	var checks int
	firstClaim, err := f.demand.addAutomaticOperation(firstCtx, f.root, f.request, f.peer, f.source(), func() error {
		checks++
		if checks == 2 {
			close(provingRoute)
			<-resume
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	first := firstClaim.operationGrant
	second := f.join(t, t.Context()).operationGrant
	if err := f.demand.testRedeemProjectOperation(t.Context(), f.ticket, first); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- f.demand.testCheckProjectOperationCreate(t.Context(), f.ticket) }()
	select {
	case <-provingRoute:
	case err := <-result:
		t.Fatalf("creation did not reach the first caller's Route proof: %v", err)
	case <-t.Context().Done():
		t.Fatal("creation canceled before Route proof")
	}
	// The second operation was absent from the initial redeemed set. It
	// takes over the same shared creation when the first connection ends.
	cancelFirst()
	if err := f.demand.testRedeemProjectOperation(t.Context(), f.ticket, second); err != nil {
		t.Fatal(err)
	}
	unblock()
	if err := receiveAutomaticReservation(t, result); err != nil {
		t.Fatalf("a canceled caller prevented backend creation for the surviving operation: %v", err)
	}
	if f.demand.testAdmitProjectOperationSend(t.Context(), f.ticket, first) == nil {
		t.Fatal("an observed operation EOF authorized send before its hold was released")
	}
	if err := f.demand.testAdmitProjectOperationSend(t.Context(), f.ticket, second); err != nil {
		t.Fatal(err)
	}
	if f.demand.testCheckProjectOperationCreate(t.Context(), f.ticket) == nil {
		t.Fatal("canceled or completed operations authorized new creation")
	}
}

func TestProjectOperationEOFWhileRedeeming(t *testing.T) {
	f := newProjectOperationFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	provingRoute, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	claim, err := f.demand.addAutomaticOperation(ctx, f.root, f.request, f.peer, f.source(), func() error {
		close(provingRoute)
		<-resume
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- f.demand.testRedeemProjectOperation(t.Context(), f.ticket, claim.operationGrant) }()
	select {
	case <-provingRoute:
	case err := <-result:
		t.Fatalf("redemption did not reach Route proof: %v", err)
	}
	cancel()
	unblock()
	if err := <-result; err == nil {
		t.Fatal("operation EOF during Route proof authorized redemption")
	}
}
