package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
)

// This is a CLI consumer-contract test: the launch callbacks return an already
// formed admission outcome. It neither launches Product nor simulates an OS
// unlock failure. The API producer has its own
// TestGUIAutomaticAdmissionRetainsPostAdmissionReleaseFailure regression.
func TestEnsureAliveAutomaticAdmissionUnconfirmedKeepsLaunchOutcome(t *testing.T) {
	cases := []struct {
		name                string
		superviseOwner      bool
		wantTaskCalls       int
		wantStandaloneCalls int
		wantDiagnostic      string
		wantEvent           string
		wantReadiness       string
	}{
		{
			name:           "verified-supervise-owner-task",
			superviseOwner: true,
			wantTaskCalls:  1,
			wantDiagnostic: "verified task relaunch ADMITTED; settings release unconfirmed",
			wantEvent:      "liveness-supervise-owner-relaunch-failed",
			wantReadiness:  "child startup/readiness unverified",
		},
		{
			name:                "standalone-under-live-gui",
			wantStandaloneCalls: 1,
			wantDiagnostic:      "standalone supervisor relaunch ADMITTED; settings release unconfirmed",
			wantEvent:           "liveness-standalone-relaunch-failed",
			wantReadiness:       "child readiness unverified",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := ensureAliveTestStateDir(t)
			if tc.superviseOwner {
				intent := &api.SupervisorIntentFile{Version: 1, OwnerMode: api.OwnerModeSupervise}
				if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), intent); err != nil {
					t.Fatalf("seed supervise owner mode: %v", err)
				}
			}
			t.Cleanup(setEnsureAliveOwnerTaskStateForTest(func(autostart.Options) (autostart.State, error) {
				return autostart.StateEnabledStopped, nil
			}))
			t.Cleanup(setGUIOwnerAliveFnForTest(func() (guiOwnerProbeState, int, int) {
				if tc.superviseOwner {
					t.Fatal("verified supervise owner must not probe GUI")
				}
				return guiOwnerStateAlive, 4242, 0
			}))
			// Keep marker recovery and its current-binary worker outside this
			// admission-outcome contract, as in the stopped-state fixture.
			t.Cleanup(setEnsureAliveGUIRecoveryDependenciesForTest(ensureAliveGUIRecoveryDependencies{
				restartV3Enabled: func() bool { return false },
			}))
			t.Cleanup(setGUIOwnerUnknownConfirmationResetFnForTest(func(string, time.Time) error {
				return nil
			}))

			cause := errors.New("controlled settings release failure")
			admissionErr := &api.GUIAutomaticStartError{
				Admitted: true,
				Cause:    errors.Join(api.ErrLockReleaseUnconfirmed, cause),
			}
			taskCalls, standaloneCalls := 0, 0
			t.Cleanup(setLivenessRelaunchFnForTest(func() error {
				taskCalls++
				return admissionErr
			}))
			t.Cleanup(setStandaloneRelaunchFnForTest(func() error {
				standaloneCalls++
				return admissionErr
			}))

			var output bytes.Buffer
			if err := runEnsureAlive(stateDir, &output); err != nil {
				t.Fatalf("best-effort liveness tick returned an error: %v", err)
			}
			if taskCalls != tc.wantTaskCalls || standaloneCalls != tc.wantStandaloneCalls {
				t.Fatalf("launch calls: task=%d standalone=%d; want task=%d standalone=%d",
					taskCalls, standaloneCalls, tc.wantTaskCalls, tc.wantStandaloneCalls)
			}
			if !strings.Contains(output.String(), tc.wantDiagnostic) || !strings.Contains(output.String(), admissionErr.Error()) {
				t.Fatalf("lost admitted outcome or original cause: output=%q", output.String())
			}
			for _, misleading := range []string{"FAILED", "will retry next tick", "relaunched "} {
				if strings.Contains(output.String(), misleading) {
					t.Errorf("output misclassifies the admitted outcome as %q: %q", misleading, output.String())
				}
			}

			if got := countSupervisorEventBody(t, stateDir, tc.wantEvent, ""); got != 1 {
				t.Fatalf("admission event count=%d, want 1", got)
			}
			encodedError, err := json.Marshal(admissionErr.Error())
			if err != nil {
				t.Fatal(err)
			}
			assertSupervisorEventBody(t, stateDir, tc.wantEvent, `"error":`+string(encodedError))
			// Readiness is qualified in the durable event message; stdout only
			// reports admission and the unconfirmed settings release.
			assertSupervisorEventBody(t, stateDir, tc.wantEvent, tc.wantReadiness)
			if got := countSupervisorEventBody(t, stateDir, tc.wantEvent, "will retry next tick"); got != 0 {
				t.Errorf("admitted event retains ordinary failure/retry advice: count=%d", got)
			}
			for _, successEvent := range []string{"liveness-relaunched-supervise-owner", "liveness-relaunched-supervisor-under-gui"} {
				if got := countSupervisorEventBody(t, stateDir, successEvent, ""); got != 0 {
					t.Errorf("unconfirmed admission emitted success event %q: count=%d", successEvent, got)
				}
			}
		})
	}
}
