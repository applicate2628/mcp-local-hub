package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

// EndBoundary deactivates either canonical trigger; even a future boundary is
// different from the writer's unbounded schedule. These are API transactions
// against the recording Scheduler, not native trigger-execution observations.
// Microsoft schema:
// https://learn.microsoft.com/en-us/windows/win32/taskschd/taskschedulerschema-endboundary-triggerbasetype-element
func TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries(t *testing.T) {
	const sid, account = "S-1-5-21-test", "test"
	canonical := scheduler.BuildLivenessXML(livenessFixtureExe, livenessFixtureWorkingDir, sid, account)
	t.Run("canonical-no-boundary", func(t *testing.T) {
		f := newLivenessTaskScheduler()
		prior := []byte(canonical)
		f.tasks[LivenessTaskName] = bytes.Clone(prior)

		receipt, err := ensureLivenessTaskFixtureResolved(f)
		if err != nil || receipt.Result != LivenessTaskUnchanged {
			t.Fatalf("canonical Ensure: receipt=%+v err=%v, want unchanged", receipt, err)
		}
		if len(f.creates) != 0 || len(f.imports) != 0 || len(f.deletes) != 0 ||
			!bytes.Equal(f.tasks[LivenessTaskName], prior) {
			t.Fatalf("canonical observation was mutated: creates=%d imports=%d deletes=%v", len(f.creates), len(f.imports), f.deletes)
		}
	})

	for _, trigger := range []struct {
		name   string
		marker string
		field  string
	}{
		{"calendar", "</StartBoundary>", "trigger.calendar.end_boundary"},
		{"logon", "<LogonTrigger>", "trigger.logon.end_boundary"},
	} {
		for _, boundary := range []struct {
			name  string
			value string
		}{
			{"expired", "2026-06-11T00:00:00"},
			{"future", "2099-06-11T00:00:00"},
		} {
			for _, phase := range []string{"observed", "post-create"} {
				t.Run(phase+"-"+trigger.name+"-"+boundary.name, func(t *testing.T) {
					root := hardenedTempDir(t)
					t.Cleanup(SetDaemonStateRootForTest(root))
					f := newLivenessTaskScheduler()
					bounded := strings.Replace(canonical, trigger.marker,
						trigger.marker+"<EndBoundary>"+boundary.value+"</EndBoundary>", 1)
					if bounded == canonical {
						t.Fatal("fixture did not add EndBoundary")
					}
					observed := []byte(bounded)
					wantResult := LivenessTaskResult("")
					wantCreates := 0
					if phase == "post-create" {
						observed = scheduler.EncodeXMLUTF16LEBOM(bounded)
						wantResult = LivenessTaskCreated
						wantCreates = 1
						f.normalizeCreate = func(raw []byte) []byte {
							if got := decodeUTF16LEBOMForTest(t, raw); got != canonical {
								t.Fatal("create did not receive the canonical unbounded definition")
							}
							return bytes.Clone(observed)
						}
					} else {
						f.tasks[LivenessTaskName] = bytes.Clone(observed)
					}

					receipt, err := ensureLivenessTaskFixtureResolved(f)
					var difference *LivenessTaskDefinitionDifference
					if !errors.As(err, &difference) || difference.LivenessTaskDifferenceField() != trigger.field {
						t.Fatalf("bounded definition error=%v, want difference at %s", err, trigger.field)
					}
					if !errors.Is(err, ErrSchedulerReplacementUnowned) {
						t.Fatalf("bounded definition lost replacement refusal: %v", err)
					}
					if receipt.Result != wantResult || len(f.creates) != wantCreates ||
						len(f.imports) != 0 || len(f.deletes) != 0 || !bytes.Equal(f.tasks[LivenessTaskName], observed) {
						t.Fatalf("refusal changed registration or receipt: receipt=%+v creates=%d imports=%d deletes=%v",
							receipt, len(f.creates), len(f.imports), f.deletes)
					}
					var postCreate *LivenessTaskPostImportError
					if phase == "post-create" {
						if !errors.As(err, &postCreate) || postCreate.Stage != LivenessTaskPostImportSemanticDrift ||
							!errors.Is(postCreate.Rollback, ErrLivenessTaskRollbackConflict) {
							t.Fatalf("post-create drift lost stage or incomplete rollback: %v", err)
						}
					} else if errors.As(err, &postCreate) {
						t.Fatalf("existing observation invented a post-create outcome: %v", err)
					}
					var refusal *SchedulerReplacementRefusedError
					if !errors.As(err, &refusal) || refusal.TaskName != LivenessTaskName ||
						refusal.Cause != nil || refusal.SnapshotPath == "" {
						t.Fatalf("bounded definition was not retained: %v", err)
					}
					if retained := readInstallRecoverySnapshot(t, root, LivenessTaskName, observed); refusal.SnapshotPath != retained {
						t.Fatalf("refusal snapshot path=%q, want retained file %q", refusal.SnapshotPath, retained)
					}
				})
			}
		}
	}
}
