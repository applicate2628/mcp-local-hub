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
)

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
	return exchangeRouteProjectDemand(lifetime, conn, req, func(ctx context.Context) (func(context.Context) error, error) {
		if err := check(ctx); err != nil {
			return nil, err
		}
		if req.Enrollment != nil {
			return deps.projectEnrollment.acquire(ctx, *req.Enrollment, ctrl, check, currentRoute)
		}
		kind := projectDemandOperation
		if req.Consumer {
			kind = projectDemandConsumer
		}
		return ctrl.acquireBoundProject(ctx, req.Selector, req.Language, req.RegistrationID, req.ExpectedPort, kind, currentRoute)
	}, check)
}

type boundProjectAcquire func(context.Context) (func(context.Context) error, error)

// A held connection stays idle until release, disconnect or shutdown.
func exchangeRouteProjectDemand(lifetime context.Context, conn net.Conn, req api.ProjectDemandOpen, acquire boundProjectAcquire, current func(context.Context) error) (retErr error) {
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	// Read during startup too so disconnect cancels just that waiter.
	wait, cancel := context.WithCancel(lifetime)
	defer cancel()
	read := make(chan error, 1)
	go func() {
		err := api.ReadRouteProjectDemandRelease(conn, req.ID)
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
	write := func(state string, failed bool) error {
		if err := conn.SetWriteDeadline(time.Now().Add(api.SupervisorAggregateStatusTimeout)); err != nil {
			return err
		}
		if failed {
			return writeAggregateFailure(conn, req.ID, "PROJECT_DEMAND_UNAVAILABLE", "verify the trusted registration and Supervisor readiness")
		}
		return writeIPCFrame(conn, api.IPCResponse{ID: req.ID, Final: true, OK: true, Result: api.ProjectDemandAck{State: state}})
	}
	release, err := acquire(wait)
	if err != nil || release == nil {
		return errors.Join(errors.New("project demand not acquired"), err, write("", true))
	}
	// A panic in peer revalidation or response encoding still relinquishes
	// this connection's exact hold. The deferred fallback never retries.
	releaseHold := func() error {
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
	if err := current(wait); err != nil || wait.Err() != nil {
		return errors.Join(err, wait.Err(), releaseHold(), write("", true))
	}
	if err := write("ready", false); err != nil {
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
			return errors.Join(err, releaseErr, write("", true))
		}
		return errors.Join(err, releaseErr)
	}
	return errors.Join(releaseErr, write("released", releaseErr != nil))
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
