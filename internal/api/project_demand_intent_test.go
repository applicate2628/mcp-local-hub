package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func projectDemandIntentFixture(t *testing.T) (WorkspaceEntry, SupervisorDaemon, string) {
	t.Helper()
	row, marked := projectDemandSelectionFixture(t)
	withDaemonStateRootOverride(t, hardenedTempDir(t))
	path, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	return row, marked, path
}

func TestPrepareProjectDemandIntentStagesOnlyExactBinding(t *testing.T) {
	row, legacyMarked, path := projectDemandIntentFixture(t)
	entry := row
	entry.ProjectSelector = ""
	got, undo, err := prepareProjectDemandIntent(entry, legacyMarked.Command, row.ProjectSelector)
	if err != nil || undo == nil {
		t.Fatalf("stage = %+v, undo supplied = %t, err = %v", got, undo != nil, err)
	}
	intent, err := ReadSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := SelectProjectDemandDescriptor(intent, row)
	if err != nil || stored == nil || stored.ProjectDemandSelector != row.ProjectSelector || !SameLSPReallocationDescriptor(*stored, got) {
		t.Fatalf("persisted first-enrollment descriptor = %+v, %v", stored, err)
	}
	if MatchProjectDemandBinding(entry, got) || !MatchProjectDemandBinding(row, legacyMarked) {
		t.Fatal("orphan first enrollment or prebound legacy behavior changed")
	}
	changed := row
	changed.ProjectSelector = strings.Repeat("e", len(row.ProjectSelector))
	if changed.ProjectSelector == row.ProjectSelector {
		changed.ProjectSelector = strings.Repeat("f", len(row.ProjectSelector))
	}
	if _, err := SelectProjectDemandDescriptor(intent, changed); !errors.Is(err, errProjectDemandRegistration) {
		t.Fatalf("another physical selector matched the stored descriptor: %v", err)
	}
	changedDescriptor := got
	changedDescriptor.ProjectDemandSelector = changed.ProjectSelector
	oldIdentity, oldOK := got.ProjectDemandIdentity()
	newIdentity, newOK := changedDescriptor.ProjectDemandIdentity()
	if !oldOK || !newOK || oldIdentity == newIdentity {
		t.Fatal("the launch identity did not bind the physical selector")
	}
	got.Args[0] = "caller-mutated"
	if err := undo(); err != nil {
		t.Fatalf("rollback of owned first enrollment: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial absence was not restored: %v", err)
	}
	if err := undo(); err != nil {
		t.Fatalf("repeated rollback: %v", err)
	}
}

func TestPrepareProjectDemandIntentRefusesExistingTaskState(t *testing.T) {
	row, marked, path := projectDemandIntentFixture(t)
	entry := row
	entry.ProjectSelector = ""
	orphan := marked
	orphan.ProjectDemandSelector = row.ProjectSelector
	unmarked := BuildSupervisorDaemonForLSP(row, marked.Command)
	alias := unmarked
	alias.TaskName = strings.ToUpper(row.TaskName)
	oneShot := alias
	oneShot.Args = []string{"watchdog", "--once"}
	stop := DaemonIntent{Desired: IntentDesiredStopped}
	for _, tc := range []struct {
		name   string
		intent SupervisorIntentFile
	}{
		{"unmarked", SupervisorIntentFile{Daemons: []SupervisorDaemon{unmarked}}},
		{"marked orphan", SupervisorIntentFile{Daemons: []SupervisorDaemon{orphan}}},
		{"task alias", SupervisorIntentFile{Daemons: []SupervisorDaemon{alias}}},
		{"ambiguous tasks", SupervisorIntentFile{Daemons: []SupervisorDaemon{unmarked, alias}}},
		{"filtered one-shot alias", SupervisorIntentFile{Daemons: []SupervisorDaemon{oneShot}}},
		{"bare stop", SupervisorIntentFile{Stops: map[string]DaemonIntent{row.TaskName: stop}}},
		{"stop watermark", SupervisorIntentFile{LegacyStopWatermarks: map[string]DaemonIntent{marked.TaskName: stop}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.intent.Version = 1
			if err := WriteStateFileAtomic(path, &tc.intent); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, undo, err := prepareProjectDemandIntent(entry, marked.Command, row.ProjectSelector); err == nil || undo != nil {
				t.Fatalf("existing state was admitted: undo supplied = %t, err = %v", undo != nil, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("refused stage changed intent bytes: %v", err)
			}
		})
	}
}

func TestProjectDemandSelectorRequiresRouteOnlyDeclaration(t *testing.T) {
	row, marked := projectDemandSelectionFixture(t)
	marked.ProjectDemandSelector = row.ProjectSelector
	invalid := marked
	invalid.ProjectDemandSelector = "invalid"
	for _, d := range []SupervisorDaemon{
		{ProjectDemandSelector: row.ProjectSelector},
		invalid,
	} {
		intent := &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{d}}
		if _, err := marshalSupervisorIntent(intent); err == nil {
			t.Fatal("writer accepted invalid selector metadata")
		}
		raw, err := json.Marshal(intent)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeOriginalSupervisorIntentFile("fixture", raw); err == nil {
			t.Fatal("reader accepted invalid selector metadata")
		}
	}
}

