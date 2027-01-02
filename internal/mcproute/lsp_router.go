package mcproute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
)

// lspForwardUpstreamTimeout is the LSP-forward upstream HTTP timeout, DECOUPLED
// from serenaUpstreamTimeout (reliability #3) so tuning cold-LSP indexing does not
// silently change serena's 60s tool-call budget. It is sized so the DAEMON proxy's
// request-hold ceiling (daemon.DefaultLSPColdRequestHoldCeiling, 120s) fires
// STRICTLY BEFORE this router timeout — the client must see the proxy's controlled
// non-retryable error, never a raw router 504. The timeout-ordering invariant
// (daemon.DefaultLSPColdStartMaxProbation > lspForwardUpstreamTimeout >
// daemon.DefaultLSPColdRequestHoldCeiling > daemon.DefaultLSPMaterializeWaitBudget)
// is asserted by TestLSPRouter_ForwardTimeoutOrderingInvariant.
//
// LANDMINE (F6): this router tier is a SEPARATE-package constant the daemon's
// NewLazyProxy runtime clamp cannot see — it is protected ONLY by the compile-time
// ordering test. If a future PR exposes daemon.ColdRequestHoldCeiling or
// ColdStartMaxProbation as a runtime flag, that clamp MUST be extended to bound
// against this router tier (pass lspForwardUpstreamTimeout into NewLazyProxy, or
// re-assert the ordering at wiring time); otherwise a misconfigured knob inverts the
// ordering and the client sees a raw router 504 instead of the controlled error.
const lspForwardUpstreamTimeout = 150 * time.Second

// defaultLSPForwardClient is the shared production http.Client for LSP forwards
// when deps leave HTTPClient nil — the LSP twin of defaultSerenaClient (F3, bot
// r3): serenaHTTPClient special-cased only the 60s serena timeout, so once the
// LSP path moved to lspForwardUpstreamTimeout every nil-dep /lsp request built a
// FRESH http.Transport (connection-pool loss + per-request idle conns lingering).
// Client.Timeout stays 0 for the same SSE reason as defaultSerenaClient; the
// transport's dial timeout + ResponseHeaderTimeout carry the LSP forward budget.
var defaultLSPForwardClient = &http.Client{
	Timeout:   0,
	Transport: newSerenaTransport(lspForwardUpstreamTimeout),
}

type lspWorkspaceResolver interface {
	ResolveByPath(path, language string) (*lsp_routing.ResolveResult, error)
	HasProjectMarker(root, language string) bool
	RegisteredWorkspace(workspaceKey, language string) (*api.WorkspaceEntry, bool)
}

type lspRouterDeps struct {
	Resolver               lspWorkspaceResolver
	ProjectResolver        lspProjectResolver
	ProjectContextResolver lspProjectContextResolver
	Sessions               *lsp_routing.SessionRouter
	HTTPClient             *http.Client
	UpstreamURLFn          func(ws *api.WorkspaceEntry) string
	UpstreamTimeout        time.Duration
	BackendKindForLanguage func(language string) (string, bool)
	ProjectDemand          func(context.Context, api.WorkspaceEntry, bool) (func(context.Context) error, error)
	ProjectEnrollment      func(context.Context, api.ProjectDemandEnrollment) (func(context.Context) error, error)
	AutomaticProject       OpenAutomaticLSPProject
	AutoRegisterFn         func(ctx context.Context, wsKey, workspacePath, language string) (*api.WorkspaceEntry, error)
	// TrustedRootCheckFn is the authorization gate for FIRST-TOUCH
	// auto-register. Given a resolved workspace root, it reports whether
	// that root is equal to, or a true subdirectory of, an operator-
	// trusted root (an operator-configured allowed root OR a root blessed
	// by a prior EXPLICIT register). workspaceFromResolvedLSPPath calls
	// this BEFORE AutoRegisterFn and refuses (exactly as PR #269 did)
	// when it returns false. An error fails CLOSED (refuse). Production
	// wires this to api.LSPWorkspaceRootTrusted, which reads the live
	// <state-dir>/lsp-trusted-roots.json store. When nil (legacy deps
	// without the gate wired), the router fails CLOSED on first touch:
	// an unset gate must never silently authorize untrusted paths.
	TrustedRootCheckFn func(workspaceRoot string) (bool, error)
	// AuditFn is the diagnostic sink forwardLSPNotificationDetached uses to
	// report a best-effort notification-forward failure/non-2xx. Nil (every
	// existing caller, including SetLSPRouterProduction) falls back to
	// api.LogHubMcpEvent — unchanged production behavior. SetLSPRouterReadOnly
	// (P1-1 fix, adversarial cross-family review) wires this explicitly to
	// routeReadOnlySink so the standalone `mcphub route` front daemon never
	// writes the GUI-owned shared hub-mcp.log.
	AuditFn func(level, event string, fields map[string]any) error
}

var lspRouterTestSeam func() *lspRouterDeps

func (s *WorkspaceRoutes) SetLSPRouterProduction(resolver *lsp_routing.WorkspaceResolver, sessions *lsp_routing.SessionRouter, languages []config.LanguageSpec) {
	if s == nil || resolver == nil || sessions == nil {
		return
	}
	backendByLanguage := map[string]string{}
	for _, spec := range languages {
		if spec.Name != "" && spec.Backend != "" {
			backendByLanguage[spec.Name] = spec.Backend
		}
	}
	s.SetLSPRouterDeps(&lspRouterDeps{
		Resolver:        resolver,
		ProjectResolver: resolver,
		Sessions:        sessions,
		BackendKindForLanguage: func(language string) (string, bool) {
			kind, ok := backendByLanguage[language]
			return kind, ok
		},
		AutoRegisterFn: func(ctx context.Context, wsKey, workspacePath, language string) (*api.WorkspaceEntry, error) {
			entry, err := api.NewAPI().EnsureLSPRegistered(ctx, wsKey, workspacePath, language)
			if err != nil {
				return nil, err
			}
			return &entry, nil
		},
		// Trusted-root gate: reads the live on-disk lsp-trusted-roots.json
		// store on each first-touch decision. NOTE this is the READ path
		// only — it never blesses. Blessing happens exclusively at the
		// explicit register call sites (internal/gui/lsp_register.go and
		// the `mcphub register` CLI path).
		TrustedRootCheckFn: api.LSPWorkspaceRootTrusted,
	})
}

