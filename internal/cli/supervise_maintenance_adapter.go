package cli

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

type maintenanceStateAdapter struct {
	statePath string
	events    *api.SupervisorEventLog
	launchCtx context.Context
}

func newMaintenanceStateAdapter(statePath string, events *api.SupervisorEventLog) *maintenanceStateAdapter {
	return &maintenanceStateAdapter{statePath: statePath, events: events}
}

func (a *maintenanceStateAdapter) GetMaintenanceFiredAt(kind string) (string, bool) {
	if a == nil {
		return "", false
	}
	file, err := readSupervisorStateFile(a.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		a.emitStateError("maintenance-state-read-failed", kind, err)
		return "", false
	}
	if file == nil || file.MaintenanceFiredAt == nil {
		return "", false
	}
	v, ok := file.MaintenanceFiredAt[kind]
	return v, ok
}

func (a *maintenanceStateAdapter) SetMaintenanceFiredAt(kind, rfc3339nanoUTC string) error {
	if a == nil {
		return nil
	}
	err := mutateSupervisorStateFile(a.statePath, func(file *api.SupervisorStateFile) error {
		if file.MaintenanceFiredAt == nil {
			file.MaintenanceFiredAt = map[string]string{}
		}
		file.MaintenanceFiredAt[kind] = rfc3339nanoUTC
		return nil
	})
	if err != nil {
		// Audit emit AND propagate error to the scheduler so it can
		// activate the in-process storm prevention cache. Without
		// the propagation, a silent persist failure leaves the
		// scheduler reading stale state on the next 60s tick and
		// re-firing — consultant flagged this as the load-bearing
		// blocker on PR #243.
		a.emitStateError("maintenance-state-write-failed", kind, err)
		return err
	}
	return nil
}

func (a *maintenanceStateAdapter) AddTransientPID(p api.TransientPID) error {
	if a == nil {
		return nil
	}
	// Use the canonical file lock with cancellation. Shutdown must be
	// able to join a launch even while another writer holds that lock.
	err := api.MutateSupervisorStateIfChangedContext(a.launchCtx, a.statePath, func(file *api.SupervisorStateFile) (bool, error) {
		file.TransientPIDs = append(file.TransientPIDs, p)
		return true, nil
	})
	if err != nil {
		// Propagate to the scheduler so it can abort the fire before
		// spawning when the PID=0 claim did not persist (PR #243 bot
		// P2#3). The audit emit is retained for operator visibility.
		a.emitStateError("maintenance-transient-write-failed", p.Kind, err)
		return err
	}
	return nil
}

func (a *maintenanceStateAdapter) RemoveTransientPID(row api.TransientPID) {
	if a == nil {
		return
	}
	err := mutateSupervisorStateFile(a.statePath, func(file *api.SupervisorStateFile) error {
		out := file.TransientPIDs[:0]
		for _, p := range file.TransientPIDs {
			if p == row {
				continue
			}
			out = append(out, p)
		}
		file.TransientPIDs = out
		return nil
	})
	if err != nil {
		a.emitStateError("maintenance-transient-remove-failed", "", err)
	}
}

// RemoveTransientClaim removes the single PID=0 claim slot matching
// (PID==0, Kind, StartedAt). Identity matching (not bare PID==0)
// prevents two kinds' simultaneous claims from colliding — removing
// one kind's claim must not erase the other's still-valid in-flight
// claim (PR #243 bot P2#4). The PID==0 guard ensures a real-PID entry
// is never removed even if a (Kind, StartedAt) pair were reused.
func (a *maintenanceStateAdapter) RemoveTransientClaim(kind, startedAt string) {
	if a == nil {
		return
	}
	err := mutateSupervisorStateFile(a.statePath, func(file *api.SupervisorStateFile) error {
		out := file.TransientPIDs[:0]
		for _, p := range file.TransientPIDs {
			if p.PID == 0 && p.Kind == kind && p.StartedAt == startedAt {
				continue
			}
			out = append(out, p)
		}
		file.TransientPIDs = out
		return nil
	})
	if err != nil {
		a.emitStateError("maintenance-transient-claim-remove-failed", kind, err)
	}
}

