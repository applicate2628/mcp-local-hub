package cli

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

func TestWindowsHeadlessReadbackSeparatesInvokingFromInstalled(t *testing.T) {
	for _, tc := range []struct {
		name, proofFailure, wantText   string
		off, bindingErr, installErr    bool
		runErr, releaseErr             bool
		wantAcquire, wantRead, wantRun int
		observedState                  scheduler.TaskRuntimeState
	}{
		{name: "installed A instead of invoking B", wantAcquire: 1, wantRead: 1, wantRun: 1, wantText: "request submitted; startup/readiness unverified"},
		{name: "wrong argv or mode", proofFailure: "task definition mismatch", wantAcquire: 1, wantRead: 1, wantText: "request not submitted"},
		{name: "XML unavailable", proofFailure: "task XML unavailable", wantAcquire: 1, wantRead: 1, wantText: "request not submitted"},
		{name: "XML malformed", proofFailure: "task XML malformed", wantAcquire: 1, wantRead: 1, wantText: "request not submitted"},
		{name: "disabled", proofFailure: "task disabled", wantAcquire: 1, wantRead: 1, wantText: "request not submitted"},
		{name: "unknown", proofFailure: "task runtime unknown", wantAcquire: 1, wantRead: 1, wantText: "request not submitted"},
		{name: "missing installed Product", installErr: true, wantAcquire: 1, wantText: "request not submitted"},
		{name: "invalid captured binding", bindingErr: true, wantText: "owner mode is unverifiable"},
		{name: "OFF", off: true, wantText: "GUI_STOPPED_BY_USER"},
		{name: "already running", observedState: scheduler.TaskRuntimeRunning, wantAcquire: 1, wantRead: 1, wantText: "already active or queued; no start request"},
		{name: "already queued", observedState: scheduler.TaskRuntimeQueued, wantAcquire: 1, wantRead: 1, wantText: "already active or queued; no start request"},
		{name: "queued release failure", observedState: scheduler.TaskRuntimeQueued, releaseErr: true, wantAcquire: 1, wantRead: 1, wantText: "no start request; cleanup unconfirmed"},
		{name: "Run acknowledgment lost", runErr: true, wantAcquire: 1, wantRead: 1, wantRun: 1, wantText: "start request acknowledgment unconfirmed"},
		{name: "Run acknowledged before release failure", releaseErr: true, wantAcquire: 1, wantRead: 1, wantRun: 1, wantText: "request submitted; cleanup unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := ensureAliveTestStateDir(t)
			intent := &api.SupervisorIntentFile{Version: 1, OwnerMode: api.OwnerModeSupervise, StrictMode: true}
			if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), intent); err != nil {
				t.Fatal(err)
			}
			if tc.off {
				stop, err := api.NewAPI().RecordGUIStop(t.Context(), strings.Repeat("c", 64), "tray-quit")
				if err != nil || !stop.Applied {
					t.Fatalf("fixture OFF: %v", err)
				}
			}
			installed := filepath.Join(t.TempDir(), "installed-product.exe")
			invoking := filepath.Join(t.TempDir(), "invoking-product.exe")
			t.Cleanup(setEnsureAliveOwnerTaskStateForTest(func(autostart.Options) (autostart.State, error) {
				t.Errorf("bound Windows tick used raw comparator based on invoking Product %q", invoking)
				return autostart.StateDrifted, nil
			}))
			t.Cleanup(setGUIOwnerAliveFnForTest(func() (guiOwnerProbeState, int, int) {
				t.Error("headless tick probed GUI")
				return guiOwnerStateUnknown, 0, 0
			}))
			held := false
			acquires, reads, runs := 0, 0, 0
			t.Cleanup(setLivenessRelaunchFnForTest(func() error {
				runs++
				if !held || reads != 1 {
					t.Error("Run escaped retained installed proof or strict task read")
				}
				if tc.runErr {
					return errors.New("Scheduler response lost after Run invocation")
				}
				return nil
			}))
			input := windowsCanonicalEntryCommandInput{supplied: true}
			if tc.bindingErr {
				input.bindingErr = errors.New("invalid binding")
			}
			prepare := newEnsureAliveWindowsOwnerTaskPrepare(t.Context(), input, ensureAliveWindowsOwnerTaskDeps{
				currentRegistry: func() (bool, error) { return true, nil },
				withInstalled: func(_ context.Context, _ binaryadmission.WindowsCanonicalEntryBuildBindingV1, use func(string) error) error {
					acquires++
					if tc.installErr {
						return errors.New("installed Product unavailable")
					}
					held = true
					defer func() { held = false }()
					err := use(installed)
					if tc.releaseErr {
						return errors.Join(err, errors.New("installed proof close unconfirmed"))
					}
					return err
				},
				verifyTask: func(opts autostart.Options) (scheduler.TaskStatus, error) {
					reads++
					if !held || opts.MCPHubPath != installed || opts.MCPHubPath == invoking ||
						opts.OwnerMode != autostart.OwnerModeSupervise || !opts.StrictMode {
						t.Fatalf("wrong retained task comparator: %+v", opts)
					}
					if tc.proofFailure != "" {
						return scheduler.TaskStatus{}, errors.New(tc.proofFailure)
					}
					state := tc.observedState
					if state == 0 {
						state = scheduler.TaskRuntimeReady
					}
					return scheduler.TaskStatus{RuntimeState: state}, nil
				},
			})
			var output bytes.Buffer
			if err := runEnsureAliveContext(t.Context(), stateDir, &output, prepare); err != nil {
				t.Fatal(err)
			}
			if held || acquires != tc.wantAcquire || reads != tc.wantRead || runs != tc.wantRun {
				t.Fatalf("held=%t acquire=%d strict read=%d Run=%d, want false %d/%d/%d", held, acquires, reads, runs,
					tc.wantAcquire, tc.wantRead, tc.wantRun)
			}
			if tc.runErr && strings.Contains(output.String(), "not submitted") {
				t.Fatalf("Run error was misreported as no submission: %q", output.String())
			}
			if runs == 0 && strings.Contains(output.String(), "acknowledgment unconfirmed") {
				t.Fatalf("pre-Run refusal was misreported as a missing acknowledgment: %q", output.String())
			}
			if !strings.Contains(output.String(), tc.wantText) || strings.Contains(output.String(), "relaunched verified owner") {
				t.Fatalf("unexpected acknowledgment wording: %q", output.String())
			}
		})
	}
}