// SetLSPRouterReadOnly wires the resolver + session router for a READ-ONLY
// forwarder — the standalone `mcphub route` front daemon (internal/cli/
// route.go). Unlike SetLSPRouterProduction, AutoRegisterFn is left nil:
//
//   - For an ALREADY-registered workspace (resolved.Registered true),
//     workspaceFromResolvedLSPPath's `if deps.AutoRegisterFn != nil` branch
//     is skipped entirely, so the resolved registry entry is returned
//     directly — no api.EnsureLSPRegistered call (which upserts the
//     registry) at all, even for a re-touch of a workspace already known.
//   - For an UNREGISTERED first-touch path, workspaceFromResolvedLSPPath's
//     `if deps.AutoRegisterFn == nil` guard returns the canonical
//     "LSP auto-register is not configured" 503 — the pre-existing
//     back-compat path for partially-wired routing, not a nil-panic.
//   - lspPathlessWorkspace's own `if deps.AutoRegisterFn == nil { return &ws,
//     true }` guard means a pathless re-touch of a session-bound workspace
//     also never calls EnsureLSPRegistered.
//
// TrustedRootCheckFn stays wired (api.LSPWorkspaceRootTrusted) — it is a
// pure READ of <state-dir>/lsp-trusted-roots.json. With AutoRegisterFn nil
// the first-touch path itself is NOT unreachable: lspWorkspaceRootIsTrusted
// still runs and the READ still executes on every unregistered first-touch
// call. What becomes unreachable is only the WRITE the trust gate exists to
// authorize — the AutoRegisterFn == nil check further down the same
// function is what actually stops an EnsureLSPRegistered call, after the
// trust check has already run. Keeping the gate wired costs nothing and
// keeps this constructor's deps shape consistent with the production one.
func (s *WorkspaceRoutes) SetLSPRouterReadOnly(resolver *lsp_routing.WorkspaceResolver, sessions *lsp_routing.SessionRouter, languages []config.LanguageSpec) {
	if s == nil || resolver == nil || sessions == nil {
		return
	}
	backendByLanguage := map[string]string{}
	for _, spec := range languages {
		if spec.Name != "" && spec.Backend != "" {
			backendByLanguage[spec.Name] = spec.Backend
		}
	}
	s.SetLSPRouterDeps(&lspRouterDeps{
		Resolver:               resolver,
		ProjectResolver:        resolver,
		ProjectContextResolver: resolver,
		Sessions:               sessions,
		BackendKindForLanguage: func(language string) (string, bool) {
			kind, ok := backendByLanguage[language]
			return kind, ok
		},
		// AutoRegisterFn deliberately nil — see doc comment.
		//
		// TrustedRootCheckFn (finding 1, adversarial cross-family review
		// round 3): the plain api.LSPWorkspaceRootTrusted default reads
		// lsp-trusted-roots.json through the shared inode-anchored state
		// reader, whose default-relax parent-DACL fallback used to call
		// api.LogHubMcpEvent directly — the SAME shared hub-mcp.log write
		// this constructor's AuditFn wiring exists to avoid, just via a
		// different, lower-layer emit site outside serena_router.go/
		// lsp_router.go's own AuditFn seam. Routed through
		// LSPWorkspaceRootTrustedWithAuditSink + routeReadOnlySink so this
		// read never reaches hub-mcp.log even when the parent-gate relax
		// fires — see api.LSPWorkspaceRootTrustedWithAuditSink's doc
		// comment.
		TrustedRootCheckFn: func(workspaceRoot string) (bool, error) {
			return api.LSPWorkspaceRootTrustedWithAuditSink(workspaceRoot, routeReadOnlySink)
		},
		// AuditFn (P1-1 fix): every other caller leaves this nil so
		// forwardLSPNotificationDetached's own default falls back to
		// api.LogHubMcpEvent, which appends to the SHARED
		// <state-dir>/hub-mcp.log the GUI process owns. That default is wrong
		// for THIS constructor specifically — wired explicitly here to
		// routeReadOnlySink (route_readonly_audit.go), which never touches
		// hub-mcp.log.
		AuditFn: routeReadOnlySink,
	})
}

func (s *WorkspaceRoutes) SetLSPRouterDeps(deps *lspRouterDeps) {
	s.lspRouterDeps.Store(deps)
}

// SetLSPProjectDemand installs demand acquisition after SetLSPRouterReadOnly,
// before serving requests. The callback receives the resolved registration
// and is responsible for obtaining Supervisor authorization and readiness.
// It returns a session hold for consumer=true and a single-call hold otherwise.
// A successful hold lives until released, independently of the acquire context.
// A nil release with no error at consumer admission identifies a legacy proxy.
func (s *WorkspaceRoutes) SetLSPProjectDemand(acquire func(context.Context, api.WorkspaceEntry, bool) (func(context.Context) error, error)) {
	deps := s.lspRouterDeps.Load()
	if deps == nil || deps.AutoRegisterFn != nil {
		return
	}
	configured := *deps
	configured.ProjectDemand = acquire
	s.SetLSPRouterDeps(&configured)
}

