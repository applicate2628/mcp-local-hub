package cli

import (
	"context"
	"time"

	"mcp-local-hub/internal/api"
)

// origin.TaskName and timer task keys are already canonical. The wake channel is
// never closed; the watcher exits through its context.
func (c *supervisorController) requestLSPReallocRefresh(t *reallocTicket) {
	if t == nil || t.origin.TaskName == "" {
		return
	}
	task := t.origin.TaskName
	for {
		current, loaded := c.reallocPending.LoadOrStore(task, t)
		if !loaded || current == t || current.(*reallocTicket).epoch > t.epoch {
			break
		}
		if c.reallocPending.CompareAndSwap(task, current, t) {
			break
		}
	}
	select {
	case c.reallocWake <- struct{}{}:
	default:
	}
}

// Run on watcher startup, wake, and tick. Startup must load authoritative
// intent even if no in-memory tickets survived a restart.
func (c *supervisorController) refreshPendingLSP(ctx context.Context) {
	readCurrent := c.reallocReadCurrent
	if readCurrent == nil || ctx.Err() != nil {
		return
	}

	c.reallocPending.Range(func(key, value any) bool {
		if ctx.Err() != nil {
			return false
		}
		task, ticket := key.(string), value.(*reallocTicket)
		if current, _ := c.reallocPending.Load(task); current != ticket {
			return true
		}

		observed := c.intentCache.CurrentIntent()
		intent, lease, err := readCurrent(ticket.origin)
		if lease != nil {
			defer func() { c.reportLSPReallocRelease(task, lease.Release()) }()
		}
		if err != nil && err != api.ErrLSPRegistrationBusy && ticket.refreshWarned.CompareAndSwap(false, true) {
			c.reportLSPReallocDelivery(task, "snapshot-unavailable")
		}
		if ctx.Err() != nil {
			return false
		}
		if err != nil || intent == nil || lease == nil {
			return true
		}
		if current, _ := c.reallocPending.Load(task); current != ticket {
			return true
		}

		if c.postLSPRefresh(ctx, ticket, observed, intent) {
			c.reallocPending.CompareAndDelete(task, ticket)
		}
		return ctx.Err() == nil
	})
}

func (c *supervisorController) retryLSPRefreshOnTimer(task string) bool {
	// Use the existing in-flight map. Sample it before pending so publication
	// of pending followed by removal of in-flight cannot hide the handoff.
	value, _ := c.reallocInFlight.Load(task)
	inFlight, _ := value.(*reallocTicket)
	value, _ = c.reallocPending.Load(task)
	pending, _ := value.(*reallocTicket)
	if pending != nil {
		select {
		case c.reallocWake <- struct{}{}:
		default:
		}
		return true
	}
	return inFlight != nil
}

const evLSPRefresh api.SMEvent = "lsp_refresh"

type lspRefreshEnvelope struct {
	observed *api.SupervisorIntentFile
	ticket   *reallocTicket
	intent   *api.SupervisorIntentFile
	consume  func(func() bool) bool
}

// postLSPRefresh waits for the event loop and must be called off-loop.
func (c *supervisorController) postLSPRefresh(ctx context.Context, ticket *reallocTicket, observed, intent *api.SupervisorIntentFile) bool {
	if ctx == nil || ticket == nil || intent == nil || c.eventLoop == nil {
		return false
	}
	task := canonicalSupervisorTaskName(ticket.origin.TaskName)
	if task == "" {
		return false
	}

	delivery := newReallocDelivery()
	body := lspRefreshEnvelope{ticket: ticket, observed: observed, intent: intent, consume: delivery.consume}
	applied, _ := delivery.postAndWait(ctx, func(deadline context.Context) error {
		return c.eventLoop.PostCtx(deadline, api.LoopEvent{
			Kind: evLSPRefresh, TaskName: task,
			Body: map[string]any{"refresh": body},
		})
	})
	// An acknowledged mutation stands even if the waiter also observed cancellation.
	return applied
}

func (c *supervisorController) consumeLSPRefresh(ev api.LoopEvent) {
	if ev.Kind != evLSPRefresh {
		return
	}
	body, ok := ev.Body["refresh"].(lspRefreshEnvelope)
	if !ok || body.consume == nil {
		return
	}
	body.consume(func() bool {
		task, ticket := ev.TaskName, body.ticket
		if task == "" || ticket == nil || body.intent == nil ||
			ticket.origin.TaskName != task {
			return false
		}

		if pending, _ := c.reallocPending.Load(task); pending != ticket {
			return false
		}
		if ticket.successCredited.Load() {
			return true
		}

		current := c.intentCache.CurrentIntent()
		if current == nil || current.IntentGeneration > body.intent.IntentGeneration {
			return false
		}
		agrees := sameRefreshedLSP(current, body.intent, task)

		now := time.Now().UTC()
		stopped, _ := c.daemonIntent.Lookup(task).IsActiveStop(now)
		diskStops := newDaemonIntentCache()
		if stops := body.intent.StopsAsDaemonIntentFile(); stops != nil {
			diskStops.Refresh(stops)
		}
		diskStopped, _ := diskStops.Lookup(task).IsActiveStop(now)
		if diskStopped && !stopped {
			return false // Keep the retry held until the watcher installs the stop.
		}
		if stopped {
			return agrees
		}

		port := int(ticket.committedPort.Load())
		if port <= 0 {
			return agrees
		}
		moved, ok := api.MovedLSPReallocationDescriptor(ticket.origin, port)
		incoming := body.intent.FindSupervisorDaemonByTaskName(task)
		if !ok || incoming == nil ||
			api.SameLSPReallocationDescriptor(ticket.origin, moved) ||
			!api.SameLSPReallocationDescriptor(moved, *incoming) {
			return agrees
		}
		if owner, ok := c.reallocInFlight.Load(task); ok && owner != ticket {
			return agrees
		}
		if !ticket.current(c, port, false) {
			return agrees
		}
		if current != body.observed {
			return false // Reread before patching or crediting an active ticket.
		}

		cached := current.FindSupervisorDaemonByTaskName(task)
		if cached == nil {
			return false
		}
		ready := cached
		var patched *api.SupervisorIntentFile
		if !api.SameLSPReallocationDescriptor(moved, *cached) {
			if !api.SameLSPReallocationDescriptor(ticket.origin, *cached) {
				return false
			}
			patched, ok = api.CloneIntentWithReallocatedPort(current, task, port)
			if !ok || patched == nil {
				return false
			}
			ready = patched.FindSupervisorDaemonByTaskName(task)
			if ready == nil || !api.SameLSPReallocationDescriptor(moved, *ready) {
				return false
			}
		}

		if !ticket.successCredited.CompareAndSwap(false, true) {
			return true
		}
		if patched != nil {
			c.intentCache.Refresh(patched)
		}
		c.recordCompletedReallocation(task)
		c.armRespawnBackoffTimer(*ready, task, respawnBackoffStep)
		return true
	})
}

func sameRefreshedLSP(a, b *api.SupervisorIntentFile, task string) bool {
	if a == nil || b == nil {
		return false
	}
	old := a.FindSupervisorDaemonByTaskName(task)
	current := b.FindSupervisorDaemonByTaskName(task)
	if old == nil || current == nil {
		return old == nil && current == nil
	}
	return api.SameLSPReallocationDescriptor(*old, *current)
}
