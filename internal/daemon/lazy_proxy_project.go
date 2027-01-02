package daemon

import (
	"context"
	"encoding/json"
	"net/http"

	"mcp-local-hub/internal/api"
)

func (p *LazyProxy) projectOperationsEnabled() bool {
	return p.cfg.ProjectProxy != nil && p.cfg.Lifecycle != nil && p.cfg.RedeemProjectOperation != nil &&
		p.cfg.CheckProjectOperationCreate != nil && p.cfg.AdmitProjectOperationSend != nil
}

// The caller has already matched the exact scoped route and checked readiness.
// Redeem the bytes read by that handler before a warm or cold backend can run.
func (p *LazyProxy) redeemProjectToolsCall(r *http.Request, req *JSONRPCRequest, body []byte) *http.Request {
	ctx := r.Context()
	if !p.projectOperationsEnabled() || len(req.ID) == 0 || string(req.ID) == "null" ||
		r.Method != LSPProjectProxyMethod || r.URL.RawQuery != "" || r.URL.ForceQuery || ctx.Err() != nil {
		return nil
	}
	references := r.Header.Values(api.ProjectOperationHeader)
	if len(references) != 1 {
		return nil
	}
	binding, err := api.NewProjectOperationBinding(r.Method, r.URL.EscapedPath(), body)
	if err != nil {
		return nil
	}
	grant := api.ProjectOperationGrant{Binding: binding, Reference: references[0]}
	if !grant.Valid() || p.cfg.RedeemProjectOperation(ctx, grant) != nil || ctx.Err() != nil || p.closed.Load() {
		return nil
	}
	return r.WithContext(withProjectOperationGuards(ctx, p.cfg.CheckProjectOperationCreate, func(sendCtx context.Context) error {
		return p.cfg.AdmitProjectOperationSend(sendCtx, grant)
	}))
}

func writeProjectOperationRefusal(w http.ResponseWriter, id json.RawMessage) {
	const unavailable = "method unavailable on this project proxy"
	if len(id) == 0 {
		http.Error(w, unavailable, http.StatusForbidden)
		return
	}
	writeRPCError(w, id, rpcErrMethodNotFound, unavailable)
}

func (p *LazyProxy) matchesProjectProxyBootstrap() bool {
	boot := p.cfg.ProjectProxy
	return boot != nil && boot.Valid() &&
		boot.RegistryPath == p.cfg.RegistryPath && boot.Workspace == p.cfg.WorkspacePath &&
		boot.Language == p.cfg.Language && boot.Backend == p.cfg.BackendKind &&
		boot.Selector == p.cfg.ProjectSelector && boot.RegistrationID == p.cfg.LSPRegistrationID &&
		boot.Port == p.cfg.Port
}

func (p *LazyProxy) projectProxyRequestReady(r *http.Request) bool {
	if p.closed.Load() || !p.matchesProjectProxyBootstrap() {
		return false
	}
	boot := p.cfg.ProjectProxy
	if r.URL.EscapedPath() != LSPProjectProxyPathPrefix+boot.Language+"/"+boot.Selector {
		return false
	}
	registry := api.NewRegistry(boot.RegistryPath)
	registry.SetAuditSink(api.RouteReadOnlyStderrSink)
	return registry.CheckProjectProxyReady(r.Context(), *boot) == nil && !p.closed.Load()
}
