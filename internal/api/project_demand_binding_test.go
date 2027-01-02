package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveProjectDemandBindingRequiresLiveTrust(t *testing.T) {
	trustPath := trustedRootsTestDir(t)
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	goRow := WorkspaceEntry{
		WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, ProjectSelector: projectBindingFixtureSelector(t, root),
		Language: "go", Port: 9311, LSPRegistrationID: "registered-go",
	}
	goRow.TaskName = LSPTaskNameForWorkspaceLanguage(goRow.WorkspaceKey, goRow.Language)
	cppRow := goRow
	cppRow.Language, cppRow.Port, cppRow.LSPRegistrationID = "cpp", 9312, ""
	cppRow.TaskName = LSPTaskNameForWorkspaceLanguage(cppRow.WorkspaceKey, cppRow.Language)
	observer := projectBindingFixtureRegistry(t, goRow, cppRow)
	previousRegistryPath := defaultRegistryPathFn
	defaultRegistryPathFn = func() (string, error) { return observer.path, nil }
	t.Cleanup(func() { defaultRegistryPathFn = previousRegistryPath })
	registryBefore, err := os.ReadFile(observer.path)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	assertRefused := func(selector, language string, want error) {
		t.Helper()
		got, err := ResolveProjectDemandBinding(ctx, selector, language)
		if !errors.Is(err, want) || got.WorkspaceKey != "" {
			t.Fatalf("resolution for language %q = (%+v, %v), want an empty row and %v", language, got, err, want)
		}
	}
	assertRefused(goRow.ProjectSelector, "", errProjectDemandLanguage)
	assertRefused(goRow.ProjectSelector, " go", errProjectDemandLanguage)
	assertRefused(root, "go", errProjectBindingSelector)
	assertRefused(goRow.ProjectSelector, "python", errProjectBindingNotFound)
	assertRefused(goRow.ProjectSelector, "cpp", errProjectDemandRegistration)
	assertRefused(goRow.ProjectSelector, "go", errProjectDemandUntrusted)
	if _, err := os.Lstat(trustPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("untrusted lookup changed an absent trust store: %v", err)
	}

	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveProjectDemandBinding(ctx, goRow.ProjectSelector, "go")
	if err != nil || got.WorkspacePath != root || got.LSPRegistrationID != goRow.LSPRegistrationID || got.Port != goRow.Port || got.TaskName != goRow.TaskName {
		t.Fatalf("trusted lookup = (%+v, %v), want the registered Go row", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ResolveProjectDemandBinding(canceled, goRow.ProjectSelector, "go"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup error = %v", err)
	}
	if err := RemoveDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	assertRefused(goRow.ProjectSelector, "go", errProjectDemandUntrusted)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-original"); err != nil {
		t.Fatal(err)
	}
	projectBindingFixtureDir(t, root)
	assertRefused(goRow.ProjectSelector, "go", errProjectBindingNotFound)
	if err := os.Rename(root, root+"-replacement"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root+"-original", root); err != nil {
		t.Fatal(err)
	}
	corruptTrust := []byte("invalid trust store\n")
	if err := os.WriteFile(trustPath, corruptTrust, 0600); err != nil {
		t.Fatal(err)
	}
	assertRefused(goRow.ProjectSelector, "go", errProjectDemandTrustRead)
	assertBytes := func(path string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("read-only lookup changed %s: %v", filepath.Base(path), err)
		}
	}
	assertBytes(trustPath, corruptTrust)
	assertBytes(observer.path, registryBefore)
}

