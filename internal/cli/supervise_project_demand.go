package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

type automaticProjectDemandRuntime struct {
	registry *api.Registry
	resolver *lsp_routing.WorkspaceResolver
	command  string
	starter  startPreparedDaemon
}

// Each hold belongs to one existing IPC session. Neither a task name, a
// process identity nor a launch command is chosen by the requesting peer.
func serveRouteProjectDemand(conn net.Conn, deps ipcDispatchDeps) error {
	creators := deps.daemonCreators
	lifetime := aggregateIPCContext(creators)
	open, cancel := context.WithTimeout(lifetime, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	deadline, _ := open.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	original, generation, pid, err := creators.observeRouteAggregatePeer(open, conn, deps.runtimeTracker)
	if err != nil {
		return writeAggregateFailure(conn, 0, "PROJECT_DEMAND_ROUTE_REQUIRED", "current original Route peer required")
	}
	req, err := api.ReadRouteProjectDemandOpen(conn)
	if err != nil {
		return writeAggregateFailure(conn, 0, "PROJECT_DEMAND_INVALID", "expected a project demand request")
	}
	if deps.controllerProvider == nil || deps.reconcileReady == nil || !deps.reconcileReady.Load() {
		return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_UNAVAILABLE", "supervisor not ready")
	}
	ctrl := deps.controllerProvider()
	if ctrl == nil || open.Err() != nil {
		return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_UNAVAILABLE", "supervisor unavailable")
	}
	if req.Automatic != nil && deps.automaticProjectDemand == nil &&
		(deps.automaticProjectLookup == nil || req.Automatic.Binding != nil) {
		return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_UNAVAILABLE", "automatic project demand unavailable")
	}
	check := func(ctx context.Context) error {
		proof, cancelProof := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
		defer cancelProof()
		current, gen, peer, err := creators.observeRouteAggregatePeer(proof, conn, deps.runtimeTracker)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil || current != original || gen != generation || peer != pid {
			return errAggregatePeerChanged
		}
		return nil
	}
	row, found := deps.runtimeTracker.Get(api.BuiltinRouteTaskName)
	if !found || row.PIDGeneration != generation || row.CurrentPID != pid {
		return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_ROUTE_REQUIRED", "original Route changed")
	}
	currentRoute := func() error {
		gen, err := creators.currentRouteAggregateGeneration(deps.runtimeTracker, original, pid, row.StartedAt)
		if err != nil || gen != generation {
			return errAggregatePeerChanged
		}
		return nil
	}
	peer := projectDemandPeer{original: original, generation: generation, pid: pid}
	return exchangeRouteProjectDemand(lifetime, conn, req, func(ctx context.Context) (api.AutomaticProjectTarget, func(context.Context) error, error) {
		var noTarget api.AutomaticProjectTarget
		if err := check(ctx); err != nil {
			return noTarget, nil, err
		}
		if req.Automatic != nil {
			if deps.automaticProjectDemand != nil {
				return acquireComposedAutomaticProject(ctx, deps, ctrl, *req.Automatic, peer, currentRoute)
			}
			return ctrl.acquireReadyAutomaticProject(ctx, *req.Automatic, peer, currentRoute, deps.automaticProjectLookup)
		}
		if req.Enrollment != nil {
			release, err := deps.projectEnrollment.acquire(ctx, *req.Enrollment, ctrl, check, currentRoute)
			return noTarget, release, err
		}
		kind := projectDemandOperation
		if req.Consumer {
			kind = projectDemandConsumer
		}
		release, err := ctrl.acquireBoundProject(ctx, req.Selector, req.Language, req.RegistrationID, req.ExpectedPort, kind, currentRoute)
		return noTarget, release, err
	}, check)
}

func acquireComposedAutomaticProject(ctx context.Context, deps ipcDispatchDeps, ctrl *supervisorController, req api.AutomaticProjectRequest, peer projectDemandPeer, currentRoute func() error) (api.AutomaticProjectTarget, func(context.Context) error, error) {
	owner, err := automaticProjectDemandOwner(deps, ctrl)
	if err != nil {
		return api.AutomaticProjectTarget{}, nil, err
	}
	runtime := deps.automaticProjectDemand
	if req.Join != nil {
		return ctrl.joinBoundAutomaticProject(ctx, req, peer, currentRoute, runtime.resolver)
	}
	return ctrl.openAutomaticProject(ctx, req, peer, currentRoute, runtime.registry, runtime.resolver, runtime.command,
		func(ctx context.Context, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, activation *projectDemandActivation) error {
			return ctrl.startAutomaticCreator(ctx, runtime.registry, owner, reservation, descriptor, activation, runtime.starter)
		})
}

func automaticProjectDemandOwner(deps ipcDispatchDeps, ctrl *supervisorController) (api.SupervisorLockOwner, error) {
	runtime := deps.automaticProjectDemand
	creators := deps.daemonCreators
	if runtime == nil || runtime.registry == nil || runtime.resolver == nil || runtime.starter == nil || runtime.command == "" ||
		creators == nil || creators.routeAggregate == nil || deps.supervisorLock == nil || deps.runtimeTracker == nil ||
		ctrl == nil || ctrl.daemonCreators != creators || creators.projectDemand != &ctrl.projectDemand || ctrl.tracker != deps.runtimeTracker {
		return api.SupervisorLockOwner{}, errors.New("automatic project demand owner unavailable")
	}
	supervisor := creators.routeAggregate.launch
	if deps.supervisorLock.Owner() != supervisor.Owner || !samePath(deps.stateDir, supervisor.StateDir) ||
		!samePath(runtime.command, supervisor.Peer.ImagePath) {
		return api.SupervisorLockOwner{}, errors.New("automatic project demand owner changed")
	}
	return supervisor.Owner, nil
}

type routeProjectAcquire func(context.Context) (api.AutomaticProjectTarget, func(context.Context) error, error)

// A held connection stays idle until release, disconnect or shutdown.
func exchangeRouteProjectDemand(lifetime context.Context, conn net.Conn, req api.ProjectDemandOpen, acquire routeProjectAcquire, current func(context.Context) error) (retErr error) {
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	// Read during startup too so disconnect cancels just that waiter.
	wait, cancel := context.WithCancel(lifetime)
	defer cancel()
	read := make(chan error, 1)
	go func() {
		err := api.ReadRouteProjectDemandRelease(conn, req.ID)
		// Invalidate any consumer reference before a release worker runs.
		cancel()
		read <- err
	}()
	joined := false
	defer func() {
		if !joined {
			if err := conn.SetReadDeadline(time.Now()); err != nil {
				retErr = errors.Join(retErr, err, conn.Close())
			}
			<-read
		}
	}()
	write := func(ack *api.ProjectDemandAck) error {
		if err := conn.SetWriteDeadline(time.Now().Add(api.SupervisorAggregateStatusTimeout)); err != nil {
			return err
		}
		if ack == nil {
			return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_UNAVAILABLE", "verify the trusted registration and Supervisor readiness")
		}
		return writeIPCFrame(conn, api.IPCResponse{ID: req.ID, Final: true, OK: true, Result: ack})
	}
	target, release, err := acquire(wait)
	// A panic in peer revalidation or response encoding still relinquishes
	// this connection's exact hold. The deferred fallback never retries.
	releaseHold := func() error {
		cancel()
		if release == nil {
			return nil
		}
		held := release
		release = nil
		ctx, done := context.WithTimeout(context.WithoutCancel(lifetime), api.DefaultReconcileTimeout)
		defer done()
		return held(ctx)
	}
	defer func() { retErr = errors.Join(retErr, releaseHold()) }()
	if err != nil || release == nil {
		return errors.Join(errors.New("project demand not acquired"), err, releaseHold(), write(nil))
	}
	if err := current(wait); err != nil || wait.Err() != nil {
		return errors.Join(err, wait.Err(), releaseHold(), write(nil))
	}
	ready := api.ProjectDemandAck{State: "ready"}
	if req.Automatic != nil && req.Automatic.Join == nil {
		if !target.Valid() || target.OperationRef != "" ||
			(req.Automatic.ExpectedRegistrationID != "" && target.RegistrationID != req.Automatic.ExpectedRegistrationID) {
			return errors.Join(errors.New("automatic project demand target unavailable"), releaseHold(), write(nil))
		}
		ready.Target = &target
	} else if req.Automatic != nil && req.Automatic.Binding != nil {
		join := req.Automatic.Join
		grant := api.ProjectOperationGrant{Binding: *req.Automatic.Binding, Reference: target.OperationRef}
		if join == nil || target.RegistrationID != join.RegistrationID || target.Port != join.Port ||
			target.ConsumerRef != join.ConsumerRef || !grant.Valid() {
			return errors.Join(errors.New("automatic project operation grant unavailable"), releaseHold(), write(nil))
		}
		ready.Target = &target
	} else if target != (api.AutomaticProjectTarget{}) {
		return errors.Join(errors.New("unexpected automatic project demand target"), releaseHold(), write(nil))
	}
	if err := write(&ready); err != nil {
		return errors.Join(err, releaseHold())
	}
	select {
	case err = <-read:
		joined = true
	case <-lifetime.Done():
		err = lifetime.Err()
	}
	releaseErr := releaseHold()
	if err != nil {
		if joined && !errors.Is(err, io.EOF) && !api.IsRouteAggregatePeerClosed(err) {
			return errors.Join(err, releaseErr, write(nil))
		}
		return errors.Join(err, releaseErr)
	}
	if releaseErr != nil {
		return errors.Join(releaseErr, write(nil))
	}
	return write(&api.ProjectDemandAck{State: "released"})
}

// Called only for an already scoped tool invocation. Manual Route instances
// have no creator proof, and may never fall back to an unverified launch.
func routeProjectDemand(ctx context.Context, row api.WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
	enabled, err := api.RouteProjectDemandEnabled(ctx, row)
	if err != nil || !enabled {
		return nil, err
	}
	launch, err := routeProjectDemandLaunch()
	if err != nil {
		return nil, err
	}
	return api.AcquireRouteProjectDemand(ctx, launch, row, consumer)
}

func routeProjectDemandLaunch() (api.RouteAggregateLaunch, error) {
	encoded, issued := os.LookupEnv(routeAggregateLaunchEnv)
	var launch api.RouteAggregateLaunch
	if !issued || json.Unmarshal([]byte(encoded), &launch) != nil {
		return api.RouteAggregateLaunch{}, errors.New("project demand requires a supervisor-owned Route")
	}
	return launch, nil
}
