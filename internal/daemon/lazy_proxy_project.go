package daemon

import (
	"net/http"

	"mcp-local-hub/internal/api"
)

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