// ReconcileTransientPIDs only discards positive exit evidence. An unresolved
// process keeps the on-disk claim too, which may be the only surviving record.
func (a *maintenanceStateAdapter) ReconcileTransientPIDs(ctx context.Context, observe func(int) (process.PIDState, error), unconfirmed []int) ([]int, error) {
	if a == nil || observe == nil {
		return nil, nil
	}
	var removed []int
	var observations []error
	err := api.MutateSupervisorStateIfChangedContext(ctx, a.statePath, func(file *api.SupervisorStateFile) (bool, error) {
		out := file.TransientPIDs[:0]
		for _, p := range file.TransientPIDs {
			if p.PID <= 0 {
				if len(unconfirmed) == 0 {
					removed = append(removed, p.PID)
					continue
				}
			} else if !slices.Contains(unconfirmed, p.PID) {
				status, err := observe(p.PID)
				if err == nil && status == process.PIDStateDead {
					removed = append(removed, p.PID)
					continue
				}
				if err != nil || status != process.PIDStateAlive {
					observations = append(observations, fmt.Errorf("liveness unconfirmed for PID %d (status %q): %v", p.PID, status, err))
				}
			}
			out = append(out, p)
		}
		file.TransientPIDs = out
		return len(removed) != 0, nil
	})
	var auditErr error
	emit := func(event string, cause error) {
		if deadline, bounded := ctx.Deadline(); bounded {
			auditErr = errors.Join(auditErr, emitSupervisorEventBefore(a.events, deadline, maintenanceStateErrorEvent(event, "", cause)))
		} else {
			a.emitStateError(event, "", cause)
		}
	}
	for _, cause := range observations {
		emit("maintenance-transient-reconcile-unconfirmed", cause)
	}
	if err != nil {
		emit("maintenance-transient-reconcile-failed", err)
		return nil, errors.Join(err, auditErr)
	}
	return removed, auditErr
}

func (a *maintenanceStateAdapter) emitStateError(event, kind string, err error) {
	if a == nil || a.events == nil || err == nil {
		return
	}
	_ = a.events.Emit(maintenanceStateErrorEvent(event, kind, err))
}

func maintenanceStateErrorEvent(event, kind string, err error) api.SupervisorEvent {
	body := map[string]any{"err": err.Error()}
	if kind != "" {
		body["kind"] = kind
	}
	return api.SupervisorEvent{Severity: "error", Source: "maintenance", Event: event, Body: body}
}

type maintenanceSpawner struct {
	events   *api.SupervisorEventLog
	graceful *gracefulCounter
	launch   func(api.MaintenanceTimer, func(api.TransientPID) error) (*maintenanceProcess, error)

	// Serialize child launch/registration with the shutdown intake seal.
	mu      sync.Mutex
	closing atomic.Bool
	procs   map[*maintenanceProcess]struct{}
}

var errMaintenanceShutdownInProgress = errors.New("maintenance spawn aborted: supervisor graceful-exit in progress")

type maintenanceProcess struct {
	pid      int
	timer    api.MaintenanceTimer
	wait     func() (exitCode int, err error)
	kill     func(context.Context) error
	done     chan struct{}
	waitErr  error
	exitCode int

	killGate     chan struct{}
	killAccepted bool
}

type maintenanceShutdownResult struct {
	Drained       int
	Killed        []int
	StillRunning  []int
	LaunchPending bool
	AuditError    error
}

func newMaintenanceSpawner(events *api.SupervisorEventLog, graceful *gracefulCounter) *maintenanceSpawner {
	return &maintenanceSpawner{
		events:   events,
		graceful: graceful,
		launch:   launchMaintenanceProcess,
		procs:    map[*maintenanceProcess]struct{}{},
	}
}

