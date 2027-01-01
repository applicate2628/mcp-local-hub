package cli

import (
	"context"
	"errors"
	"fmt"

	"mcp-local-hub/internal/api"
)

const evProjectEnrollmentRefresh api.SMEvent = "project-enrollment-refresh"

var errProjectEnrollmentCacheChanged = errors.New("project enrollment controller snapshot changed")

type projectEnrollmentRefresh struct {
	observed            *api.SupervisorIntentFile
	persistedGeneration uint64
	row                 api.WorkspaceEntry
	descriptor          api.SupervisorDaemon
	consume             func(func() bool) bool
	result              *error
}

// activateEnrolledProject holds the exact child for an enrollment transaction.
// A new draft needs controller admission and settlement before compensation.
func (c *supervisorController) activateEnrolledProject(ctx context.Context, row api.WorkspaceEntry, descriptor api.SupervisorDaemon, lookup func(context.Context) (api.WorkspaceEntry, error), currentRoute func() error) (func(context.Context) error, error) {
	return c.activateEnrolledProjectWithGuard(ctx, row, descriptor, lookup, currentRoute, api.WithTrustedProjectLaunch)
}

func (c *supervisorController) activateEnrolledProjectWithGuard(ctx context.Context, row api.WorkspaceEntry, descriptor api.SupervisorDaemon, lookup projectDemandBindingLookup, currentRoute func() error, guard projectDemandTrustGuard) (func(context.Context) error, error) {
	if c == nil || c.intentCache == nil || c.eventLoop == nil || c.tracker == nil || c.reapIntentReader == nil || ctx == nil {
		return nil, errors.New("project enrollment controller unavailable")
	}
	if lookup == nil || currentRoute == nil || guard == nil {
		return nil, errors.New("project enrollment activation inputs unavailable")
	}
	draft := row.ProjectSelector == ""
	if draft {
		row.ProjectSelector = descriptor.ProjectDemandSelector
	}
	if row.ProjectSelector == "" || !api.MatchProjectDemandBinding(row, descriptor) {
		return nil, errors.New("project enrollment activation does not match its binding")
	}
	verifiedLookup := func(ctx context.Context) (api.WorkspaceEntry, error) {
		resolved, err := lookup(ctx)
		if err != nil {
			return resolved, err
		}
		// Runtime observations may advance during activation. Registration
		// identity and the selected workspace must remain exact.
		if resolved.ProjectSelector != row.ProjectSelector || resolved.WorkspaceKey != row.WorkspaceKey ||
			resolved.WorkspacePath != row.WorkspacePath || resolved.Language != row.Language || resolved.Port != row.Port ||
			canonicalSupervisorTaskName(resolved.TaskName) != canonicalSupervisorTaskName(row.TaskName) ||
			resolved.LSPRegistrationID != row.LSPRegistrationID || !resolved.RegisteredAt.Equal(row.RegisteredAt) {
			return resolved, errors.New("project enrollment registration changed before activation")
		}
		return resolved, nil
	}
	if err := currentRoute(); err != nil {
		return nil, err
	}
	if draft {
		projected, err := verifiedLookup(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.refreshEnrolledProject(ctx, projected, descriptor); err != nil {
			return nil, err
		}
	}
	return c.acquireBoundProjectWithResolver(ctx, row.LSPRegistrationID, row.Port, projectDemandOperation, currentRoute, guard, verifiedLookup, &descriptor, draft)
}

// Read both source snapshots off-loop. Patch only the exact observed cache.
// Unrelated rows, stop intent, and fleet-wide generation stay with the watcher.
func (c *supervisorController) refreshEnrolledProject(ctx context.Context, row api.WorkspaceEntry, expected api.SupervisorDaemon) error {
	ctx, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	for ctx.Err() == nil {
		observed := c.intentCache.CurrentIntent()
		if observed == nil {
			return errors.New("project enrollment controller intent unavailable")
		}
		persisted, err := c.reapIntentReader()
		if err != nil {
			return fmt.Errorf("read project enrollment intent: %w", err)
		}
		incoming, err := selectedProjectDemandDescriptor(persisted, row)
		if err != nil {
			return err
		}
		if persisted.IntentGeneration == 0 || persisted.IntentGeneration < observed.IntentGeneration ||
			!api.SameLSPReallocationDescriptor(expected, *incoming) {
			return errors.New("persisted project enrollment descriptor or generation changed")
		}
		task := canonicalSupervisorTaskName(incoming.TaskName)
		for _, snapshot := range []*api.SupervisorIntentFile{observed, persisted} {
			for _, other := range snapshot.Daemons {
				if canonicalSupervisorTaskName(other.TaskName) != task {
					if port, ok := api.EffectiveDaemonPort(other); ok && port == incoming.Port {
						return errors.New("project enrollment descriptor conflicts with another supervisor port owner")
					}
				}
			}
		}
		var result error
		delivery := newReallocDelivery()
		refresh := projectEnrollmentRefresh{observed: observed, persistedGeneration: persisted.IntentGeneration, row: row, descriptor: *incoming, consume: delivery.consume, result: &result}
		applied, err := delivery.postAndWait(ctx, func(postCtx context.Context) error {
			return c.eventLoop.PostCtx(postCtx, api.LoopEvent{
				Kind: evProjectEnrollmentRefresh, TaskName: task, Body: map[string]any{"refresh": refresh},
			})
		})
		if err != nil {
			return errors.Join(err, result)
		}
		if !applied && result == nil {
			return errors.New("project enrollment cache update was not acknowledged")
		}
		if !errors.Is(result, errProjectEnrollmentCacheChanged) {
			return result
		}
	}
	return ctx.Err()
}

func (c *supervisorController) consumeProjectEnrollmentRefresh(ev api.LoopEvent) {
	refresh, ok := ev.Body["refresh"].(projectEnrollmentRefresh)
	if !ok || refresh.consume == nil || refresh.result == nil {
		return
	}
	refresh.consume(func() bool {
		*refresh.result = c.applyProjectEnrollmentRefresh(ev.TaskName, refresh)
		return *refresh.result == nil
	})
}

func (c *supervisorController) applyProjectEnrollmentRefresh(task string, refresh projectEnrollmentRefresh) error {
	current := c.intentCache.CurrentIntent()
	if current != refresh.observed {
		return errProjectEnrollmentCacheChanged
	}
	if current == nil || task == "" || task != canonicalSupervisorTaskName(refresh.descriptor.TaskName) {
		return errors.New("invalid project enrollment controller snapshot")
	}
	if projectDemandStopSelected(current.Stops[task]) || projectDemandStopSelected(current.Stops[toggleSupervisorTaskNameBackslash(task)]) ||
		projectDemandStopSelected(c.daemonIntent.Lookup(task)) || (c.graceful != nil && c.graceful.InProgress()) {
		return errors.New("project enrollment is blocked by a supervisor stop")
	}
	if _, pending := c.pendingReap.Load(task); pending {
		return errors.New("project enrollment conflicts with pending descriptor removal")
	}
	if c.projectDemand.current(task) != nil {
		return errors.Join(api.ErrProjectEnrollmentActivationUncertain, errors.New("project enrollment task already has a demand generation"))
	}
	entry, _ := c.tracker.Get(task)
	if entry.CurrentPID != 0 || entry.OrphanPID != 0 {
		return errors.New("project enrollment task already has a tracked runtime")
	}
	cached, err := api.SelectProjectDemandDescriptor(current, refresh.row)
	if err != nil {
		return err
	}
	if cached != nil {
		if !api.SameLSPReallocationDescriptor(*cached, refresh.descriptor) {
			return errors.New("project enrollment descriptor conflicts with the current cache")
		}
		return nil
	}
	if _, present := c.intentCache.LookupCanonical(task); present {
		return errors.New("project enrollment would replace an existing supervisor task")
	}
	if current.IntentGeneration >= refresh.persistedGeneration {
		return errors.New("project enrollment draft does not advance the selected intent generation")
	}
	patched := *current
	patched.Daemons = append(append([]api.SupervisorDaemon(nil), current.Daemons...), refresh.descriptor)
	c.intentCache.Refresh(&patched)
	return nil
}

// Release may finish while startup still owns the generation. Compensation
// needs the startup ticket and any exact drain to finish as well.
func (c *supervisorController) settleFailedProjectEnrollment(ctx context.Context, descriptor api.SupervisorDaemon, generation *projectDemandGeneration, release func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), supervisorStartupBindDeadline(descriptor)+api.DefaultReconcileTimeout)
	defer cancel()
	releaseErr := release(ctx)
	return errors.Join(releaseErr, c.waitForFailedProjectEnrollmentSettlement(ctx, generation))
}

func (c *supervisorController) waitForFailedProjectEnrollmentSettlement(ctx context.Context, g *projectDemandGeneration) error {
	for {
		c.projectDemand.mu.Lock()
		current := c.projectDemand.byTask[g.key.taskName]
		phase, started, drained, drainErr := g.phase, g.started, g.drained, g.drainErr
		c.projectDemand.mu.Unlock()
		if current == nil {
			return nil
		}
		if current != g {
			return errors.Join(api.ErrProjectEnrollmentActivationUncertain, errors.New("project enrollment demand has a successor"))
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(api.ErrProjectEnrollmentActivationUncertain, err)
		}
		var done <-chan struct{}
		switch phase {
		case projectDemandStarting:
			done = started
		case projectDemandDraining:
			done = drained
		default:
			return errors.Join(api.ErrProjectEnrollmentActivationUncertain, drainErr, errors.New("project enrollment demand remains owned"))
		}
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}
