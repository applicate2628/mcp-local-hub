package mcproute

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
)

// OpenAutomaticLSPProject returns a live consumer and the exact generation it
// authorizes. An expected registration ID constrains a previously bound session.
type OpenAutomaticLSPProject = func(context.Context, api.ProjectDemandEnrollment, string) (lsp_routing.AutomaticProjectTarget, func(context.Context) error, error)

type lspAutomaticProjectPreparer interface {
	PrepareAutomaticProjectCall(ctx context.Context, directory, selector, language string, body []byte) (root string, normalized []byte, err error)
}

type lspProjectRootChecker interface {
	CheckProjectEnrollmentRoot(ctx context.Context, directory, selector, language string) (string, error)
}

var errAutomaticLSPProjectUnavailable = errors.New("automatic LSP project is unavailable")

// SetLSPAutomaticProject enables automatic located requests on standalone
// Route. Configure it after the existing read-only resolver and demand owner.
func (s *WorkspaceRoutes) SetLSPAutomaticProject(open OpenAutomaticLSPProject) {
	deps := s.lspRouterDeps.Load()
	if deps == nil || deps.AutoRegisterFn != nil || deps.ProjectContextResolver == nil ||
		deps.ProjectDemand == nil || deps.Sessions == nil {
		return
	}
	configured := *deps
	configured.AutomaticProject = open
	s.SetLSPRouterDeps(&configured)
}

