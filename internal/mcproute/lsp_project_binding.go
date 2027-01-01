package mcproute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/daemon"
)

type lspProjectResolver interface {
	ResolveProjectBinding(selector, language string) (*api.WorkspaceEntry, error)
	NormalizeProjectToolCall(body []byte, ws *api.WorkspaceEntry) ([]byte, error)
}

func parseLSPRouterScope(path string) (lsp_routing.ProjectScope, bool) {
	rest := strings.TrimPrefix(path, "/lsp/")
	if rest == path || rest == "" {
		return lsp_routing.ProjectScope{}, false
	}
	language, tail, ok := strings.Cut(rest, "/")
	if !ok || language == "" {
		return lsp_routing.ProjectScope{}, false
	}
	if tail == "mcp" {
		return lsp_routing.ProjectScope{Language: language}, true
	}
	selector, ok := strings.CutPrefix(tail, "mcp/project/")
	if !ok || len(selector) != 64 || strings.Trim(selector, "0123456789abcdef") != "" {
		return lsp_routing.ProjectScope{}, false
	}
	return lsp_routing.ProjectScope{Language: language, Selector: selector}, true
}

func lspForwardClient(client *http.Client, scope lsp_routing.ProjectScope) *http.Client {
	if scope.Selector == "" {
		return client
	}
	bound := *client
	bound.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &bound
}

func validateLSPProjectEnvelope(w http.ResponseWriter, body []byte, scope lsp_routing.ProjectScope) bool {
	if scope.Selector == "" && scope.LocatorDirectory == "" {
		return true
	}
	if err := lsp_routing.ValidateProjectRequestEnvelope(body); err != nil {
		writeJSONRPCErrorStatus(w, nil, http.StatusBadRequest, jsonrpcInvalidRequest, err.Error(), nil)
		return false
	}
	return true
}

func admitLSPProjectRequest(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, tb *toolBody, scope lsp_routing.ProjectScope) (*api.WorkspaceEntry, *lsp_routing.ProjectSession, bool) {
	if scope.Selector == "" {
		return nil, nil, true
	}
	if deps.ProjectResolver == nil || deps.Sessions == nil {
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
			"LSP project routing is not configured", nil)
		return nil, nil, false
	}
	var session *lsp_routing.ProjectSession
	if tb.Method == "initialize" {
		if len(r.Header.Values("Mcp-Session-Id")) != 0 {
			writeJSONRPCErrorStatus(w, tb.ID, http.StatusBadRequest, jsonrpcInvalidRequest,
				"project initialize requires no session header", nil)
			return nil, nil, false
		}
	} else {
		session = findLSPProjectSession(r, deps.Sessions, scope)
		if session == nil {
			writeLSPProjectSessionError(w, tb.ID)
			return nil, nil, false
		}
	}
	var workspace *api.WorkspaceEntry
	forwardsNotification := tb.Method != "notifications/initialized" && strings.HasPrefix(tb.Method, "notifications/")
	if scope.LocatorDirectory == "" || (forwardsNotification && (deps.AutomaticProject == nil || session.OrdinaryProjectPinned())) {
		workspace = admitLSPProject(r.Context(), w, tb.ID, deps, scope, session)
		if workspace == nil {
			return nil, nil, false
		}
	}
	resolveNotification := scope.LocatorDirectory != "" && forwardsNotification && workspace == nil
	if session != nil && tb.Method != "tools/call" && !resolveNotification && !session.Refresh() {
		writeLSPProjectSessionError(w, tb.ID)
		return nil, nil, false
	}
	return workspace, session, true
}

func prepareLSPProjectToolCall(ctx context.Context, w http.ResponseWriter, id json.RawMessage, deps *lspRouterDeps, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, ws *api.WorkspaceEntry, body []byte) ([]byte, *api.WorkspaceEntry) {
	forwardBody, err := deps.ProjectResolver.NormalizeProjectToolCall(body, ws)
	if err != nil {
		detail := err.Error()
		if scope.LocatorDirectory != "" {
			detail = "tool arguments are invalid for the selected LSP project"
		}
		writeJSONRPCError(w, id, jsonrpcInvalidParams, detail)
		return nil, nil
	}
	// Path checks may involve filesystem reads. Reobserve the registration
	// afterwards, and use that registration's current forwarding target.
	workspace := admitLSPProject(ctx, w, id, deps, scope, session)
	if workspace == nil {
		return nil, nil
	}
	if !session.Refresh() {
		writeLSPProjectSessionError(w, id)
		return nil, nil
	}
	return forwardBody, workspace
}

func acquireLSPProjectOperation(w http.ResponseWriter, r *http.Request, id json.RawMessage, deps *lspRouterDeps, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, ws api.WorkspaceEntry, timeout time.Duration) (func(), bool) {
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	managed, err := session.AcquireConsumer(ctx, ws, func(ctx context.Context) (func(), error) {
		release, err := deps.ProjectDemand(ctx, ws, true)
		return lspProjectDemandRelease(deps, release, true), err
	})
	if err != nil {
		if errors.Is(err, lsp_routing.ErrProjectSessionClosed) {
			writeLSPProjectSessionError(w, id)
			return nil, false
		}
		if errors.Is(err, lsp_routing.ErrProjectSessionRegistration) {
			session.Delete()
		}
		writeLSPProjectDemandUnavailable(w, id, scope)
		return nil, false
	}
	if !session.Refresh() {
		writeLSPProjectSessionError(w, id)
		return nil, false
	}
	if ctx.Err() != nil {
		writeLSPProjectDemandUnavailable(w, id, scope)
		return nil, false
	}
	if !managed {
		if scope.LocatorDirectory != "" {
			writeLSPProjectDemandUnavailable(w, id, scope)
			return nil, false
		}
		return nil, true
	}

	release, err := deps.ProjectDemand(ctx, ws, false)
	settle := lspProjectDemandRelease(deps, release, false)
	if err != nil || ctx.Err() != nil || settle == nil {
		if settle != nil {
			settle()
		}
		writeLSPProjectDemandUnavailable(w, id, scope)
		return nil, false
	}
	// Readiness can take time. Never use its hold to forward to a different
	// registration, or let a subsequently closed session start forwarding.
	current, err := observeLSPProject(ctx, deps, scope)
	if err != nil || current == nil || current.LSPRegistrationID != ws.LSPRegistrationID || current.Port != ws.Port {
		settle()
		session.Delete()
		writeLSPProjectDemandUnavailable(w, id, scope)
		return nil, false
	}
	if !session.Refresh() {
		settle()
		writeLSPProjectSessionError(w, id)
		return nil, false
	}
	if ctx.Err() != nil {
		settle()
		writeLSPProjectDemandUnavailable(w, id, scope)
		return nil, false
	}
	return settle, true
}

