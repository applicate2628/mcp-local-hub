package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"mcp-local-hub/internal/api"
)

type projectDemandKey struct {
	taskName         string
	descriptorDigest string
}

// projectDemandPeer names the original Route creator and process generation
// verified by the incoming connection's native peer check.
type projectDemandPeer struct {
	original   *daemonCreatorOperation
	generation int
	pid        int
}

func (p projectDemandPeer) valid() bool {
	return p.original != nil && p.generation > 0 && p.pid > 0
}

type projectDemandKind uint8

const (
	projectDemandConsumer projectDemandKind = iota + 1
	projectDemandOperation
)

type projectDemandPhase uint8

const (
	projectDemandStarting projectDemandPhase = iota
	projectDemandReady
	projectDemandStartFailed
	projectDemandDraining
	projectDemandDrainFailed
	projectDemandDrained
)

// projectDemand accounts for local holds. The controller executes activation
// and drain tickets outside the lock and reports their observed outcomes.
type projectDemand struct {
	mu     sync.Mutex
	byTask map[string]*projectDemandGeneration
	// A launch decision and its matched effect are one controller turn.
	// Only settlement of this task waits for it; other projects can proceed.
	launching map[string]chan struct{}
}

type projectDemandGeneration struct {
	child     terminationExpectedTuple
	exited    bool
	owner     *projectDemand
	key       projectDemandKey
	automatic *projectDemandAutomaticBinding
	creator   *automaticCreatorTicket
	// Only the FIFO can grant readiness for a generation with a creator.
	creatorReady bool
	// The exact FIFO admission's slot in owner.launching. Retain creator
	// identity after clearing the fence so the ticket cannot be admitted again.
	creatorFence         chan struct{}
	creatorPreviousState api.SMState

	phase           projectDemandPhase
	consumers       map[*projectDemandClaim]struct{}
	operations      map[*projectDemandClaim]struct{}
	started         chan struct{}
	startErr        error
	cleanupRequired bool
	drained         chan struct{}
	drainErr        error
	exitObserved    chan struct{}
}

// The original reservation and its projected launch definition are immutable
// for the lifetime of this generation, including while it drains.
type projectDemandAutomaticBinding struct {
	reservation api.ProjectDemandReservation
	descriptor  api.SupervisorDaemon
}

type projectDemandClaim struct {
	generation   *projectDemandGeneration
	kind         projectDemandKind
	opening      context.Context
	currentRoute func() error

	// Populated only for an automatic Route consumer.
	peer           projectDemandPeer
	consumerRef    string
	connectionDone <-chan struct{}
	qualifyOpening func(context.Context) error

	// An automatic Route operation may carry a single-use grant. Its
	// connection owns the claim before and after redemption.
	operationGrant api.ProjectOperationGrant
	operationPhase projectOperationPhase
}
type projectDemandActivation struct{ generation *projectDemandGeneration }
type projectDemandDrain struct{ generation *projectDemandGeneration }

func (d *projectDemand) acquire(ctx context.Context, key projectDemandKey, kind projectDemandKind) (*projectDemandClaim, *projectDemandActivation, error) {
	return d.acquireWithRoute(ctx, key, kind, nil)
}

