// Package cli — Task 9.1 maintenance-timer scheduler + Task 9.2
// transient PID tracking with per-timer mutex.
//
// Spec §"Maintenance timer scheduler (detail)" + §"Single-run guard +
// transient tracking" + §"Graceful exit + quiesce drain"
// (docs/superpowers/specs/2026-05-16-v0.5.0-supervisor-architecture.md
// lines 452-483).
//
// Fixed-cadence in-process evaluator. Two kinds in v0.5.0:
//   - workspace-weekly-refresh — Sunday 03:00 local
//   - server-weekly-refresh    — Sunday 03:00 local
//
// Both fire weekly with DST + sleep catch-up. Persistence is
// `supervisor-state.maintenance_fired_at[key]` serialised as
// RFC3339Nano UTC (Z-suffix) — comparison uses time.Time arithmetic
// only, never manual hour math. key is Kind for legacy single-instance
// timers and Kind:Server for server-scoped timers.
//
// Task 9.2 extensions (additive to Task 9.1):
//
//   - `Spawner` interface abstracts the OS-level spawn so tests can
//     inject a synthetic process surface; production wiring (a later
//     task) uses os/exec.
//   - Per-timer in-process mutex serialises fires of the same timer
//     identity key; different keys run concurrently.
//   - "Record PID BEFORE syscall" invariant: a `PID=0` claim slot is
//     written to `supervisor-state.transient_pids` BEFORE
//     `Spawner.Start` is invoked, then the slot is rewritten to the
//     actual PID after spawn succeeds (or rolled back on failure).
//     The forensic property: a panic during Start leaves the PID=0
//     claim visible to outside observers.
//
// The Task 9.1 callers (`SetFireHook` only, no `SetSpawner`) keep
// working unchanged: when `spawner` is nil, Tick falls back to the
// bare fire-hook invocation with no transient pipeline.
package cli

import (
	"log"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
)

// StateStore decouples the scheduler from the on-disk
// SupervisorStateFile. Production wiring (a later task) supplies an
// adapter that persists the underlying map + transient slice. Tests
// use an in-memory implementation.
//
// Transient methods (Task 9.2 additions) MUST be safe for concurrent
// callers: the scheduler invokes them from goroutines spawned per
// fire. The production adapter is expected to take a short lock
// around each call and persist on every mutation (the on-disk file
// is the source of truth that QuiesceHandler.Drain consumes).
type StateStore interface {
	GetMaintenanceFiredAt(kind string) (string, bool)
	// SetMaintenanceFiredAt persists the per-timer-key last-fired
	// timestamp. Returns non-nil error when the underlying disk
	// write fails (transient disk error, AV scanner holding the
	// file open, quota policy denial). Scheduler uses the error to
	// activate in-process repeated-fire-storm prevention: on persist
	// failure, the cache stores the timestamp and authoritatively
	// blocks re-fire at the 60s tick cadence until either (a) a
	// subsequent persist succeeds, (b) the supervisor restarts and
	// re-warms from disk.
	SetMaintenanceFiredAt(kind, rfc3339nanoUTC string) error

	// AddTransientPID appends either the pre-launch claim or the original
	// child row. Both coexist until the scheduler settles the claim.
	AddTransientPID(p api.TransientPID) error

	// RemoveTransientPID removes the exact admitted child row. A different
	// generation can reuse the PID before an old waiter receives completion.
	RemoveTransientPID(row api.TransientPID)

	// RemoveTransientClaim removes the single PID=0 claim slot matching
	// (PID==0, Kind, StartedAt). Used for both the post-spawn claim
	// rewrite and the spawn-failure/bad-pid rollback. Identity-based
	// matching is required because two maintenance kinds can hold PID=0
	// claims simultaneously on the same tick; removing by PID alone
	// would erase the other kind's still-valid claim (PR #243 bot
	// P2#4). Implementations must require PID==0 in the match so a real
	// PID entry is never removed, and tolerate "no such claim" as a
	// no-op.
	RemoveTransientClaim(kind, startedAt string)
}

