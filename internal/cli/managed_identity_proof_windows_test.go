//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"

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

func TestManagedCaptureUsesOneFreshParentCensus(t *testing.T) {
	const target, supervisor = "synthetic.exe", 100
	const listenerCount = 17
	start := time.Date(2026, 9, 1, 1, 2, 3, 123, time.UTC)
	argv := []string{target, "daemon"}
	pids, frozen := make([]int, 0, listenerCount), make([]windowsProductIntentPortV1, 0, listenerCount)
	listeners, commands := make(map[int]int), make(map[int]process.ProcessIdentity)
	for i := range listenerCount {
		port, pid := 9137+i, 200+i
		pids = append(pids, pid)
		frozen = append(frozen, windowsProductIntentPortV1{TaskName: fmt.Sprintf("service-%d", i), Port: port, ArgvSHA256: windowsProductArgvSHA256(argv)})
		listeners[port] = pid
		commands[pid] = process.ProcessIdentity{PID: pid, ExecutablePath: target, CommandLine: strings.Join(argv, " "), CreationDateUnix: start.Unix()}
	}
	for _, mode := range []string{"legacy", "fresh", "first PID reused", "later PID reused", "missing", "duplicate", "canceled on failed close"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opens, closes, sidReads := 0, 0, 0
			firstGenerationReads := 0
			var afterCensus bool
			closeFault := errors.New("parent snapshot close failed")
			captureParents := func(received context.Context, selected []int) (map[int]int, error) {
				if received != ctx || (mode != "legacy" && !reflect.DeepEqual(selected, pids)) {
					t.Fatalf("unexpected parent census request: %v", selected)
				}
				if mode != "legacy" && firstGenerationReads != 2 {
					t.Fatalf("census preceded the first listener's exact generation proof: %d native reads", firstGenerationReads)
				}
				rows := []windows.ProcessEntry32{{ProcessID: 1}}
				for _, pid := range pids {
					if mode == "missing" && pid == pids[1] {
						continue
					}
					parent := uint32(supervisor)
					if mode == "fresh" && opens != 0 && pid == pids[1] {
						parent++
					}
					rows = append(rows, windows.ProcessEntry32{ProcessID: uint32(pid), ParentProcessID: parent})
				}
				if mode == "duplicate" {
					rows = append(rows, rows[1])
				}
				var closeErr error
				if mode == "canceled on failed close" {
					closeErr = closeFault
				}
				ops, closeCount := productSnapshotFixture(t, rows, nil, closeErr)
				open, close := ops.open, ops.close
				ops.open = func(flags, pid uint32) (windows.Handle, error) {
					opens++
					return open(flags, pid)
				}
				ops.close = func(handle windows.Handle) error {
					if closeErr != nil {
						cancel()
					}
					return close(handle)
				}
				parents, err := productProcessParentPIDs(received, selected, ops)
				closes += *closeCount
				afterCensus = true
				return parents, err
			}
			in := upgradeGUIObservationInputs{
				CurrentIdentity: func(pid int) (process.PIDHandleIdentity, error) {
					if pid == pids[0] {
						firstGenerationReads++
					}
					startedAt := start
					if afterCensus && ((mode == "first PID reused" && pid == pids[0]) || (mode == "later PID reused" && pid == pids[1])) {
						startedAt = startedAt.Add(time.Nanosecond)
					}
					return process.PIDHandleIdentity{PID: pid, ExecutablePath: target, StartedAt: startedAt}, nil
				},
				ParentPID:         func(int) (int, error) { t.Fatal("unexpected legacy process inventory"); return 0, nil },
				ManagedParentPIDs: captureParents,
				SIDMatches: func(int) (bool, error) {
					sidReads++
					return true, nil
				},
			}
			if mode == "legacy" {
				in.ManagedParentPIDs = nil
				in.ParentPID = func(pid int) (int, error) {
					parents, err := captureParents(ctx, []int{pid})
					return parents[pid], err
				}
			}
			observe := func() ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
				firstGenerationReads = 0
				afterCensus = false
				return captureUpgradeGUIPortOwnersFromSnapshot(ctx, target, supervisor, [32]byte{1}, frozen, in,
					func(context.Context) (map[int]int, error) { return listeners, nil },
					func(context.Context, []int) (map[int]process.ProcessIdentity, error) { return commands, nil })
			}
			hash, ports, owners, err := observe()
			wantOpens := 1
			if mode == "legacy" {
				wantOpens = listenerCount
			}
			if opens != wantOpens || closes != wantOpens {
				t.Fatalf("want %d inventories and closes, got %d/%d", wantOpens, opens, closes)
			}
			if mode == "legacy" || mode == "fresh" {
				if err != nil || hash != ([32]byte{1}) || len(ports) != listenerCount || len(owners) != listenerCount || sidReads != listenerCount {
					t.Fatalf("valid cohort did not settle: hash=%x rows=%d owners=%d SID=%d err=%v", hash, len(ports), len(owners), sidReads, err)
				}
				for i, owner := range owners {
					if owner.PID != pids[i] || owner.ParentPID != supervisor || !owner.StartedAt.Equal(start) {
						t.Fatalf("owner proof changed: %+v", owner)
					}
				}
				if mode == "legacy" {
					return
				}
				hash, ports, owners, err = observe()
				if opens != 2 || closes != 2 || err == nil || !strings.Contains(err.Error(), "managed port 9138 parent differs") {
					t.Fatalf("later observation reused previous parent evidence: %d/%d error=%v", opens, closes, err)
				}
			}
			if err == nil || hash != ([32]byte{}) || ports != nil || owners != nil {
				t.Fatalf("failed cohort exposed partial evidence: %x %v %v %v", hash, ports, owners, err)
			}
			switch mode {
			case "first PID reused", "later PID reused":
				if !strings.Contains(err.Error(), "generation unverifiable") || sidReads > 1 || (mode == "first PID reused" && sidReads != 0) {
					t.Fatalf("generation did not gate parent/SID acceptance: err=%v SID=%d", err, sidReads)
				}
			case "missing":
				if !errors.Is(err, process.ErrProcessNotFound) || sidReads != 1 {
					t.Fatalf("missing parent proof escaped: err=%v SID=%d", err, sidReads)
				}
			case "duplicate":
				if !strings.Contains(err.Error(), "duplicate process snapshot PID") || sidReads != 0 {
					t.Fatalf("duplicate native row escaped: err=%v SID=%d", err, sidReads)
				}
			case "canceled on failed close":
				if !errors.Is(err, context.Canceled) || !errors.Is(err, closeFault) || sidReads != 0 {
					t.Fatalf("late cancellation or close fault lost: err=%v SID=%d", err, sidReads)
				}
			}
		})
	}
}

