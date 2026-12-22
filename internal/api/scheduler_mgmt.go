package api

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/scheduler"
)

// SchedulerUpgradeResult is one row in the per-task upgrade report.
type SchedulerUpgradeResult struct {
	TaskName string
	OldCmd   string
	NewCmd   string
	Err      string
}

// SchedulerUpgrade resolves each listed mcp-local-hub task's intended current
// specification. Existing registrations are preserved with a per-task refusal:
// the scheduler cannot condition their replacement on an observed generation.
// A task that is absent when exported can be registered with Create's atomic
// name-conflict check. Other task rows continue after an individual refusal.
func (a *API) SchedulerUpgrade(installed ...*binaryadmission.WindowsCanonicalEntryDispatchSetV2) ([]SchedulerUpgradeResult, error) {
	canonicalPath, err := persistentSchedulerEntrypoint(installed...)
	if err != nil {
		return nil, err
	}
	// Route through the newScheduler seam (not scheduler.New directly) so the
	// upgrade flow is testable without touching the real OS scheduler (r36-5).
	sch, err := newScheduler()
	if err != nil {
		return nil, err
	}
	tasks, err := sch.List("mcp-local-hub-")
	if err != nil {
		return nil, err
	}
	// Load the registry once for workspace-scoped task upgrades.
	wsByTask := workspaceTasksByName()
	var results []SchedulerUpgradeResult
	for _, t := range tasks {
		normalized := strings.TrimPrefix(t.Name, "\\")
		// Workspace-scoped shared weekly-refresh task:
		// "mcp-local-hub-workspace-weekly-refresh". parseTaskName would
		// see server="workspace" and try to load a nonexistent manifest,
		// so this task needs its own spec resolver and existing-task refusal.
		if normalized == WeeklyRefreshTaskName {
			if r := upgradeWorkspaceWeeklyRefreshTask(sch, t.Name, canonicalPath); r != nil {
				results = append(results, *r)
			}
			continue
		}
		// Workspace-scoped lazy-proxy tasks: "mcp-local-hub-lsp-<key>-<lang>".
		// parseTaskName reports server="lsp" which also lacks a manifest.
		// Cannot reuse the per-server manifest path for fresh registration.
		// Args are reconstructed from the registry entry (port, workspace,
		// language) which is already the source of truth for these tasks.
		if IsLazyProxyTaskName(normalized) {
			if r := upgradeLazyProxyTask(sch, t.Name, normalized, canonicalPath, wsByTask); r != nil {
				results = append(results, *r)
			}
			continue
		}
		srv, dmn := parseTaskName(t.Name)
		// Hub-wide weekly-refresh ("mcp-local-hub-weekly-refresh") parses
		// as ("", "weekly-refresh") — no per-server manifest to re-read,
		// so this separate legacy task is outside this upgrade owner.
		if srv == "" && dmn == "weekly-refresh" {
			continue
		}
		if srv == "" {
			results = append(results, SchedulerUpgradeResult{TaskName: t.Name, Err: "unparseable task name"})
			continue
		}
		// r36-5: parseTaskName's last-hyphen split is LOSSY for a hyphenated
		// daemon — \mcp-local-hub-demo-alpha-beta (server demo, daemon
		// alpha-beta) splits to server=demo-alpha / daemon=beta. The pre-fix
		// code then Delete+Create'd the task with Args
		// [daemon --server demo-alpha --daemon beta], which spawns the WRONG
		// server/daemon when a sibling server demo-alpha is also installed.
		// The task NAME is the authority: resolve (server, daemon) to the
		// installed server whose manifest declares a daemon producing exactly
		// t.Name. resolveSchedulerUpgradeServerDaemon returns the verified pair
		// (and the loaded manifest) or an error when no installed manifest owns
		// the task — better to skip than recreate with corrupt Args.
		m, resolvedDaemon, rerr := resolveSchedulerUpgradeServerDaemon(t.Name, srv, dmn)
		if rerr != nil {
			results = append(results, SchedulerUpgradeResult{TaskName: t.Name, Err: rerr.Error()})
			continue
		}
		dmn = resolvedDaemon
		// Re-build the task spec with current exe path.
		var args []string
		if dmn == "weekly-refresh" {
			args = []string{"restart", "--server", m.Name}
		} else {
			args = []string{"daemon", "--server", m.Name, "--daemon", dmn}
		}
		_ = m // referenced for future expansion (env, triggers)

		// Existing XML is retained with a refusal. Only clean absence admits
		// a fresh creation; the list result does not grant deletion authority.
		priorXML, err := snapshotTaskForSchedulerUpgrade(sch, t.Name)
		if err != nil {
			results = append(results, SchedulerUpgradeResult{TaskName: t.Name, Err: fmt.Sprintf("export: %v", err)})
			continue
		}
		// Anchor WorkingDir at the canonical install dir. The install
		// flow (executeInstallTo) does the same. A newly registered task must
		// not inherit a temporary install process's working directory.
		spec := scheduler.TaskSpec{
			Name:             t.Name,
			Description:      "mcp-local-hub: " + m.Name,
			Command:          canonicalPath,
			Args:             args,
			WorkingDir:       filepath.Dir(canonicalPath),
			RestartOnFailure: dmn != "weekly-refresh",
		}
		if dmn == "weekly-refresh" {
			spec.WeeklyTrigger = &scheduler.WeeklyTrigger{DayOfWeek: 0, HourLocal: 3, MinuteLocal: 0}
		} else {
			spec.LogonTrigger = true
		}
		if err := replaceTaskForSchedulerUpgrade(sch, spec, priorXML); err != nil {
			results = append(results, SchedulerUpgradeResult{TaskName: t.Name, Err: err.Error()})
			continue
		}
		results = append(results, SchedulerUpgradeResult{TaskName: t.Name, NewCmd: canonicalPath})
	}
	return results, nil
}