// Spawner owns the original process from launch through one observed exit.
type Spawner interface {
	// Start calls admit with the created PID and its observed creation time.
	// A non-nil run transfers custody even when Start returns an error.
	Start(t api.MaintenanceTimer, admit func(api.TransientPID) error) (*maintenanceRun, error)
}

// maintenanceRun binds cleanup to the returned launch, including when the
// kernel has already reassigned its PID before the scheduler receives exit.
type maintenanceRun struct {
	pid  int
	wait func() error // nil only after confirmed original exit
	kill func() error // request only; wait confirms settlement
}

// MaintenanceScheduler evaluates maintenance timers and fans fire
// events to a caller-supplied hook + (Task 9.2) an optional Spawner.
// Construct via NewMaintenanceScheduler; the zero value is not usable.
type MaintenanceScheduler struct {
	state    StateStore
	fireHook func(api.MaintenanceTimer)

	// Task 9.2 additions:
	spawner   Spawner
	graceful  *gracefulCounter
	mu        sync.Mutex
	preparing int                 // reservations crossing state publication and launch registration
	inflight  map[string]struct{} // keyed by maintenanceTimerIdentityKey; entry presence = "fire in progress"
	clock     func() time.Time    // UTC clock used for StartedAt timestamping in fire(); test-injectable

	// lastFiredCache is the in-process authoritative store for the
	// last-fired-at timestamp per timer identity. Closes the consultant
	// strategic concern on PR #243 (repeated-fire-storm prevention):
	// pre-PR, a transient StateStore.SetMaintenanceFiredAt failure
	// (disk full, AV scanner holding the file open, quota policy)
	// meant the persisted last-fired-at stayed at the OLD value, and
	// the next Tick (60s later) saw the same "still due" deadline and
	// re-fired — at the supervisor's 60s tick cadence, that's 60 fires
	// per hour for the duration of the disk error.
	//
	// Fix: in-process cache is authoritative for the current process
	// lifetime. State-write failures emit a warn audit event but do
	// NOT trigger re-fire because the cache update happens
	// unconditionally inside Tick, before the state-store call.
	//
	// Cross-restart durability remains the StateStore's responsibility
	// (the on-disk supervisor-state.maintenance_fired_at[key] is the
	// source of truth across supervisor cold starts). The cache only
	// covers the storm window between a transient write failure and
	// the next successful persist OR supervisor restart.
	//
	// Concurrency: lastFiredCacheMu is acquired around every read AND
	// write. Tick is single-goroutine (the production runner is a
	// single ticker goroutine), but tests can call Tick concurrently
	// across multiple kinds, and inflight goroutines reading the
	// cache via the next Tick must observe the most-recent write.
	lastFiredCacheMu sync.RWMutex
	lastFiredCache   map[string]string // timer identity key -> RFC3339Nano UTC; matches StateStore on-disk representation
}

// NewMaintenanceScheduler builds a scheduler backed by the supplied
// state store.
func NewMaintenanceScheduler(state StateStore) *MaintenanceScheduler {
	return &MaintenanceScheduler{
		state:          state,
		fireHook:       func(api.MaintenanceTimer) {}, // no-op default keeps Tick crash-free if caller forgets SetFireHook
		inflight:       map[string]struct{}{},
		clock:          func() time.Time { return time.Now().UTC() },
		lastFiredCache: map[string]string{},
	}
}

// rememberLastFiredLocally records a fire timestamp in the in-process
// cache. Authoritative for the current process lifetime; survives
// state-store write failures so a transient disk error cannot cause
// repeated-fire-storm at the 60s tick cadence (consultant blocker on
// PR #243). Safe for concurrent callers via the cache mutex.
func (s *MaintenanceScheduler) rememberLastFiredLocally(kind, rfc3339nanoUTC string) {
	s.lastFiredCacheMu.Lock()
	if s.lastFiredCache == nil {
		s.lastFiredCache = map[string]string{}
	}
	s.lastFiredCache[kind] = rfc3339nanoUTC
	s.lastFiredCacheMu.Unlock()
}

