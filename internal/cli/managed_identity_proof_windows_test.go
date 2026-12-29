//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

// Full command metadata in the image-only pass would violate this guard.
func TestManagedImageOnlyProof(t *testing.T) {
	start := time.Date(2026, 9, 1, 1, 2, 3, 123, time.UTC)
	for _, tc := range []struct {
		name       string
		require    bool
		pid        int
		bound      bool
		nativeErr  error
		image      string
		wantNative int
		fail       bool
	}{
		{"unbound", false, 0, false, nil, "synthetic.exe", 0, false},
		{"require unbound", true, 7, true, nil, "synthetic.exe", 0, true},
		{"invalid PID", false, 0, true, nil, "synthetic.exe", 0, true},
		{"native close failure", false, 7, true, os.ErrPermission, "synthetic.exe", 1, true},
		{"foreign image", false, 7, true, nil, "foreign.exe", 1, true},
		{"owned", false, 7, true, nil, "synthetic.exe", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			rows, anchors, err := observeWindowsProductIntentPortsWithInputs(context.Background(), "synthetic.exe", []windowsProductIntentPortV1{{TaskName: "synthetic", Port: 7}}, tc.require,
				func(context.Context) (map[int]int, error) {
					if !tc.bound {
						return map[int]int{}, nil
					}
					return map[int]int{7: tc.pid}, nil
				},
				func(pid int) (process.PIDHandleIdentity, error) {
					calls++
					return process.PIDHandleIdentity{PID: pid, ExecutablePath: tc.image, StartedAt: start}, tc.nativeErr
				})
			if (err != nil) != tc.fail || calls != tc.wantNative || (tc.fail && (rows != nil || anchors != nil)) {
				t.Fatalf("rows=%v anchors=%v error=%v native=%d", rows, anchors, err, calls)
			}
			if !tc.fail && tc.bound && !anchors[0].StartedAt.Equal(start) {
				t.Fatal("exact observation anchor lost")
			}
		})
	}
}

func TestManagedCaptureOrderedGenerationBinding(t *testing.T) {
	for _, defect := range []string{"none", "absent", "arguments", "metadata seconds", "exact generation", "parent", "account unreadable", "account mismatch", "zero anchors"} {
		t.Run(defect, func(t *testing.T) {
			stateDir := withTempStateDir(t)
			writeStateSidecarBytes(t, filepath.Join(stateDir, "supervisor-intent.json"), []byte(`{"version":1,"daemons":[{"task_name":"synthetic-a","command":"synthetic.exe","args":["daemon","--name","a"],"port":7},{"task_name":"synthetic-b","command":"synthetic.exe","args":["daemon","--name","a"],"port":8},{"task_name":"synthetic-unbound","command":"synthetic.exe","args":["daemon"],"port":9}]}`))
			start := time.Date(2026, 9, 1, 1, 2, 3, 123, time.UTC)
			setCalls, nativeCalls, parentCalls, userCalls := 0, 0, 0, 0
			in := upgradeGUIObservationInputs{
				CurrentIdentity: func(pid int) (process.PIDHandleIdentity, error) {
					nativeCalls++
					at := start
					if defect == "exact generation" && nativeCalls > 2 {
						at = at.Add(time.Nanosecond)
					}
					if defect == "zero anchors" {
						at = time.Time{}
					}
					return process.PIDHandleIdentity{PID: pid, ExecutablePath: "synthetic.exe", StartedAt: at}, nil
				},
				ParentPID: func(int) (int, error) {
					parentCalls++
					if defect == "parent" {
						return 99, nil
					}
					return 100, nil
				},
				SIDMatches: func(int) (bool, error) {
					userCalls++
					if defect == "account unreadable" {
						return false, os.ErrPermission
					}
					return defect != "account mismatch", nil
				},
			}
			snapshot := func(context.Context) (map[int]int, error) {
				return map[int]int{7: 7, 8: 7}, nil
			}
			setQuery := func(_ context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
				setCalls++
				if !reflect.DeepEqual(pids, []int{7}) {
					t.Fatalf("unique requested cohort=%v", pids)
				}
				if defect == "absent" {
					return map[int]process.ProcessIdentity{}, nil
				}
				cmd := "synthetic.exe daemon --name a"
				if defect == "arguments" {
					cmd = "synthetic.exe daemon --name wrong"
				}
				seconds := start.Unix()
				if defect == "metadata seconds" {
					seconds++
				}
				return map[int]process.ProcessIdentity{7: {PID: 7, CommandLine: cmd, ExecutablePath: "synthetic.exe", CreationDateUnix: seconds}}, nil
			}
			hash, frozen, owners, err := captureUpgradeGUIPortOwnersWithInputs(context.Background(), stateDir, "synthetic.exe", 100, in, snapshot, setQuery)
			if defect == "none" {
				if err != nil || hash == ([32]byte{}) || len(frozen) != 3 || len(owners) != 3 || owners[0].PID != 7 || owners[1].PID != 7 || owners[2].PID != 0 || owners[0].TaskName != "synthetic-a" || owners[1].TaskName != "synthetic-b" || !owners[0].StartedAt.Equal(start) || setCalls != 1 || nativeCalls != 4 || parentCalls != 2 || userCalls != 2 {
					t.Fatalf("valid capture hash=%x rows=%v owners=%v error=%v counts=%d/%d/%d/%d", hash, frozen, owners, err, setCalls, nativeCalls, parentCalls, userCalls)
				}
			} else if err == nil || hash != ([32]byte{}) || frozen != nil || owners != nil {
				t.Fatalf("defect=%s tuple=%x/%v/%v/%v", defect, hash, frozen, owners, err)
			}
			if defect == "absent" && !errors.Is(err, process.ErrProcessNotFound) {
				t.Fatalf("absence cause=%v", err)
			}
			if defect == "arguments" && (nativeCalls != 2 || parentCalls != 0 || userCalls != 0) {
				t.Fatal("argument-first proof order lost")
			}
			if (defect == "metadata seconds" || defect == "exact generation") && (parentCalls != 0 || userCalls != 0) {
				t.Fatal("generation-first proof order lost")
			}
			if defect == "account unreadable" && !errors.Is(err, os.ErrPermission) {
				t.Fatalf("account cause=%v", err)
			}
		})
	}
}