// acquire returns a hold and, for the first hold, the sole activation ticket.
// The ticket owner must settle activation even if its own request is canceled.
// The caller must release its hold on every exit, including a failed wait.
func (d *projectDemand) acquireWithRoute(ctx context.Context, key projectDemandKey, kind projectDemandKind, currentRoute func() error) (*projectDemandClaim, *projectDemandActivation, error) {
	if ctx == nil || key.taskName == "" || key.descriptorDigest == "" ||
		(kind != projectDemandConsumer && kind != projectDemandOperation) {
		return nil, nil, errors.New("invalid project demand claim")
	}
	for {
		d.mu.Lock()
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return nil, nil, err
		}
		generation := d.byTask[key.taskName]
		if generation == nil {
			if d.launching[key.taskName] != nil {
				d.mu.Unlock()
				return nil, nil, errors.New("legacy launch already admitted for this project task")
			}
			activation := d.beginGenerationLocked(key, nil)
			claim := activation.generation.addClaim(ctx, kind, currentRoute)
			d.mu.Unlock()
			return claim, activation, nil
		}
		if generation.automatic != nil {
			d.mu.Unlock()
			return nil, nil, errors.New("an automatic project generation owns this task")
		}
		if generation.key != key {
			d.mu.Unlock()
			return nil, nil, errors.New("previous project registration still owns demand for this task")
		}
		switch generation.phase {
		case projectDemandStartFailed:
			err := generation.startErr
			d.mu.Unlock()
			return nil, nil, err
		case projectDemandDrainFailed:
			err := generation.drainErr
			d.mu.Unlock()
			return nil, nil, fmt.Errorf("previous project demand drain failed: %w", err)
		case projectDemandDraining:
			drained := generation.drained
			d.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-drained:
			}
			// A settled drain can admit a new generation. Recheck the exact
			// registration and drain result under the same lock as admission.
		default:
			claim := generation.addClaim(ctx, kind, currentRoute)
			d.mu.Unlock()
			return claim, nil, nil
		}
	}
}

func (d *projectDemand) beginGenerationLocked(key projectDemandKey, automatic *projectDemandAutomaticBinding) *projectDemandActivation {
	g := &projectDemandGeneration{owner: d, key: key, automatic: automatic, started: make(chan struct{})}
	if d.byTask == nil {
		d.byTask = make(map[string]*projectDemandGeneration)
	}
	d.byTask[key.taskName] = g
	return &projectDemandActivation{generation: g}
}