func TestWindowsHeadlessReadbackLegacyNeedsExplicitAbsenceAndExecutingProof(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		registryErr, legacyErr error
		wantLegacy, wantRead   int
	}{
		{name: "absent and proved V1", wantLegacy: 1, wantRead: 1},
		{name: "absent but no proof", legacyErr: errors.New("unverified legacy"), wantLegacy: 1},
		{name: "malformed registry", registryErr: errors.New("malformed registry")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy, reads := 0, 0
			t.Cleanup(setEnsureAliveOwnerTaskStateForTest(func(opts autostart.Options) (autostart.State, error) {
				reads++
				if opts.MCPHubPath != "" {
					t.Fatal("legacy comparator unexpectedly changed")
				}
				return autostart.StateEnabledStopped, nil
			}))
			prepare := newEnsureAliveWindowsOwnerTaskPrepare(t.Context(),
				windowsCanonicalEntryCommandInput{supplied: true}, ensureAliveWindowsOwnerTaskDeps{
					currentRegistry: func() (bool, error) { return false, tc.registryErr },
					verifyLegacy: func(context.Context, binaryadmission.WindowsCanonicalEntryBuildBindingV1) error {
						legacy++
						return tc.legacyErr
					},
				})
			submit, err := prepare(autostart.Options{OwnerMode: autostart.OwnerModeSupervise})
			if legacy != tc.wantLegacy || reads != tc.wantRead || submit != nil || (err == nil) != (reads > 0) {
				t.Fatalf("legacy proof=%d Status=%d returned bound submission=%t err=%v", legacy, reads, submit != nil, err)
			}
		})
	}
}
