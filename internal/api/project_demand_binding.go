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
