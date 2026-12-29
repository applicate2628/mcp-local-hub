//go:build windows

package cli

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/scheduler"
)

type syntheticAdoptedLease struct {
	gui.OwnedSingleInstanceLease
	release func() error
}

func (s *syntheticAdoptedLease) ReleaseErr() error { return s.release() }

func TestCommittedAdoptedSettlement(t *testing.T) {
	for _, c := range []struct {
		fault string
		want  string
	}{
		{"", "exit retire recheck release start ready"},
		{"exit", "exit release"},
		{"no-lease", "exit"},
		{"retire", "exit retire release"},
		{"recheck", "exit retire recheck release"},
		{"release", "exit retire recheck release"},
		{"start", "exit retire recheck release start"},
		{"ready", "exit retire recheck release start ready"},
		{"cancel-exit", "exit release"},
		{"cancel-retire", "exit retire release"},
		{"cancel-recheck", "exit retire recheck release"},
		{"cancel-release", "exit retire recheck release"},
		{"cancel-start", "exit retire recheck release start"},
		{"cancel-ready", "exit retire recheck release start ready"},
		{"cancel-before", ""},
	} {
		t.Run(c.fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.fault == "cancel-before" {
				cancel()
			}
			var trace []string
			fail := errors.New("synthetic fault")
			step := func(name string) func() error {
				return func() error {
					trace = append(trace, name)
					if c.fault == "cancel-"+name {
						cancel()
					}
					if c.fault == name {
						return fail
					}
					return nil
				}
			}
			ops := committedAdoptedRepairOps{
				exit: func() (gui.OwnedSingleInstanceLease, error) {
					err := step("exit")()
					if c.fault == "no-lease" {
						return nil, nil
					}
					return &syntheticAdoptedLease{release: step("release")}, err
				},
				retire: step("retire"), recheck: step("recheck"), start: step("start"), ready: step("ready"),
			}
			err := settleCommittedAdoptedRepair(ctx, ops)
			if got := strings.Join(trace, " "); got != c.want {
				t.Fatalf("steps %q want %q", got, c.want)
			}
			switch {
			case c.fault == "no-lease":
				if err == nil {
					t.Fatal("missing lease accepted")
				}
			case c.fault == "":
				if err != nil {
					t.Fatal(err)
				}
			case strings.HasPrefix(c.fault, "cancel-"):
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation lost: %v", err)
				}
			default:
				if !errors.Is(err, fail) {
					t.Fatalf("effect failure lost: %v", err)
				}
			}
		})
	}
}

