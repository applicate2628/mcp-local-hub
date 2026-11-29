package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

func TestLivenessTaskDifferenceLaunchSettings(t *testing.T) {
	const sid, account = "S-1-5-21-test", "test"
	canonical := scheduler.BuildLivenessXML(livenessFixtureExe, livenessFixtureWorkingDir, sid, account)
	for _, tc := range []struct {
		name, old, replacement, field string
	}{
		{"idle-only", "<RunOnlyIfIdle>false</RunOnlyIfIdle>", "<RunOnlyIfIdle>true</RunOnlyIfIdle>", "settings.run_only_if_idle"},
		{"network-only", "</Settings>", "<RunOnlyIfNetworkAvailable>true</RunOnlyIfNetworkAvailable></Settings>", "settings.run_only_if_network_available"},
		{"battery-start", "<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>", "<DisallowStartIfOnBatteries>true</DisallowStartIfOnBatteries>", "settings.disallow_start_if_on_batteries"},
		{"battery-default-is-opposite", "<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>", "", "settings.disallow_start_if_on_batteries"},
		{"battery-stop", "</Settings>", "<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries></Settings>", "settings.stop_if_going_on_batteries"},
		{"missed-start", "</Settings>", "<StartWhenAvailable>true</StartWhenAvailable></Settings>", "settings.start_when_available"},
		{"hard-terminate", "</Settings>", "<AllowHardTerminate>false</AllowHardTerminate></Settings>", "settings.allow_hard_terminate"},
		{"on-demand", "<AllowStartOnDemand>true</AllowStartOnDemand>", "<AllowStartOnDemand>false</AllowStartOnDemand>", "settings.allow_start_on_demand"},
		{"invalid-is-not-default", "</Settings>", "<RunOnlyIfNetworkAvailable>FALSE</RunOnlyIfNetworkAvailable></Settings>", "settings.run_only_if_network_available"},
		{"idle-default", "<RunOnlyIfIdle>false</RunOnlyIfIdle>", "", ""},
		{"on-demand-default", "<AllowStartOnDemand>true</AllowStartOnDemand>", "", ""},
		{"battery-zero", "<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>", "<DisallowStartIfOnBatteries> 0 </DisallowStartIfOnBatteries>", ""},
		{"native-materialized-defaults", "</Settings>", "<RunOnlyIfNetworkAvailable>0</RunOnlyIfNetworkAvailable><StopIfGoingOnBatteries>1</StopIfGoingOnBatteries><StartWhenAvailable>0</StartWhenAvailable><AllowHardTerminate>1</AllowHardTerminate></Settings>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			xml := strings.Replace(canonical, tc.old, tc.replacement, 1)
			if xml == canonical {
				t.Fatal("fixture did not change the selected setting")
			}
			got := livenessTaskDifference([]byte(xml), livenessFixtureExe, livenessFixtureWorkingDir, sid, account)
			if tc.field == "" {
				if got != nil {
					t.Fatalf("equivalent settings rejected: %v", got)
				}
			} else if got == nil || got.LivenessTaskDifferenceField() != tc.field {
				t.Fatalf("difference=%v, want %s", got, tc.field)
			}
		})
	}
}

// Exercise both transaction outcomes without multiplying the settings matrix.
// The observed idle restriction must be retained; an omitted post-create
// battery setting means the opposite default and must retain Created + drift.
func TestEnsureLivenessTaskResolved_RetainsLaunchSettingsDrift(t *testing.T) {
	canonical := scheduler.BuildLivenessXML(livenessFixtureExe, livenessFixtureWorkingDir, "S-1-5-21-test", "test")
	for _, tc := range []struct {
		name, old, replacement, field string
		postCreate                    bool
	}{
		{"observed-idle-only", "<RunOnlyIfIdle>false</RunOnlyIfIdle>", "<RunOnlyIfIdle>true</RunOnlyIfIdle>", "settings.run_only_if_idle", false},
		{"created-battery-default", "<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>", "", "settings.disallow_start_if_on_batteries", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := hardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(root))
			f := newLivenessTaskScheduler()
			changed := strings.Replace(canonical, tc.old, tc.replacement, 1)
			if changed == canonical {
				t.Fatal("fixture did not change the selected setting")
			}
			observed := []byte(changed)
			wantResult := LivenessTaskResult("")
			wantCreates := 0
			if tc.postCreate {
				observed = scheduler.EncodeXMLUTF16LEBOM(changed)
				wantResult, wantCreates = LivenessTaskCreated, 1
				f.normalizeCreate = func(raw []byte) []byte {
					if decodeUTF16LEBOMForTest(t, raw) != canonical {
						t.Fatal("create did not receive canonical settings")
					}
					return bytes.Clone(observed)
				}
			} else {
				f.tasks[LivenessTaskName] = bytes.Clone(observed)
			}
			receipt, err := ensureLivenessTaskFixtureResolved(f)
			var difference *LivenessTaskDefinitionDifference
			if !errors.As(err, &difference) || difference.LivenessTaskDifferenceField() != tc.field ||
				!errors.Is(err, ErrSchedulerReplacementUnowned) {
				t.Fatalf("settings drift error=%v, want retained refusal at %s", err, tc.field)
			}
			if receipt.Result != wantResult || len(f.creates) != wantCreates ||
				len(f.imports) != 0 || len(f.deletes) != 0 || !bytes.Equal(f.tasks[LivenessTaskName], observed) {
				t.Fatalf("refusal changed registration: receipt=%+v creates=%d imports=%d deletes=%v",
					receipt, len(f.creates), len(f.imports), f.deletes)
			}
			var postCreate *LivenessTaskPostImportError
			if tc.postCreate {
				if !errors.As(err, &postCreate) || postCreate.Stage != LivenessTaskPostImportSemanticDrift ||
					!errors.Is(postCreate.Rollback, ErrLivenessTaskRollbackConflict) {
					t.Fatalf("post-create drift lost stage or incomplete rollback: %v", err)
				}
			} else if errors.As(err, &postCreate) {
				t.Fatalf("existing observation invented a post-create result: %v", err)
			}
			var refusal *SchedulerReplacementRefusedError
			if !errors.As(err, &refusal) || refusal.TaskName != LivenessTaskName || refusal.Cause != nil || refusal.SnapshotPath == "" {
				t.Fatalf("settings drift was not retained: %v", err)
			}
			if retained := readInstallRecoverySnapshot(t, root, LivenessTaskName, observed); refusal.SnapshotPath != retained {
				t.Fatalf("refusal snapshot=%q, want %q", refusal.SnapshotPath, retained)
			}
		})
	}
}
