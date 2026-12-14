//go:build windows

package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

// Exercise the production callbacks through their existing observation leaves.
// No process, Product, GUI, Scheduler task, or native collector is launched.
func TestCanonicalGUIRecoveryObservationUsesOperationContext(t *testing.T) {
	for _, mode := range []string{"supervisor-state", "independent-fleet"} {
		t.Run(mode, func(t *testing.T) {
			for _, outcome := range []string{"live", "collector-cancelled", "late-success-after-cancel"} {
				t.Run(outcome, func(t *testing.T) {
					stateDir := apitest.HardenedTempDir(t)
					target := filepath.Join(stateDir, "mcphub.exe")
					started := time.Date(2026, 9, 29, 1, 0, 0, 0, time.UTC)
					owner := api.SupervisorLockOwner{PID: 7, StartedAt: started.Format(time.RFC3339Nano)}
					hold := &upgradeGUIAuthorityJobHold{
						identity: process.PIDHandleIdentity{PID: owner.PID, ExecutablePath: target, StartedAt: started},
						member:   mode == "supervisor-state",
					}
					recorded := windowsProductSupervisorGenerationV1{PID: owner.PID, StartedAt: owner.StartedAt}
					if mode == "independent-fleet" {
						recorded.PID = 8
					} else {
						// Only an isolated file lock is real. All process observations below
						// must use the declared test leaves.
						lock, err := api.AcquireSupervisorLockQuiet(filepath.Join(stateDir, "supervisor.lock"))
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(lock.Release)
					}
					journal := windowsProductRecoveryJournalV3{
						Product: windowsProductRecoveryArtifactV3{Target: target, PriorPresent: true, PriorSHA256: strings.Repeat("a", 64)},
						PreSettlement: &windowsProductPreSettlementV3{
							GUIOwner:   windowsProductGUIOwnerConfirmedPresent,
							Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled, Generation: &recorded},
						},
					}

					type operationKey struct{}
					factoryContext := context.WithValue(t.Context(), operationKey{}, "factory")
					ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), operationKey{}, "operation"), 2*time.Minute)
					defer cancel()
					parentDeadline, _ := ctx.Deadline()
					var operationStarted time.Time
					ownerReads, holds, identityReads, accounts, fleetReads := 0, 0, 0, 0, 0
					in := canonicalRecoveryNoLiveObservationInputs(t)
					in.SupervisorOwner = func(path string) (api.SupervisorLockOwner, error) {
						ownerReads++
						if path != filepath.Join(stateDir, "supervisor.lock") {
							t.Errorf("owner path = %q", path)
						}
						return owner, nil
					}
					in.HoldJob = func(pid int) (process.HeldPIDJobObservation, error) {
						holds++
						if pid != owner.PID {
							t.Errorf("held PID = %d, want %d", pid, owner.PID)
						}
						return hold, nil
					}
					in.SIDMatches = func(pid int) (bool, error) {
						accounts++
						if pid != owner.PID {
							t.Errorf("account PID = %d, want %d", pid, owner.PID)
						}
						return true, nil
					}
					in.CommandIdentity = func(received context.Context, pid int) (process.ProcessIdentity, error) {
						identityReads++
						if pid != owner.PID || received.Value(operationKey{}) != "operation" {
							t.Errorf("identity did not receive operation values: pid=%d value=%v", pid, received.Value(operationKey{}))
						}
						deadline, bounded := received.Deadline()
						if mode == "supervisor-state" {
							if received != ctx || !bounded || !deadline.Equal(parentDeadline) {
								t.Errorf("supervisor-state replaced its exact operation context: deadline=%v bounded=%v", deadline, bounded)
							}
						} else {
							if received == ctx || !bounded || !deadline.Before(parentDeadline) ||
								deadline.Before(operationStarted.Add(defaultSupervisorLockReleaseTimeout)) ||
								deadline.After(time.Now().Add(defaultSupervisorLockReleaseTimeout)) {
								t.Errorf("independent-fleet lost its operation limit: deadline=%v bounded=%v parent=%v", deadline, bounded, parentDeadline)
							}
						}
						if outcome != "live" {
							cancel()
							if !errors.Is(received.Err(), context.Canceled) {
								t.Error("identity context did not observe caller cancellation")
							}
							if outcome == "collector-cancelled" {
								return process.ProcessIdentity{}, context.Canceled
							}
						}
						return process.ProcessIdentity{PID: pid, ExecutablePath: target, CommandLine: target + " supervise", CreationDateUnix: started.Unix()}, nil
					}
					in.PortOwners = func(received context.Context, gotState, gotTarget string, pid int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
						fleetReads++
						if outcome != "live" || received.Err() != nil {
							t.Error("fleet observation continued after identity cancellation")
						}
						if gotState != stateDir || gotTarget != target || pid != owner.PID {
							t.Error("fleet observation changed the bound namespace or generation")
						}
						return [32]byte{}, nil, nil, nil
					}
					ops, err := buildGUIOwnedPriorRecoveryOpsWithInputs(factoryContext, stateDir, target, journal, nil, nil, nil, in)
					if err != nil {
						t.Fatal(err)
					}
					operationStarted = time.Now()
					var state guiOwnedPriorSupervisorState
					if mode == "supervisor-state" {
						state, err = ops.SupervisorState(ctx, journal)
					} else {
						err = ops.ProveIndependent(ctx, journal)
					}
					if outcome == "live" {
						if err != nil || (mode == "supervisor-state" && state != guiOwnedPriorSupervisorSame) {
							t.Errorf("live observation failed: state=%q error=%v", state, err)
						}
					} else if !errors.Is(err, context.Canceled) || state != "" {
						t.Errorf("cancelled observation published a result: state=%q error=%v", state, err)
					}
					wantFleetReads := 0
					if mode == "independent-fleet" && outcome == "live" {
						wantFleetReads = 1
					}
					if ownerReads != 1 || holds != 1 || identityReads != 1 || accounts != 1 ||
						fleetReads != wantFleetReads || hold.queries != 1 || hold.closed != 1 {
						t.Errorf("observation custody/effects: owner=%d holds=%d identity=%d account=%d fleet=%d job=%d close=%d",
							ownerReads, holds, identityReads, accounts, fleetReads, hold.queries, hold.closed)
					}
				})
			}
		})
	}
}