func TestManagedParentCensusBenchmarkChild(t *testing.T) {
	if os.Getenv("MCPHUB_TEST_MANAGED_PARENT_CENSUS_CHILD") != "1" {
		return
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkManagedParentCensus(b *testing.B) {
	const listenerCount = 17
	exe, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	childCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	b.Cleanup(cancel)
	pids := make([]int, 0, listenerCount)
	for range listenerCount {
		cmd := exec.CommandContext(childCtx, exe, "-test.run=^TestManagedParentCensusBenchmarkChild$", "-test.count=1")
		cmd.Env = append(os.Environ(), "MCPHUB_TEST_MANAGED_PARENT_CENSUS_CHILD=1")
		process.NoConsole(cmd)
		input, err := cmd.StdinPipe()
		if err != nil {
			b.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			b.Fatal(errors.Join(err, input.Close()))
		}
		b.Cleanup(func() {
			if err := errors.Join(input.Close(), cmd.Wait()); err != nil {
				b.Error(err)
			}
		})
		held, err := process.HoldPIDForObservation(cmd.Process.Pid)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() {
			if err := held.Close(); err != nil {
				b.Error(err)
			}
		})
		identity, err := held.Identity()
		if err != nil || identity.PID != cmd.Process.Pid || identity.StartedAt.IsZero() || !samePath(exe, identity.ExecutablePath) {
			b.Fatalf("benchmark child generation unavailable: %v", err)
		}
		pids = append(pids, identity.PID)
	}
	b.Run("PerPID", func(b *testing.B) {
		for range b.N {
			for _, pid := range pids {
				if parent, err := retainedGenerationParentPID(pid); err != nil || parent != os.Getpid() {
					b.Fatalf("PID %d parent=%d: %v", pid, parent, err)
				}
			}
		}
		b.ReportMetric(listenerCount, "censuses/op")
	})
	b.Run("Cohort", func(b *testing.B) {
		for range b.N {
			parents, err := productProcessParentPIDs(b.Context(), pids, nativeProductProcessSnapshotOps())
			if err != nil {
				b.Fatal(err)
			}
			for _, pid := range pids {
				if parent := parents[pid]; parent != os.Getpid() {
					b.Fatalf("PID %d parent=%d", pid, parent)
				}
			}
		}
		b.ReportMetric(1, "censuses/op")
	})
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