// SetLSPProjectEnrollment enables first-use enrollment for located tools/call
// on standalone Route after SetLSPProjectDemand and before serving requests.
// The callback obtains a Supervisor-owned provisioning hold. Route relinquishes
// it once the normal native holds take over or the request fails.
func (s *WorkspaceRoutes) SetLSPProjectEnrollment(enroll func(context.Context, api.ProjectDemandEnrollment) (func(context.Context) error, error)) {
	deps := s.lspRouterDeps.Load()
	if deps == nil || deps.AutoRegisterFn != nil || deps.ProjectContextResolver == nil || deps.ProjectDemand == nil {
		return
	}
	configured := *deps
	configured.ProjectEnrollment = enroll
	s.SetLSPRouterDeps(&configured)
}

// CloseLSPProjectDemand settles this Route instance's project consumers. HTTP
// shutdown should drain forwarding first. Active calls own their own holds.
func (s *WorkspaceRoutes) CloseLSPProjectDemand() {
	if deps := s.lspRouterDeps.Load(); deps != nil && deps.ProjectDemand != nil && deps.Sessions != nil {
		deps.Sessions.CloseProjectSessions()
	}
}

func (s *WorkspaceRoutes) lspRouterDepsProd() *lspRouterDeps {
	if lspRouterTestSeam != nil {
		return lspRouterTestSeam()
	}
	return s.lspRouterDeps.Load()
}

