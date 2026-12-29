//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func TestReapStaleTransients_Windows(t *testing.T) {
	base := time.Date(2026, 5, 17, 4, 0, 0, 0, time.UTC)
	makeRow := func(pid int, exact bool) api.TransientPID {
		return api.TransientPID{PID: pid, Kind: "workspace-weekly-refresh", StartedAt: base.Format(time.RFC3339Nano), OriginalStartKnown: exact}
	}
	legacy := makeRow(3, false)
	invalid := makeRow(7, true)
	invalid.StartedAt = "invalid"
	zero := makeRow(8, true)
	zero.StartedAt = time.Time{}.Format(time.RFC3339Nano)
	state := &api.SupervisorStateFile{TransientPIDs: []api.TransientPID{
		makeRow(0, false), makeRow(1, true), makeRow(2, true), legacy,
		makeRow(4, true), makeRow(5, true), makeRow(6, true), invalid, zero,
	}}
	want := []api.TransientPID{makeRow(2, true), legacy, makeRow(4, true), makeRow(6, true), invalid, zero}
	wrote := false
	res, err := ReapStaleTransients(context.Background(), ReaperDeps{
		ReadState: func(string) (*api.SupervisorStateFile, error) { return state, nil },
		WriteState: func(_ string, s *api.SupervisorStateFile) error {
			wrote = true
			return nil
		},
		ObservePID: func(pid int) (process.PIDState, error) {
			switch pid {
			case 1:
				return process.PIDStateDead, nil
			case 4:
				return process.PIDStateUnknown, errors.New("access denied")
			case 6:
				return process.PIDStateDead, errors.New("wait failed")
			default:
				return process.PIDStateAlive, nil
			}
		},
		ProcessStartTime: func(pid int) (time.Time, bool) {
			switch pid {
			case 2:
				return base, true
			case 3, 5:
				return base.Add(time.Second), true
			default:
				t.Errorf("queried creation time without usable identity or confirmed liveness for PID %d", pid)
				return time.Time{}, false
			}
		},
		KillProcess: func(pid int) error { t.Errorf("attempted to kill unowned PID %d", pid); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !wrote || !slices.Equal(state.TransientPIDs, want) {
		t.Fatalf("unexpected state: got %+v want %+v", state.TransientPIDs, want)
	}
	if !slices.Equal(res.DeadPIDs, []int{0, 1}) || !slices.Equal(res.DisplacedPIDs, []int{5}) ||
		!slices.Equal(res.SkippedPIDs, []int{2, 3, 4, 6, 7, 8}) || res.ClearedTransients != 3 || len(res.KilledPIDs) != 0 {
		t.Fatalf("unexpected reaper result: %+v", res)
	}
}

func TestReapStaleTransients_WindowsIdentityMarkerRoundTrip(t *testing.T) {
	const legacy = `{"pid":42,"kind":"workspace-weekly-refresh","started_at":"2026-05-17T04:00:00Z"}`
	var row api.TransientPID
	if err := json.Unmarshal([]byte(legacy), &row); err != nil || row.OriginalStartKnown {
		t.Fatalf("legacy observation became exact: %+v, err=%v", row, err)
	}
	absent, err := json.Marshal(row)
	if err != nil || string(absent) != legacy {
		t.Fatalf("legacy wire representation changed: %s, err=%v", absent, err)
	}
	row.OriginalStartKnown = true
	exact, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var readback api.TransientPID
	if err := json.Unmarshal(exact, &readback); err != nil || readback != row {
		t.Fatalf("exact original observation did not round-trip: %+v, err=%v", readback, err)
	}
}