func TestCommittedAdoptedInputBinding(t *testing.T) {
	var j windowsProductRecoveryJournalV3
	j.Product.Target = filepath.Join(t.TempDir(), "Product.exe")
	j.TaskSetSHA256 = strings.Repeat("a", 64)
	task := upgradeGUITaskAction{Name: autostart.WindowsTaskName, Command: j.Product.Target, XMLSHA256: [32]byte{1}}
	if err := validateCommittedAdoptedTasks(j, []upgradeGUITaskAction{task}); err != nil {
		t.Fatal(err)
	}
	sibling := task
	sibling.Name = "other"
	other := task
	other.Command += ".other"
	for _, bad := range [][]upgradeGUITaskAction{nil, {sibling}, {task, task}, {other}} {
		if err := validateCommittedAdoptedTasks(j, bad); err == nil {
			t.Fatal("unverified task admitted")
		}
	}
	j.FrozenPorts = []api.SupervisorFrozenPort{{TaskName: "alpha", Port: 3001, ArgvSHA256: strings.Repeat("b", 64)}, {TaskName: "beta", Port: 3002, ArgvSHA256: strings.Repeat("c", 64)}}
	before := append([]api.SupervisorFrozenPort(nil), j.FrozenPorts...)
	current := &api.SupervisorRuntimeIntent{Ports: []api.SupervisorFrozenPort{j.FrozenPorts[1], j.FrozenPorts[0]}}
	if err := validateCommittedAdoptedIntent(j, current); err != nil {
		t.Fatal(err)
	}
	current.Ports[0].ArgvSHA256 = j.FrozenPorts[0].ArgvSHA256
	if err := validateCommittedAdoptedIntent(j, current); err == nil || !reflect.DeepEqual(j.FrozenPorts, before) {
		t.Fatal("drift accepted or journal changed")
	}
}
func TestCommittedAdoptedHandoffObservation(t *testing.T) {
	for _, tc := range []struct {
		name string
		obs  error
		want int
	}{
		{"healthy", nil, 0}, {"close", errors.Join(errors.New("observation"), errUpgradeGUIObservationRelease), 0}, {"adopted", errors.New("ordinary observer refused"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := receiveCommittedRepairObservation(t.Context(), tc.obs, func() error { calls++; return nil })
			if calls != tc.want || errors.Is(tc.obs, errUpgradeGUIObservationRelease) != errors.Is(err, errUpgradeGUIObservationRelease) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestCommittedAdoptedReadyOnly(t *testing.T) {
	row := scheduler.TaskStatus{Name: autostart.WindowsTaskName, RuntimeState: scheduler.TaskRuntimeReady}
	if err := committedRepairGUIReady([]scheduler.TaskStatus{row}); err != nil {
		t.Fatal(err)
	}
	if committedRepairGUIReady(nil) == nil || committedRepairGUIReady([]scheduler.TaskStatus{row, row}) == nil {
		t.Fatal("ambiguous GUI task")
	}
	for _, state := range []scheduler.TaskRuntimeState{scheduler.TaskRuntimeDisabled, scheduler.TaskRuntimeQueued, scheduler.TaskRuntimeRunning, scheduler.TaskRuntimeUnknown} {
		row.RuntimeState = state
		if err := committedRepairGUIReady([]scheduler.TaskStatus{row}); err == nil {
			t.Fatal("non-idle scheduled task accepted")
		}
	}
}

func TestCommittedAdoptedServiceAdmission(t *testing.T) {
	intent := &api.SupervisorRuntimeIntent{Ports: []api.SupervisorFrozenPort{{TaskName: "alpha", Port: 3101}, {TaskName: "beta", Port: 3102}}, Stopped: map[string]bool{"beta": true}}
	owners := []upgradeGUIPortOwner{{TaskName: "alpha", Port: 3101, PID: 12}, {TaskName: "beta", Port: 3102}}
	observation := api.DaemonReadinessObservationV1{TaskName: `\alpha`, Port: 3101, PID: 12}
	rows := []api.DaemonStatus{{TaskName: "alpha", Port: 3101, PID: 12, ReadinessObservation: &observation, ReadinessSettled: true, ServiceState: api.ServiceStateRunning}, {TaskName: "beta", Port: 3102, ReadinessSettled: true, ServiceState: api.ServiceStateStopped}}
	if err := validateCommittedRepairServices(intent, owners, rows); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*api.DaemonReadinessObservationV1){
		func(o *api.DaemonReadinessObservationV1) { o.TaskName = "beta" },
		func(o *api.DaemonReadinessObservationV1) { o.Port++ },
		func(o *api.DaemonReadinessObservationV1) { o.PID++ },
	} {
		mixed := observation
		change(&mixed)
		rows[0].ReadinessObservation = &mixed
		if err := validateCommittedRepairServices(intent, owners, rows); err == nil {
			t.Fatal("stale nested generation accepted")
		}
	}
	rows[0].ReadinessObservation = nil
	if err := validateCommittedRepairServices(intent, owners, rows); err == nil {
		t.Fatal("active row missing evidence accepted")
	}
	rows[0].ReadinessObservation = &observation
	observation.Port = 0
	if err := validateCommittedRepairServices(intent, owners, rows); err != nil {
		t.Fatal(err)
	}
	if err := validateCommittedRepairServices(intent, owners, rows[1:]); err == nil {
		t.Fatal("missing active service admitted")
	}
	if err := validateCommittedRepairServices(intent, owners, rows[:1]); err == nil {
		t.Fatal("missing stopped proof admitted")
	}
	rows[0].ServiceState = api.ServiceStateStarting
	if err := validateCommittedRepairServices(intent, owners, rows); err == nil {
		t.Fatal("starting service admitted")
	}
	rows[0].ServiceState = api.ServiceStateRunning
	rows[0].PID++
	if err := validateCommittedRepairServices(intent, owners, rows); err == nil {
		t.Fatal("stale process admitted")
	}
}