func writeLSPProjectDemandUnavailable(w http.ResponseWriter, id json.RawMessage, scope lsp_routing.ProjectScope) {
	if scope.LocatorDirectory != "" {
		writeLocatedLSPProjectUnavailable(w, id)
		return
	}
	writeJSONRPCErrorStatus(w, id, http.StatusServiceUnavailable, jsonrpcInternalError,
		"LSP project unavailable; check its registration, workspace trust, and Supervisor readiness", nil)
}

func lspProjectDemandRelease(deps *lspRouterDeps, release func(context.Context) error, consumer bool) func() {
	if release == nil {
		return nil
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), api.DefaultReconcileTimeout+api.SupervisorAggregateStatusTimeout)
		defer cancel()
		if err := release(ctx); err != nil {
			audit := deps.AuditFn
			if audit == nil {
				audit = routeReadOnlySink
			}
			_ = audit("warn", "lsp-project-demand-release-failed", map[string]any{"consumer": consumer})
		}
	}
}

func openLSPRouterSession(sessions *lsp_routing.SessionRouter, scope lsp_routing.ProjectScope) string {
	id := newMcpSessionID()
	if scope.Selector != "" {
		return sessions.OpenProjectSession(id, scope)
	}
	sessions.EnsureSession(id)
	return id
}

func newLSPUpstreamRequest(ctx context.Context, upstreamURL string, body []byte, scope lsp_routing.ProjectScope) (*http.Request, error) {
	if scope.Selector == "" {
		return http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL, bytes.NewReader(body))
	}
	target, err := url.Parse(upstreamURL)
	if err != nil {
		return nil, err
	}
	target.Path = daemon.LSPProjectProxyPathPrefix + scope.Language + "/" + scope.Selector
	target.RawPath = ""
	return http.NewRequestWithContext(ctx, daemon.LSPProjectProxyMethod, target.String(), bytes.NewReader(body))
}

func findLSPProjectSession(r *http.Request, sessions *lsp_routing.SessionRouter, scope lsp_routing.ProjectScope) *lsp_routing.ProjectSession {
	ids := r.Header.Values("Mcp-Session-Id")
	if len(ids) != 1 {
		return nil
	}
	return sessions.FindProjectSession(ids[0], scope)
}

func writeLSPProjectSessionError(w http.ResponseWriter, id json.RawMessage) {
	writeJSONRPCErrorStatus(w, id, http.StatusNotFound, jsonrpcInvalidRequest,
		"no LSP project session matches this endpoint", nil)
}

func observeLSPProject(ctx context.Context, deps *lspRouterDeps, scope lsp_routing.ProjectScope) (*api.WorkspaceEntry, error) {
	if scope.LocatorDirectory == "" {
		return deps.ProjectResolver.ResolveProjectBinding(scope.Selector, scope.Language)
	}
	_, selector, err := deps.ProjectContextResolver.ResolveProjectDirectory(ctx, scope.LocatorDirectory)
	if err != nil {
		return nil, err
	}
	if selector != scope.Selector {
		return nil, errors.New("located LSP project identity changed")
	}
	return deps.ProjectContextResolver.ResolveProjectDemand(ctx, scope.Selector, scope.Language)
}

func admitLSPProject(ctx context.Context, w http.ResponseWriter, id json.RawMessage, deps *lspRouterDeps, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession) *api.WorkspaceEntry {
	ws, err := observeLSPProject(ctx, deps, scope)
	if err != nil || ws == nil || ws.Port <= 0 || ws.Port > 65535 {
		if scope.LocatorDirectory != "" {
			writeLocatedLSPProjectUnavailable(w, id)
			return nil
		}
		// Invalidate only this exact session instance once its live binding
		// cannot be verified. A subsequent registration requires initialize.
		if session != nil {
			session.Delete()
		}
		writeJSONRPCErrorStatus(w, id, http.StatusNotFound, jsonrpcInvalidParams,
			"LSP project binding has no current, unambiguous registration", nil)
		return nil
	}
	return ws
}

func deleteLSPProjectSession(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, scope lsp_routing.ProjectScope) {
	if deps == nil || deps.ProjectResolver == nil || deps.Sessions == nil {
		http.Error(w, "LSP project routing is not configured", http.StatusServiceUnavailable)
		return
	}
	session := findLSPProjectSession(r, deps.Sessions, scope)
	if session == nil {
		http.NotFound(w, r)
		return
	}
	if scope.LocatorDirectory == "" && admitLSPProject(r.Context(), w, nil, deps, scope, session) == nil {
		return
	}
	if !session.Delete() {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