// snapshotTaskForSchedulerUpgrade admits either a successful, non-empty prior
// definition or confirmed absence. Callers must not delete after absence: Create
// owns conflict detection if another task occupies the name after this observation.
func snapshotTaskForSchedulerUpgrade(sch interface {
	ExportXML(string) ([]byte, error)
}, name string) ([]byte, error) {
	priorXML, err := sch.ExportXML(name)
	if err != nil {
		if errors.Is(err, scheduler.ErrTaskNotFound) && len(priorXML) == 0 {
			return nil, nil
		}
		return nil, err
	}
	if len(priorXML) == 0 {
		return nil, fmt.Errorf("%w: empty XML snapshot", scheduler.ErrTaskCorrupt)
	}
	return bytes.Clone(priorXML), nil
}

// replaceTaskForSchedulerUpgrade refuses an existing registration because the
// scheduler cannot make deletion conditional on its observed generation. Only a
// previously absent name reaches Create, whose create-only contract preserves a
// competing occupant. Uncertain creation results never authorize compensation.
func replaceTaskForSchedulerUpgrade(sch scheduler.Scheduler, spec scheduler.TaskSpec, priorXML []byte) error {
	if len(priorXML) > 0 {
		return refuseSchedulerTaskReplacement(spec.Name, priorXML)
	}
	if err := sch.Create(spec); err != nil {
		return installTaskMutationFailure(sch, spec.Name, nil, fmt.Errorf("create: %w", err))
	}
	return nil
}