func (s *maintenanceSpawner) Start(t api.MaintenanceTimer, admit func(api.TransientPID) error) (*maintenanceRun, error) {
	if s == nil {
		return nil, errors.New("maintenance spawner is nil")
	}
	if strings.TrimSpace(t.Command) == "" {
		err := errors.New("maintenance command is empty")
		s.emitSpawnFailed(t, err)
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing.Load() || (s.graceful != nil && s.graceful.InProgress()) {
		return nil, errMaintenanceShutdownInProgress
	}

	entry, err := s.launch(t, func(row api.TransientPID) error {
		if e := admit(row); e != nil {
			return e
		}
		if s.closing.Load() || (s.graceful != nil && s.graceful.InProgress()) {
			return errMaintenanceShutdownInProgress
		}
		return nil
	})
	if entry == nil {
		s.emitSpawnFailed(t, err)
		return nil, err
	}
	entry.timer = t
	entry.done = make(chan struct{})
	entry.killGate = make(chan struct{}, 1)
	s.procs[entry] = struct{}{}
	go s.waitAndRecord(entry.pid, entry)
	run := &maintenanceRun{
		pid: entry.pid,
		kill: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), maintenanceForcedExitAllowance)
			defer cancel()
			return entry.requestKill(ctx)
		},
		wait: func() error {
			<-entry.done
			if entry.waitErr == nil {
				s.mu.Lock()
				delete(s.procs, entry)
				s.mu.Unlock()
			}
			return entry.waitErr
		},
	}
	return run, err
}

func (entry *maintenanceProcess) requestKill(ctx context.Context) error {
	select {
	case entry.killGate <- struct{}{}:
		defer func() { <-entry.killGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-entry.done:
		if entry.waitErr == nil {
			return nil
		}
	default:
	}
	if entry.killAccepted {
		return nil
	}
	err := entry.kill(ctx)
	entry.killAccepted = err == nil
	return err
}

// The existing forced-exit allowance also bounds state reconciliation
// after the natural maintenance drain deadline.
const maintenanceForcedExitAllowance = 5 * time.Second

func (s *maintenanceSpawner) Shutdown(drainDeadline time.Time) maintenanceShutdownResult {
	result := maintenanceShutdownResult{}
	if s == nil {
		return result
	}
	forceDeadline := drainDeadline.Add(maintenanceForcedExitAllowance)
	forceCtx, cancelForce := context.WithDeadline(context.Background(), forceDeadline)
	defer cancelForce()
	entries, launchPending := s.sealAndSnapshotProcesses(forceCtx)
	if launchPending {
		result.LaunchPending = true
		result.AuditError = s.emitShutdown(forceDeadline, result)
		return result
	}

	drainCtx, cancelDrain := context.WithDeadline(forceCtx, drainDeadline)
	remaining := waitMaintenanceProcesses(drainCtx, entries, &result)
	cancelDrain()
	if len(remaining) == 0 {
		return result
	}

	type killOutcome struct {
		pid int
		err error
	}
	outcomes := make(chan killOutcome, len(remaining))
	for entry := range remaining {
		go func() {
			outcomes <- killOutcome{entry.pid, entry.requestKill(forceCtx)}
		}()
	}
	var failed []killOutcome
	record := func(outcome killOutcome) {
		if outcome.err == nil {
			result.Killed = append(result.Killed, outcome.pid)
		} else {
			failed = append(failed, outcome)
		}
	}
receiveOutcomes:
	for range len(remaining) {
		select {
		case outcome := <-outcomes:
			record(outcome)
		case <-forceCtx.Done():
			// Receive already published outcomes without renewing the budget.
			for len(outcomes) != 0 {
				record(<-outcomes)
			}
			break receiveOutcomes
		}
	}

	for _, outcome := range failed {
		if err := emitSupervisorEventBefore(s.events, forceDeadline, api.SupervisorEvent{
			Severity: "error", Source: "maintenance", Event: "maintenance-shutdown-kill-failed",
			Body: map[string]any{"pid": outcome.pid, "err": outcome.err.Error()},
		}); err != nil {
			result.AuditError = errors.Join(result.AuditError, fmt.Errorf("PID %d termination request: %w", outcome.pid, errors.Join(outcome.err, err)))
		}
	}

	for entry := range waitMaintenanceProcesses(forceCtx, remaining, &result) {
		result.StillRunning = append(result.StillRunning, entry.pid)
	}
	if len(result.Killed) > 0 || len(result.StillRunning) > 0 {
		result.AuditError = errors.Join(result.AuditError, s.emitShutdown(forceDeadline, result))
	}
	return result
}

func waitMaintenanceProcesses(ctx context.Context, entries map[*maintenanceProcess]struct{}, result *maintenanceShutdownResult) map[*maintenanceProcess]struct{} {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		entries = collectFinishedMaintenance(entries, result)
		if len(entries) == 0 {
			return entries
		}
		select {
		case <-ctx.Done():
			return collectFinishedMaintenance(entries, result)
		case <-ticker.C:
		}
	}
}