// attachAutomaticConsumer receives the reservation while its tuple lease is
// still held. Only a newly reserved attempt can create its generation. The
// Route and locator callbacks are captured for subsequent checks outside the lease.
func (d *projectDemand) attachAutomaticConsumer(ctx context.Context, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, newlyReserved bool, peer projectDemandPeer, currentRoute func() error, qualify func(context.Context) error) (*projectDemandClaim, *projectDemandActivation, error) {
	if d == nil || ctx == nil || !peer.valid() || currentRoute == nil || qualify == nil {
		return nil, nil, errors.New("invalid automatic project demand claim")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	done := ctx.Done()
	if done == nil {
		return nil, nil, errors.New("automatic project demand requires a connection lifetime")
	}
	projected, err := reservation.Descriptor(descriptor.Command)
	if err != nil {
		return nil, nil, err
	}
	key, ok := projectDemandKeyFor(&projected)
	selected, valid := projectDemandKeyFor(&descriptor)
	if !ok || !valid || selected != key {
		return nil, nil, errors.New("automatic project descriptor does not match the reservation")
	}
	ref := rand.Text()
	d.mu.Lock()
	select {
	case <-done:
		d.mu.Unlock()
		return nil, nil, ctx.Err()
	default:
	}
	defer d.mu.Unlock()
	g := d.byTask[key.taskName]
	var activation *projectDemandActivation
	if g == nil {
		if !newlyReserved || d.launching[key.taskName] != nil {
			return nil, nil, errors.New("automatic project reservation has no available generation")
		}
		activation = d.beginGenerationLocked(key, &projectDemandAutomaticBinding{reservation: reservation, descriptor: projected})
		g = activation.generation
	} else if newlyReserved || g.key != key || g.automatic == nil || !g.automatic.reservation.SameAttempt(reservation) ||
		(g.phase != projectDemandStarting && g.phase != projectDemandReady) || g.startErr != nil || g.exited ||
		(g.phase == projectDemandReady && g.creator != nil && !g.creatorReady) {
		return nil, nil, errors.New("automatic project reservation does not match the current generation")
	}
	if g.findRouteConsumer(ref) != nil {
		return nil, nil, errors.New("duplicate project consumer reference")
	}
	claim := g.addRouteConsumer(ctx, peer, ref, done, currentRoute)
	claim.qualifyOpening = qualify
	return claim, activation, nil
}

// acquireReadyProject only takes holds on an existing ready child. A consumer
// owns a reference for its connection lifetime. An operation joins through a
// live reference from the same Route peer and then owns its hold independently.
func (d *projectDemand) acquireReadyProject(ctx context.Context, key projectDemandKey, peer projectDemandPeer, ref string, currentRoute func() error) (*projectDemandClaim, string, error) {
	if d == nil || ctx == nil || key.taskName == "" || key.descriptorDigest == "" ||
		!peer.valid() || currentRoute == nil {
		return nil, "", errors.New("invalid ready project demand claim")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	done := ctx.Done()
	if done == nil {
		return nil, "", errors.New("ready project demand requires a connection lifetime")
	}
	if err := currentRoute(); err != nil {
		return nil, "", err
	}
	consumerRef := ref
	if ref == "" {
		consumerRef = rand.Text()
	}

	d.mu.Lock()
	select {
	case <-done:
		d.mu.Unlock()
		return nil, "", ctx.Err()
	default:
	}
	defer d.mu.Unlock()
	g := d.byTask[key.taskName]
	if g == nil || g.key != key || g.phase != projectDemandReady || g.startErr != nil || g.exited ||
		!g.child.Valid || g.child.CanonicalTaskName != key.taskName || !g.held() || (g.creator != nil && !g.creatorReady) {
		return nil, "", errors.New("no matching ready project generation")
	}
	consumer := g.findRouteConsumer(consumerRef)
	if ref != "" {
		if consumer == nil || consumer.peer != peer || consumer.connectionDone == nil {
			return nil, "", errors.New("project consumer reference is not held by this Route peer")
		}
		select {
		case <-consumer.connectionDone:
			return nil, "", errors.New("project consumer connection has closed")
		default:
		}
		return g.addClaim(ctx, projectDemandOperation, currentRoute), "", nil
	}
	if consumer != nil {
		return nil, "", errors.New("duplicate project consumer reference")
	}
	return g.addRouteConsumer(ctx, peer, consumerRef, done, currentRoute), consumerRef, nil
}

func (g *projectDemandGeneration) findRouteConsumer(ref string) *projectDemandClaim {
	for claim := range g.consumers {
		if claim.consumerRef == ref {
			return claim
		}
	}
	return nil
}

func (g *projectDemandGeneration) addRouteConsumer(ctx context.Context, peer projectDemandPeer, ref string, done <-chan struct{}, currentRoute func() error) *projectDemandClaim {
	claim := g.addClaim(ctx, projectDemandConsumer, currentRoute)
	claim.peer, claim.consumerRef, claim.connectionDone = peer, ref, done
	return claim
}

func (g *projectDemandGeneration) addClaim(ctx context.Context, kind projectDemandKind, currentRoute func() error) *projectDemandClaim {
	claim := &projectDemandClaim{generation: g, kind: kind, currentRoute: currentRoute}
	if g.phase == projectDemandStarting {
		claim.opening = ctx
	}
	claims := g.claims(kind)
	if *claims == nil {
		*claims = make(map[*projectDemandClaim]struct{})
	}
	(*claims)[claim] = struct{}{}
	return claim
}

func (g *projectDemandGeneration) claims(kind projectDemandKind) *map[*projectDemandClaim]struct{} {
	if kind == projectDemandConsumer {
		return &g.consumers
	}
	return &g.operations
}

func (g *projectDemandGeneration) held() bool {
	return len(g.consumers) != 0 || len(g.operations) != 0
}

func (d *projectDemand) wanted(key projectDemandKey) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.byTask[key.taskName]
	return g.wanted(key)
}

func (g *projectDemandGeneration) wanted(key projectDemandKey) bool {
	if g == nil || g.key != key || g.startErr != nil {
		return false
	}
	if g.phase == projectDemandReady {
		return g.held()
	}
	if g.phase == projectDemandStarting {
		// A canceled waiter may still be queuing release. It cannot by
		// itself authorize a launch, even before release has run.
		for _, claims := range []map[*projectDemandClaim]struct{}{g.consumers, g.operations} {
			for claim := range claims {
				if claim.opening != nil && claim.opening.Err() == nil {
					return true
				}
			}
		}
	}
	return false
}

// currentOpening is used on the FIFO and checks the Route peer without
// invoking the locator qualifier.
func (d *projectDemand) currentOpening(ctx context.Context, g *projectDemandGeneration) bool {
	return d.currentOpeningWithChecks(ctx, g, false)
}

// currentQualifiedOpening runs on the startup worker, outside the FIFO.
func (d *projectDemand) currentQualifiedOpening(ctx context.Context, g *projectDemandGeneration) bool {
	return d.currentOpeningWithChecks(ctx, g, true)
}

// The Route owner and qualifier may take their own locks. Verify the hold
// again after checking the snapshot's original claimant outside the lock.
func (d *projectDemand) currentOpeningWithChecks(ctx context.Context, g *projectDemandGeneration, requireQualification bool) bool {
	type opening struct {
		claim *projectDemandClaim
		ctx   context.Context
	}
	checked := make(map[*projectDemandClaim]struct{})
	for ctx.Err() == nil {
		d.mu.Lock()
		if d.byTask[g.key.taskName] != g || g.phase != projectDemandStarting || g.startErr != nil {
			d.mu.Unlock()
			return false
		}
		var openings []opening
		for _, claims := range []map[*projectDemandClaim]struct{}{g.consumers, g.operations} {
			for claim := range claims {
				if _, seen := checked[claim]; !seen && claim.currentRoute != nil && claim.opening != nil && claim.opening.Err() == nil {
					openings = append(openings, opening{claim, claim.opening})
				}
			}
		}
		d.mu.Unlock()
		if len(openings) == 0 {
			return false
		}
		for _, candidate := range openings {
			checked[candidate.claim] = struct{}{}
			if ctx.Err() != nil {
				return false
			}
			if candidate.ctx.Err() != nil || candidate.claim.currentRoute() != nil {
				continue
			}
			if requireQualification && !candidate.claim.qualifiedOpening(ctx, candidate.ctx) {
				continue
			}
			d.mu.Lock()
			_, held := (*g.claims(candidate.claim.kind))[candidate.claim]
			valid := held && d.byTask[g.key.taskName] == g && g.phase == projectDemandStarting &&
				g.startErr == nil && candidate.ctx.Err() == nil && ctx.Err() == nil
			d.mu.Unlock()
			if valid {
				return true
			}
		}
		// Catch claims admitted during the creator check. A failed checker
		// pins a retired generation, so each pending claim needs one check.
	}
	return false
}

func (c *projectDemandClaim) qualifiedOpening(worker, opening context.Context) bool {
	if c.qualifyOpening == nil || worker.Err() != nil || opening.Err() != nil {
		return false
	}
	ctx, cancel := context.WithCancel(worker)
	defer cancel()
	stop := context.AfterFunc(opening, cancel)
	defer stop()
	return c.qualifyOpening(ctx) == nil
}

func (c *projectDemandClaim) wait(ctx context.Context) error {
	if c == nil || c.generation == nil || ctx == nil {
		return errors.New("invalid project demand wait")
	}
	g := c.generation
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.started:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.owner.mu.Lock()
	defer g.owner.mu.Unlock()
	if _, held := (*g.claims(c.kind))[c]; !held {
		return errors.New("project demand claim is no longer held")
	}
	return g.startErr
}

// release may return the sole drain ticket. A duplicate or stale release has
// no effect, even when the task already has a new demand generation.
func (c *projectDemandClaim) release() *projectDemandDrain {
	if c == nil || c.generation == nil {
		return nil
	}
	g := c.generation
	g.lockForSettlement()
	defer g.owner.mu.Unlock()
	claims := *g.claims(c.kind)
	if _, held := claims[c]; !held {
		return nil
	}
	delete(claims, c)
	return g.settleUnheld()
}

func (a *projectDemandActivation) key() projectDemandKey { return a.generation.key }

// fenceUnused stops new attachments and launch checks while the controller
// settles the durable reservation. Only complete publishes the outcome to
// existing waiters. The controller owns proof that start was never entered.
func (a *projectDemandActivation) fenceUnused(err error) bool {
	if a == nil || a.generation == nil || a.generation.owner == nil || err == nil {
		return false
	}
	g := a.generation
	d := g.owner
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.byTask[g.key.taskName] != g || g.automatic == nil || g.phase != projectDemandStarting || g.startErr != nil ||
		g.child.Valid || g.exited || g.cleanupRequired || d.launching[g.key.taskName] != nil {
		return false
	}
	g.startErr = err
	return true
}

// complete reports readiness or the startup failure. Set cleanupRequired for
// a failed activation when the generation may still own runtime resources.
func (a *projectDemandActivation) complete(err error, cleanupRequired bool) *projectDemandDrain {
	g := a.generation
	g.lockForSettlement()
	defer g.owner.mu.Unlock()
	return a.completeLocked(err, cleanupRequired)
}

func (a *projectDemandActivation) completeLocked(err error, cleanupRequired bool) *projectDemandDrain {
	g := a.generation
	if g.phase != projectDemandStarting {
		return nil
	}
	if g.startErr != nil {
		err = errors.Join(g.startErr, err)
	}
	if err == nil && g.creator != nil && !g.creatorReady {
		err = errors.New("automatic project creator readiness was not published by the FIFO")
	}
	for claim := range g.consumers {
		claim.opening = nil
	}
	for claim := range g.operations {
		claim.opening = nil
	}
	g.phase = projectDemandReady
	g.startErr = err
	g.cleanupRequired = g.cleanupRequired || cleanupRequired || g.child.Valid
	if err != nil {
		g.phase = projectDemandStartFailed
	}
	close(g.started)
	return g.settleUnheld()
}

// settleUnheld runs with the owner lock held. Starting remains owned until
// completion establishes whether runtime cleanup is necessary.
func (g *projectDemandGeneration) settleUnheld() *projectDemandDrain {
	if g.held() || g.phase == projectDemandStarting {
		return nil
	}
	if (g.exited && g.boundProjectSettlementError() == nil) ||
		(!g.exited && g.phase == projectDemandStartFailed && !g.cleanupRequired) {
		delete(g.owner.byTask, g.key.taskName)
		return nil
	}
	g.phase = projectDemandDraining
	g.drained = make(chan struct{})
	return &projectDemandDrain{g}
}

func (d *projectDemandDrain) key() projectDemandKey { return d.generation.key }

// complete releases the task only after a successful drain. An uncertain
// drain retains the generation and refuses subsequent demand for the task.
func (d *projectDemandDrain) complete(err error) {
	g := d.generation
	g.owner.mu.Lock()
	defer g.owner.mu.Unlock()
	if g.phase != projectDemandDraining {
		return
	}
	settlementErr := g.boundProjectSettlementError()
	if (err != nil && !g.exited) || settlementErr != nil {
		g.phase = projectDemandDrainFailed
		if settlementErr != nil && !errors.Is(err, settlementErr) {
			err = errors.Join(err, settlementErr)
		}
		g.drainErr = err
	} else {
		g.phase = projectDemandDrained
		if g.owner.byTask[g.key.taskName] == g {
			delete(g.owner.byTask, g.key.taskName)
		}
	}
	close(g.drained)
}

// A live or unsettled generation also fences an unmarked replacement.
// Dormancy is a launch guard, not a request to terminate a borrowed child.
func (d *projectDemand) current(task string) *projectDemandGeneration {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.byTask[canonicalSupervisorTaskName(task)]
}

// automaticProjectDescriptor projects only an automatic generation's exact
// retained child. A nil result with automatic=true is an identity mismatch.
func (d *projectDemand) automaticProjectDescriptor(task string, child terminationExpectedTuple) (descriptor *api.SupervisorDaemon, automatic bool) {
	task = canonicalSupervisorTaskName(task)
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.byTask[task]
	if g == nil || g.automatic == nil {
		return nil, false
	}
	if !child.Valid || child.CanonicalTaskName != task || child != g.child {
		return nil, true
	}
	projected := g.automatic.descriptor
	return &projected, true
}

func (d *projectDemand) dormant(desc *api.SupervisorDaemon) bool {
	if desc == nil {
		return false
	}
	if desc.ProjectDemand == "" {
		return d.current(desc.TaskName) != nil
	}
	key, ok := projectDemandKeyFor(desc)
	return !ok || d == nil || !d.wanted(key)
}

// Only the controller loop can identify the launched generation and
// acknowledge readiness. The historical direct test path cannot do either.
func (d *projectDemand) spawnLegacyWithoutLoop(desc api.SupervisorDaemon, spawn SpawnFunc) error {
	if desc.ProjectDemand != "" {
		return errors.New("project demand requires the supervisor event loop")
	}
	if d != nil {
		cold, finish := d.guardTransition(&desc)
		if finish != nil {
			defer finish()
		}
		if cold {
			return errors.New("project generation still retained")
		}
	}
	return spawn(desc)
}

// The controller loop serializes transitions. Admission and final release
// contend only for a short snapshot; no process operation runs under mu.
func (d *projectDemand) guardTransition(desc *api.SupervisorDaemon) (bool, func()) {
	task := canonicalSupervisorTaskName(desc.TaskName)
	key, eligible := projectDemandKeyFor(desc)
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.byTask[task]
	if desc.ProjectDemand != "" || g != nil {
		if !eligible || !g.wanted(key) {
			return true, nil
		}
	} else if !api.IsWorkspaceLSPProxyDescriptor(*desc) {
		return false, nil
	}
	if d.launching[task] != nil {
		return true, nil
	}
	if d.launching == nil {
		d.launching = make(map[string]chan struct{})
	}
	done := make(chan struct{})
	d.launching[task] = done
	return false, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.launching, task)
		close(done)
	}
}

