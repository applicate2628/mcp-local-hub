# CLI reference

Full command reference for `mcphub`. The [README](../README.md#cli-surface)
keeps only the core day-to-day operations; this file is the complete surface.
For install / per-client behaviour / troubleshooting see
[INSTALL.md](../INSTALL.md); for supervisor / lifecycle depth see
[supervisor-architecture.md](supervisor-architecture.md).

## Core operations

| Command | What it does |
|---|---|
| `mcphub setup` | Install binary to `~/.local/bin` and register on user PATH (idempotent) |
| `mcphub setup --trusted-root <abs-path>` | Same as `setup`, plus bless one or more ABSOLUTE workspace paths as LSP trusted roots (repeatable; idempotent) so the GUI LSP router auto-registers language servers under them without a manual GUI bless |
| `mcphub upgrade` / `mcphub install --upgrade` | Apply an admitted product build through the managed supervisor transaction. Requires daemon-bearing supervisor state; fresh, legacy-scheduler, and unsupported-platform states fail closed before mutation. Success requires successor identity/readiness, canonical SHA readback, and durable `upgrade-receipt-v1.json`; failures restore and prove the exact prior when rollback evidence is available. |
| `mcphub install --server <name>` | Persist supervisor-owned daemon intent, write default client configs, and reconcile/start the managed daemon |
| `mcphub install --server <name> --clients <ids>` | Install only the named client bindings |
| `mcphub install --server <name> --all-clients` | Install every client binding declared by the manifest |
| `mcphub install --all` | Bulk install every manifest under `servers/` into default clients |
| `mcphub install --server <n> --dry-run` | Print plan without applying |
| `mcphub install --server <name> --json --attempt-generation <generation> --attempt-key <key> --expected-hash <sha256>` | Apply a keyed install for one server and return the original receipt as JSON on verified success |
| `mcphub install attempt status --server <name>` | Read the current attempt state as JSON, without the receipt token |
| `mcphub install attempt ack --server <name>` | Read acknowledgment JSON from stdin and return the resulting attempt state |
| `mcphub uninstall --server <name>` | Remove managed daemon intent and client entries (backups retained) |
| `mcphub status` | Read the supervisor-owned fleet view with lifecycle state, PID, RAM, uptime, and health details |
| `mcphub restart --server <n>` / `--all` | Request supervisor-owned restart/reconcile for one or all daemons |
| `mcphub stop --server <n>` / `--all` | Persist stopped intent and settle the selected managed daemons |
| `mcphub version` | Print version, commit, build metadata |

A keyed install requires an existing setup. Read the server's attempt status.
Use the generation from a `free` status, a fresh 32-character lowercase hex
key, and the exact 64-character lowercase SHA-256 of the manifest to install.
For previews, checks, bulk installs, upgrades, reconciliation, and project
attachments, use their ordinary commands.

Keep the receipt private and pass its JSON to `install attempt ack` on stdin.
The token appears only in the original verified install's receipt. If the
output is lost or the install is interrupted, read status first. Once the
attempt is recorded, submitting the same install request again cannot repeat
the installation or recover the receipt.

If the receipt is unavailable, inspect the recorded outcome. When
`reviewable` is `true`, acknowledge a deliberate review by sending the exact
`generation`, `key`, `manifest_hash`, `status`, and `result` from status,
plus `"review": true`. Omit the token in review mode. Acknowledgment frees
the attempt and retains its recorded result. An exact retry of a successful
acknowledgment returns the recorded state while that generation is current.
Ordinary installs issue no attempt receipt and cannot bypass a protected
attempt for the same server.

On Windows, `mcphub status --workspace-scoped --json` distinguishes three Task Scheduler outcomes.

- If Task Scheduler denies access, the command exits nonzero before writing status rows to stdout.
- If the scheduler snapshot is unavailable, the command may return rows from other sources and writes `{"code":"STATUS_SCHEDULER_UNAVAILABLE"}` to stderr.
- A successful scheduler read with no matching tasks emits no scheduler warning.

Access denial and an unavailable snapshot leave scheduler task presence unknown. Plain `mcphub status` uses the supervisor fleet view.

## Project endpoints and Codex profiles

| Command | What it does |
|---|---|
| `mcphub workspace endpoints [--project-root <path>] [--language <name>]...` | Print ready project-scoped URLs as JSON. Repeat `--language` to select multiple languages. Omit it to include all physically verified language registrations for the project. |
| `mcphub workspace codex-profile [--project-root <path>] [--language <name>]... [--route-port <port>] [--cbuild-port <port>] [--apply]` | Print Codex TOML for CBuild and all verified language registrations in this project. Repeat `--language` to select a subset. For the former single-language default, pass `--language clangd`. Use `--apply` to create the project's `.codex/config.toml` when absent. |

With no `--project-root`, discovery walks up from the current directory to
the nearest registered workspace or project marker, regardless of language filters. A boundary without a
matching registration produces an error. Use `--project-root` to select the
exact registered directory from elsewhere.

The endpoint JSON contains `project_root`, the resolved directory, and
`endpoints`, an array of entries with `name` and `url`. Language entries also
have `language`. The CBuild entry comes first, with the other entries sorted
by language. Every requested language must be registered. Discovery requires
one ready Hub language router and one ready CBuild listener. Its ports come
from the running Supervisor's status. This is a read-only command for
headless use, independent of client configuration.

The profile command is read-only by default and can prepare URLs before
services are ready. Each port can be overridden with a value from 1 to
65535. For omitted ports, the command uses matching active status rows
when available, then the configured Hub router port and the CBuild manifest
port for the daemon bound to Codex, respectively. See
[Codex project routing](superpowers/specs/2026-12-28-codex-project-routing.md)
for project identity, legacy registration migration, and applying or
retiring client configuration.

## Discovery & migration

| Command | What it does |
|---|---|
| `mcphub scan` | Classify every MCP entry across managed clients into `via-hub`, `can-migrate`, `unknown`, `per-session`, `not-installed` |
| `mcphub migrate <server>...` | Rewrite stdio client entries to hub HTTP for the given servers |
| `mcphub manifest list` | List every manifest under `servers/*/manifest.yaml` |
| `mcphub manifest show <name>` | Print a manifest's contents |

`--clients` selects clients for the ordinary client-entry rewrite. The Serena
dynamic-pool cutover (`mcphub migrate serena legacy-to-dynamic-pool`) reconciles
Serena clients together and cold-starts the supervisor after committing the
workspace intent.

### Serena maintenance without client configuration changes

```sh
mcphub migrate serena legacy-to-dynamic-pool --no-client-config
```

Use this mode with the supervisor stopped, complete Serena workspace
registrations with assigned ports, and existing client endpoints compatible
with the intended setup. Settle any legacy Serena listeners first. The command leaves every client configuration and the
workspace registry intact. It verifies exact prepared descriptors in the
supervisor's desired-state file and appends only missing ones whose ports are
free. An exact rerun verifies the existing intent without rewriting it.
Conflicting descriptors cause a refusal.

A successful maintenance operation leaves activation pending. If the command
reports that publication is pending, verify the persisted intent before
retrying or starting the supervisor. Start the supervisor separately through
the normal controlled launch procedure, then check `mcphub status` and confirm
a Serena request succeeds through the clients' existing endpoint. Normal
startup may reallocate a port that became unavailable after maintenance.

### Adopt an existing enabled stdio entry

`mcphub adopt` converts one exact, already-configured stdio entry into a
supervisor-owned manifest and repoints the selected clients to its loopback hub
endpoint. The source entry must be enabled. Run without `--yes` first: the
preview shows the selected clients, command, argument vector, environment,
port, omissions, and signature mismatches without writing state. Apply only
after that projection is correct. A second identical apply is an already-adopted
no-op. Use `mcphub de-adopt <manifest-name> --yes` to restore the captured
pre-adopt client state.

Graphify `graphifyy==0.9.53` uses one named identity per fixed graph and
environment profile. The existing entry must launch `graphify-mcp <graph-json>`;
do not reuse one entry name for multiple graph files. For example:

```text
mcphub adopt graphify-project-a --client codex-cli --port <port> --clients codex-cli,claude-code
mcphub adopt graphify-project-a --client codex-cli --port <port> --clients codex-cli,claude-code --yes
```

The generated manifest preserves that entry's exact command, arguments, and
environment. Graphify's optional per-call `project_path` remains an upstream
tool argument; MCPHub neither filters it nor treats it as a new authorization
boundary. No shared graph manifest or dynamic graph pool is shipped.

Scholar Search is adopted once per exact environment profile. Its enabled entry
must use the complete compatible launch recipe
`uv run --no-project --with scholar-search-mcp==0.1.3 --with mcp==1.29.0 python -m scholar_search_mcp`
and keep its backend-selection environment. Both pins are required: Scholar
declares `mcp>=0.9.0`, but its `@app.list_tools()` / `@app.call_tool()` integration
uses the decorator-compatible MCP Software Development Kit (SDK) 1.29.0 API;
an unconstrained MCP 2.x resolution fails during module import before protocol
startup. This recipe constrains MCPHub-owned dependency resolution; it does not
claim the upstream Scholar dependency range has been corrected. For example:

```text
mcphub adopt scholar-search-default --client codex-cli --port <port> --clients codex-cli,claude-code
mcphub adopt scholar-search-default --client codex-cli --port <port> --clients codex-cli,claude-code --yes
```

Scholar's `download_arxiv_source` tool is destructive: it deletes or overwrites
`<output_dir>/<arxiv_id>` before fetching. Only pass a safe, dedicated
`output_dir`; never pass a home or configuration directory. Setting
`SCHOLAR_ARXIV_SOURCE_DIR` changes the default only and does not constrain an
explicit caller-supplied `output_dir`. MCPHub forwards that argument unchanged
and adds no filesystem-containment guarantee.

Chrome, Codex Security, and a generic `server.cjs` entry are deliberately not
managed recipes in this release. Chrome still needs an exact package pin plus
the browser endpoint/profile identity; Codex Security still needs evidence for
its plugin-owned activation and repointing path; `server.cjs` still needs the
owning package/script identity. Capture those facts before proposing adoption;
their presence in a client config does not prove a managed installation.

### Define a stopped project service

For an existing Codex project entry, use `--client codex-cli`,
`--project-source <absolute-path>`, `--project-service graphify` (or `graft`),
`--project-service-intent define-stopped`, and a positive Go duration for
`--action-timeout`.

Omit `--yes` to preview. Add `--yes` to save the stopped definition without
starting a backend or repointing clients. This path rejects `attach-target`,
`detach-target`, and `retire`: they require a bound receiver.

On Windows, preview may migrate an eligible legacy adopt lease namespace
even though it does not save the stopped definition.

## Supervisor lifecycle

| Command | Short | Long |
|---|---|---|
| `mcphub migrate-legacy [--dry-run\|--yes\|--json]` | Detect + migrate disabled mcp-language-server entries into managed registry | Scan every installed MCP client config (Codex + Claude Code) for |
| | | disabled entries whose command is mcp-language-server. For each unique |
| | | workspace, emit one 'mcphub register' — which allocates ports, persists |
| | | managed supervisor intent, and writes new client entries for ALL manifest |
| | | languages — and THEN delete the original disabled entries. |
| | | Lazy-mode note: one 'register' call covers every manifest language at |
| | | once, so migration dedupes the detected rows by workspace and emits |
| | | exactly one register per unique workspace (not one per language). |
| | | Interactive by default: prompts per workspace. --yes skips every prompt. |
| | | --dry-run prints the plan without changing any state. |
| | | Examples: |
| | | mcphub migrate-legacy --dry-run    # preview |
| | | mcphub migrate-legacy              # interactive |
| | | mcphub migrate-legacy --yes        # non-interactive |
| | | See also: register, workspaces. |
| `mcphub autostart {enable\|disable\|status} [--strict-mode]` | Manage supervisor autostart at logon | mcphub autostart installs (or removes) an OS-native shim for the |
| | | current platform. |
| | | - Windows managed: Task Scheduler entry `\mcp-local-hub-supervisor` |
| | | with a LogonTrigger; it runs `mcphub gui [--strict-mode]` at |
| | | current-user sign-in. |
| | | - Linux managed: systemd user service |
| | | `~/.config/systemd/user/mcphub-supervisor.service`; it runs |
| | | `mcphub supervise [--strict-mode]` via `systemctl --user enable --now`. |
| | | - macOS managed: LaunchAgent plist |
| | | `~/Library/LaunchAgents/com.applicate2628.mcphub-supervisor.plist`; |
| | | it runs `mcphub supervise [--strict-mode]` via `launchctl bootstrap`. |
| | | - Linux/macOS unmanaged: no autostart backend; run `mcphub supervise` |
| | | manually or enable the managed backend. |
| | | `status` prints one of: absent, enabled-running, enabled-stopped, drifted, |
| | | stale-residue. Drifted means the on-disk shim's args or binary path |
| | | disagree with what `mcphub autostart enable [--strict-mode]` would |
| | | write today; re-run `mcphub autostart enable` to reconcile. |
| `mcphub strict-mode {enable\|disable\|--recover}` | Atomically toggle supervisor strict-mode (intent + autostart shim) | mcphub strict-mode mutates the supervisor's strict-mode policy by |
| | | writing supervisor-intent.json AND the autostart shim's argv in a |
| | | single atomic operation. If either write fails, the other is reverted |
| | | so the two resources never drift. |
| | | enable     — set strict_mode=true; shim launches with --strict-mode. |
| | | disable    — set strict_mode=false; shim launches without the flag. |
| | | --recover  — read the breadcrumb left by a torn previous run and |
| | | reconcile both resources interactively. |
| | | Exit codes: |
| | | 9   STRICT_MODE_BUSY          — migration.lock or --once.lock held by |
| | | another holder; wait and retry. |
| | | 10  STRICT_MODE_REVERT_FAILED — both shim write AND intent revert |
| | | failed; breadcrumb written to |
| | | <state-dir>/strict-mode-mutation-incomplete.json |
| | | and operator must run --recover. |

## Exit codes

`cmd/mcphub` exits 0 on success. On ordinary command errors it prints
`error: ...` and exits 1. The table below is the complete set of mcphub-owned
typed exit codes that the main binary preserves from command code.

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | generic |
| 2 | `mcphub gui --force` diagnostic-only path: printed stale-instance details; no kill attempted |
| 3 | `mcphub gui --force --kill`: race lost or recorded PID already gone |
| | `mcphub gui --reset-port`: refused because another GUI is running |
| 4 | `mcphub gui --force --kill`: pidport malformed/unrecoverable or kill attempt failed |
| 6 | Non-interactive shell requires `--yes`: `mcphub gui --force --kill`, `mcphub gui --reset-port`, `mcphub hub-mcp regenerate-token --client <name>`, or `mcphub hub-mcp regenerate-instance-id` |
| 7 | `mcphub gui --force --kill`: identity gate refused to kill the recorded PID |
| 8 | setup-state-path-rejected |
| | `mcphub gui --reset-port`: refused while hub-aggregate clients are gate-ON |
| 9 | STRICT_MODE_BUSY |
| 10 | STRICT_MODE_REVERT_FAILED |
| 11 | setup elevated override audit required but failed |
| 12 | setup supervisor-liveness task install failed |

## Logs, backups, recovery

| Command | What it does |
|---|---|
| `mcphub logs <server> [--tail N]` | Tail daemon's stdout/stderr log |
| `mcphub backups list` | Every `.bak-mcp-local-hub-*` across managed clients |
| `mcphub backups clean` | Prune old timestamped backups, keep N most recent + pristine sentinel |
| `mcphub backups show <file>` | Diff a backup against the live config |
| `mcphub rollback` | Restore the latest backup for every client |
| `mcphub rollback --original` | Restore the pristine pre-hub sentinel |
| `mcphub cleanup --dry-run` | List candidate orphan MCP server processes (safe sweep) |
| `mcphub cleanup aggressive --client <name>` | Preview live-rooted MCP-stdio processes under a client (codex/claude/...) + print a confirmation token |
| `mcphub cleanup aggressive --client <name> --confirm-aggressive-token <token>` | Kill the previewed live-rooted candidates (token-bound to that exact set) |
| `mcphub cleanup aggressive --root-pid <pid>` | Same, scoped to descendants of an explicit process id |

## Advanced scheduler repair & secrets

| Command | What it does |
|---|---|
| `mcphub scheduler upgrade` | Advanced repair only: rewrite surviving scheduler infrastructure-task `<Command>` values to the canonical binary. It is not the routine binary-upgrade workflow; use `mcphub upgrade`. |
| `mcphub scheduler weekly-refresh set "SUN 03:00"` | Install a hub-wide weekly `restart --all` task |
| `mcphub scheduler weekly-refresh disable` | Remove the hub-wide weekly task |
| `mcphub secrets {init,set,get,list,delete,edit,migrate}` | Age-encrypted vault for API keys |
| `mcphub settings {get,set,list}` | GUI preference registry for Phase 3B/3B-II surfaces |

## Transport shims (Hidden; called by the supervisor/infrastructure, not by humans)

| Command | What it does |
|---|---|
| `mcphub daemon --server <n> --daemon <d>` | Invoked by the managed supervisor; exec real server with tee'd logs |
| `mcphub relay --server <n> --daemon <d>` | Stdio↔HTTP bridge (for clients that reject loopback-HTTP) |
| `mcphub relay --url <url>` | Direct relay to an arbitrary Streamable HTTP endpoint |
| `mcphub godbolt` | Embedded godbolt MCP server (also ships as `./cmd/godbolt` standalone) |
| `mcphub lldb-bridge <host:port>` | LLDB TCP↔stdio bridge + auto-spawn (also `./cmd/lldb-bridge`) |
| `mcphub perftools` | Embedded perf-toolbox MCP (also `./cmd/perftools`) |