func (s *WorkspaceRoutes) lspRouterHandler(w http.ResponseWriter, r *http.Request) {
	scope, ok := parseLSPRouterScope(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	language := scope.Language
	sessionID := r.Header.Get("Mcp-Session-Id")
	deps := s.lspRouterDepsProd()
	scope, ok = resolveLSPProjectContext(w, r, deps, scope)
	if !ok {
		return
	}
	if r.Method == http.MethodDelete {
		if scope.Selector != "" {
			deleteLSPProjectSession(w, r, deps, scope)
			return
		}
		if deps != nil && deps.Sessions != nil {
			deps.Sessions.UnbindSession(sessionID)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if deps == nil || deps.Resolver == nil {
		writeJSONRPCError(w, nil, jsonrpcInternalError, "lsp router is not configured")
		return
	}
	backendKind, ok := lspBackendKind(deps, language)
	if !ok {
		writeJSONRPCError(w, nil, jsonrpcInvalidParams, "unknown LSP language "+language)
		return
	}
	upstreamURLFn := deps.UpstreamURLFn
	if upstreamURLFn == nil {
		upstreamURLFn = defaultUpstreamURL
	}
	upstreamTimeout := deps.UpstreamTimeout
	if upstreamTimeout <= 0 {
		// Reliability #3: LSP forwards use their OWN upstream timeout (decoupled
		// from serena's 60s), sized so the proxy's request-hold ceiling fires first.
		upstreamTimeout = lspForwardUpstreamTimeout
	}
	httpClient := lspForwardClient(serenaHTTPClient(deps.HTTPClient, upstreamTimeout), scope)

	const maxBodyBytes = 4 << 20
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) > maxBodyBytes {
		http.Error(w, "request body exceeds 4 MiB", http.StatusBadRequest)
		return
	}

	if !validateLSPProjectEnvelope(w, body, scope) {
		return
	}
	var tb toolBody
	if err := json.Unmarshal(body, &tb); err != nil {
		http.Error(w, "malformed JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if tb.JSONRPC != "2.0" {
		echoID := tb.ID
		if !isValidJSONRPCRequestID(echoID) {
			echoID = nil
		}
		writeJSONRPCErrorStatus(w, echoID, http.StatusBadRequest, jsonrpcInvalidRequest,
			"invalid request: jsonrpc must be \"2.0\"", nil)
		return
	}
	if tb.Method == "" {
		http.Error(w, "missing required field: method", http.StatusBadRequest)
		return
	}
	if !initializeLSPProjectContext(w, r, deps, &tb, &scope) {
		return
	}

	projectWorkspace, projectSession, admitted := admitLSPProjectRequest(w, r, deps, &tb, scope)
	if !admitted {
		return
	}
	switch tb.Method {
	case "initialize":
		s.handleLSPInitialize(w, &tb, backendKind, deps.Sessions, scope)
		return
	case "tools/list":
		s.handleLSPToolsList(w, &tb, backendKind)
		return
	case "resources/list":
		s.handleLSPResourcesList(w, &tb, backendKind)
		return
	case "prompts/list":
		s.handleLSPPromptsList(w, &tb, backendKind)
		return
	case "ping":
		if isJSONRPCNotificationID(tb.ID) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if !isValidJSONRPCRequestID(tb.ID) {
			writeJSONRPCError(w, nil, jsonrpcInvalidRequest,
				"invalid request: id must be a non-null string or number")
			return
		}
		writeJSONRPCResult(w, tb.ID, map[string]any{}, nil)
		return
	case "notifications/initialized":
		if !isJSONRPCNotificationID(tb.ID) {
			writeJSONRPCError(w, tb.ID, jsonrpcInvalidRequest,
				"invalid request: notifications/* must not include id")
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	default:
		if strings.HasPrefix(tb.Method, "notifications/") {
			s.handleLSPNotification(w, r, deps, &tb, body, httpClient, upstreamURLFn, sessionID, upstreamTimeout, projectWorkspace, projectSession, scope)
			return
		}
	}

	if tb.Method != "tools/call" {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidRequest, "unsupported method "+tb.Method)
		return
	}
	if isJSONRPCNotificationID(tb.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !isValidJSONRPCRequestID(tb.ID) {
		writeJSONRPCError(w, nil, jsonrpcInvalidRequest,
			"invalid request: id must be a non-null string or number")
		return
	}

	toolName, toolArguments := lsp_routing.ToolCallParams(tb.Params)
	if toolName == "" {
		writeRequiredFieldError(w, "params.name")
		return
	}
	var finishEnrollment func()
	if scope.LocatorDirectory != "" {
		if deps.AutomaticProject != nil {
			if !projectSession.AutomaticPinned() {
				projectWorkspace = currentLocatedLSPWorkspace(r.Context(), deps, scope)
			}
			if projectWorkspace == nil {
				if projectSession.OrdinaryProjectPinned() {
					writeLocatedLSPProjectUnavailable(w, tb.ID)
					return
				}
				s.handleLSPAutomaticToolCall(w, r, deps, &tb, scope, projectSession, backendKind, body, httpClient, upstreamTimeout)
				return
			}
		} else {
			projectWorkspace, finishEnrollment = admitLocatedLSPToolCall(w, r, deps, &tb, scope, projectSession, backendKind, body, upstreamTimeout)
			if projectWorkspace == nil {
				return
			}
			if finishEnrollment != nil {
				defer finishEnrollment()
			}
		}
	}
	if projectWorkspace != nil {
		forwardBody, workspace := prepareLSPProjectToolCall(r.Context(), w, tb.ID, deps, scope, projectSession, projectWorkspace, body)
		if workspace == nil {
			return
		}
		if deps.ProjectDemand != nil {
			finish, ok := projectSession.BeginProjectOperation()
			if !ok {
				writeLSPProjectSessionError(w, tb.ID)
				return
			}
			defer finish()
			release, allowed := acquireLSPProjectOperation(w, r, tb.ID, deps, scope, projectSession, *workspace, upstreamTimeout)
			if !allowed {
				return
			}
			if release != nil {
				defer release()
			}
		}
		if finishEnrollment != nil {
			finishEnrollment()
			current := currentLocatedLSPWorkspace(r.Context(), deps, scope)
			if current == nil || current.LSPRegistrationID != workspace.LSPRegistrationID || current.Port != workspace.Port {
				projectSession.Delete()
				writeLocatedLSPProjectUnavailable(w, tb.ID)
				return
			}
			if !projectSession.Refresh() {
				writeLSPProjectSessionError(w, tb.ID)
				return
			}
		}
		s.forwardLSPToWorkspace(w, r, forwardBody, httpClient, upstreamURLFn, workspace, upstreamTimeout, scope)
		return
	}
	pathArgs, hasPath := lsp_routing.ExtractPathArgs(toolArguments)
	var touch *lsp_routing.WorkspaceTouch
	var touched *api.WorkspaceEntry
	if hasPath && deps.Sessions != nil && sessionID != "" {
		touch = deps.Sessions.BeginWorkspaceTouch(sessionID)
		defer func() { touch.Finish(touched) }()
	}

	ws, resolved := s.resolveLSPToolWorkspace(w, r, deps, &tb, language, pathArgs, sessionID, touch)
	if !resolved {
		return
	}
	if s.forwardLSPToWorkspace(w, r, body, httpClient, upstreamURLFn, ws, upstreamTimeout, scope) {
		touched = ws
	}
}

func lspBackendKind(deps *lspRouterDeps, language string) (string, bool) {
	if deps == nil || deps.BackendKindForLanguage == nil {
		return "", false
	}
	return deps.BackendKindForLanguage(language)
}

func (s *WorkspaceRoutes) handleLSPInitialize(w http.ResponseWriter, tb *toolBody, backendKind string, sessions *lsp_routing.SessionRouter, scope lsp_routing.ProjectScope) {
	if isJSONRPCNotificationID(tb.ID) {
		writeJSONRPCErrorStatus(w, json.RawMessage("null"), http.StatusBadRequest, jsonrpcInvalidRequest,
			"invalid request: initialize requires a non-null id", nil)
		return
	}
	if !isValidJSONRPCRequestID(tb.ID) {
		writeJSONRPCError(w, nil, jsonrpcInvalidRequest,
			"invalid request: id must be a non-null string or number")
		return
	}
	resp, err := api.SyntheticInitializeResponse(tb.ID, backendKind)
	if err != nil {
		writeJSONRPCError(w, tb.ID, jsonrpcInternalError, err.Error())
		return
	}
	sessionID := openLSPRouterSession(sessions, scope)
	if sessionID == "" {
		writeJSONRPCError(w, tb.ID, jsonrpcInternalError, "could not create LSP project session")
		return
	}
	w.Header().Set("Mcp-Session-Id", sessionID)
	writeLSPRawJSON(w, resp)
}

func (s *WorkspaceRoutes) handleLSPToolsList(w http.ResponseWriter, tb *toolBody, backendKind string) {
	if isJSONRPCNotificationID(tb.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !isValidJSONRPCRequestID(tb.ID) {
		writeJSONRPCError(w, nil, jsonrpcInvalidRequest,
			"invalid request: id must be a non-null string or number")
		return
	}
	resp, err := api.SyntheticToolsListResponse(tb.ID, backendKind)
	if err != nil {
		writeJSONRPCError(w, tb.ID, jsonrpcInternalError, err.Error())
		return
	}
	writeLSPRawJSON(w, resp)
}

func (s *WorkspaceRoutes) handleLSPResourcesList(w http.ResponseWriter, tb *toolBody, backendKind string) {
	s.handleLSPEmptyList(w, tb, backendKind, api.SyntheticResourcesListResponse)
}

func (s *WorkspaceRoutes) handleLSPPromptsList(w http.ResponseWriter, tb *toolBody, backendKind string) {
	s.handleLSPEmptyList(w, tb, backendKind, api.SyntheticPromptsListResponse)
}

func (s *WorkspaceRoutes) handleLSPEmptyList(
	w http.ResponseWriter,
	tb *toolBody,
	backendKind string,
	build func(json.RawMessage, string) ([]byte, error),
) {
	if isJSONRPCNotificationID(tb.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !isValidJSONRPCRequestID(tb.ID) {
		writeJSONRPCError(w, nil, jsonrpcInvalidRequest,
			"invalid request: id must be a non-null string or number")
		return
	}
	resp, err := build(tb.ID, backendKind)
	if err != nil {
		writeJSONRPCError(w, tb.ID, jsonrpcInternalError, err.Error())
		return
	}
	writeLSPRawJSON(w, resp)
}

func writeLSPRawJSON(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *WorkspaceRoutes) resolveLSPToolWorkspace(
	w http.ResponseWriter,
	r *http.Request,
	deps *lspRouterDeps,
	tb *toolBody,
	language string,
	pathArgs []string,
	sessionID string,
	touch *lsp_routing.WorkspaceTouch,
) (*api.WorkspaceEntry, bool) {
	if len(pathArgs) == 0 {
		return lspPathlessWorkspace(w, r, deps, tb, language, sessionID)
	}

	resolved, ok := s.resolveLSPToolPathArg(w, deps, tb, language, pathArgs[0], touch)
	if !ok {
		return nil, false
	}
	for _, pathArg := range pathArgs[1:] {
		next, ok := s.resolveLSPToolPathArg(w, deps, tb, language, pathArg, touch)
		if !ok {
			return nil, false
		}
		if !sameLSPResolvedWorkspace(resolved, next) {
			writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams,
				"files span multiple LSP workspaces ("+lspResolvedWorkspaceLabel(resolved)+", "+lspResolvedWorkspaceLabel(next)+"); split the call per workspace")
			return nil, false
		}
	}
	return s.workspaceFromResolvedLSPPath(w, r, deps, tb, resolved, language, pathArgs[0])
}

func (s *WorkspaceRoutes) resolveLSPToolPathArg(
	w http.ResponseWriter,
	deps *lspRouterDeps,
	tb *toolBody,
	language string,
	pathArg string,
	touch *lsp_routing.WorkspaceTouch,
) (*lsp_routing.ResolveResult, bool) {
	resolved, err := deps.Resolver.ResolveByPath(pathArg, language)
	if err != nil && errors.Is(err, lsp_routing.ErrInvalidPath) && isRelativeLSPPathArg(pathArg) {
		candidates := touch.Candidates()
		switch len(candidates) {
		case 1:
			if joined, ok := relativeLSPPathUnderWorkspace(candidates[0].WorkspacePath, pathArg); ok {
				resolved, err = deps.Resolver.ResolveByPath(joined, language)
			}
		case 0:
		default:
			writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams,
				"ambiguous LSP workspace for relative path "+pathArg+"; candidates: "+lspCandidateList(candidates))
			return nil, false
		}
	}
	if err != nil {
		if errors.Is(err, lsp_routing.ErrWorkspaceNotFound) || errors.Is(err, lsp_routing.ErrInvalidPath) {
			writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "no LSP workspace for path "+pathArg)
			return nil, false
		}
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
			"resolve LSP workspace: "+err.Error(), nil)
		return nil, false
	}
	if resolved == nil {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "no LSP workspace for path "+pathArg)
		return nil, false
	}
	return resolved, true
}

func (s *WorkspaceRoutes) workspaceFromResolvedLSPPath(
	w http.ResponseWriter,
	r *http.Request,
	deps *lspRouterDeps,
	tb *toolBody,
	resolved *lsp_routing.ResolveResult,
	language string,
	pathArg string,
) (*api.WorkspaceEntry, bool) {
	if resolved.Registered {
		if deps.AutoRegisterFn != nil {
			entry, ok := s.ensureResolvedLSPWorkspace(w, r, deps, tb, resolved, language)
			return entry, ok
		}
		if resolved.Entry == nil {
			writeJSONRPCError(w, tb.ID, jsonrpcInternalError, "registered LSP workspace has no registry entry")
			return nil, false
		}
		return resolved.Entry, true
	}
	// First-touch auto-register. The ProjectMarker is NOT an
	// authorization boundary — it is only a discovery hint (per PR #269's
	// reasoning, an attacker-named path commonly carries a marker). The
	// trusted-root gate below is the authorization boundary: auto-register
	// proceeds ONLY when the resolved workspace root is equal to, or a
	// true subdirectory of, an operator-trusted root (an operator-
	// configured allowed root OR a root blessed by a prior EXPLICIT
	// register). Untrusted MCP tool arguments must never authorize a new
	// local LSP workspace. The store lives at
	// <state-dir>/lsp-trusted-roots.json; see
	// internal/api/lsp_trusted_roots.go.
	if !s.lspWorkspaceRootIsTrusted(deps, resolved) {
		// AREA-5 gap-a option B (additive): keep the existing refusal wire shape
		// (HTTP 200, JSON-RPC code -32602, same human message) but fold a
		// machine-readable `code:"NEEDS_TRUST"` + the SANITIZED candidate path
		// into `data` so a client/UI can future-proof one-click trust.
		//
		// area-5 r2 (codex P2): name the resolved WORKSPACE ROOT the gate
		// authorizes — NOT the raw tool-arg `pathArg`, which may be a FILE inside
		// the project (e.g. /repo/app/main.py). `mcphub register <file>` would
		// target the wrong path, and exposing the file path needlessly widens the
		// info surface; the resolved root is both the correct trust target and the
		// minimal disclosure. Defensive fallback to pathArg only when the resolver
		// supplied no root (then there is nothing better to name). The path is an
		// untrusted MCP tool argument, so it is C0/C1/ESC-stripped via
		// sanitizeRefusalPath before it reaches the client/UI/logs.
		refusedPath := lspResolvedWorkspaceRoot(resolved)
		if refusedPath == "" {
			refusedPath = pathArg
		}
		safePath := sanitizeRefusalPath(refusedPath)
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusOK, jsonrpcInvalidParams,
			"LSP workspace for "+safePath+" is not registered; run mcphub register for this workspace before using the LSP router",
			map[string]any{
				"code": "NEEDS_TRUST",
				"path": safePath,
			})
		return nil, false
	}
	// Defense-in-depth on top of the trusted-root gate: even inside a trusted
	// tree, first-touch auto-register still requires the language's own project
	// marker, not just a .git ancestor. A broad trusted root (a home dir or
	// monorepo parent) would otherwise let any git-only subdirectory spawn a
	// language daemon it has no project files for — wasteful and surprising. The
	// marker is a discovery hint, NOT an authorization boundary (the trusted-root
	// gate above is the authorization); restoring it keeps the path-bearing
	// branch consistent with the pathless branch, which already enforces
	// HasProjectMarker (Codex bot #272 P2).
	if !resolved.ProjectMarker {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams,
			"no language project marker for "+language+" under "+pathArg+"; refusing .git-only LSP auto-register")
		return nil, false
	}
	if deps.AutoRegisterFn == nil {
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
			"LSP auto-register is not configured", nil)
		return nil, false
	}
	entry, ok := s.ensureResolvedLSPWorkspace(w, r, deps, tb, resolved, language)
	return entry, ok
}

