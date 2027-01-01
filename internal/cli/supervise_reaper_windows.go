//go:build windows

// Windows startup can reconcile stale observations. Only the original
// maintenance spawner retains authority over its Job, so a saved PID and
// timestamp never authorize termination after a supervisor restart.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

// ReaperResult reports what the reaper did during this supervisor cold
// start. Fields mirror the POSIX surface so cross-platform tests compile
// against the same API. See the POSIX impl for field semantics.
type ReaperResult struct {
	KilledPIDs        []int         // maintenance transients killed (after the start-time gate)
	SkippedPIDs       []int         // unresolved records retained for operator review
	DisplacedPIDs     []int         // exact original creation time disproved by current PID
	DeadPIDs          []int         // PIDs already gone or PID<=0 claim slots (no kill needed)
	KillErrors        map[int]error // PIDs where the tree-kill returned an error; retained in state
	ClearedTransients int           // number of dead or displaced rows removed
	SettleDuration    time.Duration // actual settle wait
}

// ReaperDeps allows test injection. Production wires only StateDir; the
// rest fall back to the Windows defaults below. The shared fixture fields
// also exist on the POSIX surface.
type ReaperDeps struct {
	StateDir           string
	ReadState          func(path string) (*api.SupervisorStateFile, error)
	WriteState         func(path string, s *api.SupervisorStateFile) error
	PIDAlive           func(pid int) bool
	ObservePID         func(pid int) (process.PIDState, error)
	ProcessIdentity    func(pid int) (basename, cmdline string, uid int, ok bool)
	CurrentUID         func() int
	KillProcessGroup   func(pid int) error
	KillProcess        func(pid int) error
	ProcessStartTime   func(pid int) (time.Time, bool)
	StartedAtTolerance time.Duration
	SettleDuration     time.Duration
	Now                func() time.Time
}

// ReapStaleTransients removes confirmed dead or displaced rows. A live
// matching PID, a legacy timestamp, or a failed query remains unresolved.
func ReapStaleTransients(ctx context.Context, deps ReaperDeps) (ReaperResult, error) {
	res := ReaperResult{}

	customStateIO := deps.ReadState != nil || deps.WriteState != nil
	readState := deps.ReadState
	if readState == nil {
		readState = api.ReadSupervisorState
	}
	writeState := deps.WriteState
	if writeState == nil {
		writeState = api.WriteSupervisorState
	}
	observe := deps.ObservePID
	if observe == nil {
		observe = process.QueryPIDState
		if deps.PIDAlive != nil { // existing synthetic callers
			observe = func(pid int) (process.PIDState, error) {
				if deps.PIDAlive(pid) {
					return process.PIDStateAlive, nil
				}
				return process.PIDStateDead, nil
			}
		}
	}
	startTime := deps.ProcessStartTime
	if startTime == nil {
		startTime = process.ProcessStartTime
	}

	statePath := filepath.Join(deps.StateDir, "supervisor-state.json")
	reapState := func(state *api.SupervisorStateFile) (bool, error) {
		if state == nil || len(state.TransientPIDs) == 0 {
			return false, nil
		}
		var retained []api.TransientPID
		for _, t := range state.TransientPIDs {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			pid := t.PID
			if pid <= 0 {
				res.DeadPIDs = append(res.DeadPIDs, pid)
				continue
			}
			status, err := observe(pid)
			if err == nil && status == process.PIDStateDead {
				res.DeadPIDs = append(res.DeadPIDs, pid)
				continue
			}
			if err == nil && status == process.PIDStateAlive && t.OriginalStartKnown {
				recorded, parseErr := time.Parse(time.RFC3339Nano, t.StartedAt)
				if parseErr == nil && !recorded.IsZero() {
					observed, known := startTime(pid)
					if known && !observed.IsZero() && observed.After(recorded) {
						res.DisplacedPIDs = append(res.DisplacedPIDs, pid)
						continue
					}
				}
			}
			res.SkippedPIDs = append(res.SkippedPIDs, pid)
			retained = append(retained, t)
		}

		res.ClearedTransients = len(state.TransientPIDs) - len(retained)
		if res.ClearedTransients == 0 {
			return false, nil
		}
		state.TransientPIDs = retained
		return true, nil
	}

	if !customStateIO {
		if err := api.MutateSupervisorStateIfChangedContext(ctx, statePath, reapState); err != nil {
			return res, fmt.Errorf("mutate supervisor state: %w", err)
		}
		return res, nil
	}

	state, err := readState(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("read supervisor state: %w", err)
	}
	changed, err := reapState(state)
	if err != nil {
		return res, err
	}
	if changed {
		if err := writeState(statePath, state); err != nil {
			return res, fmt.Errorf("write supervisor state: %w", err)
		}
	}
	return res, nil
}
