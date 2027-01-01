package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

var errProjectProxyPeer = errors.New("project proxy bootstrap requires its current original creator peer")

// prepareProjectProxyLaunch owns the final selector environment entry. A
// caller-supplied value cannot survive the ordinary environment merge.
func (r *daemonCreatorRecords) prepareProjectProxyLaunch(d api.SupervisorDaemon, cmd *exec.Cmd, ticket *automaticCreatorTicket) error {
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	clean := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, api.ProjectProxyLaunchEnv) {
			clean = append(clean, entry)
		}
	}
	if cmd.Env != nil || len(clean) != len(env) {
		cmd.Env = clean
	}
	if r == nil || r.routeAggregate == nil || ticket == nil {
		return nil
	}
	supervisor := r.routeAggregate.launch
	if ticket.creators != r || ticket.operation == nil || ticket.owner != supervisor.Owner ||
		ticket.operation.task != d.TaskName || !samePath(d.Command, supervisor.Peer.ImagePath) ||
		!samePath(cmd.Path, d.Command) || !samePath(cmd.Dir, d.Workspace) ||
		len(cmd.Args) == 0 || !slices.Equal(cmd.Args[1:], d.Args) {
		return errProjectProxyPeer
	}
	launch := api.ProjectProxyLaunchV1{Supervisor: supervisor, TaskName: ticket.operation.task, CreatorID: ticket.operation.id}
	raw, err := api.EncodeProjectProxyLaunch(launch)
	if err != nil {
		return err
	}
	cmd.Env = append(clean, api.ProjectProxyLaunchEnv+"="+raw)
	ticket.proxyRequired.Store(true)
	return nil
}

func serveProjectProxyBootstrap(conn net.Conn, deps ipcDispatchDeps) error {
	creators := deps.daemonCreators
	if _, protected := conn.(*aggregateIPCConn); !protected || creators == nil ||
		creators.routeAggregate == nil || deps.controllerProvider == nil || deps.supervisorLock == nil {
		return errProjectProxyPeer
	}
	supervisor := creators.routeAggregate.launch
	if deps.supervisorLock.Owner() != supervisor.Owner || !samePath(deps.stateDir, supervisor.StateDir) {
		return errProjectProxyPeer
	}
	ctrl := deps.controllerProvider()
	if ctrl == nil || ctrl.daemonCreators != creators || creators.projectDemand != &ctrl.projectDemand ||
		ctrl.tracker == nil || ctrl.tracker != deps.runtimeTracker {
		return errProjectProxyPeer
	}
	ctx, cancel := context.WithTimeout(aggregateIPCContext(creators), api.SupervisorAggregateStatusTimeout)
	defer cancel()
	// Read no application body until the kernel proves the accepted client
	// belongs to the Supervisor's user, session and executable class.
	peer, err := observeAggregateIPCClient(conn)
	if err != nil {
		return err
	}
	if peer.PID == supervisor.Peer.PID {
		return errProjectProxyPeer
	}
	peerIdentity := api.SupervisorLockOwner{PID: peer.PID, StartedAt: peer.CreationTime}
	if err := api.ValidateSupervisorStatusServerIdentityV1(peerIdentity, peer, supervisor.Peer.UserSID, supervisor.Peer.SessionID, supervisor.Peer.ImagePath); err != nil {
		return errors.Join(errProjectProxyPeer, err)
	}
	var authorized *automaticCreatorTicket
	err = api.ServeProjectProxyBootstrap(ctx, conn, func(task string, creatorID uint64) (api.ProjectProxyBootstrapV1, error) {
		ticket := ctrl.currentProjectProxyTicket(task, creatorID)
		if ticket == nil || ticket.registry == nil || ticket.owner != supervisor.Owner || ticket.proxyClaimed.Load() {
			return api.ProjectProxyBootstrapV1{}, errProjectProxyPeer
		}
		select {
		case <-ticket.accounted:
		case <-ctx.Done():
			return api.ProjectProxyBootstrapV1{}, ctx.Err()
		}
		if err := ctrl.checkProjectProxyPeer(ctx, peer, supervisor.Peer, ticket); err != nil {
			return api.ProjectProxyBootstrapV1{}, err
		}
		bootstrap, err := ticket.registry.ProjectProxyBootstrap(ticket.dispatched, ticket.owner, ticket.operation.id)
		if err != nil {
			return api.ProjectProxyBootstrapV1{}, err
		}
		if !ticket.proxyClaimed.CompareAndSwap(false, true) {
			return api.ProjectProxyBootstrapV1{}, errProjectProxyPeer
		}
		authorized = ticket
		return bootstrap, nil
	}, func() error {
		if authorized == nil {
			return errProjectProxyPeer
		}
		if _, err := ctrl.observeAutomaticCreatorListener(ctx, authorized); err != nil {
			return err
		}
		// Use the identity captured from this accepted connection. A stop
		// or lost claim during the listener probe must refuse the grant.
		return ctrl.checkProjectProxyPeer(ctx, peer, supervisor.Peer, authorized)
	})
	if err != nil {
		return err
	}
	authorized.proxyBound.Store(true)
	return nil
}

// The wire fields select a candidate only. Its creator, registry and native
// authority are obtained from the controller's original generation.
func (c *supervisorController) currentProjectProxyTicket(task string, creatorID uint64) *automaticCreatorTicket {
	demand := &c.projectDemand
	demand.mu.Lock()
	defer demand.mu.Unlock()
	g := demand.byTask[canonicalSupervisorTaskName(task)]
	if g == nil || g.phase != projectDemandStarting || g.startErr != nil || g.exited {
		return nil
	}
	ticket := g.creator
	if ticket == nil || ticket.activation == nil || ticket.activation.generation != g ||
		ticket.operation == nil || ticket.operation.task != task || ticket.operation.id != creatorID ||
		ticket.accounted == nil || !ticket.proxyRequired.Load() {
		return nil
	}
	return ticket
}

func (c *supervisorController) checkProjectProxyPeer(ctx context.Context, peer, supervisor api.SupervisorProcessIdentityV1, ticket *automaticCreatorTicket) error {
	entry, err := c.observeBoundProjectRuntime(ticket.activation.generation)
	if err != nil {
		return err
	}
	owner, err := c.automaticCreatorLiveOwner(ticket, entry)
	if err != nil {
		return err
	}
	original := api.SupervisorLockOwner{PID: entry.CurrentPID, StartedAt: entry.StartedAt.UTC().Format(time.RFC3339Nano)}
	if err := api.ValidateSupervisorStatusServerIdentityV1(original, peer, supervisor.UserSID, supervisor.SessionID, ticket.descriptor.Command); err != nil {
		return errors.Join(errProjectProxyPeer, err)
	}
	if err := observeAutomaticCreatorIdentity(ctx, owner, ticket.descriptor.Command, entry); err != nil {
		return err
	}
	if err := c.requireAutomaticCreatorOpening(ctx, ticket); err != nil {
		return err
	}
	return errors.Join(ctx.Err(), c.checkAutomaticCreatorLive(ticket, entry))
}