func syntheticUpgradeGUIRecheckTopology(t *testing.T) *upgradeGUIHeldTopology {
	start := time.Date(2026, 9, 1, 1, 2, 3, 0, time.UTC)
	hold := &upgradeGUIAuthorityJobHold{identity: process.PIDHandleIdentity{PID: 7, ExecutablePath: "synthetic.exe", StartedAt: start}}
	in := upgradeGUIObservationInputs{
		OwnerPath:        func() (string, error) { t.Fatal("unexpected owner path read"); return "", nil },
		VerifyListener:   func(context.Context, string, int, int) error { t.Fatal("unexpected listener read"); return nil },
		ProbeLeaseUnheld: func(string) (bool, error) { t.Fatal("unexpected lease read"); return false, nil },
		FindGUIs: func(context.Context, string) ([]api.ProcessInfo, error) {
			t.Fatal("unexpected GUI read")
			return nil, nil
		},
		ListProcesses: func(context.Context, []string) ([]api.ProcessInfo, error) {
			t.Fatal("unexpected process list")
			return nil, nil
		},
		HoldTermination: func(int) (process.HeldPIDGeneration, error) { t.Fatal("unexpected termination hold"); return nil, nil },
		HoldJob:         func(int) (process.HeldPIDJobObservation, error) { t.Fatal("unexpected Job hold"); return nil, nil },
		SIDMatches:      func(int) (bool, error) { t.Fatal("unexpected SID read"); return false, nil },
		ParentPID:       func(int) (int, error) { t.Fatal("unexpected parent read"); return 0, nil },
		SupervisorOwner: func(string) (api.SupervisorLockOwner, error) {
			return api.SupervisorLockOwner{PID: 7, StartedAt: start.Format(time.RFC3339Nano)}, nil
		},
		CommandIdentities: syntheticGUICommands(func(pid int) (process.ProcessIdentity, error) {
			return process.ProcessIdentity{PID: 7, ExecutablePath: "synthetic.exe", CommandLine: "synthetic.exe supervise", CreationDateUnix: start.Unix()}, nil
		}),
		CurrentIdentity: func(int) (process.PIDHandleIdentity, error) { return hold.identity, nil },
		TaskActions:     func(context.Context, string) ([]upgradeGUITaskAction, error) { return nil, nil },
		PortOwners: func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
			t.Fatal("unexpected port probe")
			return [32]byte{}, nil, nil, nil
		},
	}
	return &upgradeGUIHeldTopology{inputs: in, Supervisor: hold, SupervisorOwner: api.SupervisorLockOwner{PID: 7, StartedAt: start.Format(time.RFC3339Nano)}, IntentHash: [32]byte{1}, Identity: upgradeGUIIdentitySnapshot{Target: "synthetic.exe", Supervisor: upgradeGUIProcessIdentity{PID: 7, StartedAt: start}}}
}