func (s *maintenanceSpawner) waitAndRecord(pid int, entry *maintenanceProcess) {
	entry.exitCode, entry.waitErr = entry.wait()
	close(entry.done)
	s.emitExited(pid, entry, entry.waitErr)
}

func (s *maintenanceSpawner) sealAndSnapshotProcesses(ctx context.Context) (map[*maintenanceProcess]struct{}, bool) {
	s.closing.Store(true)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for !s.mu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, true
		case <-ticker.C:
		}
	}
	defer s.mu.Unlock()
	return s.copyProcesses(), false
}

// Quiesce cannot infer an empty register while Start holds the acquisition
// gate. A completed waiter is authoritative only if settlement succeeded.
func (s *maintenanceSpawner) quiesceProcesses(active map[int]bool) (unconfirmed bool) {
	if !s.mu.TryLock() {
		return true
	}
	defer s.mu.Unlock()
	for entry := range s.procs {
		select {
		case <-entry.done:
			active[entry.pid] = active[entry.pid] || entry.waitErr != nil
			unconfirmed = unconfirmed || entry.waitErr != nil
		default:
			active[entry.pid] = true
		}
	}
	return unconfirmed
}

func (s *maintenanceSpawner) snapshotProcesses() map[*maintenanceProcess]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copyProcesses()
}

func (s *maintenanceSpawner) copyProcesses() map[*maintenanceProcess]struct{} {
	out := make(map[*maintenanceProcess]struct{}, len(s.procs))
	for entry := range s.procs {
		out[entry] = struct{}{}
	}
	return out
}

func collectFinishedMaintenance(in map[*maintenanceProcess]struct{}, result *maintenanceShutdownResult) map[*maintenanceProcess]struct{} {
	out := make(map[*maintenanceProcess]struct{}, len(in))
	for entry := range in {
		select {
		case <-entry.done:
			if entry.waitErr == nil {
				result.Drained++
			} else {
				out[entry] = struct{}{}
			}
		default:
			out[entry] = struct{}{}
		}
	}
	return out
}

// The event log owns an asynchronous file write if the wait times out.
// Report its observed outcome without retrying or unlocking its resources.
func emitSupervisorEventBefore(events *api.SupervisorEventLog, deadline time.Time, event api.SupervisorEvent) error {
	if events == nil {
		return nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return fmt.Errorf("event %s had no remaining shutdown budget: %w", event.Event, context.DeadlineExceeded)
	}
	pending, err := events.EmitWithTimeoutTracked(event, remaining)
	if pending != nil {
		err = pending.Wait(0)
		if errors.Is(err, api.ErrSupervisorEventEmitTimeout) {
			return fmt.Errorf("event %s append still pending under event-log ownership: %w", event.Event, err)
		}
	}
	if err != nil {
		return fmt.Errorf("event %s could not be confirmed: %w", event.Event, err)
	}
	return nil
}

