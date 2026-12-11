//go:build windows

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/scheduler"
)

func TestEnsureAlive_EmptyGUIAndAbsentAutorunDoesNotCreateFleet(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		name := "missing"
		if malformed {
			name = "malformed"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := ensureAliveTestStateDir(t)
			pidportPath, err := gui.PidportPath()
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(stateDir, pidportPath)
			if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				t.Fatalf("GUI probe escaped private fixture: %q %v", pidportPath, err)
			}
			if err := os.MkdirAll(filepath.Dir(pidportPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if malformed {
				if err := api.WriteStateFileBytesAtomic(pidportPath, []byte("not-a-valid-owner-record")); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(pidportPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected genuinely absent owner record: %v", err)
			}
			if _, err := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fixture already has supervisor intent: %v", err)
			}
			state, pid, port := probeGUIOwnerAlive()
			if state != guiOwnerStateUnknown || pid != 0 || port != 0 {
				t.Fatalf("actual private GUI probe=%v,%d,%d; want Unknown,0,0", state, pid, port)
			}
			if unheld, err := gui.ProbeSingleInstanceLockUnheld(pidportPath); err != nil || !unheld {
				t.Fatalf("private GUI mutex not proved free: %t %v", unheld, err)
			}
			t.Cleanup(setEnsureAliveGUIRecoveryDependenciesForTest(ensureAliveGUIRecoveryDependencies{
				restartV3Enabled: func() bool { return false },
			}))
			taskObservations := 0
			t.Cleanup(setEnsureAliveGUIOwnerTaskVerifyForTest(func(autostart.Options) error {
				taskObservations++
				return scheduler.ErrTaskNotFound
			}))
			standalone, task := 0, 0
			t.Cleanup(setStandaloneRelaunchFnForTest(func() error { standalone++; return nil }))
			t.Cleanup(setLivenessRelaunchFnForTest(func() error { task++; return nil }))
			var output bytes.Buffer
			if err := runEnsureAlive(stateDir, &output); err != nil {
				t.Fatal(err)
			}
			if taskObservations != 1 {
				t.Fatalf("exact GUI task observations=%d, want 1", taskObservations)
			}
			if standalone != 0 || task != 0 {
				t.Fatalf("no GUI holder or autorun task may create a fleet: standalone=%d task=%d output=%q", standalone, task, output.String())
			}
			if _, err := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("suppressed tick created supervisor intent: %v", err)
			}
		})
	}
}

func TestEnsureAlive_StandaloneRecoveryRequiresPositiveAuthority(t *testing.T) {
	probeFailure := errors.New("controlled GUI singleton observation failure")
	taskFailure := errors.New("controlled exact Task observation failure")
	driftFailure := errors.New("controlled GUI Task definition mismatch")
	spawnFailure := errors.New("controlled standalone spawn failure")
	cases := []struct {
		name                                  string
		live, held, retained, strict, stopped bool
		autorun                               string
		lockErr, taskErr, spawnErr            error
		wantLaunch, wantTask, wantLock        int
		authority, diagnostic                 string
	}{
		{name: "live_gui_autorun_off", live: true, autorun: "off", wantLaunch: 1, authority: "live_gui"},
		{name: "held_gui_autorun_off", held: true, autorun: "off", wantLaunch: 1, wantLock: 1, authority: "held_gui_singleton"},
		{name: "verified_legacy_task", wantLaunch: 1, wantTask: 1, wantLock: 1, authority: "verified_autorun_task"},
		{name: "verified_enabled_task_strict", autorun: "on", strict: true, wantLaunch: 1, wantTask: 1, wantLock: 1, authority: "verified_autorun_task"},
		{name: "task_cannot_override_explicit_off", autorun: "off", wantLock: 1, diagnostic: "GUI_AUTORUN_DISABLED"},
		{name: "absent_task", taskErr: scheduler.ErrTaskNotFound, wantTask: 1, wantLock: 1, diagnostic: scheduler.ErrTaskNotFound.Error()},
		{name: "drifted_task", taskErr: driftFailure, wantTask: 1, wantLock: 1, diagnostic: driftFailure.Error()},
		{name: "unreadable_task", taskErr: taskFailure, wantTask: 1, wantLock: 1, diagnostic: taskFailure.Error()},
		{name: "probe_error_is_not_held", held: true, lockErr: probeFailure, taskErr: scheduler.ErrTaskNotFound, wantTask: 1, wantLock: 1, diagnostic: probeFailure.Error()},
		{name: "retained_phase_i_is_not_another_gui", held: true, retained: true, taskErr: scheduler.ErrTaskNotFound, wantTask: 1, diagnostic: scheduler.ErrTaskNotFound.Error()},
		{name: "quit_overrides_verified_task", autorun: "on", stopped: true, wantLock: 1, diagnostic: "GUI_STOPPED_BY_USER"},
		{name: "quit_overrides_held_gui", held: true, stopped: true, wantLock: 1, diagnostic: "GUI_STOPPED_BY_USER"},
		{name: "verified_task_spawn_failure", spawnErr: spawnFailure, wantLaunch: 1, wantTask: 1, wantLock: 1, diagnostic: spawnFailure.Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := ensureAliveTestStateDir(t)
			if tc.retained {
				installEnsureAliveRetainedLeasePhaseI(t)
			} else {
				t.Cleanup(setEnsureAliveGUIRecoveryDependenciesForTest(ensureAliveGUIRecoveryDependencies{
					restartV3Enabled: func() bool { return false },
				}))
			}
			if tc.strict {
				if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{Version: 1, OwnerMode: api.OwnerModeGUI, StrictMode: true}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.autorun != "" {
				result, err := api.NewAPI().SetGUIAutorunEnabled(tc.autorun == "on", func(api.GUIOwnerControl) error { return nil })
				if err != nil || !result.Applied {
					t.Fatalf("private autorun fixture: %#v %v", result, err)
				}
			}
			if tc.stopped {
				result, err := api.NewAPI().RecordGUIStop(context.Background(), strings.Repeat("a", 64), "cli-quit")
				if err != nil || !result.Applied {
					t.Fatalf("private quit fixture: %#v %v", result, err)
				}
			}
			t.Cleanup(setGUIOwnerAliveFnForTest(func() (guiOwnerProbeState, int, int) {
				if tc.live {
					return guiOwnerStateAlive, 1234, 9125
				}
				return guiOwnerStateUnknown, 0, 0
			}))
			locks, tasks, launches := 0, 0, 0
			t.Cleanup(setGUIOwnerLockUnheldProbeFnForTest(func() (bool, error) {
				locks++
				return !tc.held, tc.lockErr
			}))
			t.Cleanup(setEnsureAliveGUIOwnerTaskVerifyForTest(func(opts autostart.Options) error {
				tasks++
				if opts.OwnerMode != autostart.OwnerModeGUI || opts.StrictMode != tc.strict || opts.MCPHubPath != "" {
					t.Fatalf("GUI task options=%#v", opts)
				}
				return tc.taskErr
			}))
			t.Cleanup(setStandaloneRelaunchFnForTest(func() error { launches++; return tc.spawnErr }))
			t.Cleanup(setLivenessRelaunchFnForTest(func() error { t.Fatal("Unknown/live GUI must never fire the owner Task"); return nil }))
			var out bytes.Buffer
			if err := runEnsureAlive(stateDir, &out); err != nil {
				t.Fatal(err)
			}
			if launches != tc.wantLaunch || tasks != tc.wantTask || locks != tc.wantLock {
				t.Fatalf("calls launch/task/lock=%d/%d/%d, want %d/%d/%d; %s", launches, tasks, locks, tc.wantLaunch, tc.wantTask, tc.wantLock, out.String())
			}
			if tc.diagnostic != "" && !strings.Contains(out.String(), tc.diagnostic) {
				t.Fatalf("missing refusal %q in %q", tc.diagnostic, out.String())
			}
			if tc.authority != "" {
				assertSupervisorEventBody(t, stateDir, "liveness-relaunched-supervisor-under-gui", `"recovery_authority":"`+tc.authority+`"`)
			}
		})
	}
}