func TestMatchProjectDemandBindingRequiresExactDescriptor(t *testing.T) {
	root := projectBindingFixtureDir(t, t.TempDir())
	row := WorkspaceEntry{
		WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, ProjectSelector: projectBindingFixtureSelector(t, root),
		Language: "go", Port: 9311, LSPRegistrationID: "registered-go",
	}
	row.TaskName = LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
	build := func() SupervisorDaemon {
		d := BuildSupervisorDaemonForLSP(row, "mcphub")
		d.ProjectDemand = ProjectDemandRouteOnly
		return d
	}
	d := build()
	if !MatchProjectDemandBinding(row, d) {
		t.Fatal("the route-only descriptor built from the selected row did not match")
	}
	d.TaskName = row.TaskName
	if !MatchProjectDemandBinding(row, d) {
		t.Fatal("the supported bare task spelling did not match")
	}
	for _, tc := range []struct {
		name string
		edit func(*WorkspaceEntry, *SupervisorDaemon)
	}{
		{"eager descriptor", func(_ *WorkspaceEntry, d *SupervisorDaemon) { d.ProjectDemand = "" }},
		{"changed generation", func(_ *WorkspaceEntry, d *SupervisorDaemon) { d.LSPRegistrationID = "re-registered" }},
		{"wrong task", func(_ *WorkspaceEntry, d *SupervisorDaemon) { d.TaskName += "-other" }},
		{"wrong argument port", func(_ *WorkspaceEntry, d *SupervisorDaemon) { d.Args[3] = "9312" }},
		{"wrong argument language", func(_ *WorkspaceEntry, d *SupervisorDaemon) { d.Args[7] = "cpp" }},
		{"missing registration generation", func(row *WorkspaceEntry, _ *SupervisorDaemon) { row.LSPRegistrationID = "" }},
		{"missing workspace key", func(row *WorkspaceEntry, _ *SupervisorDaemon) { row.WorkspaceKey = "" }},
		{"wrong registry task", func(row *WorkspaceEntry, _ *SupervisorDaemon) { row.TaskName += "-other" }},
		{"wrong registry port", func(row *WorkspaceEntry, _ *SupervisorDaemon) { row.Port++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changedRow, changedDaemon := row, build()
			tc.edit(&changedRow, &changedDaemon)
			if MatchProjectDemandBinding(changedRow, changedDaemon) {
				t.Fatal("inconsistent registration and descriptor matched")
			}
		})
	}
}

func projectDemandSelectionFixture(t *testing.T) (WorkspaceEntry, SupervisorDaemon) {
	t.Helper()
	root := projectBindingFixtureDir(t, t.TempDir())
	row := WorkspaceEntry{
		WorkspaceKey: WorkspaceKey(root), WorkspacePath: root, ProjectSelector: projectBindingFixtureSelector(t, root),
		Language: "go", Port: 9311, LSPRegistrationID: "registered-go",
	}
	row.TaskName = LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
	d := BuildSupervisorDaemonForLSP(row, "mcphub")
	d.ProjectDemand = ProjectDemandRouteOnly
	return row, d
}

func TestSelectProjectDemandDescriptor(t *testing.T) {
	row, marked := projectDemandSelectionFixture(t)
	legacy := marked
	legacy.TaskName = row.TaskName
	legacy.ProjectDemand = ""
	legacy.LSPRegistrationID = ""
	unrelated := marked
	unrelated.TaskName += "-other"
	unknown := marked
	unknown.ProjectDemand = "unknown"
	for _, tc := range []struct {
		name   string
		intent *SupervisorIntentFile
		match  bool
		refuse bool
	}{
		{name: "missing intent", refuse: true},
		{name: "absent task", intent: &SupervisorIntentFile{Daemons: []SupervisorDaemon{unrelated}}},
		{name: "unmarked task", intent: &SupervisorIntentFile{Daemons: []SupervisorDaemon{legacy}}},
		{name: "marked task", intent: &SupervisorIntentFile{Daemons: []SupervisorDaemon{unrelated, marked}}, match: true},
		{name: "ambiguous task spellings", intent: &SupervisorIntentFile{Daemons: []SupervisorDaemon{legacy, marked}}, refuse: true},
		{name: "unknown marker", intent: &SupervisorIntentFile{Daemons: []SupervisorDaemon{unknown}}, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := SelectProjectDemandDescriptor(tc.intent, row)
			if (err != nil) != tc.refuse || (selected != nil) != tc.match {
				t.Fatalf("selected = %v, error = %v; want match %t, refusal %t", selected, err, tc.match, tc.refuse)
			}
			if selected != nil && !SameLSPReallocationDescriptor(*selected, marked) {
				t.Fatal("selected an unexpected descriptor")
			}
		})
	}
}