// A missing or accidentally reached leaf cannot fall through to the live OS.
func canonicalRecoveryNoLiveObservationInputs(t *testing.T) upgradeGUIObservationInputs {
	t.Helper()
	unexpected := func(name string) {
		t.Helper()
		t.Fatalf("unexpected live-observation boundary: %s", name)
	}
	return upgradeGUIObservationInputs{
		OwnerPath:        func() (string, error) { unexpected("owner path"); return "", nil },
		VerifyListener:   func(context.Context, string, int, int) error { unexpected("listener"); return nil },
		ProbeLeaseUnheld: func(string) (bool, error) { unexpected("lease"); return false, nil },
		FindGUIs:         func(context.Context, string) ([]api.ProcessInfo, error) { unexpected("GUI inventory"); return nil, nil },
		ListProcesses: func(context.Context, []string) ([]api.ProcessInfo, error) {
			unexpected("process inventory")
			return nil, nil
		},
		HoldTermination: func(int) (process.HeldPIDGeneration, error) { unexpected("termination hold"); return nil, nil },
		HoldJob:         func(int) (process.HeldPIDJobObservation, error) { unexpected("job hold"); return nil, nil },
		CurrentIdentity: func(int) (process.PIDHandleIdentity, error) {
			unexpected("current identity")
			return process.PIDHandleIdentity{}, nil
		},
		CommandIdentity: func(context.Context, int) (process.ProcessIdentity, error) {
			unexpected("command identity")
			return process.ProcessIdentity{}, nil
		},
		SIDMatches: func(int) (bool, error) { unexpected("account"); return false, nil },
		ParentPID:  func(int) (int, error) { unexpected("parent"); return 0, nil },
		SupervisorOwner: func(string) (api.SupervisorLockOwner, error) {
			unexpected("supervisor owner")
			return api.SupervisorLockOwner{}, nil
		},
		TaskActions: func(context.Context, string) ([]upgradeGUITaskAction, error) {
			unexpected("task actions")
			return nil, nil
		},
		PortOwners: func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
			unexpected("port owners")
			return [32]byte{}, nil, nil, nil
		},
	}
}