// loadLastFiredLocally reads the in-process cache, returning the
// cached value if present. Tick consults the cache before the state
// store so a state-write failure does not cause re-fire.
func (s *MaintenanceScheduler) loadLastFiredLocally(kind string) (string, bool) {
	s.lastFiredCacheMu.RLock()
	v, ok := s.lastFiredCache[kind]
	s.lastFiredCacheMu.RUnlock()
	return v, ok
}

// forgetLastFiredLocally drops the in-process cache entry for kind so
// the next parseLastFiredOrSynthesise read falls through to disk.
// Called on a SUCCESSFUL persist: a cache value left over from an
// earlier transient persist failure would otherwise win over disk
// forever (parseLastFiredOrSynthesise prefers cache), and once it aged
// past a week every 60s tick would look due → repeated-fire storm
// (PR #243 bot P1#1). On the happy path the cache is already empty so
// this is a no-op; the invariant is "cache is populated ONLY during a
// storm window, disk is authoritative otherwise".
func (s *MaintenanceScheduler) forgetLastFiredLocally(kind string) {
	s.lastFiredCacheMu.Lock()
	delete(s.lastFiredCache, kind)
	s.lastFiredCacheMu.Unlock()
}

// persistFiredAt writes the last-fired timestamp through the state
// store and reconciles the in-process storm-prevention cache in one
// place (used by both the spawner path inside fire() and the Task 9.1
// nil-spawner compat path in Tick):
//   - persist error  → cache the timestamp so the next 60s tick does
//     not re-fire while disk stays stale (storm prevention).
//   - persist success → forget any stale cache entry so disk becomes
//     authoritative again (PR #243 bot P1#1).
func (s *MaintenanceScheduler) persistFiredAt(kind, firedAt string) {
	if err := s.state.SetMaintenanceFiredAt(kind, firedAt); err != nil {
		s.rememberLastFiredLocally(kind, firedAt)
		log.Printf("severity=warn event=maintenance-state-write-failed kind=%q err=%v in-memory-cache-engaged=true", kind, err)
		return
	}
	s.forgetLastFiredLocally(kind)
}

// SetFireHook installs the callback invoked once per fired timer.
// Task 9.1: production wires this to the transient-spawn path; tests
// record fires for assertions.
//
// Task 9.2: when a Spawner is also set, the hook fires AFTER
// `Spawner.Start` returns successfully and AFTER the PID is recorded
// in state. The hook is now an observability surface, not the spawn
// surface; the spawn happens through Spawner.
func (s *MaintenanceScheduler) SetFireHook(fn func(api.MaintenanceTimer)) {
	if fn == nil {
		s.fireHook = func(api.MaintenanceTimer) {}
		return
	}
	s.fireHook = fn
}

// SetSpawner installs the process-launch surface used by the Task 9.2
// transient pipeline. When nil, Tick falls back to the Task 9.1
// fire-hook-only path (no PID tracking, no per-timer mutex
// engagement). Wiring this is required for the supervisor's
// fire-and-forget transient lifecycle.
func (s *MaintenanceScheduler) SetSpawner(sp Spawner) {
	s.spawner = sp
}

// SetClock injects a clock used by `fire()` to stamp `StartedAt` on
// the recorded `api.TransientPID`. Defaults to `time.Now().UTC()`.
// Tests use this to make StartedAt deterministic for assertions.
//
// Note: this clock is independent of the `now` value passed to Tick
// (which drives cadence math). Tick keeps using its caller-supplied
// `now`; only the StartedAt timestamp of the recorded transient comes
// from this clock.
func (s *MaintenanceScheduler) SetClock(c func() time.Time) {
	if c == nil {
		s.clock = func() time.Time { return time.Now().UTC() }
		return
	}
	s.clock = c
}

