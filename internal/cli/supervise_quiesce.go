package cli

import (
	"context"
	"errors"
	"os"
	"sort"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/api"
)

// QuiesceHandler observes the original maintenance runs and current persisted
// transients while IPC holds the maintenance admission gate.
type QuiesceHandler struct {
	state                *api.SupervisorStateFile
	statePath            string
	spawner              *maintenanceSpawner
	hasPreparingLaunches func() bool
	inProgress           atomic.Bool
}

func NewQuiesceHandler(state *api.SupervisorStateFile, statePath string) *QuiesceHandler {
	return &QuiesceHandler{state: state, statePath: statePath}
}

func (q *QuiesceHandler) InProgress() bool {
	return q.inProgress.Load()
}

type QuiesceResult struct {
	Drained      int   `json:"drained"`
	StillRunning []int `json:"still_running"`
	Unconfirmed  bool  `json:"-"`
}

// Drain waits for original owner settlement. A PID observation can account for
// a legacy row but cannot override an outstanding original wait or Job.
func (q *QuiesceHandler) Drain(ctx context.Context, timeoutMs int) QuiesceResult {
	q.inProgress.Store(true)
	defer q.inProgress.Store(false)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	seen := make(map[int]struct{})
	for {
		result := q.observeDrain(seen)
		if len(result.StillRunning) == 0 && !result.Unconfirmed {
			return result
		}
		select {
		case <-ctx.Done():
			return result
		case <-ticker.C:
		}
	}
}

func (q *QuiesceHandler) observeDrain(seen map[int]struct{}) QuiesceResult {
	var result QuiesceResult
	active := make(map[int]bool)
	if q.hasPreparingLaunches != nil {
		result.Unconfirmed = q.hasPreparingLaunches()
	}
	if q.spawner != nil {
		result.Unconfirmed = q.spawner.quiesceProcesses(active) || result.Unconfirmed
	}

	state := q.state
	if q.statePath != "" {
		var err error
		state, err = api.ReadSupervisorState(q.statePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Unconfirmed = true
		}
	}
	if state != nil {
		for _, row := range state.TransientPIDs {
			if row.PID <= 0 {
				result.Unconfirmed = true
				continue
			}
			if _, exists := active[row.PID]; !exists {
				active[row.PID] = isPIDAlive(row.PID)
			}
		}
	}
	result.StillRunning = make([]int, 0, len(active))
	for pid, pending := range active {
		seen[pid] = struct{}{}
		if pending {
			result.StillRunning = append(result.StillRunning, pid)
		}
	}
	sort.Ints(result.StillRunning)
	result.Drained = len(seen) - len(result.StillRunning)
	return result
}

// isPIDAlive reports whether quiesce must still account for a transient.
// Windows retains the PID when the liveness observation is inconclusive.
func isPIDAlive(pid int) bool {
	return pid > 0 && pidAliveImpl(pid)
}
