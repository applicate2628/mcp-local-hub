package cli

import (
	"slices"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
)

type reallocTicket struct {
	origin         api.SupervisorDaemon
	epoch          uint64
	pidGeneration  int
	trackerPresent bool

	committedPort      atomic.Int64
	successCredited    atomic.Bool
	collisionDelivered atomic.Bool
	refreshWarned      atomic.Bool
}

func (c *supervisorController) newReallocTicket(d api.SupervisorDaemon) *reallocTicket {
	task := canonicalSupervisorTaskName(d.TaskName)
	if task == "" || !api.IsWorkspaceLSPProxyDescriptor(d) {
		return nil
	}

	value, loaded := c.respawnArmGen.Load(task)
	epoch, typed := value.(uint64)
	if !loaded || !typed || epoch == 0 {
		return nil
	}

	entry, present := c.tracker.Get(task)
	d.TaskName = task
	d.Args = slices.Clone(d.Args)
	return &reallocTicket{
		origin:         d,
		epoch:          epoch,
		pidGeneration:  entry.PIDGeneration,
		trackerPresent: present,
	}
}

func (ticket *reallocTicket) current(c *supervisorController, newPort int, requireInFlight bool) bool {
	if ticket == nil {
		return false
	}
	task := ticket.origin.TaskName
	if !c.smStateIs(task, api.StBackoffWaiting) {
		return false
	}

	entry, present := c.tracker.Get(task)
	if present != ticket.trackerPresent || (present && entry.PIDGeneration != ticket.pidGeneration) {
		return false
	}

	d, ok := c.intentCache.LookupCanonical(task)
	if !ok || d == nil {
		return false
	}
	if !api.SameLSPReallocationDescriptor(ticket.origin, *d) {
		if newPort <= 0 {
			return false
		}
		origin := ticket.origin
		moved, ok := api.MovedLSPReallocationDescriptor(origin, newPort)
		if !ok || !api.SameLSPReallocationDescriptor(moved, *d) {
			return false
		}
	}

	if requireInFlight {
		value, loaded := c.reallocInFlight.Load(task)
		inFlight, typed := value.(*reallocTicket)
		if !loaded || !typed || inFlight != ticket {
			return false
		}
	}

	if stopped, _ := c.daemonIntent.Lookup(task).IsActiveStop(time.Now().UTC()); stopped {
		return false
	}

	value, loaded := c.respawnArmGen.Load(task)
	epoch, typed := value.(uint64)
	return loaded && typed && epoch == ticket.epoch
}

// Only event consumers claim delivery; current can be called repeatedly.
func (ticket *reallocTicket) claimCollision(c *supervisorController) bool {
	return ticket.current(c, 0, false) && ticket.collisionDelivered.CompareAndSwap(false, true)
}