func (s *maintenanceSpawner) emitSpawnFailed(t api.MaintenanceTimer, err error) {
	if s == nil || s.events == nil || err == nil {
		return
	}
	_ = s.events.Emit(api.SupervisorEvent{
		Severity: "warn",
		Source:   "maintenance",
		Event:    "maintenance-spawn-failed",
		TaskName: t.Name,
		Body: map[string]any{
			"kind":    t.Kind,
			"command": t.Command,
			"err":     err.Error(),
		},
	})
}

func (s *maintenanceSpawner) emitExited(pid int, entry *maintenanceProcess, rawErr error) {
	if s == nil || s.events == nil || entry == nil {
		return
	}
	severity := "info"
	body := map[string]any{
		"pid":       pid,
		"kind":      entry.timer.Kind,
		"command":   entry.timer.Command,
		"exit_code": entry.exitCode,
	}
	if entry.exitCode != 0 || rawErr != nil {
		severity = "warn"
	}
	if rawErr != nil {
		body["wait_err"] = rawErr.Error()
	}
	if err := emitSupervisorEventBefore(s.events, time.Now().Add(maintenanceForcedExitAllowance), api.SupervisorEvent{
		Severity: severity,
		Source:   "maintenance",
		Event:    "maintenance-exited",
		TaskName: entry.timer.Name,
		Body:     body,
	}); err != nil {
		log.Printf("severity=warn event=maintenance-exit-audit-unconfirmed pid=%d exit_code=%d wait_error=%v audit_error=%v", pid, entry.exitCode, rawErr, err)
	}
}

func (s *maintenanceSpawner) emitShutdown(deadline time.Time, result maintenanceShutdownResult) error {
	severity := "info"
	if result.LaunchPending || len(result.StillRunning) > 0 {
		severity = "warn"
	}
	return emitSupervisorEventBefore(s.events, deadline, api.SupervisorEvent{
		Severity: severity,
		Source:   "maintenance",
		Event:    "maintenance-shutdown",
		Body: map[string]any{
			"drained":        result.Drained,
			"killed":         result.Killed,
			"still_running":  result.StillRunning,
			"launch_pending": result.LaunchPending,
		},
	})
}

func maintenanceTimersFromController(ctrl *supervisorController) []api.MaintenanceTimer {
	if ctrl == nil {
		return nil
	}
	return maintenanceTimersFromIntentCache(ctrl.intentCache)
}

func maintenanceTimersFromIntentCache(cache *IntentCache) []api.MaintenanceTimer {
	if cache == nil {
		return nil
	}
	snap, ok := cache.snap.Load().(*intentSnapshot)
	if !ok || snap == nil || snap.intent == nil || len(snap.intent.MaintenanceTimers) == 0 {
		return nil
	}
	out := make([]api.MaintenanceTimer, len(snap.intent.MaintenanceTimers))
	copy(out, snap.intent.MaintenanceTimers)
	return out
}

func runMaintenanceScheduler(ctxDone <-chan struct{}, graceful *gracefulCounter, sched *MaintenanceScheduler, timers func() []api.MaintenanceTimer, cadence time.Duration) {
	if sched == nil || timers == nil {
		return
	}
	if cadence <= 0 {
		cadence = 60 * time.Second
	}
	tick := func(now time.Time) {
		if graceful != nil && graceful.InProgress() {
			return
		}
		sched.Tick(now, timers())
	}
	tick(time.Now())
	ticker := time.NewTicker(cadence)
	defer ticker.Stop()
	for {
		select {
		case <-ctxDone:
			return
		case now := <-ticker.C:
			tick(now)
		}
	}
}
