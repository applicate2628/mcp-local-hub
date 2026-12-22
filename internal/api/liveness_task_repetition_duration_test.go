package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

func TestEnsureLivenessTaskResolved_RejectsFiniteCalendarRepetition(t *testing.T) {
	const sid, account = "S-1-5-21-test", "test"
	const minute = "<Interval>PT1M</Interval>"
	canonical := scheduler.BuildLivenessXML(livenessFixtureExe, livenessFixtureWorkingDir, sid, account)
	if strings.Contains(canonical, "<Duration>") || strings.Count(canonical, minute) != 1 {
		t.Fatal("writer no longer emits one unbounded minute repetition")
	}
	f := newLivenessTaskScheduler()
	f.tasks[LivenessTaskName] = []byte(canonical)
	if result, err := ensureLivenessTaskFixtureResolved(f); err != nil || result.Result != LivenessTaskUnchanged {
		t.Fatalf("canonical result=%+v err=%v; expected unchanged", result, err)
	}

	root := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(root))
	bounded := []byte(strings.Replace(canonical, minute, minute+"<Duration>PT5M</Duration>", 1))
	f.tasks[LivenessTaskName] = bytes.Clone(bounded)
	receipt, err := ensureLivenessTaskFixtureResolved(f)
	var difference *LivenessTaskDefinitionDifference
	if !errors.As(err, &difference) || difference.LivenessTaskDifferenceField() != "trigger.calendar.repetition.duration" {
		t.Fatalf("finite repetition: receipt=%+v err=%v; want duration difference", receipt, err)
	}
	if !errors.Is(err, ErrSchedulerReplacementUnowned) || len(f.creates) != 0 || len(f.imports) != 0 || len(f.deletes) != 0 ||
		!bytes.Equal(f.tasks[LivenessTaskName], bounded) {
		t.Fatalf("finite repetition was not preserved: receipt=%+v creates=%d imports=%d deletes=%v", receipt, len(f.creates), len(f.imports), f.deletes)
	}
	var refusal *SchedulerReplacementRefusedError
	if !errors.As(err, &refusal) || refusal.SnapshotPath == "" ||
		refusal.SnapshotPath != readInstallRecoverySnapshot(t, root, LivenessTaskName, bounded) {
		t.Fatalf("missing preservation receipt: %v", err)
	}
}