// resolveSchedulerUpgradeServerDaemon resolves a per-server daemon task name to
// the (manifest, daemon) pair that ACTUALLY owns it, treating the task name as
// the authority rather than parseTaskName's lossy last-hyphen split (r36-5).
//
// hintServer/hintDaemon are parseTaskName's split candidate; they are used only
// as a deterministic tie-break, never trusted blindly. The resolver scans every
// installed server manifest and finds the (server, daemon) whose canonical task
// name `mcp-local-hub-<server>-<daemon>` (or `mcp-local-hub-<server>-weekly-refresh`)
// equals taskName EXACTLY. For \mcp-local-hub-demo-alpha-beta this returns
// (demo, "alpha-beta") when demo's manifest declares daemon alpha-beta — even
// though the lossy split says demo-alpha/beta — so the recreated task carries
// the correct Args.
//
// Resolution:
//   - exactly one installed manifest declares a daemon producing the task name
//     → that pair (the common, unambiguous case).
//   - the hint pair (parseTaskName split) round-trips to taskName AND is among
//     the matches → prefer it (stable behavior for the non-hyphenated majority).
//   - multiple matches, hint not among them → first by sorted server name
//     (deterministic; a genuine cross-server daemon-name collision is degenerate
//     and never occurs with real manifests).
//   - zero matches → error (no installed manifest owns the task; better to skip
//     than recreate with corrupt Args from the lossy split).
func resolveSchedulerUpgradeServerDaemon(taskName, hintServer, hintDaemon string) (*config.ServerManifest, string, error) {
	bare := strings.TrimPrefix(taskName, "\\")
	const prefix = "mcp-local-hub-"

	names, err := listManifestNamesEmbedFirst()
	if err != nil {
		return nil, "", fmt.Errorf("list installed manifests for %s: %v", taskName, err)
	}
	sort.Strings(names)

	type match struct {
		m      *config.ServerManifest
		daemon string
	}
	var matches []match
	for _, name := range names {
		m, lerr := loadManifestForServer("", name)
		if lerr != nil || m == nil {
			continue
		}
		// Per-server daemon tasks: exact concatenation must equal the task name.
		for _, d := range m.Daemons {
			if d.Name == "" {
				continue
			}
			if prefix+m.Name+"-"+d.Name == bare {
				matches = append(matches, match{m: m, daemon: d.Name})
			}
		}
		// Per-server weekly-refresh task: derived, not a manifest daemon.
		if prefix+m.Name+"-weekly-refresh" == bare {
			matches = append(matches, match{m: m, daemon: "weekly-refresh"})
		}
	}

	switch len(matches) {
	case 0:
		return nil, "", fmt.Errorf("no installed manifest owns task %s", taskName)
	case 1:
		return matches[0].m, matches[0].daemon, nil
	default:
		// Tie-break: prefer parseTaskName's hint pair when it round-trips to the
		// exact task name AND is among the matches; otherwise the first sorted.
		if hintServer != "" && prefix+hintServer+"-"+hintDaemon == bare {
			for _, mt := range matches {
				if mt.m.Name == hintServer && mt.daemon == hintDaemon {
					return mt.m, mt.daemon, nil
				}
			}
		}
		return matches[0].m, matches[0].daemon, nil
	}
}

// upgradeWorkspaceWeeklyRefreshTask delegates to the shared weekly owner.
// Existing registrations are refused; an absent task receives the default
// weekly spec because there is no previous trigger to preserve.
func upgradeWorkspaceWeeklyRefreshTask(sch scheduler.Scheduler, taskName, canonicalPath string) *SchedulerUpgradeResult {
	_, err := runWeeklyRefreshTaskTransaction(sch, weeklyRefreshMutation{
		taskName: taskName,
		desired: func([]byte, bool) (scheduler.TaskSpec, error) {
			return weeklyRefreshTaskSpec(canonicalPath, nil), nil
		},
	})
	if err != nil {
		if errors.Is(err, ErrWeeklyRefreshSnapshotUnavailable) {
			return &SchedulerUpgradeResult{TaskName: taskName, Err: fmt.Sprintf("export: %v", err)}
		}
		return &SchedulerUpgradeResult{TaskName: taskName, Err: err.Error()}
	}
	return &SchedulerUpgradeResult{TaskName: taskName, NewCmd: canonicalPath}
}

// upgradeLazyProxyTask resolves a `mcp-local-hub-lsp-<key>-<lang>`
// task's Command + Args and refuses replacement of an existing task. Args
// (port, workspace path, language) come from the registry entry
// which is the source of truth for these tasks. Missing registry
// entry surfaces as an error — upgrading a task with no registry
// row would produce a broken config, better to let the operator
// re-register.
func upgradeLazyProxyTask(sch scheduler.Scheduler, taskName, normalizedName, canonicalPath string, wsByTask map[string]WorkspaceEntry) *SchedulerUpgradeResult {
	entry, ok := wsByTask[normalizedName]
	if !ok {
		return &SchedulerUpgradeResult{TaskName: taskName, Err: "no registry entry for workspace-proxy task; run mcphub register to rebuild"}
	}
	priorXML, err := snapshotTaskForSchedulerUpgrade(sch, taskName)
	if err != nil {
		return &SchedulerUpgradeResult{TaskName: taskName, Err: fmt.Sprintf("export: %v", err)}
	}
	spec := scheduler.TaskSpec{
		Name:        taskName,
		Description: fmt.Sprintf("mcp-local-hub: workspace %s lang %s", entry.WorkspacePath, entry.Language),
		Command:     canonicalPath,
		Args: []string{
			"daemon", "workspace-proxy",
			"--port", fmt.Sprintf("%d", entry.Port),
			"--workspace", entry.WorkspacePath,
			"--language", entry.Language,
		},
		WorkingDir:       filepath.Dir(canonicalPath),
		RestartOnFailure: true,
		LogonTrigger:     true,
	}
	if err := replaceTaskForSchedulerUpgrade(sch, spec, priorXML); err != nil {
		return &SchedulerUpgradeResult{TaskName: taskName, Err: err.Error()}
	}
	return &SchedulerUpgradeResult{TaskName: taskName, NewCmd: canonicalPath}
}