func maintenanceTimerIdentityKey(t api.MaintenanceTimer) string {
	// Prefer the launch-truth argv `--server X` over a possibly-stale/lying Server
	// field so a timer keys by the server it ACTUALLY restarts (commission PR #505
	// r6b): a lying-cache timer ({Server:demo-alpha, args restart --server demo})
	// must key under demo, not demo-alpha. Only the server-weekly-refresh timer
	// carries `--server`; a workspace timer has none, so this is inert for it and
	// falls to the field / task-name split below.
	if as := api.MaintenanceTimerArgvServer(t); as != "" {
		return t.Kind + ":" + as
	}
	if t.Server != "" {
		return t.Kind + ":" + t.Server
	}
	if t.Kind == "server-weekly-refresh" {
		server, _ := api.ParseManagedTaskName(t.Name)
		if server != "" {
			return t.Kind + ":" + server
		}
	}
	return t.Kind
}

// Tick is one evaluation pass. Called every 60s by the reconcile
// loop (Task 7.1 caller wiring lands later). Pure with respect to
// `now` and the state store for cadence math — no clock calls, no I/O.
//
// Per-timer algorithm (spec lines 458-462):
//
//   - Compute next_due from last_fired_at[key]:
//   - real last_fired_at → first Sun 03:00 local STRICTLY after it,
//     so a fire that lands exactly on Sun 03:00:00 does not re-fire
//     on the next 60s tick (PR #243 bot round-2 P2);
//   - no entry → synthetic baseline = most-recent-past Sun 03:00
//     local, with an inclusive boundary so a fresh install catches
//     up and fires on the first tick.
//   - If now >= next_due → fire.
//   - The spec's 6h split (within-6h vs. catch-up) is documentation:
//     both paths fire ONCE, so a multi-week sleep produces exactly one
//     catch-up fire on the first post-sleep tick.
//
// "Fire" routing (Task 9.2):
//
//   - When `spawner` is set: route through `fire(t, firedAt)`, which
//     engages the per-timer mutex + claim-before-syscall pipeline +
//     post-Wait drain goroutine, and persists last_fired_at ONLY after
//     the child spawns successfully (PR #243 bot P1#3).
//   - When `spawner` is nil: fall back to the Task 9.1 fire-hook-only
//     path (persist inline, then fire the hook).
//
// last_fired_at is advanced on a successful fire (spawner path: after
// Spawner.Start succeeds; compat path: inline before the hook). A fire
// skipped by the per-timer mutex (overlap) does NOT advance
// last_fired_at, so the next tick re-evaluates the same window once the
// in-flight instance finishes — the cadence does not silently skip a
// window because a prior run was slow.
func (s *MaintenanceScheduler) Tick(now time.Time, timers []api.MaintenanceTimer) {
	for _, t := range timers {
		// Operator-supported off-switch (PR #243 consultant blocker):
		// timers with Enabled set to &false are skipped entirely —
		// no fire, no transient PID, no audit event. nil + &true
		// both honor the timer (default-on). Live reload via the
		// IntentWatcher refreshes the cached intent on every
		// supervisor-intent.json mtime change, so an operator edit
		// to `enabled: false` takes effect on the next 60s tick.
		if t.Enabled != nil && !*t.Enabled {
			continue
		}
		switch t.Kind {
		case "workspace-weekly-refresh", "server-weekly-refresh":
			// known cadence — fall through to the weekly evaluator
		default:
			log.Printf("severity=warn event=unknown-maintenance-kind kind=%q name=%q", t.Kind, t.Name)
			continue
		}

		timerKey := maintenanceTimerIdentityKey(t)
		baseline, fired, found := s.parseLastFiredOrSynthesise(timerKey, now)
		if !found && timerKey != t.Kind {
			// One-way rekey migration for hosts that already recorded the
			// pre-C3 shared server-weekly-refresh fired_at. The first real
			// fire below writes timerKey; the legacy bare-kind entry is left
			// untouched so not-yet-upgraded readers can still see it.
			if legacyBaseline, legacyFired, _ := s.parseLastFiredOrSynthesise(t.Kind, now); legacyFired {
				baseline = legacyBaseline
				fired = true
			}
		}
		// Real last-fire → strictly-after boundary (a fire at exactly
		// Sun 03:00:00 must not re-fire next tick, PR #243 bot round-2
		// P2). Synthetic baseline → inclusive, so a fresh install
		// catches up on the first tick.
		var nextDue time.Time
		if fired {
			nextDue = nextSunday0300LocalAfter(baseline)
		} else {
			nextDue = nextSunday0300Local(baseline)
		}

		if !now.Before(nextDue) {
			// Fire once. Both within-6h and catch-up paths use the
			// same single-fire semantics; setting last_fired_at = now
			// rebases next_due strictly past the just-fired window, so
			// the same Tick (and any immediate follow-up Tick before
			// another Sunday elapses) cannot re-fire it.
			firedAt := now.UTC().Format(time.RFC3339Nano)

			if s.spawner == nil {
				// Task 9.1 compat path: no spawner → no spawn outcome
				// to gate on, so persist the cadence advance inline,
				// then fire the hook. persistFiredAt handles the
				// storm-prevention cache (engage on persist error,
				// clear on success). No PID tracking, no per-timer
				// mutex engagement.
				s.persistFiredAt(timerKey, firedAt)
				s.fireHook(t)
				continue
			}

			// Spawner path: DEFER the fired_at write until the child
			// is actually spawned (PR #243 bot P1#3). A transient
			// Spawner.Start failure must NOT advance the weekly cadence
			// — otherwise the next 60s tick reads the fresh timestamp,
			// computes next_due 7 days out, and silently skips the
			// whole window. fire() persists fired_at only on spawn
			// success.
			s.fire(t, firedAt, timerKey)
		}
	}
}