// lspWorkspaceRootIsTrusted is the router-side adapter over the
// trusted-root authorization gate. It resolves the workspace root from
// the ResolveResult (the resolver supplies resolved.WorkspaceRoot in
// canonical form for an unregistered first-touch; fall back to
// resolved.Entry.WorkspacePath defensively), then consults
// deps.TrustedRootCheckFn.
//
// Fail-CLOSED on every uncertainty: a nil gate (legacy deps without the
// gate wired), an empty workspace root, or a gate error (corrupt store,
// insecure-parent rejection) all return false so the caller emits the
// "not registered" refusal. An unset or erroring gate must never
// silently authorize an untrusted path.
func (s *WorkspaceRoutes) lspWorkspaceRootIsTrusted(deps *lspRouterDeps, resolved *lsp_routing.ResolveResult) bool {
	if deps == nil || deps.TrustedRootCheckFn == nil {
		return false
	}
	workspaceRoot := lspResolvedWorkspaceRoot(resolved)
	if workspaceRoot == "" {
		return false
	}
	trusted, err := deps.TrustedRootCheckFn(workspaceRoot)
	if err != nil {
		return false
	}
	return trusted
}

// lspResolvedWorkspaceRoot is the SINGLE owner of "which root does the gate
// authorize" — the canonical workspace ROOT the trust check runs against. The
// untrusted-refusal path (area-5 r2, codex P2) names THIS root in its
// `mcphub register` / NEEDS_TRUST `data.path`, NOT the raw tool-arg `pathArg`
// (which may be a FILE or SUBDIRECTORY inside the project): surfacing the file
// path would tell the operator to trust the wrong path AND needlessly expose the
// deeper file path. Prefers resolved.WorkspaceRoot, falls back to the registered
// entry's WorkspacePath, mirroring exactly what lspWorkspaceRootIsTrusted checks
// so the refusal can never name a path different from the one the gate gated.
func lspResolvedWorkspaceRoot(resolved *lsp_routing.ResolveResult) string {
	if resolved == nil {
		return ""
	}
	workspaceRoot := resolved.WorkspaceRoot
	if workspaceRoot == "" && resolved.Entry != nil {
		workspaceRoot = resolved.Entry.WorkspacePath
	}
	return workspaceRoot
}