func TestUpgradeGUIPreExitRefusesDriftWhileRoleCheckWasBlocked(t *testing.T) {
	for _, change := range []struct {
		name string
		want string
	}{
		{"task", "UPGRADE_GUI_TASK_DRIFT: exact task actions changed"},
		{"listener", "UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed intent/listeners changed"},
	} {
		t.Run(change.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				held := syntheticUpgradeGUIRecheckTopology(t)
				snapshot := &held.Identity
				snapshot.Supervisor.Role, snapshot.Supervisor.Image, snapshot.Supervisor.SameUser = "supervise", snapshot.Target, true
				snapshot.GUI = upgradeGUIProcessIdentity{PID: 8, Role: "gui", Image: snapshot.Target, SameUser: true, StartedAt: snapshot.Supervisor.StartedAt.Add(time.Second)}
				snapshot.Tray = upgradeGUIProcessIdentity{PID: 9, ParentPID: 8, Role: "tray", Image: snapshot.Target, SameUser: true, StartedAt: snapshot.GUI.StartedAt.Add(time.Second)}
				roles := map[int]upgradeGUIProcessIdentity{snapshot.GUI.PID: snapshot.GUI, snapshot.Tray.PID: snapshot.Tray, snapshot.Supervisor.PID: snapshot.Supervisor}
				held.inputs.CurrentIdentity = func(pid int) (process.PIDHandleIdentity, error) {
					identity := roles[pid]
					return process.PIDHandleIdentity{PID: identity.PID, ExecutablePath: identity.Image, StartedAt: identity.StartedAt}, nil
				}
				guiID, _ := held.inputs.CurrentIdentity(snapshot.GUI.PID)
				trayID, _ := held.inputs.CurrentIdentity(snapshot.Tray.PID)
				guiHold := &upgradeGUIAuthorityHold{identity: guiID}
				trayHold := &upgradeGUIAuthorityHold{identity: trayID}
				held.GUI, held.Tray = guiHold, trayHold

				roleStarted, allowRoleReturn := make(chan struct{}), make(chan struct{})
				commands := syntheticGUICommands(func(pid int) (process.ProcessIdentity, error) {
					role := roles[pid]
					return process.ProcessIdentity{PID: pid, ExecutablePath: role.Image, CommandLine: role.Image + " " + role.Role, CreationDateUnix: role.StartedAt.Unix()}, nil
				})
				held.inputs.CommandIdentities = func(ctx context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
					close(roleStarted)
					<-allowRoleReturn
					return commands(ctx, pids)
				}
				held.FrozenPorts = []windowsProductIntentPortV1{{TaskName: "service", Port: 9137}}
				held.PortOwners = []upgradeGUIPortOwner{{TaskName: "service", Port: 9137, PID: 10}}
				var changed bool
				held.inputs.TaskActions = func(context.Context, string) ([]upgradeGUITaskAction, error) {
					if changed && change.name == "task" {
						return []upgradeGUITaskAction{{Name: "changed task"}}, nil
					}
					return nil, nil
				}
				held.inputs.PortOwners = func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
					owners := held.PortOwners
					if changed && change.name == "listener" {
						owners = []upgradeGUIPortOwner{{TaskName: "service", Port: 9137, PID: 11}}
					}
					return held.IntentHash, held.FrozenPorts, owners, nil
				}

				pastPreExitGate := errors.New("reached exit after stale evidence")
				done := make(chan error, 1)
				go func() {
					_, err := exitAndReserveHeldUpgradeGUI(context.Background(), held, validateUpgradeGUIIdentitySnapshot, upgradeGUIExitOps{
						PreExitCheck: func(ctx context.Context, held *upgradeGUIHeldTopology) error {
							return recheckUpgradeGUISupervisorAndInputs(ctx, held, true)
						},
						OnExitRequested: func() error { return pastPreExitGate },
					})
					done <- err
				}()
				select {
				case <-roleStarted:
				case err := <-done:
					t.Fatalf("fixture exited before role probe: %v", err)
				}
				// Drain every read that can run while the role proof is blocked.
				synctest.Wait()
				changed = true
				close(allowRoleReturn)
				err := <-done
				if err == nil || errors.Is(err, pastPreExitGate) || !strings.Contains(err.Error(), change.want) || guiHold.terminated != 0 || trayHold.terminated != 0 {
					t.Fatalf("pre-exit accepted stale evidence or lost the drift cause: %v", err)
				}
			})
		})
	}
}