// fire is the Task 9.2 per-timer side-effect path. It runs the full
// claim-before-syscall pipeline + spawns a goroutine that waits for
// the transient to exit and drains it from state. `firedAt` is the
// RFC3339Nano UTC cadence timestamp Tick computed; it is persisted
// ONLY after the child spawns successfully (PR #243 bot P1#3).
//
// The pre-launch claim stays until the actual PID is recorded or the
// original child exits. The in-memory slot stays until exit is confirmed.
func (s *MaintenanceScheduler) hasPreparingLaunches() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preparing != 0
}

func (s *MaintenanceScheduler) fire(t api.MaintenanceTimer, firedAt, timerKey string) {
	// Step 1: acquire the per-timer slot.
	s.mu.Lock()
	if s.graceful != nil && s.graceful.InProgress() {
		s.mu.Unlock()
		return
	}
	if _, busy := s.inflight[timerKey]; busy {
		s.mu.Unlock()
		log.Printf("severity=warn event=maintenance-fire-skipped-busy kind=%q timer_key=%q", t.Kind, timerKey)
		return
	}
	s.inflight[timerKey] = struct{}{}
	s.preparing++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.preparing--
		s.mu.Unlock()
	}()

	// Step 2: write the PID=0 claim slot BEFORE the spawn syscall.
	// Spec §"Single-run guard + transient tracking": "Transient child
	// PID + kind + started_at recorded in supervisor-state.transient_pids
	// BEFORE the syscall." The StartedAt is this claim's identity for
	// RemoveTransientClaim, so it is captured once and reused.
	startedAt := s.clock().UTC().Format(time.RFC3339Nano)
	if err := s.state.AddTransientPID(api.TransientPID{PID: 0, Kind: t.Kind, StartedAt: startedAt}); err != nil {
		// PR #243 bot P2#3: the claim did not persist. Do NOT spawn —
		// a child launched now would be invisible to quiesce, shutdown
		// cleanup, and the cold-start reaper. Release the slot so the
		// next Tick retries; fired_at is untouched.
		s.mu.Lock()
		delete(s.inflight, timerKey)
		s.mu.Unlock()
		log.Printf("severity=error event=maintenance-claim-write-failed kind=%q err=%v", t.Kind, err)
		return
	}

	// Step 3: spawn. Deferred recovery preserves the claim on panic
	// (the forensic property) while still releasing the inflight slot
	// so the system doesn't wedge.
	var run *maintenanceRun
	var row api.TransientPID
	var startErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				// Preserve the PID=0 claim (don't roll back) for
				// forensic visibility, but release the slot and
				// re-raise the panic to the caller of Tick. The
				// scheduler is in-process; re-raising matches Go
				// convention for unexpected programmer error.
				s.mu.Lock()
				delete(s.inflight, timerKey)
				s.mu.Unlock()
				panic(r)
			}
		}()
		run, startErr = s.spawner.Start(t, func(child api.TransientPID) error {
			row = child
			if err := s.state.AddTransientPID(child); err != nil {
				log.Printf("severity=error event=maintenance-realpid-write-failed kind=%q pid=%d err=%v killing-child=true", t.Kind, child.PID, err)
				return err
			}
			return nil
		})
	}()

	if run == nil {
		s.state.RemoveTransientClaim(t.Kind, startedAt)
		s.mu.Lock()
		delete(s.inflight, timerKey)
		s.mu.Unlock()
		if startErr != nil {
			log.Printf("severity=warn event=maintenance-spawn-error kind=%q err=%v", t.Kind, startErr)
		} else {
			log.Printf("severity=warn event=maintenance-spawn-bad-pid kind=%q pid=0", t.Kind)
		}
		return
	}

	if startErr != nil {
		log.Printf("severity=error event=maintenance-start-unsettled kind=%q pid=%d err=%v", t.Kind, run.pid, startErr)
		if err := run.kill(); err != nil {
			log.Printf("severity=error event=maintenance-realpid-write-failed-kill-failed kind=%q pid=%d err=%v", t.Kind, run.pid, err)
		}
	} else {
		s.state.RemoveTransientClaim(t.Kind, startedAt)
		s.persistFiredAt(timerKey, firedAt)
	}

	go func() {
		if err := run.wait(); err != nil {
			log.Printf("severity=error event=maintenance-wait-unconfirmed kind=%q pid=%d err=%v", t.Kind, run.pid, err)
			return
		}
		if row.PID > 0 {
			s.state.RemoveTransientPID(row)
		}
		if startErr != nil {
			s.state.RemoveTransientClaim(t.Kind, startedAt)
		}
		s.mu.Lock()
		delete(s.inflight, timerKey)
		s.mu.Unlock()
	}()
	if startErr == nil {
		s.fireHook(t)
	}
}