// WeeklyRefreshSet creates an absent hub-wide weekly-refresh scheduler task.
// An existing registration is retained because replacement cannot be bound to
// its observed generation. Schedule format is "<DAY> <HH:MM>" where DAY is a
// 3-letter abbreviation (SUN|MON|...|SAT, case-insensitive).
func (a *API) WeeklyRefreshSet(schedule string, installed ...*binaryadmission.WindowsCanonicalEntryDispatchSetV2) error {
	day, hr, min, err := parseWeeklyRefreshSchedule(schedule)
	if err != nil {
		return err
	}
	canonicalPath, err := persistentSchedulerEntrypoint(installed...)
	if err != nil {
		return err
	}
	sch, err := newScheduler()
	if err != nil {
		return err
	}
	const taskName = "mcp-local-hub-weekly-refresh"
	priorXML, err := snapshotTaskForSchedulerUpgrade(sch, taskName)
	if err != nil {
		return fmt.Errorf("observe prior weekly refresh task: %w", err)
	}
	return replaceTaskForSchedulerUpgrade(sch, scheduler.TaskSpec{
		Name:             taskName,
		Description:      "mcp-local-hub: weekly refresh (restart --all)",
		Command:          canonicalPath,
		Args:             []string{"restart", "--all"},
		WorkingDir:       filepath.Dir(canonicalPath),
		WeeklyTrigger:    &scheduler.WeeklyTrigger{DayOfWeek: day, HourLocal: hr, MinuteLocal: min},
		RestartOnFailure: false,
	}, priorXML)
}

// WeeklyRefreshDisable removes the hub-wide weekly-refresh task.
// Per-manifest weekly_refresh: true entries are not affected.
func (a *API) WeeklyRefreshDisable() error {
	sch, err := scheduler.New()
	if err != nil {
		return err
	}
	return sch.Delete("mcp-local-hub-weekly-refresh")
}

// parseWeeklyRefreshSchedule parses "<DAY> <HH:MM>" into numeric parts.
// DAY: SUN=0, MON=1, TUE=2, WED=3, THU=4, FRI=5, SAT=6 (matches Go's Weekday).
func parseWeeklyRefreshSchedule(s string) (day, hour, min int, err error) {
	parts := strings.SplitN(strings.TrimSpace(s), " ", 2)
	if len(parts) != 2 {
		return 0, 0, 0, fmt.Errorf("expected '<DAY> <HH:MM>', got %q", s)
	}
	dayMap := map[string]int{"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6}
	day, ok := dayMap[strings.ToUpper(parts[0])]
	if !ok {
		return 0, 0, 0, fmt.Errorf("unknown day %q (use SUN..SAT)", parts[0])
	}
	hm := strings.SplitN(parts[1], ":", 2)
	if len(hm) != 2 {
		return 0, 0, 0, fmt.Errorf("expected HH:MM, got %q", parts[1])
	}
	hour, err = strconv.Atoi(hm[0])
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, 0, fmt.Errorf("invalid hour %q", hm[0])
	}
	min, err = strconv.Atoi(hm[1])
	if err != nil || min < 0 || min > 59 {
		return 0, 0, 0, fmt.Errorf("invalid minute %q", hm[1])
	}
	return day, hour, min, nil
}

// _ keeps config import alive for future use in this file.
var _ = config.KindGlobal
