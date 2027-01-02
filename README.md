# MCP Local Hub

**Run and manage local Model Context Protocol (MCP) servers from one place.**

When several editors or agents use the same MCP server, each client can end up launching its own copy. MCP Local Hub lets compatible clients reuse a managed instance instead. The Hub supervises the servers it starts. Server configurations that require separate state or runtimes can use separate instances.

![MCP Local Hub dashboard and server catalog](docs/assets/hero-gui.gif)

> [!NOTE]
> MCP Local Hub is in preview. Windows 11 x64 is the primary desktop target. The npm release and the repository's default branch are different snapshots; check `mcphub version` before following source-branch instructions.

## Install on Windows

The published [npm package](https://www.npmjs.com/package/mcp-local-hub/v/0.4.41) described here is **0.4.41**. It targets **Windows x64** and requires **Node.js 18 or newer**. Use a maintained Node.js release and leave npm optional dependencies enabled.

~~~powershell
npm install -g mcp-local-hub@0.4.41 --ignore-scripts
mcphub version
mcphub gui
~~~

The package is named `mcp-local-hub`; the installed command is `mcphub`. npm supplies the native Windows executable through a platform dependency. The npm launcher runs that copy directly; `mcphub setup` is a separate, opt-in local installation, not an npm prerequisite.

To run the version command without a global install:

~~~powershell
npx --ignore-scripts mcp-local-hub@0.4.41 version
~~~

## Connect a client

Start with one server and one client. For example, with Codex CLI installed, scan existing configuration and preview adding Memory:

~~~powershell
mcphub scan
mcphub install --server memory --clients codex-cli --dry-run
~~~

If the preview names the client and server you expect, apply the change:

~~~powershell
mcphub install --server memory --clients codex-cli
mcphub status
~~~

Reload the MCP configuration in Codex CLI and check that its Memory tools are available. Memory uses Node.js and a per-user store. Clients connected to the same instance share that store. Check each recipe's dependencies before applying it.

Default and optional client bindings depend on the server manifest. Claude Code and Codex CLI are the usual default targets. Pass `--clients` when you want an explicit subset; use [client setup](INSTALL.md#per-client-notes) and the preview to check the exact entry.

For local data and circuit analysis, see [HDF5, KiCad and ngspice setup on Windows](docs/scientific-providers.md).

### Connect CBuild and language tools to a project

Use a Hub build that includes project routing and a workspace registered for the selected language. With the Hub router and CBuild daemon ready, run this from the project directory to print the project-scoped MCP URLs:

~~~powershell
mcphub workspace endpoints --language clangd
~~~

Both commands select the nearest project before filtering languages. Omit `--language` to include all registered languages or repeat it to select several. For Codex, preview the project profile before creating it.

~~~powershell
mcphub workspace codex-profile
mcphub workspace codex-profile --apply
~~~

If the project already has a `.codex/config.toml` with different contents, review the preview and update the affected entries yourself. Trust the project in Codex and open a session there to load its configuration. See the [CLI reference](docs/cli-reference.md#project-endpoints-and-codex-profiles) for command options and [Codex project routing](docs/superpowers/specs/2026-12-28-codex-project-routing.md) for registration migration and routing limits.

## CLI surface

| Command | Use |
| --- | --- |
| `mcphub gui` | Open the local dashboard and server catalog. |
| `mcphub status` | Inspect the state of managed servers. |
| `mcphub scan` | Inspect supported client configurations. |
| `mcphub marketplace search` | Browse catalog recipes and documentation entries. |
| `mcphub marketplace install trail --connected-projects --action-timeout 5m` | Verify existing Trail wiring and Codex hook registration across connected projects. Reports a setup hold for missing wiring. |
| `mcphub manifest show memory` | Read the Memory server recipe. |
| `mcphub stop --server memory` | Stop the managed Memory instance. |

After intentionally quitting the Hub, use `mcphub gui --resume` to open the dashboard again. This does not enable logon autostart.

For adoption of existing stdio entries, workspace registration, backups, and rollback, see the [CLI reference](docs/cli-reference.md). Catalog listings are not a guarantee that a server is installed or ready. Some entries document external tools or services that you must supply separately.

## Update or uninstall

For an npm installation, install the specific published version you intend to use and check it with `mcphub version`. That updates the npm copy, not a separately installed local copy or necessarily the already-running Supervisor. In PowerShell, `Get-Command mcphub -All` shows which launchers your shell can find. For a source-built local installation, see [setup and managed upgrade](INSTALL.md#setup-canonical-install).

Before removing npm, use `mcphub stop --server <name>` for the managed servers you want to stop and `mcphub uninstall --server <name>` for the registrations and client entries you want to remove. Then remove the npm package:

~~~powershell
npm uninstall -g mcp-local-hub
~~~

Removing the npm package alone is not a rollback of client settings. See [uninstall and rollback](INSTALL.md#uninstall--rollback) before restoring backups; a restore can replace newer client edits.

## Architecture highlights

Managed endpoints use Streamable HTTP on loopback. A bridge can expose a standard-input/output (stdio) server over HTTP; a relay serves clients that need a stdio entry. The Supervisor manages the server processes it launches, including when it starts or stops them. Sharing depends on the server's configured scope; it is not a rule to combine all processes with the same name.

The Hub is designed for a local workstation, not as a public network gateway. Review any server's filesystem, network, and credential requirements before enabling it. See the [Supervisor architecture](docs/supervisor-architecture.md) and [architecture overview](docs/architecture-highlights.md).

## Build from source

Use Go **1.26.2 or newer** as declared in [go.mod](go.mod).

**Windows (PowerShell 7):**

~~~powershell
pwsh -NoProfile -File ./build.ps1
.\bin\mcphub.exe version
~~~

Use `build.ps1` for the Windows product payload. A plain `go build` is a compile check, not the supported Windows installation artifact.

**Linux and macOS (Bash):**

~~~bash
bash ./build.sh
./bin/mcphub version
~~~

Linux and macOS have a source build path, not a current npm package. Do not assume Windows installer, scheduling, or desktop parity. The Linux and macOS task-scheduler backends are stubs; Supervisor logon autostart is a separate mechanism.

## Feature & readiness matrix

The npm instructions apply to the published package. This matrix describes the features in the repository. Preview features have partial runtime coverage or open compatibility work. [Review criteria](CONTRIBUTING.md#review)

| Surface | Status | Scope |
| --- | --- | --- |
| Run on Windows | ⚠ Preview | Windows 11 x64 is the primary desktop path and the published npm target. |
| Run on Linux | ⚠ Preview | Source builds and a systemd user-service backend are available. |
| Run on macOS | ⚠ Preview | Source builds and a LaunchAgent backend are available. |
| Auto-start on logon — Windows | ⚠ Preview | Uses Windows Task Scheduler. |
| Auto-start on logon — Linux | ⚠ Preview | Uses a systemd user unit. |
| Auto-start on logon — macOS | ⚠ Preview | Uses a LaunchAgent. |
| Default client install | ⚠ Preview | Claude Code and Codex CLI. |
| Opt-in client install | ⚠ Preview | Other supported clients can be selected explicitly. |
| GUI dashboard | ⚠ Preview | Local dashboard and server controls. |
| GUI logs viewer | ⚠ Preview | View and follow server logs. |
| Workspace-scoped LSP lazy proxies | ⚠ Preview | Workspace registration and on-demand language-server startup. |
| Project-scoped MCP endpoints | ⚠ Preview | Discovers CBuild and language server URLs for a registered workspace and can create a Codex project profile. |
| Encrypted secrets vault | ⚠ Preview | Encrypted storage for server credentials. |
| Local manifest authoring | ⚠ Preview | Create and import local server configurations. |
| Backups, rollback and migration | ⚠ Preview | Client configuration backups and explicit restore and migration commands. |
| Per-server HTTP API | ⚠ Preview | Managed servers expose a local MCP endpoint. |
| Unified health and status | ⚠ Preview | Dashboard view of managed-server state. |
| Capability browser | ⚠ Preview | Inspect a server's declared tools, resources and prompts. |
| HFSS saved-source query | ⚠ Preview | Reads saved declarations from an owned project copy with AEDT 2021 R2. Live solver qualification is pending. |
| HFSS saved export port metadata (`hfss_port_info`) | ⚠ Preview | Reads native generalized Gamma and port impedance from an existing HFSS export using its job ID and current `hfss_export_sparams` manifest SHA-256. Does not start a solver or produce an export. |
| Catalog and marketplace | ⚠ Preview | Browse server recipes and documentation from the GUI or CLI. Connected Trail checks verify existing wiring and hook registration. First-time wiring for connected projects is on hold pending verified write targets and exclusive access. Fresh unconnected installation remains unverified. Hook dispatch requires a separate check. |

## Documentation

- [Installation and troubleshooting](INSTALL.md)
- [CLI reference](docs/cli-reference.md) and [server requirements](INSTALL.md#per-server-notes-beyond-serena)
- [npm versions](https://www.npmjs.com/package/mcp-local-hub?activeTab=versions) and [changelog](CHANGELOG.md)
- [Contributing](CONTRIBUTING.md), [issue tracker](https://github.com/applicate2628/mcp-local-hub/issues), and [security reporting](SECURITY.md)

## License

Mozilla Public License Version 2.0 (`MPL-2.0`) — see [LICENSE](LICENSE).

Commercial licenses and commercial versions are available by separate agreement
for teams that need different licensing terms, private distribution, support,
warranty, indemnity, integration, packaging, or proprietary deployment terms.
To discuss a commercial version or commercial license, contact Dmitry Denisenko
through GitHub at [@applicate2628](https://github.com/applicate2628).

Unless and until a separate commercial agreement is signed, use, modification,
and distribution of this repository remain governed by `MPL-2.0`. A commercial
offer does not reduce the rights granted for the public source code under
`MPL-2.0`.

Copyright 2026 Dmitry Denisenko ([@applicate2628](https://github.com/applicate2628))

## Terms and Abbreviations

- **CLI** — command-line interface.
- **GUI** — graphical user interface.
- **LSP** — Language Server Protocol.
- **MCP** — Model Context Protocol.