// parseLastFiredOrSynthesise returns either the parsed last_fired_at
// entry or, when the entry is missing/empty/unparseable, a synthetic
// baseline = most-recent-past Sun 03:00 local on or before `now`.
//
// Lookup precedence (PR #243 consultant blocker — repeated-fire-storm
// prevention):
//
//  1. In-process cache (lastFiredCache). Populated ONLY when a Tick
//     fire's StateStore.SetMaintenanceFiredAt returns error. The
//     cache covers the storm window from a transient persist failure
//     to either (a) the next successful Tick that updates state,
//     (b) supervisor restart (cache drops, disk re-reads on next
//     fire). On the happy path the cache is empty and disk is the
//     sole source of truth.
//  2. StateStore.GetMaintenanceFiredAt — disk source of truth across
//     supervisor restarts and across the happy path (where the
//     cache never engages).
//
// An unparseable stored value is treated identically to a missing
// entry — the alternative would be silently never firing the timer,
// which is the worse outcome (operator sees nothing happen and has
// no diagnostic). Caller flow on first install reaches this with no
// stored entry.
//
// The second bool return reports whether the baseline is a REAL
// last-fire (from cache or disk) vs a SYNTHETIC catch-up baseline. The
// caller uses it to pick a strictly-after vs inclusive due boundary (PR
// #243 bot round-2 P2): a real fire at exactly Sun 03:00:00 must not
// re-fire next tick, but a synthetic baseline must fire on the first
// tick. The third bool reports whether the exact key had any stored
// entry (including empty or unparseable), so migration fallback can be
// limited to genuinely absent per-server keys.
func (s *MaintenanceScheduler) parseLastFiredOrSynthesise(kind string, now time.Time) (time.Time, bool, bool) {
	found := false
	if raw, ok := s.loadLastFiredLocally(kind); ok {
		found = true
		if raw != "" {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				return t, true, true
			}
			// Cache poisoning is impossible in production (only
			// rememberLastFiredLocally writes here, with a known
			// time.RFC3339Nano value) but the parse-fail branch matches
			// the state-store path defensively.
			log.Printf("severity=warn event=maintenance-last-fired-cache-unparseable kind=%q value=%q", kind, raw)
		}
	}
	if raw, ok := s.state.GetMaintenanceFiredAt(kind); ok {
		found = true
		if raw != "" {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				return t, true, true
			}
			log.Printf("severity=warn event=maintenance-last-fired-unparseable kind=%q value=%q", kind, raw)
		}
	}
	return mostRecentPastSunday0300Local(now), false, found
}