func TestProjectDemandIntentRollbackPreservesNewerState(t *testing.T) {
	for _, change := range []string{"unrelated row", "replacement", "operator stop"} {
		t.Run(change, func(t *testing.T) {
			row, marked, path := projectDemandIntentFixture(t)
			sibling := BuildSupervisorDaemonForLSP(WorkspaceEntry{WorkspaceKey: "other", Language: "cpp"}, marked.Command)
			if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{sibling}}); err != nil {
				t.Fatal(err)
			}
			entry := row
			entry.ProjectSelector = ""
			got, undo, err := prepareProjectDemandIntent(entry, marked.Command, row.ProjectSelector)
			if err != nil || undo == nil {
				t.Fatalf("stage = %+v, undo supplied = %t, err = %v", got, undo != nil, err)
			}
			current, err := ReadSupervisorIntent(path)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "unrelated row":
				current.Daemons[0].Command = "newer"
			case "replacement":
				current.Daemons[1].LSPRegistrationID = "newer"
			case "operator stop":
				current.Stops = map[string]DaemonIntent{got.TaskName: {Desired: IntentDesiredStopped}}
			}
			if err := WriteSupervisorIntent(path, current); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := undo(); (err == nil) != (change == "unrelated row") {
				t.Fatalf("rollback after %s = %v", change, err)
			}
			if change == "unrelated row" {
				after, err := ReadSupervisorIntent(path)
				if err != nil || len(after.Daemons) != 1 || after.Daemons[0].Command != "newer" {
					t.Fatalf("rollback disturbed unrelated state: %+v, %v", after, err)
				}
				return
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("refused rollback changed state: %v", err)
			}
		})
	}
}

func TestProjectDemandIntentWriteErrorKeepsExactCompensation(t *testing.T) {
	row, marked, path := projectDemandIntentFixture(t)
	entry := row
	entry.ProjectSelector = ""
	reopenErr := errors.New("injected post-rename read failure")
	previousHook := postRenameOpenFailHook
	t.Cleanup(func() { postRenameOpenFailHook = previousHook })
	postRenameOpenFailHook = func() error { return reopenErr }
	got, undo, err := prepareProjectDemandIntent(entry, marked.Command, row.ProjectSelector)
	postRenameOpenFailHook = previousHook
	if !errors.Is(err, reopenErr) || undo == nil {
		t.Fatalf("stage = %+v, undo supplied = %t, err = %v", got, undo != nil, err)
	}
	if _, err := ReadSupervisorIntent(path); err != nil {
		t.Fatalf("expected published intent after transient re-open failure: %v", err)
	}
	if err := undo(); err != nil {
		t.Fatalf("undo after unconfirmed write: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial absence was not restored: %v", err)
	}
}