func TestUpgradeGUITaskRecheckRetainsFailure(t *testing.T) {
	failure := errors.New("scheduler bridge failed")
	for _, tc := range []struct {
		name    string
		failure error
		cancel  bool
	}{
		{"failed", failure, false},
		{"failed while canceled", failure, true},
		{"canceled after observation", nil, true},
		{"task removed", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := syntheticUpgradeGUIRecheckTopology(t)
			held.TaskActions = []upgradeGUITaskAction{{Name: "synthetic"}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			held.inputs.TaskActions = func(context.Context, string) ([]upgradeGUITaskAction, error) {
				if tc.cancel {
					cancel()
				}
				if tc.failure == nil && tc.cancel {
					return held.TaskActions, nil
				}
				return nil, tc.failure
			}
			err := recheckUpgradeGUISupervisorAndInputs(ctx, held, false)
			if err == nil || !strings.HasPrefix(err.Error(), "UPGRADE_GUI_TASK_DRIFT:") ||
				errors.Is(err, failure) != (tc.failure != nil) || errors.Is(err, context.Canceled) != tc.cancel {
				t.Fatalf("wrong task drift cause: %v", err)
			}
			if tc.failure == nil && !tc.cancel && errors.Unwrap(err) != nil {
				t.Fatal("task removal must report value drift without a wrapped cause")
			}
		})
	}
}

func TestManagedIdentityCallerCancellationPortReceiver(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, nil} {
		held := syntheticUpgradeGUIRecheckTopology(t)
		held.inputs.PortOwners = func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
			return [32]byte{2}, nil, nil, cause
		}
		err := recheckUpgradeGUISupervisorAndInputs(context.Background(), held, false)
		if err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_IDENTITY_AMBIGUOUS") {
			t.Fatalf("receiver category=%v", err)
		}
		if cause != nil && !errors.Is(err, cause) {
			t.Fatalf("receiver lost cause: %v", err)
		}
		if cause == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			t.Fatal("value drift recast as cancellation")
		}
		limit, cancel := context.WithCancel(context.Background())
		cancel()
		health := waitUpgradeGUIForwardHealth(limit, func() error { return err })
		if cause != nil && !errors.Is(health, cause) {
			t.Fatalf("enclosing health lost receiver cause: %v", health)
		}
	}
}

func TestManagedIdentityCallerCancellationCapture(t *testing.T) {
	for _, phase := range []string{"port", "image", "set", "generation", "parent", "account"} {
		t.Run(phase, func(t *testing.T) {
			stateDir := withTempStateDir(t)
			writeStateSidecarBytes(t, filepath.Join(stateDir, "supervisor-intent.json"), []byte(`{"version":1,"daemons":[{"task_name":"synthetic","command":"synthetic.exe","args":["daemon"],"port":7}]}`))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			start := time.Date(2026, 9, 1, 1, 2, 3, 123, time.UTC)
			native, setCalls, parentCalls, userCalls := 0, 0, 0, 0
			in := upgradeGUIObservationInputs{
				CurrentIdentity: func(pid int) (process.PIDHandleIdentity, error) {
					native++
					if (phase == "image" && native == 1) || (phase == "generation" && native == 2) {
						cancel()
					}
					return process.PIDHandleIdentity{PID: pid, ExecutablePath: "synthetic.exe", StartedAt: start}, nil
				},
				ParentPID: func(int) (int, error) {
					parentCalls++
					if phase == "parent" {
						cancel()
					}
					return 100, nil
				},
				SIDMatches: func(int) (bool, error) {
					userCalls++
					if phase == "account" {
						cancel()
					}
					return true, nil
				},
			}
			hash, rows, owners, err := captureUpgradeGUIPortOwnersWithInputs(ctx, stateDir, "synthetic.exe", 100, in,
				func(received context.Context) (map[int]int, error) {
					if received != ctx {
						t.Fatal("caller port context replaced")
					}
					if phase == "port" {
						cancel()
					}
					return map[int]int{7: 7}, nil
				},
				func(received context.Context, _ []int) (map[int]process.ProcessIdentity, error) {
					setCalls++
					if received != ctx {
						t.Fatal("caller set context replaced")
					}
					if phase == "set" {
						cancel()
					}
					return map[int]process.ProcessIdentity{7: {PID: 7, CommandLine: "synthetic.exe daemon", ExecutablePath: "synthetic.exe", CreationDateUnix: start.Unix()}}, nil
				})
			if !errors.Is(err, context.Canceled) || hash != ([32]byte{}) || rows != nil || owners != nil {
				t.Fatalf("phase=%s tuple=%x/%v/%v/%v", phase, hash, rows, owners, err)
			}
			if (phase == "port" || phase == "image") && setCalls != 0 {
				t.Fatal("metadata queried after image cancellation")
			}
			if (phase == "set" || phase == "generation") && (parentCalls != 0 || userCalls != 0) {
				t.Fatal("proof continued after cancellation")
			}
			if phase == "parent" && userCalls != 0 {
				t.Fatal("account read after canceled parent")
			}
		})
	}
}

