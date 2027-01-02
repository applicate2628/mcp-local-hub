package mcproute

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

var errLSPProjectEnrollmentUnavailable = errors.New("LSP project enrollment is unavailable")

func admitLocatedLSPToolCall(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, tb *toolBody, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, backend string, body []byte, timeout time.Duration) (*api.WorkspaceEntry, func()) {
	if workspace := currentLocatedLSPWorkspace(r.Context(), deps, scope); workspace != nil {
		return workspace, nil
	}
	if deps.ProjectEnrollment == nil {
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return nil, nil
	}
	name, arguments := lsp_routing.ToolCallParams(tb.Params)
	if !validLSPEnrollmentToolArguments(backend, name, arguments) {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "project enrollment requires a tool from the language catalog and valid arguments")
		return nil, nil
	}
	workspace, settle, err := enrollLocatedLSPProject(r.Context(), deps, scope, session, body, timeout)
	if errors.Is(err, lsp_routing.ErrProjectSessionClosed) {
		writeLSPProjectSessionError(w, tb.ID)
		return nil, nil
	}
	if err != nil {
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return nil, nil
	}
	return workspace, settle
}

func currentLocatedLSPWorkspace(ctx context.Context, deps *lspRouterDeps, scope lsp_routing.ProjectScope) *api.WorkspaceEntry {
	workspace, err := observeLSPProject(ctx, deps, scope)
	if err != nil || workspace == nil || workspace.ProjectSelector != scope.Selector || workspace.Language != scope.Language ||
		workspace.LSPRegistrationID == "" || workspace.Port < 1 || workspace.Port > 65535 {
		return nil
	}
	return workspace
}

func validLSPEnrollmentToolArguments(backend, name string, arguments json.RawMessage) bool {
	catalog, ok := api.ToolCatalogForBackend(backend)
	if !ok {
		return false
	}
	for _, tool := range catalog.Tools {
		if tool.Name != name {
			continue
		}
		args := map[string]any{}
		if len(arguments) != 0 {
			if err := json.Unmarshal(arguments, &args); err != nil || args == nil {
				return false
			}
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			return false
		}
		resolved, err := schema.Resolve(nil)
		return err == nil && resolved.Validate(args) == nil
	}
	return false
}

func enrollLocatedLSPProject(ctx context.Context, deps *lspRouterDeps, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, body []byte, timeout time.Duration) (_ *api.WorkspaceEntry, settle func(), _ error) {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	enrollmentCtx, finish, err := session.BeginProjectEnrollment(bounded)
	if err != nil {
		cancel()
		if errors.Is(err, lsp_routing.ErrProjectSessionRegistration) {
			// Another tool may have pinned the new registration while this
			// request waited. Only normal consumer checks may use that row.
			if workspace := currentLocatedLSPWorkspace(ctx, deps, scope); workspace != nil {
				return workspace, nil, nil
			}
		}
		return nil, nil, err
	}
	var release func()
	closeEnrollment := sync.OnceFunc(func() {
		defer cancel()
		defer finish()
		if release != nil {
			release()
		}
	})
	defer func() {
		if settle == nil {
			closeEnrollment()
		}
	}()
	if workspace := currentLocatedLSPWorkspace(enrollmentCtx, deps, scope); workspace != nil {
		return workspace, nil, nil
	}
	root, err := deps.ProjectContextResolver.PrepareProjectEnrollment(enrollmentCtx, scope.LocatorDirectory, scope.Selector, scope.Language, body)
	if err != nil || root == "" || enrollmentCtx.Err() != nil {
		return nil, nil, errLSPProjectEnrollmentUnavailable
	}
	hold, err := deps.ProjectEnrollment(enrollmentCtx, api.ProjectDemandEnrollment{
		Directory: scope.LocatorDirectory,
		Selector:  scope.Selector,
		Language:  scope.Language,
	})
	release = lspProjectDemandRelease(deps, hold, false)
	if err != nil || hold == nil || enrollmentCtx.Err() != nil {
		return nil, nil, errLSPProjectEnrollmentUnavailable
	}
	workspace := currentLocatedLSPWorkspace(enrollmentCtx, deps, scope)
	if workspace == nil {
		return nil, nil, errLSPProjectEnrollmentUnavailable
	}
	return workspace, closeEnrollment, nil
}
