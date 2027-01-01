package mcproute

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/projectcontext"
)

type lspProjectContextResolver interface {
	ResolveProjectDirectory(context.Context, string) (root, selector string, err error)
	ResolveProjectDemand(context.Context, string, string) (*api.WorkspaceEntry, error)
	PrepareProjectEnrollment(ctx context.Context, directory, selector, language string, body []byte) (string, error)
}

// A located session enters only through its bare language endpoint, even
// though its upstream requests use the established project-scoped protocol.
func resolveLSPProjectContext(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, scope lsp_routing.ProjectScope) (lsp_routing.ProjectScope, bool) {
	locators := r.Header.Values(projectcontext.Header)
	ids := r.Header.Values("Mcp-Session-Id")
	hasProjectID := slices.ContainsFunc(ids, lsp_routing.IsProjectSessionID)
	if len(locators) == 0 && (scope.Selector != "" || !hasProjectID) {
		return scope, true
	}
	if scope.Selector != "" || len(locators) > 1 {
		http.Error(w, "project context requires one locator on the bare LSP endpoint", http.StatusBadRequest)
		return scope, false
	}
	if deps == nil || deps.ProjectContextResolver == nil || deps.ProjectDemand == nil || deps.Sessions == nil {
		http.NotFound(w, r)
		return scope, false
	}
	var directory string
	if len(locators) == 1 {
		var err error
		directory, err = projectcontext.Decode(locators[0])
		if err != nil || directory == "" {
			http.Error(w, "invalid LSP project context locator", http.StatusBadRequest)
			return scope, false
		}
	}
	if len(ids) == 0 && r.Method == http.MethodPost {
		scope.LocatorDirectory = directory
		return scope, true
	}
	if len(ids) != 1 || !hasProjectID {
		http.NotFound(w, r)
		return scope, false
	}
	session, locatedScope := deps.Sessions.FindLocatedProjectSession(ids[0], scope.Language)
	if session == nil {
		http.NotFound(w, r)
		return scope, false
	}
	if len(locators) != 0 && directory != locatedScope.LocatorDirectory {
		http.Error(w, "project context does not match this LSP session", http.StatusBadRequest)
		return scope, false
	}
	return locatedScope, true
}

func initializeLSPProjectContext(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, tb *toolBody, scope *lsp_routing.ProjectScope) bool {
	if scope.LocatorDirectory == "" || scope.Selector != "" {
		return true
	}
	if tb.Method != "initialize" {
		writeLSPProjectSessionError(w, tb.ID)
		return false
	}
	_, selector, err := deps.ProjectContextResolver.ResolveProjectDirectory(r.Context(), scope.LocatorDirectory)
	if err != nil || selector == "" {
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusForbidden, jsonrpcInvalidParams,
			"LSP project context requires a trusted, recognized project directory", nil)
		return false
	}
	scope.Selector = selector
	return true
}

func writeLocatedLSPProjectUnavailable(w http.ResponseWriter, id json.RawMessage) {
	writeJSONRPCErrorStatus(w, id, http.StatusServiceUnavailable, jsonrpcInternalError,
		"LSP project demand requires a current trusted Route-only registration. Register this project language or verify its workspace trust and Supervisor readiness.", nil)
}
