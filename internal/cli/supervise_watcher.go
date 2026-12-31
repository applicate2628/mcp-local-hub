// Package cli — Task 7.2 parent-dir intent watcher with 60s poll fallback.
//
// Spec §"Reconcile loop" + plan Task 7.2.
//
// The supervisor needs to notice when the two intent files
// (supervisor-intent.json, daemon-intent.json) under <state-dir> change
// so the reconcile loop can pick up new desired-state without operator
// intervention. Sources of change:
//
//   - `mcphub install` / manifest edits — rewrite supervisor-intent.json
//     via atomic-rename through the canonical writer.
//   - `mcphub stop` / `mcphub stop --force` — rewrite daemon-intent.json
//     via the flock+atomic-rename helper.
//   - GUI Servers matrix Apply / per-client demigrate — same canonical
//     writers as above.
//
// Per spec, fsnotify is NOT required for v0.5.0 GA: the IPC `reload`
// command (Task 6.3) is the authoritative signal — clients call it
// immediately after rewriting either intent file, so the supervisor
// reconciles within milliseconds of the write. The 60s parent-dir
// poll fallback exists only to cover edge cases where the IPC reload
// was skipped (out-of-band edit, crashed client, manual file copy).
//
// Pure polling is simpler than fsnotify on Windows (where fsnotify
// requires CGO-free `ReadDirectoryChangesW` wrapping) and on macOS
// (where kqueue file watches are notoriously chatty under high I/O).
// The 60s cadence is the spec-mandated upper bound on watch-miss
// latency; tests inject a shorter pollInterval to exercise the
// fire path in <1s wall-clock.
//
// The watcher tracks mtime changes on the two intent filenames only.
// Other files under <state-dir> (supervisor.lock, supervisor-events.log,
// supervisor-state.json) are owned by their own lifecycle paths and
// must NOT trigger a reconcile — touching them would mean a noisy
// audit-log append fires a full intent re-read every time.
//
// File-absent ↔ file-present transitions count as changes: a daemon
// added to a freshly-created supervisor-intent.json must trigger
// reconcile, and a wiped daemon-intent.json (operator manually
// removed the file to clear all stops) must also propagate. The
// detection uses a separate "tracked map" instead of just comparing
// time.Time zero values so the absent ↔ absent steady state stays
// quiet.
package cli

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// watchedIntentFiles is the canonical list of filenames the watcher
// tracks under <state-dir>. Kept package-private so the reconcile
// loop can't accidentally widen the surface — adding a new tracked
// file is a deliberate code change in this file.
//
// Phase 4-E2: daemon-intent.json is DROPPED from this list. After E2 the
// supervisor-intent.json `stops` sub-block is the SOLE stop source (the
// boot-merge deletes daemon-intent.json + its writers are gone), so a write
// that changes a stop now bumps supervisor-intent.json's mtime — already
// tracked. A perpetually-absent daemon-intent.json need not be polled.
var watchedIntentFiles = []string{
	"supervisor-intent.json",
}

// IntentWatcher polls the canonical intent file. It remembers only the
// observation that prompted an accepted reload, not a later stat that
// could describe a write the callback never read.
type IntentWatcher struct {
	reallocWake    <-chan struct{}
	refreshPending func(context.Context)
	stateDir       string
	pollInterval   time.Duration
	onChange       func() bool
	last           intentWatchSnapshot
	primed         bool
}

type intentWatchSnapshot map[string]os.FileInfo

// NewIntentWatcher adapts callbacks that have no read failure to report.
func NewIntentWatcher(stateDir string, pollInterval time.Duration, onChange func()) *IntentWatcher {
	if onChange == nil {
		return newAcknowledgingIntentWatcher(stateDir, pollInterval, nil)
	}
	return newAcknowledgingIntentWatcher(stateDir, pollInterval, func() bool {
		onChange()
		return true
	})
}

func newAcknowledgingIntentWatcher(stateDir string, pollInterval time.Duration, onChange func() bool) *IntentWatcher {
	if pollInterval <= 0 {
		pollInterval = 60 * time.Second
	}
	return &IntentWatcher{stateDir: stateDir, pollInterval: pollInterval, onChange: onChange}
}

// Run polls until ctx is canceled. Production primes the observation before
// loading its initial intent; independent callers otherwise take a quiet
// initial baseline. An unknown baseline is retried, not acknowledged.
func (w *IntentWatcher) Run(ctx context.Context) {
	if !w.primed {
		w.snapshotMtimes()
	}
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.poll(ctx)
			if w.refreshPending != nil {
				w.refreshPending(ctx)
			}
		case <-w.reallocWake:
			if w.refreshPending != nil {
				w.refreshPending(ctx)
			}
		}
	}
}

func (w *IntentWatcher) poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	snapshot := observeIntentWatchFiles(w.stateDir)
	if snapshot == nil || !w.differs(snapshot) {
		return
	}
	if w.onChange != nil && !w.onChange() {
		return // failed reload: keep pending even if the file does not change again
	}
	if ctx.Err() == nil {
		w.last = snapshot
	}
}

// observeIntentWatchFiles returns nil if presence cannot be established.
// Missing files are a valid, present map with the missing entries omitted.
func observeIntentWatchFiles(stateDir string) intentWatchSnapshot {
	snapshot := make(intentWatchSnapshot, len(watchedIntentFiles))
	for _, name := range watchedIntentFiles {
		info, err := observeIntentWatchFile(filepath.Join(stateDir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil
		}
		snapshot[name] = info
	}
	return snapshot
}

func (w *IntentWatcher) snapshotMtimes() {
	w.last = observeIntentWatchFiles(w.stateDir)
}

func (w *IntentWatcher) detectChange() bool {
	snapshot := observeIntentWatchFiles(w.stateDir)
	return snapshot != nil && w.differs(snapshot)
}

func (w *IntentWatcher) differs(snapshot intentWatchSnapshot) bool {
	if w.last == nil || len(snapshot) != len(w.last) {
		return true
	}
	for name, now := range snapshot {
		before, ok := w.last[name]
		if !ok || !now.ModTime().Equal(before.ModTime()) || now.Size() != before.Size() || !os.SameFile(now, before) {
			return true
		}
	}
	return false
}