func isRelativeLSPPathArg(pathArg string) bool {
	return pathArg != "" && filepath.VolumeName(pathArg) == "" && !filepath.IsAbs(pathArg)
}

func relativeLSPPathUnderWorkspace(workspaceRoot, pathArg string) (string, bool) {
	if workspaceRoot == "" || !isRelativeLSPPathArg(pathArg) {
		return "", false
	}
	root := filepath.Clean(workspaceRoot)
	joined := filepath.Clean(filepath.Join(root, pathArg))
	rel, err := filepath.Rel(root, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return joined, true
}

func sameLSPResolvedWorkspace(a, b *lsp_routing.ResolveResult) bool {
	aKey, aRoot := lspResolvedWorkspaceIdentity(a)
	bKey, bRoot := lspResolvedWorkspaceIdentity(b)
	if aKey != "" && bKey != "" {
		return aKey == bKey
	}
	return aRoot != "" && aRoot == bRoot
}

func lspResolvedWorkspaceIdentity(res *lsp_routing.ResolveResult) (workspaceKey, workspaceRoot string) {
	if res == nil {
		return "", ""
	}
	workspaceKey = res.WorkspaceKey
	workspaceRoot = res.WorkspaceRoot
	if res.Entry != nil {
		if workspaceKey == "" {
			workspaceKey = res.Entry.WorkspaceKey
		}
		if workspaceRoot == "" {
			workspaceRoot = res.Entry.WorkspacePath
		}
	}
	return workspaceKey, workspaceRoot
}

func lspResolvedWorkspaceLabel(res *lsp_routing.ResolveResult) string {
	workspaceKey, workspaceRoot := lspResolvedWorkspaceIdentity(res)
	if workspaceRoot != "" && workspaceKey != "" {
		return fmt.Sprintf("%s (%s)", workspaceRoot, workspaceKey)
	}
	if workspaceRoot != "" {
		return workspaceRoot
	}
	if workspaceKey != "" {
		return workspaceKey
	}
	return "unknown"
}

func (s *WorkspaceRoutes) ensureResolvedLSPWorkspace(
	w http.ResponseWriter,
	r *http.Request,
	deps *lspRouterDeps,
	tb *toolBody,
	resolved *lsp_routing.ResolveResult,
	language string,
) (*api.WorkspaceEntry, bool) {
	wsKey := resolved.WorkspaceKey
	workspaceRoot := resolved.WorkspaceRoot
	if resolved.Entry != nil {
		if wsKey == "" {
			wsKey = resolved.Entry.WorkspaceKey
		}
		if workspaceRoot == "" {
			workspaceRoot = resolved.Entry.WorkspacePath
		}
	}
	if wsKey == "" || workspaceRoot == "" {
		writeJSONRPCError(w, tb.ID, jsonrpcInternalError, "resolved LSP workspace has no workspace identity")
		return nil, false
	}
	regCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	entry, err := deps.AutoRegisterFn(regCtx, wsKey, workspaceRoot, language)
	if err != nil {
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
			"LSP auto-register failed: "+err.Error(), nil)
		return nil, false
	}
	if entry == nil {
		writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
			"LSP auto-register returned no entry", nil)
		return nil, false
	}
	return entry, true
}

