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
		if !strings.EqualFold(key, api.ProjectProxyLaunchEnv) && !strings.EqualFold(key, ordinaryLSPRuntimeCreatorEnv) {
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
		creators.routeAggregate == nil || deps.runtimeTracker == nil || deps.supervisorLock == nil {
		return errProjectProxyPeer
	}
	supervisor := creators.routeAggregate.launch
	if deps.supervisorLock.Owner() != supervisor.Owner || !samePath(deps.stateDir, supervisor.StateDir) {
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
	var ctrl *supervisorController
	// All stages use the same accepted native peer and current original
	// generation. Do not enter on-disk transactions here: the backend
	// creator may already hold those locks while asking for admission.
	readyOperationPeer := func(task string, creatorID uint64) (*supervisorController, *automaticCreatorTicket, DaemonRuntimeEntry, error) {
		if deps.controllerProvider == nil {
			return nil, nil, DaemonRuntimeEntry{}, errProjectProxyPeer
		}
		current := deps.controllerProvider()
		owner, err := automaticProjectDemandOwner(deps, current)
		if err != nil {
			return nil, nil, DaemonRuntimeEntry{}, err
		}
		ticket := current.currentProjectProxyTicket(task, creatorID, projectDemandReady)
		if ticket == nil || ticket.owner != owner || ticket.registry != deps.automaticProjectDemand.registry || !ticket.proxyBound.Load() {
			return nil, nil, DaemonRuntimeEntry{}, errProjectProxyPeer
		}
		entry, err := current.observeAutomaticCreatorListener(ctx, ticket)
		if err != nil {
			return nil, nil, DaemonRuntimeEntry{}, err
		}
		if err := validateOriginalProjectProxyPeer(peer, supervisor.Peer, ticket, entry); err != nil {
			return nil, nil, DaemonRuntimeEntry{}, err
		}
		return current, ticket, entry, nil
	}
	err = api.ServeProjectProxyBootstrapWithOperation(ctx, conn, func(task string, creatorID uint64) (api.ProjectProxyBootstrapV1, error) {
		if deps.controllerProvider == nil {
			return api.ProjectProxyBootstrapV1{}, errProjectProxyPeer
		}
		ctrl = deps.controllerProvider()
		if ctrl == nil || ctrl.daemonCreators != creators || creators.projectDemand != &ctrl.projectDemand ||
			ctrl.tracker != deps.runtimeTracker {
			return api.ProjectProxyBootstrapV1{}, errProjectProxyPeer
		}
		ticket := ctrl.currentProjectProxyTicket(task, creatorID, projectDemandStarting)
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
	}, func(task string, creatorID uint64) (api.OrdinaryLSPProxyProofV1, error) {
		return creators.authorizeOrdinaryLSPProxy(ctx, deps.runtimeTracker, peer, task, creatorID)
	}, api.ProjectProxyOperationHandlers{
		Redeem: func(task string, creatorID uint64, grant api.ProjectOperationGrant) error {
			current, ticket, observed, err := readyOperationPeer(task, creatorID)
			if err != nil {
				return err
			}
			return current.redeemProjectOperation(ctx, ticket, observed, grant)
		},
		CheckCreate: func(task string, creatorID uint64) error {
			current, ticket, observed, err := readyOperationPeer(task, creatorID)
			if err != nil {
				return err
			}
			return current.checkProjectOperationCreate(ctx, ticket, observed)
		},
		AdmitSend: func(task string, creatorID uint64, grant api.ProjectOperationGrant) error {
			current, ticket, observed, err := readyOperationPeer(task, creatorID)
			if err != nil {
				return err
			}
			return current.admitProjectOperationSend(ctx, ticket, observed, grant)
		},
	})
	if err != nil {
		return err
	}
	if authorized != nil {
		authorized.proxyBound.Store(true)
	}
	return nil
}

// The wire fields select a candidate only. Its creator, registry and native
// authority are obtained from the controller's original generation.
func (c *supervisorController) currentProjectProxyTicket(task string, creatorID uint64, phase projectDemandPhase) *automaticCreatorTicket {
	demand := &c.projectDemand
	demand.mu.Lock()
	defer demand.mu.Unlock()
	g := demand.byTask[canonicalSupervisorTaskName(task)]
	if g == nil || g.phase != phase || g.startErr != nil || g.exited {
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
	if err := validateOriginalProjectProxyPeer(peer, supervisor, ticket, entry); err != nil {
		return err
	}
	if err := observeAutomaticCreatorIdentity(ctx, owner, ticket.descriptor.Command, entry); err != nil {
		return err
	}
	if err := c.requireAutomaticCreatorOpening(ctx, ticket); err != nil {
		return err
	}
	return errors.Join(ctx.Err(), c.checkAutomaticCreatorLive(ticket, entry))
}

func validateOriginalProjectProxyPeer(peer, supervisor api.SupervisorProcessIdentityV1, ticket *automaticCreatorTicket, entry DaemonRuntimeEntry) error {
	original := api.SupervisorLockOwner{PID: entry.CurrentPID, StartedAt: entry.StartedAt.UTC().Format(time.RFC3339Nano)}
	if err := api.ValidateSupervisorStatusServerIdentityV1(original, peer, supervisor.UserSID, supervisor.SessionID, ticket.descriptor.Command); err != nil {
		return errors.Join(errProjectProxyPeer, err)
	}
	return nil
}
