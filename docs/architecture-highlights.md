# Architecture highlights

Deep notes on the five architecture highlights summarized in the
[README](../README.md#architecture-highlights). For the supervisor /
lifecycle design, see [supervisor-architecture.md](supervisor-architecture.md).

For the canonical stabilization and modernization program, including the
roadmap, target architecture, governance, traceability registry, and detailed
work-package plans, see [docs/modernization](modernization/README.md).

## PATH-based install model

On Windows, direct terminal commands use the canonical CUI
`~/.local/bin/mcphub.exe`, while supported Scheduler and Explorer/background
routes use its exact `~/.local/bin/mcphub-windowless.exe` sibling. `mcphub
setup` admits and installs both as one product pair and registers the directory
on user PATH (`HKCU\Environment\Path` plus `WM_SETTINGCHANGE`). Linux/macOS
retain the single `~/.local/bin/mcphub` executable and printed shell-rc setup.

## First-run onboarding

A fresh install lands on an empty GUI. Two affordances smooth the first run: pass `mcphub setup --trusted-root <abs-path>` (repeatable) to bless your workspaces as LSP trusted roots up front — it writes the same `lsp-trusted-roots.json` store the GUI **Settings → Trusted Roots** panel writes, via the same hardened idempotent append, so the LSP router auto-registers language servers under those paths without a manual GUI bless. Independently, the GUI shows a dismissable **"Welcome to mcp-local-hub"** banner with a one-click link to the Add-server flow whenever no MCP servers are installed yet (it hides automatically once the first server appears).

## go:embed manifests

All 18 server manifests are baked into the binary via `//go:embed */manifest.yaml`. Seventeen are global install targets; `mcp-language-server` is workspace-scoped. Daemons load their config from the embedded FS, not from disk, so `~/.local/bin/mcphub.exe` works without a sibling `servers/` directory.

## Dual-entry pattern

Embedded Go servers (`godbolt`, `lldb-bridge`, `perftools`, `vcpkg`) expose a `NewCommand() *cobra.Command` factory through the hub. The first three also import that factory from `cmd/<name>/main.go` for a standalone binary; `vcpkg` is deliberately hub-only. Same implementation path, with the shipping shape explicit per server.

## Native Go stdio-host with child-exit detection

Stdio-bridge daemons run external stdio servers (npx/uvx/node/python) via a Go host (`internal/daemon/host.go`) that:

1. Spawns one subprocess per daemon (not per HTTP client)
2. Multiplexes concurrent HTTP clients by rewriting JSON-RPC `id` to an internal atomic counter, then routes responses back via a pending-request map
3. Caches the `initialize` response — first client's result is replayed for all subsequent clients with their own `id` substituted
4. Returns HTTP 405 for a valid `GET /mcp` because the stdio bridge has no event channel. The lazy proxy also rejects event subscriptions without starting a backend. Clients can continue sending requests over POST. Native HTTP adapters still forward upstream event streams.
5. **Detects child-process exit** via a dedicated `cmd.Wait()` goroutine; propagates the signal up so the daemon exits non-zero and Task Scheduler's `RestartOnFailure` (3 retries, 1min spacing) auto-recovers from npx/uvx children that die mid-session
