package cli

import (
	"context"
	"errors"

	"mcp-local-hub/internal/api"
)

const reallocResultHeldBodyKey = "held_lsp_realloc"

type heldLSPReallocEnvelope struct {
	task     string
	ticket   *reallocTicket
	newPort  int
	delivery *reallocDelivery
}

func (c *supervisorController) handleHeldLSPRealloc(ctx context.Context, req reallocReq) {
	if req.ticket == nil || c.eventLoop == nil || c.reallocHeldFn == nil {
		return
	}

	task := canonicalSupervisorTaskName(req.d.TaskName)
	oldPort, hasOldPort := api.EffectiveDaemonPort(req.d)
	current := func() bool {
		return ctx.Err() == nil && req.ticket.current(c, 0, true)
	}
	tracked, ok := c.reallocInFlight.Load(task)
	if task == "" || !hasOldPort || !ok || tracked != req.ticket || !current() {
		c.requestLSPReallocRefresh(req.ticket)
		return
	}

	newPort, lease, err := c.reallocHeldFn(req.d, current)
	var applied, reallocated, refresh bool
	defer func() {
		var releaseErr error
		if refresh {
			c.requestLSPReallocRefresh(req.ticket)
		}
		if lease != nil {
			releaseErr = lease.Release()
		}
		if errors.Is(err, api.ErrLockReleaseUnconfirmed) {
			if releaseErr == nil {
				releaseErr = err
			} else {
				releaseErr = errors.Join(err, releaseErr)
			}
		}
		if releaseErr != nil {
			c.reportLSPReallocRelease(task, releaseErr)
		}
		if applied && reallocated {
			details := map[string]any{
				"old_port":             oldPort,
				"new_port":             newPort,
				"reallocation_attempt": req.attempt,
				"cap":                  reallocationCap,
			}
			if err != nil || releaseErr != nil {
				details["lock_release_warning"] = "lock-release-unconfirmed"
			}
			c.emitBindAccessDenied(req.d, bindAccessDeniedActionReallocated, oldPort, details, oldPort)
		}
	}()

	switch {
	case errors.Is(err, api.ErrLSPReallocationStale):
		refresh = true
		return
	case err == api.ErrLSPRegistrationBusy:
		return
	case lease == nil:
		refresh = true
		return
	}

	outcome := reallocOutcomeFailed
	reallocated = err == nil || (newPort > 0 && errors.Is(err, api.ErrLockReleaseUnconfirmed))
	switch {
	case reallocated:
		outcome = reallocOutcomeReallocated
	case errors.Is(err, api.ErrPortPoolExhausted):
		outcome = reallocOutcomePoolExhausted
	}

	d := newReallocDelivery()
	body := map[string]any{
		reallocResultOutcomeBodyKey: outcome,
		reallocResultOldPortBodyKey: oldPort,
		reallocResultNewPortBodyKey: newPort,
		reallocResultAttemptBodyKey: req.attempt,
		reallocResultHeldBodyKey: heldLSPReallocEnvelope{
			task:     task,
			ticket:   req.ticket,
			newPort:  newPort,
			delivery: d,
		},
	}
	if err != nil {
		body[reallocResultErrBodyKey] = err.Error()
	}
	event := api.LoopEvent{Kind: evReallocApplied, TaskName: task, Body: body}
	var waitErr error
	applied, waitErr = d.postAndWait(ctx, func(deadline context.Context) error {
		return c.eventLoop.PostCtx(deadline, event)
	})
	refresh = !applied
	if refresh && reallocated && newPort > 0 {
		req.ticket.committedPort.Store(int64(newPort))
	}
	if waitErr != nil && !applied {
		c.reportLSPReallocDelivery(task, "delivery-unconfirmed")
	}
}

func (c *supervisorController) consumeHeldLSPRealloc(ev api.LoopEvent) {
	if ev.Kind != evReallocApplied {
		return
	}
	held, ok := ev.Body[reallocResultHeldBodyKey].(heldLSPReallocEnvelope)
	if !ok || held.delivery == nil {
		return
	}

	held.delivery.consume(func() bool {
		if held.ticket == nil || held.task == "" || ev.TaskName != held.task {
			return false
		}
		newPort, ok := ev.Body[reallocResultNewPortBodyKey].(int)
		if !ok || newPort != held.newPort {
			return false
		}
		tracked, ok := c.reallocInFlight.Load(held.task)
		if !ok || tracked != held.ticket || !held.ticket.current(c, newPort, true) {
			return false
		}
		if ev.Body[reallocResultOutcomeBodyKey] == reallocOutcomeReallocated && !held.ticket.successCredited.CompareAndSwap(false, true) {
			return true
		}
		c.applyReallocOutcome(ev)
		return true
	})
}
func (c *supervisorController) reportLSPReallocRelease(task string, err error) {
	if err != nil {
		c.reportLSPReallocDelivery(task, "lock-release-unconfirmed")
	}
}

func (c *supervisorController) reportLSPReallocDelivery(task, reason string) {
	if c.events != nil {
		_ = c.events.Emit(api.SupervisorEvent{Severity: api.SupervisorEventSeverityWarn, Source: api.SupervisorEventSourceRestartPolicy, Event: "lsp-reallocation-unconfirmed", TaskName: task, Body: map[string]any{"reason": reason}})
	}
}