func TestEnsureAliveRootPreservesTaskObservationInput(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		name := "valid"
		if invalid {
			name = "binding_error"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := ensureAliveTestStateDir(t)
			previousState := stateDirFunc
			stateDirFunc = func() (string, error) { return stateDir, nil }
			t.Cleanup(func() { stateDirFunc = previousState })
			t.Cleanup(setEnsureAliveGUIRecoveryDependenciesForTest(ensureAliveGUIRecoveryDependencies{restartV3Enabled: func() bool { return false }}))
			t.Cleanup(setGUIOwnerAliveFnForTest(func() (guiOwnerProbeState, int, int) { return guiOwnerStateUnknown, 0, 0 }))
			t.Cleanup(setGUIOwnerLockUnheldProbeFnForTest(func() (bool, error) { return true, nil }))
			binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(strings.Repeat("a", 32), strings.Repeat("b", 64), binaryadmission.WindowsCanonicalEntryReverseProjectionV1)
			if err != nil {
				t.Fatal(err)
			}
			input := windowsCanonicalEntryCommandInput{binding: binding}
			if invalid {
				input.bindingErr = errors.New("controlled original root binding refusal")
			}
			expected := input
			command := newRootCmdWithWindowsCanonicalEntryInput(input)
			input.binding = binaryadmission.WindowsCanonicalEntryBuildBindingV1{}
			input.bindingErr = errors.New("later caller mutation must not replace captured input")
			type probeKey struct{}
			ctx := context.WithValue(t.Context(), probeKey{}, "original root context")
			command.SetContext(ctx)
			command.SetArgs([]string{"supervise", "--ensure-alive"})
			previousVerify := ensureAliveGUIOwnerTaskVerifyFn
			observations, launches := 0, 0
			ensureAliveGUIOwnerTaskVerifyFn = func(got context.Context, gotInput windowsCanonicalEntryCommandInput, opts autostart.Options) error {
				observations++
				if got.Value(probeKey{}) != ctx.Value(probeKey{}) || gotInput != expected || opts.OwnerMode != autostart.OwnerModeGUI {
					t.Fatalf("root input/context changed: input=%+v opts=%+v", gotInput, opts)
				}
				return gotInput.bindingErr
			}
			t.Cleanup(func() { ensureAliveGUIOwnerTaskVerifyFn = previousVerify })
			t.Cleanup(setStandaloneRelaunchFnForTest(func() error { launches++; return nil }))
			t.Cleanup(setLivenessRelaunchFnForTest(func() error { t.Fatal("binding probe fired a Task"); return nil }))
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}
			wantLaunch := 1
			if invalid {
				wantLaunch = 0
			}
			if observations != 1 || launches != wantLaunch {
				t.Fatalf("root observation/launch=%d/%d, want1/%d", observations, launches, wantLaunch)
			}
		})
	}
}