// Returns with the owner lock held. The launch owner records the exact
// child before either a late failure or the last release can lose it.
func (g *projectDemandGeneration) lockForSettlement() {
	d := g.owner
	d.mu.Lock()
	for d.byTask[g.key.taskName] == g {
		done := d.launching[g.key.taskName]
		if done == nil {
			return
		}
		d.mu.Unlock()
		<-done
		d.mu.Lock()
	}
}

func (d *projectDemand) recordLaunch(desc *api.SupervisorDaemon, child terminationExpectedTuple) {
	if desc.ProjectDemand == "" || !child.Valid {
		return
	}
	key, ok := projectDemandKeyFor(desc)
	if !ok || key.taskName != child.CanonicalTaskName {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.byTask[key.taskName]; g != nil && g.key == key && g.phase == projectDemandStarting && g.automatic == nil {
		g.child = child
	}
}

// An accepted exit invalidates readiness. Only the original child's
// terminal observation can retire an otherwise uncertain drain.
func (d *projectDemand) recordExit(ev api.LoopEvent, owned bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g := d.byTask[ev.TaskName]
	// Final drain is settled by the original-exit observer after the state
	// machine has processed the exit. Never expose a successor in between.
	if g == nil || g.phase == projectDemandDraining || g.phase == projectDemandDrainFailed {
		return
	}
	if owned && g.child.Valid && exitTuple(ev) == g.child {
		g.exited = true
	}
	if g.phase == projectDemandReady || g.phase == projectDemandStarting {
		if g.startErr == nil {
			g.startErr = errors.New("project runtime exited; reinitialize the project session")
		}
		if g.phase == projectDemandReady {
			g.phase = projectDemandStartFailed
			g.cleanupRequired = !g.exited
		}
	}
}

func projectDemandKeyFor(desc *api.SupervisorDaemon) (projectDemandKey, bool) {
	if desc == nil {
		return projectDemandKey{}, false
	}
	id, ok := desc.ProjectDemandIdentity()
	if !ok {
		return projectDemandKey{}, false
	}
	return projectDemandKey{taskName: canonicalSupervisorTaskName(desc.TaskName), descriptorDigest: id}, true
}
