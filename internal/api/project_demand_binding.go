package api

import (
	"context"
	"fmt"
	"strings"
)

const (
	errProjectDemandLanguage     projectBindingError = "project demand requires one exact LSP language"
	errProjectDemandRegistration projectBindingError = "project demand registration is incomplete or inconsistent; repair the language registration"
	errProjectDemandTrustRead    projectBindingError = "cannot verify current project trust; check the trusted roots store"
	errProjectDemandUntrusted    projectBindingError = "project is not currently trusted; an operator must authorize the root before retrying"
	errProjectDemandIntent       projectBindingError = "project supervisor intent unavailable; check Supervisor state"
	errProjectDemandAmbiguous    projectBindingError = "project supervisor task has ambiguous descriptors; repair the language registration"
)

func validProjectDemandLanguage(language string) bool {
	return language != "" && language == strings.TrimSpace(language) && language != SerenaLanguageSentinel
}

// ResolveProjectDemandBinding reads the exact registered language for a physical
// project selector and verifies current trust. The caller owns any subsequent
// launch decision and must recheck the binding before acting on it.
func ResolveProjectDemandBinding(ctx context.Context, selector, language string) (WorkspaceEntry, error) {
	if err := ctx.Err(); err != nil {
		return WorkspaceEntry{}, err
	}
	if !validProjectDemandLanguage(language) {
		return WorkspaceEntry{}, errProjectDemandLanguage
	}
	observer, err := NewProjectBindingObserver()
	if err != nil {
		return WorkspaceEntry{}, err
	}
	row, err := ResolveProjectBinding(observer, selector, language)
	if err != nil {
		return WorkspaceEntry{}, fmt.Errorf("select registered project language: %w", err)
	}
	if _, ok := projectDemandDescriptorForRow(*row, ""); !ok {
		return WorkspaceEntry{}, errProjectDemandRegistration
	}
	trusted, err := LSPWorkspaceRootTrustedWithAuditSink(row.WorkspacePath, RouteReadOnlyStderrSink)
	if err != nil {
		return WorkspaceEntry{}, errProjectDemandTrustRead
	}
	if !trusted {
		return WorkspaceEntry{}, errProjectDemandUntrusted
	}
	if err := verifyProjectBindingRoot(row.WorkspacePath, selector); err != nil {
		return WorkspaceEntry{}, fmt.Errorf("recheck registered project directory: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return WorkspaceEntry{}, err
	}
	return *row, nil
}

// MatchProjectDemandBinding compares the selected registration to a supervisor
// descriptor without reading state. The command belongs to the supervisor.
func MatchProjectDemandBinding(row WorkspaceEntry, d SupervisorDaemon) bool {
	if _, ok := d.ProjectDemandIdentity(); !ok {
		return false
	}
	expected, ok := projectDemandDescriptorForRow(row, d.Command)
	return ok && SameLSPReallocationDescriptor(expected, d)
}

func projectDemandDescriptorForRow(row WorkspaceEntry, command string) (SupervisorDaemon, bool) {
	if !validProjectBindingSelector(row.ProjectSelector) || strings.TrimSpace(row.WorkspaceKey) == "" ||
		row.WorkspacePath == "" || !validProjectDemandLanguage(row.Language) || row.LSPRegistrationID == "" ||
		row.LSPRegistrationID != strings.TrimSpace(row.LSPRegistrationID) || row.Port < 1 || row.Port > 65535 {
		return SupervisorDaemon{}, false
	}
	expected := BuildSupervisorDaemonForLSP(row, command)
	if canonicalIntentTaskKey(row.TaskName) != expected.TaskName {
		return SupervisorDaemon{}, false
	}
	expected.ProjectDemand = ProjectDemandRouteOnly
	return expected, true
}

// RouteProjectDemandEnabled selects only an explicitly marked binding. The
// ordinary scheduler and direct clients retain their old path. Selection
// grants no launch rights; Supervisor independently qualifies its own row.
func RouteProjectDemandEnabled(ctx context.Context, row WorkspaceEntry) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		return false, err
	}
	raw, err := ReadStateFileInodeAnchoredWithAuditSink(path, RouteReadOnlyStderrSink)
	if err != nil {
		if isHubMcpStateMissingErr(err) {
			return false, nil
		}
		return false, err
	}
	intent, _, err := decodeSupervisorIntentFile(path, raw)
	if err != nil {
		return false, err
	}
	selected, err := SelectProjectDemandDescriptor(intent, row)
	return selected != nil, err
}

// SelectProjectDemandDescriptor selects the unique marked descriptor for the
// registered task. An absent or unmarked task returns nil without error.
func SelectProjectDemandDescriptor(intent *SupervisorIntentFile, row WorkspaceEntry) (*SupervisorDaemon, error) {
	if intent == nil {
		return nil, errProjectDemandIntent
	}
	task := canonicalIntentTaskKey(row.TaskName)
	var selected *SupervisorDaemon
	for i := range intent.Daemons {
		d := &intent.Daemons[i]
		if canonicalIntentTaskKey(d.TaskName) != task {
			continue
		}
		if selected != nil {
			return nil, errProjectDemandAmbiguous
		}
		selected = d
	}
	if selected == nil || selected.ProjectDemand == "" {
		return nil, nil
	}
	if !MatchProjectDemandBinding(row, *selected) {
		return nil, errProjectDemandRegistration
	}
	descriptor := *selected
	return &descriptor, nil
}