func lspPathlessWorkspace(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, tb *toolBody, language, sessionID string) (*api.WorkspaceEntry, bool) {
	if sessionID == "" || deps == nil || deps.Sessions == nil {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "make a file-scoped call first")
		return nil, false
	}
	candidates := deps.Sessions.Candidates(sessionID)
	switch len(candidates) {
	case 0:
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "make a file-scoped call first")
		return nil, false
	case 1:
		ws := candidates[0]
		// Trust chain (why no trusted-root gate on this branch): a pathless call
		// re-ensures a NEW language on a workspace already bound to this session.
		// The router records candidates only after a path-bearing call passes
		// the trusted-root + marker
		// gate in workspaceFromResolvedLSPPath and forwarded successfully. So
		// ws.WorkspaceKey/WorkspacePath is provably an already-authorized root, and
		// the re-ensure uses that candidate's OWN identity (never an
		// attacker-supplied path). The HasProjectMarker check below is the
		// per-language discovery bound, consistent with the path-bearing branch
		// (Codex review #272 sonnet F1 — documents the load-bearing invariant).
		if deps.AutoRegisterFn == nil {
			return &ws, true
		}
		markerRoot := ws.WorkspacePath
		if markerRoot == "" {
			markerRoot = ws.WorkspaceKey
		}
		if registered, ok := deps.Resolver.RegisteredWorkspace(ws.WorkspaceKey, language); ok && registered != nil {
			ws = *registered
		} else if !deps.Resolver.HasProjectMarker(ws.WorkspacePath, language) {
			writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams,
				"no language project marker for "+language+" under "+markerRoot+"; refusing .git-only LSP auto-register")
			return nil, false
		}
		regCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
		defer cancel()
		entry, err := deps.AutoRegisterFn(regCtx, ws.WorkspaceKey, ws.WorkspacePath, language)
		if err != nil {
			writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
				"LSP re-ensure failed for pathless call: "+err.Error(), nil)
			return nil, false
		}
		if entry == nil {
			writeJSONRPCErrorStatus(w, tb.ID, http.StatusServiceUnavailable, jsonrpcInternalError,
				"LSP re-ensure returned no entry", nil)
			return nil, false
		}
		return entry, true
	default:
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams,
			"ambiguous LSP workspace for pathless call; candidates: "+lspCandidateList(candidates))
		return nil, false
	}
}