func TestManagedIdentityCallerCancellationRoleHold(t *testing.T) {
	for _, lateSuccess := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		start := time.Date(2026, 9, 1, 1, 2, 3, 0, time.UTC)
		hold := &upgradeGUIAuthorityHold{identity: process.PIDHandleIdentity{PID: 7, ExecutablePath: "synthetic.exe", StartedAt: start}}
		in := upgradeGUIObservationInputs{
			HoldTermination: func(int) (process.HeldPIDGeneration, error) { return hold, nil },
			CurrentIdentity: func(int) (process.PIDHandleIdentity, error) {
				cancel()
				if lateSuccess {
					return hold.identity, nil
				}
				return process.PIDHandleIdentity{}, context.Canceled
			},
		}
		_, retained, err := holdUpgradeGUIRole(ctx, 7, "synthetic.exe", start, "gui", in)
		cancel()
		if !errors.Is(err, context.Canceled) || retained != nil || hold.closed != 1 {
			t.Fatalf("role cause=%v retained=%v close=%d", err, retained, hold.closed)
		}
	}
}

func TestProductPortObservationSnapshot(t *testing.T) {
	frozen := []windowsProductIntentPortV1{{Port: 1}, {Port: 65535}}
	calls := 0
	snapshot := func(context.Context) (map[int]int, error) {
		calls++
		if calls == 1 {
			return map[int]int{}, nil
		}
		return map[int]int{65535: 7}, nil
	}
	noIdentity := func(int) (process.PIDHandleIdentity, error) {
		t.Fatal("unexpected identity lookup for unbound proof")
		return process.PIDHandleIdentity{}, nil
	}
	observe := func(ports []windowsProductIntentPortV1) ([]windowsProductPortSettlementV1, error) {
		rows, _, err := observeWindowsProductIntentPortsWithInputs(context.Background(), "synthetic.exe", ports, true, snapshot, noIdentity)
		return rows, err
	}
	if rows, err := observe(nil); err != nil || len(rows) != 0 || calls != 0 {
		t.Fatal("empty intent must skip the OS query")
	}
	for _, invalid := range []int{0, -1, 65536} {
		if rows, err := observe([]windowsProductIntentPortV1{{Port: 1}, {Port: invalid}}); err == nil || rows != nil || calls != 0 {
			t.Fatal("invalid port accepted or probed")
		}
	}
	if rows, err := observe(frozen); err != nil || len(rows) != 2 || !rows[0].PostUnbound || !rows[1].PostUnbound || calls != 1 {
		t.Fatal("empty snapshot did not prove both unbound ports in one query")
	}
	if rows, err := observe(frozen); err == nil || rows != nil || calls != 2 {
		t.Fatal("next observation missed a newly bound listener")
	}

	for _, phase := range []string{"failure", "missing", "cancelled", "cancel during probe"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "cancelled" {
				cancel()
			}
			rows, anchors, err := observeWindowsProductIntentPortsWithInputs(ctx, "synthetic.exe", frozen, true, func(context.Context) (map[int]int, error) {
				switch phase {
				case "failure":
					return map[int]int{}, os.ErrInvalid
				case "cancelled":
					t.Fatal("cancelled observation queried the OS")
				case "cancel during probe":
					cancel()
					return map[int]int{}, os.ErrInvalid
				}
				return nil, nil
			}, noIdentity)
			if err == nil || rows != nil || anchors != nil {
				t.Fatal("incomplete snapshot admitted")
			}
			if (phase == "failure" || phase == "cancel during probe") && !errors.Is(err, os.ErrInvalid) {
				t.Fatal("probe error lost")
			}
			if ctx.Err() != nil && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost")
			}
		})
	}
}