// nextSunday0300Local returns the earliest Sunday 03:00 local time
// `t` such that `t >= after`. Uses time.Date + Weekday() exclusively;
// no manual hour/second arithmetic, so DST transitions are absorbed
// by the runtime's location handling.
//
// Implementation: convert `after` to its local-zone view, build a
// candidate at this week's Sunday 03:00, and walk forward day-by-day
// until the candidate is on a Sunday and at-or-past `after`.
func nextSunday0300Local(after time.Time) time.Time {
	loc := time.Local
	a := after.In(loc)

	// Start with the same calendar day at 03:00 local.
	candidate := time.Date(a.Year(), a.Month(), a.Day(), 3, 0, 0, 0, loc)
	// Walk forward up to 7 days to land on Sunday at-or-after `after`.
	// The bound is 8 iterations to cover the worst case where the
	// starting candidate is a Sunday 03:00 already-past `after` (then
	// we step exactly 7 days forward).
	for i := 0; i < 8; i++ {
		if candidate.Weekday() == time.Sunday && !candidate.Before(after) {
			return candidate
		}
		candidate = candidate.AddDate(0, 0, 1)
	}
	// Unreachable: AddDate always lands on a Sunday within 7 steps and
	// the candidate strictly advances toward `after`. Returning the
	// last computed value preserves total-function semantics.
	return candidate
}

// nextSunday0300LocalAfter returns the earliest Sunday 03:00 local time
// `t` such that `t` is STRICTLY after `after`. Same DST-safe time.Date +
// Weekday walk as nextSunday0300Local, but with a strict `>` boundary so
// a last_fired_at landing exactly on Sunday 03:00:00 advances a full
// week instead of re-satisfying the due check on the next 60s tick
// (PR #243 bot round-2 P2). Used only for REAL last-fire baselines; the
// synthetic catch-up baseline keeps the inclusive nextSunday0300Local.
func nextSunday0300LocalAfter(after time.Time) time.Time {
	loc := time.Local
	a := after.In(loc)

	candidate := time.Date(a.Year(), a.Month(), a.Day(), 3, 0, 0, 0, loc)
	// Bound 9 covers the worst case: `after` is exactly Sunday 03:00:00,
	// so the same-day candidate is rejected (not strictly after) and we
	// step a full 7 days to the next Sunday.
	for i := 0; i < 9; i++ {
		if candidate.Weekday() == time.Sunday && candidate.After(after) {
			return candidate
		}
		candidate = candidate.AddDate(0, 0, 1)
	}
	return candidate
}

// mostRecentPastSunday0300Local returns the latest Sunday 03:00
// local time `t` such that `t <= before`. Used to synthesise a
// baseline when no last_fired_at entry exists.
func mostRecentPastSunday0300Local(before time.Time) time.Time {
	loc := time.Local
	b := before.In(loc)

	candidate := time.Date(b.Year(), b.Month(), b.Day(), 3, 0, 0, 0, loc)
	for i := 0; i < 8; i++ {
		if candidate.Weekday() == time.Sunday && !candidate.After(before) {
			return candidate
		}
		candidate = candidate.AddDate(0, 0, -1)
	}
	return candidate
}