func lspCandidateList(candidates []api.WorkspaceEntry) string {
	parts := make([]string, 0, len(candidates))
	for _, ws := range candidates {
		label := ws.WorkspacePath
		if label == "" {
			label = ws.WorkspaceKey
		}
		if ws.WorkspaceKey != "" && ws.WorkspacePath != "" {
			label = fmt.Sprintf("%s (%s)", ws.WorkspacePath, ws.WorkspaceKey)
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func (s *WorkspaceRoutes) handleLSPNotification(
	w http.ResponseWriter,
	r *http.Request,
	deps *lspRouterDeps,
	tb *toolBody,
	body []byte,
	httpClient *http.Client,
	upstreamURLFn func(ws *api.WorkspaceEntry) string,
	sessionID string,
	upstreamTimeout time.Duration,
	projectWorkspace *api.WorkspaceEntry,
	projectSession *lsp_routing.ProjectSession,
	scope lsp_routing.ProjectScope,
) {
	if !isJSONRPCNotificationID(tb.ID) {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidRequest,
			"invalid request: notifications/* must not include id")
		return
	}
	if scope.LocatorDirectory != "" && deps.AutomaticProject != nil && projectWorkspace == nil {
		if projectSession.AutomaticPinned() {
			if !projectSession.Refresh() {
				writeLSPProjectSessionError(w, tb.ID)
				return
			}
			forwardLSPAutomaticNotification(r, deps, tb.Method, scope, projectSession, body, httpClient, upstreamTimeout)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		projectWorkspace = currentLocatedLSPWorkspace(r.Context(), deps, scope)
		if projectWorkspace == nil && projectSession.OrdinaryProjectPinned() {
			writeLocatedLSPProjectUnavailable(w, tb.ID)
			return
		}
		if !projectSession.Refresh() {
			writeLSPProjectSessionError(w, tb.ID)
			return
		}
		if projectWorkspace == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}
	if projectWorkspace == nil {
		candidates := deps.Sessions.Candidates(sessionID)
		if len(candidates) != 1 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		projectWorkspace = &candidates[0]
	}
	// Genuine notification: answer 202 immediately and forward best-effort in a
	// DETACHED goroutine. A JSON-RPC notification has no response, so a transport
	// failure or a non-2xx upstream status must NEVER be propagated to the client
	// as a 502/504/JSON-RPC-error — the pre-fix synchronous forwardLSPToWorkspace
	// did exactly that, violating the notifications->202 contract (and, on a
	// wedged daemon, blocked the client for the full upstream timeout). Mirrors
	// the serena router's notifications/cancelled detach (finding 2). Detaching
	// (cleanupContext, not r.Context) also lets the forward survive the client
	// closing its connection right after the 202.
	upstreamURL := upstreamURLFn(projectWorkspace)
	if upstreamURL != "" {
		var finish func()
		if projectSession != nil && deps.ProjectDemand != nil {
			var managed bool
			finish, managed = projectSession.BeginProjectNotification(*projectWorkspace)
			if (managed || scope.LocatorDirectory != "") && finish == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
		}
		hdrs := lspNotificationHeaders(r)
		method, port := tb.Method, projectWorkspace.Port
		// Resolve the audit sink BEFORE the goroutine launches (P1-1 fix): the
		// default (deps.AuditFn nil, every production/GUI caller) falls back
		// to api.LogHubMcpEvent, unchanged from before this fix.
		// SetLSPRouterReadOnly wires deps.AuditFn to routeReadOnlySink so the
		// standalone route daemon's best-effort forward diagnostics never
		// reach the GUI-owned shared hub-mcp.log.
		auditFn := deps.AuditFn
		if auditFn == nil {
			auditFn = api.LogHubMcpEvent
		}
		fwdCtx, cancel := cleanupContext(upstreamTimeout)
		go func() {
			defer cancel()
			if finish != nil {
				defer finish()
			}
			forwardLSPNotificationDetached(fwdCtx, httpClient, upstreamURL, method, hdrs, body, port, auditFn, scope)
		}()
	}
	w.WriteHeader(http.StatusAccepted)
}

func lspNotificationHeaders(r *http.Request) map[string]string {
	return map[string]string{
		"Content-Type":         r.Header.Get("Content-Type"),
		"Accept":               r.Header.Get("Accept"),
		"MCP-Protocol-Version": r.Header.Get("MCP-Protocol-Version"),
	}
}

// forwardLSPNotificationDetached POSTs a genuine notifications/* body to the
// bound workspace daemon's /mcp on a DETACHED, bounded context. Best-effort:
// the router already answered the client 202 (a notification has no response),
// so a transport failure or a non-2xx upstream status is audited via auditFn
// but NEVER propagated. Mirrors serena's forwardSerenaCancelledUpstream. All
// inputs are value snapshots taken before the goroutine launched, so nothing
// here touches the (now-returned) handler's ResponseWriter or *http.Request.
//
// auditFn is the caller-resolved diagnostic sink (handleLSPNotification
// resolves deps.AuditFn, defaulting to api.LogHubMcpEvent when nil) — P1-1
// fix: this function must never hardcode api.LogHubMcpEvent directly, or the
// standalone read-only route daemon's notification-forward failures would
// write the GUI-owned shared hub-mcp.log.
func forwardLSPNotificationDetached(ctx context.Context, httpClient *http.Client, upstreamURL, method string, hdrs map[string]string, body []byte, port int, auditFn func(level, event string, fields map[string]any) error, scope lsp_routing.ProjectScope) {
	req, err := newLSPUpstreamRequest(ctx, upstreamURL, body, scope)
	if err != nil {
		_ = auditFn("warn", "lsp-notification-forward-failed", map[string]any{
			"port": port, "method": method, "err": "build request: " + err.Error(),
		})
		return
	}
	for k, v := range hdrs {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Del("Mcp-Session-Id")
	resp, err := httpClient.Do(req)
	if err != nil {
		_ = auditFn("warn", "lsp-notification-forward-failed", map[string]any{
			"port": port, "method": method, "err": err.Error(),
		})
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = auditFn("warn", "lsp-notification-forward-non2xx", map[string]any{
			"port": port, "method": method, "status": resp.StatusCode,
		})
	}
}

func (s *WorkspaceRoutes) forwardLSPToWorkspace(
	w http.ResponseWriter,
	r *http.Request,
	body []byte,
	httpClient *http.Client,
	upstreamURLFn func(ws *api.WorkspaceEntry) string,
	ws *api.WorkspaceEntry,
	upstreamTimeout time.Duration,
	scope lsp_routing.ProjectScope,
) bool {
	upstreamURL := upstreamURLFn(ws)
	if upstreamURL == "" {
		writeJSONRPCError(w, nil, jsonrpcInternalError, "LSP upstream URL is empty")
		return false
	}
	upstreamReq, err := newLSPUpstreamRequest(r.Context(), upstreamURL, body, scope)
	if err != nil {
		writeJSONRPCError(w, nil, jsonrpcInternalError, "build LSP upstream request: "+err.Error())
		return false
	}
	for _, h := range []string{"Content-Type", "Accept", "MCP-Protocol-Version"} {
		if v := r.Header.Get(h); v != "" {
			upstreamReq.Header.Set(h, v)
		}
	}
	if upstreamReq.Header.Get("Content-Type") == "" {
		upstreamReq.Header.Set("Content-Type", "application/json")
	}
	upstreamReq.Header.Del("Mcp-Session-Id")

	return forwardLSPUpstream(w, upstreamReq, httpClient, ws.Port, upstreamTimeout, scope)
}

func forwardLSPUpstream(w http.ResponseWriter, upstreamReq *http.Request, httpClient *http.Client, port int, upstreamTimeout time.Duration, scope lsp_routing.ProjectScope) bool {
	upstreamResp, err := httpClient.Do(upstreamReq)
	if err != nil {
		if isTimeoutErr(err) {
			http.Error(w, fmt.Sprintf("upstream LSP proxy at port %d did not respond within %ds", port, int(upstreamTimeout/time.Second)), http.StatusGatewayTimeout)
			return false
		}
		detail := fmt.Sprintf("upstream LSP proxy at port %d unreachable", port)
		if upstreamReq.Header.Get(api.ProjectOperationHeader) == "" {
			detail += ": " + err.Error()
		}
		http.Error(w, detail, http.StatusBadGateway)
		return false
	}
	defer upstreamResp.Body.Close()
	if scope.Selector != "" && upstreamResp.StatusCode >= 300 && upstreamResp.StatusCode < 400 {
		http.Error(w, "LSP project proxy returned an unexpected redirect", http.StatusBadGateway)
		return false
	}

	copyHeaders(w.Header(), upstreamResp.Header)
	w.Header().Del("Mcp-Session-Id")
	w.Header().Del(api.ProjectOperationHeader)
	contentType := upstreamResp.Header.Get("Content-Type")
	isSSE := strings.Contains(strings.ToLower(contentType), "text/event-stream")
	w.WriteHeader(upstreamResp.StatusCode)
	if isSSE {
		streamSSE(w, upstreamResp.Body)
		return true
	}
	_, _ = io.Copy(w, upstreamResp.Body)
	return true
}