func TestRouteProjectDemandEnabledChecksMarkerForIncompleteRows(t *testing.T) {
	trustedRootsTestDir(t)
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	row, marked := projectDemandSelectionFixture(t)
	ctx := context.Background()
	assertEnabled := func(row WorkspaceEntry, wantEnabled bool, wantErr error) {
		t.Helper()
		enabled, err := RouteProjectDemandEnabled(ctx, row)
		if enabled != wantEnabled || !errors.Is(err, wantErr) {
			t.Fatalf("enabled = %t, error = %v; want %t, %v", enabled, err, wantEnabled, wantErr)
		}
	}
	write := func(d SupervisorDaemon) {
		t.Helper()
		if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{d}}); err != nil {
			t.Fatal(err)
		}
	}
	missingID := row
	missingID.LSPRegistrationID = ""
	missingSelector := row
	missingSelector.ProjectSelector = ""
	assertEnabled(missingID, false, nil)
	legacy := marked
	legacy.ProjectDemand = ""
	legacy.LSPRegistrationID = ""
	write(legacy)
	assertEnabled(missingID, false, nil)
	assertEnabled(missingSelector, false, nil)
	write(marked)
	assertEnabled(row, true, nil)
	assertEnabled(missingID, false, errProjectDemandRegistration)
	assertEnabled(missingSelector, false, errProjectDemandRegistration)
}

func TestProjectDemandIntentRequiresExplicitEligibleDescriptor(t *testing.T) {
	root := t.TempDir()
	d := BuildSupervisorDaemonForLSP(WorkspaceEntry{WorkspacePath: root, WorkspaceKey: WorkspaceKey(root), Language: "go", Port: 9143, LSPRegistrationID: "generation"}, "mcphub")
	d.ProjectDemand = ProjectDemandRouteOnly
	for _, tc := range []struct {
		name   string
		change func(*SupervisorDaemon)
		valid  bool
	}{
		{"enrolled", func(*SupervisorDaemon) {}, true},
		{"old", func(r *SupervisorDaemon) { r.ProjectDemand = ""; r.LSPRegistrationID = "" }, true},
		{"whitespace-padded language", func(r *SupervisorDaemon) {
			*r = BuildSupervisorDaemonForLSP(WorkspaceEntry{WorkspacePath: root, WorkspaceKey: WorkspaceKey(root), Language: " go", Port: 9143, LSPRegistrationID: "generation"}, "mcphub")
			r.ProjectDemand = ProjectDemandRouteOnly
		}, false},
		{"unknown-version", func(r *SupervisorDaemon) { r.ProjectDemand = "unknown" }, false},
		{"unbound", func(r *SupervisorDaemon) { r.LSPRegistrationID = "" }, false},
		{"inconsistent-port", func(r *SupervisorDaemon) { r.Port++ }, false},
		{"shared", func(r *SupervisorDaemon) { r.Args = []string{"daemon", "--server", "fetch"} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := d
			tc.change(&row)
			doc := SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{row}}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, readErr := decodeOriginalSupervisorIntentFile("fixture", raw)
			_, writeErr := marshalSupervisorIntent(&doc)
			if (readErr == nil) != tc.valid || (writeErr == nil) != tc.valid {
				t.Fatalf("admission read=%v write=%v", readErr, writeErr)
			}
		})
	}
}

func TestProjectDemandIntentDistinguishesOmittedMarker(t *testing.T) {
	for _, v := range []string{"null", `""`} {
		var d SupervisorDaemon
		if err := json.Unmarshal([]byte(`{"project_demand":`+v+"}"), &d); err == nil {
			t.Fatal("explicit invalid demand silently selected eager startup", v)
		}
	}
}