func (s *WorkspaceRoutes) handleLSPAutomaticToolCall(w http.ResponseWriter, r *http.Request, deps *lspRouterDeps, tb *toolBody, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, backend string, body []byte, client *http.Client, timeout time.Duration) {
	name, arguments := lsp_routing.ToolCallParams(tb.Params)
	if !validLSPEnrollmentToolArguments(backend, name, arguments) {
		writeJSONRPCError(w, tb.ID, jsonrpcInvalidParams, "automatic project calls require a tool from the language catalog and valid arguments")
		return
	}
	preparer, ok := deps.ProjectContextResolver.(lspAutomaticProjectPreparer)
	if !ok {
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	root, prepared, err := preparer.PrepareAutomaticProjectCall(ctx, scope.LocatorDirectory, scope.Selector, scope.Language, body)
	if err != nil || root == "" || len(prepared) == 0 || ctx.Err() != nil {
		closeLostAutomaticProject(ctx, deps, scope, session, root)
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	prepared = bytes.Clone(prepared)
	finish, ok := session.BeginProjectOperation()
	if !ok {
		writeLSPProjectSessionError(w, tb.ID)
		return
	}
	defer finish()
	target, err := session.AcquireAutomaticConsumer(ctx, func(ctx context.Context, expected string) (lsp_routing.AutomaticProjectTarget, func(), error) {
		target, release, err := deps.AutomaticProject(ctx, api.ProjectDemandEnrollment{
			Directory: scope.LocatorDirectory,
			Selector:  scope.Selector,
			Language:  scope.Language,
		}, expected)
		return target, lspProjectDemandRelease(deps, release, true), err
	})
	if errors.Is(err, lsp_routing.ErrProjectSessionClosed) || !session.Refresh() {
		writeLSPProjectSessionError(w, tb.ID)
		return
	}
	if err != nil || ctx.Err() != nil {
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	upstreamURL := defaultUpstreamURL(&api.WorkspaceEntry{Port: target.Port})
	upstream, err := newLSPUpstreamRequest(r.Context(), upstreamURL, prepared, scope)
	if err != nil {
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	binding, err := api.NewProjectOperationBinding(upstream.Method, upstream.URL.EscapedPath(), prepared)
	if err != nil || target.JoinBoundOperation == nil {
		session.Delete()
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	// The IPC exchange has its own deadline. Its acquired grant and the HTTP
	// request share the client's lifetime, including while the response streams.
	grant, release, err := target.JoinBoundOperation(upstream.Context(), binding)
	if err == nil && (!grant.Valid() || grant.Binding != binding) {
		err = errAutomaticLSPProjectUnavailable
	}
	settle, err := retainAutomaticLSPProjectOperation(ctx, deps, release, err)
	if err != nil {
		if ctx.Err() == nil {
			session.Delete()
		}
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	defer settle()

	// Recheck the original body and locator once the exact generation is held.
	// The request can leave Route only if its approved bytes still match.
	currentRoot, normalized, err := preparer.PrepareAutomaticProjectCall(ctx, scope.LocatorDirectory, scope.Selector, scope.Language, body)
	if err != nil || currentRoot != root || !bytes.Equal(normalized, prepared) || ctx.Err() != nil {
		settle()
		closeLostAutomaticProject(ctx, deps, scope, session, root)
		writeLocatedLSPProjectUnavailable(w, tb.ID)
		return
	}
	if !session.Refresh() {
		writeLSPProjectSessionError(w, tb.ID)
		return
	}
	// Supply only internal headers and disable even the transport's body replay.
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set(api.ProjectOperationHeader, grant.Reference)
	upstream.GetBody = nil
	sender := *client
	sender.Jar = nil
	forwardLSPUpstream(w, upstream, &sender, target.Port, timeout, scope)
}

func joinAutomaticLSPProjectOperation(ctx context.Context, deps *lspRouterDeps, target lsp_routing.AutomaticProjectTarget) (func(), error) {
	if ctx.Err() != nil || target.RegistrationID == "" || target.Port < 1 || target.Port > 65535 || target.JoinOperation == nil {
		return nil, errAutomaticLSPProjectUnavailable
	}
	release, err := target.JoinOperation(ctx)
	return retainAutomaticLSPProjectOperation(ctx, deps, release, err)
}

func retainAutomaticLSPProjectOperation(ctx context.Context, deps *lspRouterDeps, release func(context.Context) error, err error) (func(), error) {
	settle := lspProjectDemandRelease(deps, release, false)
	if err != nil || settle == nil || ctx.Err() != nil {
		if settle != nil {
			settle()
		}
		return nil, errAutomaticLSPProjectUnavailable
	}
	return sync.OnceFunc(settle), nil
}

func currentAutomaticProjectRoot(ctx context.Context, deps *lspRouterDeps, scope lsp_routing.ProjectScope) (string, error) {
	if checker, ok := deps.ProjectContextResolver.(lspProjectRootChecker); ok {
		root, err := checker.CheckProjectEnrollmentRoot(ctx, scope.LocatorDirectory, scope.Selector, scope.Language)
		if err != nil || root == "" {
			return "", errAutomaticLSPProjectUnavailable
		}
		return root, nil
	}
	root, selector, err := deps.ProjectContextResolver.ResolveProjectDirectory(ctx, scope.LocatorDirectory)
	if err != nil || root == "" || selector != scope.Selector {
		return "", errAutomaticLSPProjectUnavailable
	}
	return root, nil
}

func closeLostAutomaticProject(ctx context.Context, deps *lspRouterDeps, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, expectedRoot string) {
	if ctx.Err() != nil || !session.AutomaticPinned() {
		return
	}
	root, err := currentAutomaticProjectRoot(ctx, deps, scope)
	if ctx.Err() == nil && (err != nil || (expectedRoot != "" && root != expectedRoot)) {
		session.Delete()
	}
}

func forwardLSPAutomaticNotification(r *http.Request, deps *lspRouterDeps, method string, scope lsp_routing.ProjectScope, session *lsp_routing.ProjectSession, body []byte, client *http.Client, timeout time.Duration) {
	target, finish, ok := session.BorrowAutomaticNotification()
	if !ok {
		return
	}
	hdrs := lspNotificationHeaders(r)
	audit := deps.AuditFn
	if audit == nil {
		audit = routeReadOnlySink
	}
	ctx, cancel := cleanupContext(timeout)
	go func() {
		defer cancel()
		defer finish()
		root, err := currentAutomaticProjectRoot(ctx, deps, scope)
		if err != nil {
			closeLostAutomaticProject(ctx, deps, scope, session, "")
			return
		}
		settle, err := joinAutomaticLSPProjectOperation(ctx, deps, target)
		if err != nil {
			if ctx.Err() == nil {
				session.Delete()
			}
			return
		}
		defer settle()
		current, err := currentAutomaticProjectRoot(ctx, deps, scope)
		if err != nil || current != root || ctx.Err() != nil {
			settle()
			closeLostAutomaticProject(ctx, deps, scope, session, root)
			return
		}
		upstream := defaultUpstreamURL(&api.WorkspaceEntry{Port: target.Port})
		forwardLSPNotificationDetached(ctx, client, upstream, method, hdrs, body, target.Port, audit, scope)
	}()
}
