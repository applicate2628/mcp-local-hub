package cli

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSupervisorStatusAdmittedProductListener(t *testing.T) {
	for _, tc := range []struct {
		name          string
		match         bool
		direct        bool
		freshChanged  bool
		freshError    bool
		replace       bool
		wantRunning   bool
		wantFreshCall bool
	}{
		{name: "current Product listener", match: true, wantRunning: true, wantFreshCall: true},
		{name: "foreign listener"},
		{name: "changed fresh owner", match: true, freshChanged: true, wantFreshCall: true},
		{name: "fresh probe refusal", match: true, freshError: true, wantFreshCall: true},
		{name: "generation replaced during probe", match: true, replace: true, wantFreshCall: true},
		{name: "direct listener", direct: true, wantRunning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, tracker, meta := seedRunningDaemons(t, 1)
			installOwnsPortProbe(t)
			for task, row := range meta {
				productPID := row.pid + 1
				if tc.direct {
					productPID = row.pid
				}
				withFakePortOwnersSnapshot(t, func() (map[int]int, error) {
					return map[int]int{row.port: productPID}, nil
				})
				matchCalls, freshCalls := 0, 0
				rows, err := supervisorStatusDaemons(stateDir, tracker, nil, supervisorStatusProductListener{
					ctx: t.Context(),
					match: func(ctx context.Context, observedTask string, current DaemonRuntimeEntry, candidate int, sample func() bool) bool {
						matchCalls++
						if ctx.Err() != nil || observedTask != task || current.CurrentPID != row.pid || current.PIDGeneration <= 0 || candidate != productPID {
							t.Fatalf("wrong original operation: %q generation=%d current=%d candidate=%d", observedTask, current.PIDGeneration, current.CurrentPID, candidate)
						}
						return tc.match && sample()
					},
					freshOwner: func(ctx context.Context, port int) (int, bool, error) {
						freshCalls++
						if _, bounded := ctx.Deadline(); !bounded || port != row.port {
							t.Fatalf("invalid fresh probe: context=%v port=%d", ctx, port)
						}
						if tc.replace {
							tracker.MarkSpawned(task, row.pid+2, time.Now())
						}
						if tc.freshError {
							return 0, false, errors.New("probe refused")
						}
						if tc.freshChanged {
							return productPID + 10, true, nil
						}
						return productPID, true, nil
					},
				})
				if err != nil || len(rows) != 1 {
					t.Fatalf("status rows=%v err=%v", rows, err)
				}
				wantState, wantPID := "Restarting", 0
				if tc.wantRunning {
					wantState, wantPID = "Running", row.pid
				}
				_, stale := rows[0]["stale_pid"]
				if rows[0]["state"] != wantState || rows[0]["current_pid"] != wantPID || stale == tc.wantRunning {
					t.Fatalf("status=%v, want state=%s root PID=%d", rows[0], wantState, wantPID)
				}
				wantMatch, wantFresh := 1, 0
				if tc.direct {
					wantMatch = 0
				}
				if tc.wantFreshCall {
					wantFresh = 1
				}
				if matchCalls != wantMatch || freshCalls != wantFresh {
					t.Fatalf("calls: original match=%d, fresh socket=%d", matchCalls, freshCalls)
				}
			}
		})
	}
}

func TestSupervisorStatusProductListenersShareRefreshBudget(t *testing.T) {
	for _, exhaust := range []bool{false, true} {
		name := "shared deadline and absent owner"
		if exhaust {
			name = "expired deadline skips remaining owner proofs"
		}
		t.Run(name, func(t *testing.T) {
			stateDir, tracker, meta := seedRunningDaemons(t, 3)
			installOwnsPortProbe(t)
			owners := make(map[int]int, len(meta))
			for _, daemon := range meta {
				owners[daemon.port] = daemon.pid + 100
			}
			// Direct ownership stays live without consuming the shared allowance.
			owners[9302] = meta[`\mcp-local-hub-srv2-default`].pid
			snapshots := withFakePortOwnersSnapshot(t, func() (map[int]int, error) { return owners, nil })
			var firstDeadline time.Time
			matchCalls, freshCalls := 0, 0
			rows, err := supervisorStatusDaemons(stateDir, tracker, nil, supervisorStatusProductListener{
				ctx: t.Context(),
				match: func(ctx context.Context, _ string, _ DaemonRuntimeEntry, _ int, sample func() bool) bool {
					matchCalls++
					deadline, bounded := ctx.Deadline()
					if !bounded {
						t.Fatal("supplemental proof was not bounded")
					}
					if matchCalls == 1 {
						firstDeadline = deadline
						if exhaust {
							<-ctx.Done()
							return false
						}
					} else if !deadline.Equal(firstDeadline) {
						t.Errorf("second row received a new budget: %v vs %v", deadline, firstDeadline)
					}
					return sample()
				},
				freshOwner: func(ctx context.Context, port int) (int, bool, error) {
					freshCalls++
					deadline, bounded := ctx.Deadline()
					if !bounded || !deadline.Equal(firstDeadline) {
						t.Errorf("socket sample does not share the proof deadline: %v", deadline)
					}
					if port == 9301 {
						return 0, false, nil
					}
					return owners[port], true, nil
				},
			})
			if err != nil || len(rows) != len(meta) {
				t.Fatalf("status rows=%v err=%v", rows, err)
			}
			if exhaust {
				if matchCalls != 1 || freshCalls != 0 {
					t.Errorf("expired refresh started more proof work: match=%d fresh=%d", matchCalls, freshCalls)
				}
			} else if matchCalls != 2 || freshCalls != 2 {
				t.Errorf("expected two supplemental observations: match=%d fresh=%d", matchCalls, freshCalls)
			}
			if *snapshots != 1 {
				t.Errorf("ordinary refresh used %d cached-snapshot queries", *snapshots)
			}
			for _, row := range rows {
				want := "Restarting"
				if row["port"] == 9302 || (!exhaust && row["port"] == 9300) {
					want = "Running"
				}
				if row["state"] != want {
					t.Errorf("port %v: state=%v, want %s", row["port"], row["state"], want)
				}
			}
		})
	}
}
