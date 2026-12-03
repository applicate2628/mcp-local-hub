# Installation

## Prerequisites

1. **Go 1.26+** — `go version` must succeed. Required by `go.mod` (uses 1.24+ stdlib APIs such as `strings.SplitSeq`). Tested on 1.26.2 windows/amd64.
2. **Git for Windows** (includes Git Bash; the CLI expects Unix-style shell for some setup commands).
3. **uv / uvx** — Python package tools, needed by Serena. Prepared Serena installation requires **uv >= 0.13.4** for the ordinary bundled-certificate installation path and an installed **Python >= 3.11**. Discovery requests the resolved Python lower bound without downloading an interpreter. Actual command, ABI, source, package metadata and native qualification must still succeed; the supplier's own dependency constraints remain effective. Install via [uv](https://github.com/astral-sh/uv). Do NOT pipe the upstream installer directly into a shell — download it first, inspect it, then run:
   ```powershell
   # 1. Fetch the installer to a file you can audit
   irm https://astral.sh/uv/install.ps1 -OutFile "$env:TEMP\uv-install.ps1"

   # 2. Review the contents — confirm what it does before executing
   notepad "$env:TEMP\uv-install.ps1"

   # 3. Run it only after you're satisfied
   powershell -ExecutionPolicy Bypass -File "$env:TEMP\uv-install.ps1"

   # 4. Verify
   uvx --version
   ```
   Alternatively install via `winget`:
   ```powershell
   winget install --id=astral-sh.uv -e
   ```
   The previous version of this document recommended `irm ... | iex` — that pattern executes remote code with no audit step and is the classic "pipe-to-shell" anti-pattern. Keep the download-inspect-run flow for any third-party installer.
4. **Windows 11** recommended. Windows 10 should work but is untested. Linux/macOS currently fail at `mcphub install` — stubs only.
5. **An MCP client or two** (Claude Code, Codex CLI, Gemini CLI, Cursor, Continue…) already installed on the machine.

## Build

```powershell
Set-Location <repo-root>
pwsh ./build.ps1
```

`build.ps1` is the sole Windows product-payload route. It embeds the captured
git commit, build date, and product version into the sole native
`mcphub.exe` (GUI subsystem 2), then calls the repository-only
`tools/windows-product-validate` source runner. The runner reads PE and
VERSIONINFO bytes without executing the candidate.

On success, `bin/` contains `mcphub.exe` plus the non-executable
`windows-product-identity.json`. No windowless launcher, admission helper, or
other MCPHub executable is shipped. Plain `go build` is a compile check only;
do not install or promote its output.

For compatibility, the canonical CLI still accepts exact first-argument
placement:

```text
mcphub --debug-console [command ...]
```

There is no environment/config alias. Redirected standard handles are
preserved; background, GUI, and explicit command modes share the same native
product image, and a GUI editor configured for manifest editing must itself be
a GUI-subsystem executable.

## Setup (canonical install)

On Windows, Scheduler, Explorer/background, terminal, and relay routes use the
sole `~/.local/bin/mcphub.exe` product. `mcphub setup` admits and installs that
identity, migrates only exact-owned task `Command` nodes, writes a read-back V3
receipt, and then registers PATH:

```bash
./mcphub.exe setup
```

What it does:

- On Windows, installs the admitted one-executable product. On Linux/macOS,
  copies the running binary to `~/.local/bin/mcphub`.
- On Windows: appends that directory to `HKCU\Environment\Path` if it isn't already there, then broadcasts `WM_SETTINGCHANGE` so new shells pick up the change. **The shell that ran `setup` won't see the updated PATH — close and reopen it.**
- On Linux/macOS: prints the one-line `export PATH=...` snippet to paste into your shell rc. Does not touch rc files.

Idempotent — running it again reconciles the receipt-bound committed event and
does not reapply product mutation when the source, installed product, and V3
receipt already match; PATH registration never creates duplicate entries.

If you skip this step, `mcphub install` will detect that `mcphub.exe` isn't on PATH and either prompt to bootstrap (interactive shells) or fail with a pointer back to `mcphub setup` (CI, pipes).

For a routine move or rebuild on an existing supervised installation, build an
admitted product and run that candidate's `mcphub upgrade`. The managed
transaction stages and admits that identity, releases the prior fleet, promotes
the canonical product, rewrites exact-owned task commands, verifies successor
identity/canonical bytes, removes exact retired helper images, and writes a
durable V3 receipt. Fresh hosts and legacy scheduler-only hosts fail closed:
run `mcphub setup`,
establish/migrate supervised daemon state, then use `mcphub upgrade`.
`mcphub scheduler upgrade` is advanced repair for surviving infrastructure-task
command paths, not the routine managed-product upgrade workflow.

### Windows x64 npm 0.4.37: copy-only canonical delivery

On Windows x64, use the exact 0.4.37 positional package spec before the
per-package script permission:

```bash
npm install -g mcp-local-hub@0.4.37 --allow-scripts=mcp-local-hub --foreground-scripts
```

Do not use `npm install -g --allow-scripts=mcp-local-hub`: it supplies no
positional install root. The command above grants permission only for this
package and invocation; it does not enable scripts globally.

Windows ARM64, Linux x64/ARM64, and macOS x64/ARM64 are deferred for 0.4.37.
On those hosts, use the exact pinned `mcp-local-hub@0.4.36`, not `@latest`,
until a matching newer platform package is supported. The 0.4.37 meta package
does not load an older native package as a fallback; its shim reports the host
as unsupported.

The Windows x64 0.4.37 platform package has no `bin` mapping. npm therefore
generates the public `mcphub` command only from the meta package's `bin/cli.js`
waiting shim.
Before its first candidate launch, postinstall parses
`windows-product-identity-v1` and independently recomputes the platform
`mcphub.exe` SHA-256.

`~/.local/bin` sits *earlier* on `PATH` than the npm global bin by design. On an
eligible Windows x64 GLOBAL 0.4.37 npm install, `scripts/postinstall.js` asks
the verified platform candidate to run the copy-only `mcphub canonicalize`
delivery step (no PATH
edits, task changes, fleet restart, readiness proof, or durable upgrade
receipt). If that copy fails, postinstall prints a notice and leaves the
canonical binary unchanged. A successful canonicalize is therefore **not
upgrade success**; it proves only that bytes were delivered to the canonical
path. A managed supervised installation reaches upgrade success only through
`mcphub upgrade` and its
readiness/readback/receipt contract. Local/transitive installs skip
canonicalization.

If you installed with `npm install --ignore-scripts`, the delivery hook is skipped. Use `mcphub setup` for first installation; on an established supervised installation, run the admitted platform candidate's `mcphub upgrade`. Running `canonicalize` manually refreshes bytes only and must not be reported as a completed upgrade.

## First install

Sixteen manifests ship in the binary. Fifteen describe global servers that can
be installed independently (and are the targets of `mcphub install --all`);
`mcp-language-server` is workspace-scoped and is materialized through
`mcphub register`. Start with Serena (Phase 1 flagship):

```bash
# Preview what would happen (no side effects)
./mcphub.exe install --server serena --dry-run

# Apply: creates 2 Task Scheduler tasks (claude + codex daemons), writes default client configs, starts both daemons
./mcphub.exe install --server serena
```

Expected output:

```
✓ Scheduler task created: mcp-local-hub-serena-claude
✓ Scheduler task created: mcp-local-hub-serena-codex
  backup: C:\Users\<you>\.claude.json.bak-mcp-local-hub-<timestamp>
✓ claude-code → http://localhost:9121/mcp
  backup: C:\Users\<you>\.codex\config.toml.bak-mcp-local-hub-<timestamp>
✓ codex-cli → http://localhost:9122/mcp
✓ Run request submitted: mcp-local-hub-serena-claude
✓ Run request submitted: mcp-local-hub-serena-codex

Install complete.
```

First `✓ Started` triggers `uvx` to download Serena (~30 seconds on a fresh machine). After that Serena processes live on ports 9121 and 9122.

Verify:

```bash
./mcphub.exe status        # 2 tasks; -claude and -codex Running (auto-refresh disabled since v0.x; reinstall prunes any stale `-weekly-refresh` task left from earlier versions)
claude mcp get serena   # Status: ✓ Connected, Type: http, URL: http://localhost:9121/mcp
codex mcp get serena    # enabled: true, transport: streamable_http
```

### Client selection

By default, `install` writes only `claude-code` and `codex-cli`. Cursor and the
heavier or more experimental clients are explicit opt-ins so a bulk install
does not silently burn config churn across every assistant on the machine.

```bash
# Explicit subset (e.g. the default two plus cursor, an opt-in client)
./mcphub.exe install --server serena --clients claude-code,codex-cli,cursor
./mcphub.exe install --server serena --clients qwen-cli,vscode

# All manifest client bindings, including opt-in clients
./mcphub.exe install --server serena --all-clients
./mcphub.exe install --all --all-clients
```

Default clients:

| Client id | Config path |
|---|---|
| `claude-code` | `~/.claude.json` |
| `codex-cli` | `~/.codex/config.toml` |

Opt-in clients:

| Client id | Config path |
|---|---|
| `cursor` | `~/.cursor/mcp.json` |
| `vscode` | VS Code user-profile `mcp.json` |
| `gemini-cli` | `~/.gemini/settings.json` |
| `qwen-cli` | `~/.qwen/settings.json` |
| `antigravity` | `~/.gemini/antigravity/mcp_config.json` |

### Partial install (one daemon only)

```bash
./mcphub.exe install --server serena --daemon codex
```

Creates only the `codex` daemon (port 9122), applies only the `codex-cli` client binding, skips weekly refresh. Useful when trying it out on a single client first.

## Per-client notes

### Claude Code

Writes to `~/.claude.json` (user scope) — the single-file config at your home directory, not `~/.claude/settings.json` (that file holds UI preferences and is ignored for MCP).

HTTP entry shape:
```json
"mcpServers": {
  "serena": {
    "type": "http",
    "url": "http://localhost:9121/mcp"
  }
}
```

**If you had Claude Code open before `install`, restart the Claude session.** Claude reads the MCP list at session start and caches it; `claude mcp get serena` will show Connected immediately, but the current chat session will not see `serena` tools until you start a fresh one.

### Codex CLI

Writes to `~/.codex/config.toml`:
```toml
[mcp_servers.serena]
startup_timeout_sec = 10.0
url = 'http://localhost:9122/mcp'
```

Same session-cache caveat as Claude: restart the Codex CLI after install for its agent to pick up the new MCP. `codex exec` always starts a fresh session, so experiments via `codex exec "use find_symbol..."` bypass the caching issue.

### Cursor

Writes to `~/.cursor/mcp.json`:

```json
"mcpServers": {
  "serena": {
    "type": "http",
    "url": "http://localhost:9121/mcp"
  }
}
```

Cursor is opt-in — pass `--clients cursor` (or `--all-clients`) to include it.
If Cursor has never created `~/.cursor/` on this machine, install reports it as
not installed and skips it; open Cursor once or create the directory, then
rerun install with `--clients cursor`.

### VS Code

VS Code is opt-in via `--clients vscode` or `--all-clients`. The installer
writes the user-profile MCP config:

| OS | Default path |
|---|---|
| Windows | `%APPDATA%\Code\User\mcp.json` |
| macOS | `~/Library/Application Support/Code/User/mcp.json` |
| Linux | `$XDG_CONFIG_HOME/Code/User/mcp.json` or `~/.config/Code/User/mcp.json` |

Entry shape:

```json
"servers": {
  "serena": {
    "type": "http",
    "url": "http://localhost:9121/mcp"
  }
}
```

VS Code also supports workspace `.vscode/mcp.json`; this preview install path
intentionally writes the user profile. Workspace import/JSON5 compatibility is
tracked as follow-up work.

### Gemini CLI

Gemini CLI is opt-in via `--clients gemini-cli` or `--all-clients`.

Writes to `~/.gemini/settings.json`:
```json
"mcpServers": {
  "serena": {
    "url": "http://localhost:9121/mcp",
    "type": "http",
    "timeout": 10000
  }
}
```

Namespace for Serena tools inside a Gemini prompt is `mcp_serena_*` (single underscore), not `mcp__serena__*` (double underscore) as in Claude/Codex. Example:
```bash
gemini -p "use mcp_serena_find_symbol with name_path=main" -m gemini-2.5-flash --yolo
```

### Qwen Code CLI

Qwen Code CLI is opt-in via `--clients qwen-cli` or `--all-clients`.

Writes to `~/.qwen/settings.json`:

```json
"mcpServers": {
  "serena": {
    "httpUrl": "http://localhost:9121/mcp",
    "timeout": 10000
  }
}
```

### Antigravity (Cascade)

Antigravity is opt-in via `--clients antigravity` or `--all-clients`.

Antigravity's Cascade agent silently drops any `mcp_config.json` entry pointing at a loopback HTTP URL. `mcp-local-hub` works around this by writing a **stdio relay** entry instead:

```json
"serena": {
  "command": "<absolute-path-to>\\mcphub.exe",
  "args": ["relay", "--server", "serena", "--daemon", "claude"],
  "disabled": false
}
```

`<absolute-path-to>` is filled in by `mcphub install` using `os.Executable()` — whatever absolute path points at the `mcphub.exe` that ran the install. If you move the binary afterwards, re-run `mcphub install --server serena` so the entry is rewritten with the new path.

Cascade spawns `mcphub.exe relay` as a normal stdio subprocess. The relay translates JSON-RPC between stdin/stdout and the shared HTTP daemon on port 9121. No extra Serena process per Antigravity session — it shares the same `claude` context daemon as Claude Code, Cursor, VS Code, Gemini CLI, and Qwen CLI.

**After install, restart Antigravity gracefully** for Cascade to pick up the
new entry: use the application's Exit/Quit action, confirm its window and tray
icon close, then launch it normally. If the application is unresponsive, inspect
its executable path and command line in Task Manager and terminate only the
single verified Antigravity UI PID; never kill every matching process by name.

The relay path remains the deterministic canonical `~/.local/bin/mcphub.exe`. Use `setup` to establish it on a fresh host; use the admitted managed `mcphub upgrade` transaction for subsequent binary changes. Client entries keep the same path and need no rewrite.

## Manifest resolution model

Shipped manifests live under `servers/<name>/manifest.yaml` in the source tree and are embedded into `mcphub.exe` at build time via `//go:embed`. The canonical installed binary at `~/.local/bin/mcphub.exe` resolves manifests from its embedded FS first; CLI commands (`manifest list`, `install`, `scan`, `migrate`, `status`, `relay`) all see the same 16 shipped manifests regardless of the invocation's cwd. Fifteen are global install targets; `mcp-language-server` is workspace-scoped. Dev flow: a newly-added `servers/<name>/manifest.yaml` that has not yet been compiled into the binary is still picked up from disk via a secondary lookup under `defaultManifestDir()` — useful for editing a manifest and immediately testing with `./bin/mcphub.exe manifest get <name>` without a full build cycle.

Write operations (`manifest create` / `edit` / `delete`) still write to disk only — the embedded FS is immutable at runtime.

## Per-server notes (beyond serena)

Phase 2 added 6 global daemons. Each has its own manifest in `servers/<name>/manifest.yaml`.

### memory (port 9123)

Runs `npx -y @modelcontextprotocol/server-memory@2.2.2`. Memory requires Node.js 24+
on the PATH used to launch the provider. Check `node --version` there and
upgrade that runtime before enabling Memory if needed. This does not change
Hub's own Node.js requirement. Stores data at
`${HOME}/.local/share/mcp-memory/memory.jsonl` by default. Override the
`MEMORY_FILE_PATH` env var in the manifest (or export it in the shell
that launches `mcphub install`) to relocate. This is the critical
daemon — previously each client spawned its own memory server, causing
concurrent writes to the same JSONL file (data race). The shared
daemon serializes all writes through one subprocess.

### sequential-thinking (port 9124)

Runs `npx -y @modelcontextprotocol/server-sequential-thinking`. Stateless
reasoning helper. No env needed.

### wolfram (port 9132)

Runs `node ${HOME}/.local/mcp-servers/wolframalpha-llm-mcp/build/index.js`.
Clone the Wolfram LLM MCP server into that location and build it:
```bash
mkdir -p ~/.local/mcp-servers
git clone https://github.com/SecretiveShell/MCP-wolfram-alpha.git \
    ~/.local/mcp-servers/wolframalpha-llm-mcp
cd ~/.local/mcp-servers/wolframalpha-llm-mcp
npm install && npm run build
```
`WOLFRAM_LLM_APP_ID` is stored in the encrypted vault:

```bash
mcphub secrets set wolfram_app_id            # interactive prompt (no echo)
# or, for scripts:
printf '%s' "$WOLFRAM_APP_ID" | mcphub secrets set wolfram_app_id --from-stdin
```

### godbolt (port 9126)

Embedded in `mcphub.exe` — no external dependency. Manifest runs `mcphub godbolt` as the daemon command. Proxies the Godbolt Compiler Explorer API at godbolt.org.

**Tools:**
- `compile_code` — compile a single-file source via the chosen compiler. Returns JSON with separate `asm[]`, `stdout[]`, `stderr[]`, optional `execResult` (when `filters.execute=true`), and optional `optOutput[]` (when `filters.optOutput=true` — structured LLVM optimization remarks).
- `compile_cmake` — same as compile_code but for CMake projects.
- `format_code` — run source through a godbolt-hosted formatter (clang-format, rustfmt, gofmt, etc.).

**Tool options (for compile_code / compile_cmake):**
- `user_arguments` — compiler flags as a single string (e.g. `"-O3 -march=x86-64-v3"`).
- `files` — additional source files (array of `{filename, contents}`).
- `libraries` — godbolt-hosted libraries to link (array of `{id, version}`, list via `resource://libraries/{language_id}`).
- `filters` — godbolt filter flags (object). Most useful: `execute: true` (run binary), `optOutput: true` (LLVM opt remarks), `intel: true` (Intel asm syntax).
- `execute_parameters` — stdin + args for execute mode (object: `{stdin: string, args: [string]}`).
- `tools` — godbolt-hosted tools that operate on the compile result (array of `{id, args}`). Killer use cases: `llvm-mcatrunk` for cycle-accurate throughput/port-pressure analysis, `pahole` for struct layout / cacheline packing. Not for clang-tidy/cppcheck/iwyu — those belong in a separate MCP wrapped around local binaries.

**Resources:**
- `resource://languages` — supported languages.
- `resource://compilers/{language_id}` — compilers for a language.
- `resource://libraries/{language_id}` — available libraries with versions.
- `resource://formats` — available formatters.
- `resource://asm/{instruction_set}/{opcode}` — documentation for a single asm instruction.
- `resource://popularArguments/{compiler_id}` — popular flag combinations for a compiler (discoverability for unfamiliar toolchains).
- `resource://version` — godbolt.org instance version.

**Performance-review workflow examples:**

*1. Optimization remarks — did the loop vectorize?*

```
compile_code(
  compiler_id="gcc-13.2",
  source="<hot loop>",
  user_arguments="-O3 -march=x86-64-v3 -Rpass-missed=vector",
  filters={"optOutput": true, "intel": true}
)
```

Response contains `optOutput[]` with structured remarks like `{Name: "loop-vectorize", Function: "hot_loop", Args: [{String: "loop not vectorized: unsafe dependency"}]}` — no more guessing why SIMD didn't kick in.

*2. Execute with stdin to verify correctness*

Add `filters={"execute": true}` and `execute_parameters={"stdin": "input..."}` to run the compiled binary with a specific input in the same call; the response gains an `execResult` object with `stdout[]`, `stderr[]`, and exit `code`.

*3. Cycle-accurate throughput analysis with llvm-mca*

```
compile_code(
  compiler_id="clang-17",
  source="<hot loop>",
  user_arguments="-O3 -march=skylake",
  tools=[{"id": "llvm-mcatrunk", "args": "-mcpu=skylake -timeline"}]
)
```

Response gains a `tools[]` field with per-tool output — llvm-mca reports IPC, uOps/cycle, Block RThroughput, and resource-pressure tables per port. Move from "it vectorized" to "the bottleneck is port 5 at 2.5 uOps/cycle".

*4. Struct layout audit with pahole*

```
compile_code(
  compiler_id="gcc-13.2",
  source="struct Foo { ... };",
  user_arguments="-g -O2",
  tools=[{"id": "pahole", "args": ""}]
)
```

pahole output shows padding holes, cacheline boundaries, member ordering — the bread and butter of data-oriented perf work.

The Go rewrite lives in `internal/godbolt/` and can also be built as a standalone binary — see *Standalone binaries* below.

### paper-search-mcp (port 9127)

Runs `uvx --from paper-search-mcp==0.1.4 --with fastmcp==3.4.7 --with mcp==1.29.0 python -m paper_search_mcp.server`.
Requires `uvx`. `PAPER_SEARCH_MCP_UNPAYWALL_EMAIL` is stored in the vault:

```bash
mcphub secrets set unpaywall_email            # interactive prompt
# or, for scripts:
printf '%s' "$UNPAYWALL_EMAIL" | mcphub secrets set unpaywall_email --from-stdin
```

First install may take ~30s as `uvx` downloads `paper-search-mcp`.

### time (port 9128)

Runs `npx -y @mcpcentral/mcp-time`. Trivial, stateless.

### gdb (port 9129)

Runs `uv run --directory ${HOME}/.local/mcp-servers/GDB-MCP python server.py`.
Multi-debugger MCP server (gdb + lldb submodules) with built-in session
management — one daemon serves N concurrent debug sessions identified
by `session_id`. Clone the project at that path:
```bash
git clone https://github.com/pansila/GDB-MCP.git \
    ~/.local/mcp-servers/GDB-MCP
```
Requires `uv` on PATH.

### lldb (port 9130)

Embedded in `mcphub.exe`. LLDB has its own MCP server implementation
but it speaks MCP over a raw TCP socket (`protocol-server start MCP
listen://host:port`), not stdio. The manifest runs `mcphub lldb-bridge
localhost:47000` which:

1. Connects to an LLDB instance already listening on :47000, or
2. Spawns `lldb.exe` (path: `--lldb-path`, defaults to
   `C:\msys64\ucrt64\bin\lldb.exe` on Windows) and waits for it to bind
   :47000, then
3. Forwards stdio↔TCP in both directions until either side closes.

When the stdio-bridge transport in mcphub HTTP-multiplexes this daemon,
multiple Claude / Codex sessions share one LLDB instance — LLDB's
protocol-server itself can only service one TCP client at a time, so
per-session bridges would race. Auto-spawned LLDB is terminated cleanly
on daemon exit. The bridge lives in `internal/lldb/` and can also be
built as a standalone binary — see *Standalone binaries* below.

### perftools (port 9131)

Embedded in `mcphub.exe` — no external dependency beyond what MSYS2/ucrt64 already provides. Manifest runs `mcphub perftools` as the daemon command. Wraps three always-on local analysis tools plus an opt-in benchmarker (`hyperfine`, see below). All operate on the user's **real** build output (post-LTO/PGO/linker-inlining) instead of godbolt's single-file sandbox compile.

**Tools:**

- `clang_tidy` — run clang-tidy with a checks filter against files in a project with a `compile_commands.json`. Returns structured JSON `{diagnostics[{file, line, column, severity, check, message}], raw_stderr, exit_code}`. Catches the dozens of `performance-*` and `bugprone-*` checks that need real build context (transitive includes, preprocessor state, platform macros).
- `hyperfine` — **disabled by default** (opt-in; see "Opting into hyperfine" below). When enabled, benchmarks one or more shell commands with statistical rigor (warmup, outlier detection, min/max runs). Returns hyperfine's `--export-json` verbatim: `{results[{command, mean, stddev, median, min, max, user, system, times[]}]}`. For 2+ commands hyperfine also computes pairwise ratios. Use this to answer "is variant A actually faster than B?" with sub-percent precision.
- `llvm_objdump` — disassemble a function/section of the user's REAL binary (post-LTO/PGO/linker-inlining). Supports Intel/AT&T syntax, source interleave, symbol filtering. Unique vs godbolt: godbolt is compile-only/sandbox/single-file — `llvm_objdump` shows what's in the `.exe` after your whole build pipeline.
- `iwyu` — run include-what-you-use on a source file. Returns per-file `{add[], remove[], full_list[]}` include suggestions plus raw output. Shaves compile time by trimming unused transitive includes.

**Resource:**

- `resource://tools` — JSON catalog of the tools **advertised by this daemon**: the three always-on analyzers (`clang-tidy`, `llvm-objdump`, `include-what-you-use`) when their binary is present, plus `hyperfine` only when the opt-in gate is open (see below). Each entry carries the detected version probed once at startup via `exec.LookPath` + `<bin> --version`. Lets MCP clients skip tools that would fail rather than guessing.

**Prerequisites (tools on PATH):**

On the MSYS2/ucrt64 stack, install via `pacman`:

```powershell
pacman -S mingw-w64-ucrt-x86_64-clang-tools-extra    # clang-tidy
pacman -S mingw-w64-ucrt-x86_64-hyperfine            # hyperfine
pacman -S mingw-w64-ucrt-x86_64-llvm                 # llvm-objdump
pacman -S mingw-w64-ucrt-x86_64-include-what-you-use # include-what-you-use
```

Then make sure `C:\msys64\ucrt64\bin` is on PATH for the mcphub scheduler task. `mcphub perftools` checks at startup and advertises missing tools via `resource://tools` — the server starts regardless; per-tool calls surface a clean "X not installed" error.

**Opting into hyperfine (default: disabled):**

`hyperfine` executes arbitrary shell commands supplied by the MCP client — that's exactly its benchmark contract, but the same surface is a remote-code-execution path for any client that can reach the perftools daemon. To keep reinstall and first-setup safe by default, `hyperfine` is **unregistered** unless you opt in explicitly.

To enable it, set the environment variable

```
MCP_LOCAL_HUB_ENABLE_UNSAFE_HYPERFINE=1
```

on the **process that runs `mcphub perftools`**, i.e. the user account that owns the scheduler task `mcp-local-hub-perftools-default`. On Windows the simplest route is a persistent user-level env var:

```powershell
# PowerShell (sets HKCU so the scheduler-launched process inherits it at next logon):
[Environment]::SetEnvironmentVariable("MCP_LOCAL_HUB_ENABLE_UNSAFE_HYPERFINE", "1", "User")

# Or via cmd/setx equivalent:
setx MCP_LOCAL_HUB_ENABLE_UNSAFE_HYPERFINE 1
```

Log out and back in (or restart the scheduler task) so the daemon picks it up.

Any value other than the literal string `"1"` (including absent, `"true"`, `"yes"`, `"0"`, or trailing whitespace) keeps the gate closed. When closed:

- the tool is **not registered** — `tools/call hyperfine` returns method-not-found from the SDK layer as if the tool never existed
- `resource://tools` and `list_tools` both **hide** `hyperfine` — the "check availability, then call" contract stays consistent ("advertised ⇒ callable")

To confirm the gate state:

```
resource://tools
→ clang-tidy / llvm-objdump / include-what-you-use present; hyperfine absent  (gate closed)
→ all tools listed                                                            (gate open)
```

**The complete perf loop in one chat:**

```text
clang_tidy(files=["src/hot.cpp"], project_root="/path/to/repo",
           checks="performance-*")
  → finds: performance-unnecessary-value-param on foo's std::string arg

<edit to pass by const-ref>

compile_code(compiler_id="gcc-13.2", source=..., filters={optOutput: true})
  → godbolt check: vectorized, no spurious copies

<rebuild via user's cmake>

hyperfine(commands=["./build-old/mybin", "./build-new/mybin"],
          warmup=3, min_runs=10)
  → new is 1.28× faster (±0.4%)

llvm_objdump(binary="./build-new/mybin", project_root=".", function="hot_loop")
  → confirm LTO-linked final output still retains the vectorization
```

The Go implementation lives in `internal/perftools/` and can also be built as a standalone binary — see *Standalone binaries* below.

### Standalone binaries (optional)

Three of the bundled servers — `godbolt`, `lldb-bridge`, and `perftools` — live inside
`mcphub.exe` but can also be built as independent binaries for users
who want them without the full hub:

```bash
go build -o godbolt.exe ./cmd/godbolt
go build -o lldb-bridge.exe ./cmd/lldb-bridge
go build -o perftools.exe ./cmd/perftools
```

Each is a thin entry point (`cmd/<name>/main.go`) that imports the same
library package the hub uses (`internal/godbolt`, `internal/lldb`, `internal/perftools`), so
there is zero code duplication between the embedded and standalone
shapes. Behavior is identical to `mcphub godbolt` / `mcphub lldb-bridge` / `mcphub perftools`
— the binaries just skip the hub's scheduler/multiplexer.

When to use standalone binaries:

- You want a compiler-explorer stdio MCP server in another tool that
  doesn't need mcphub.
- You want to run the LLDB bridge from a custom script or a non-Windows
  host where the hub's Task-Scheduler integration is not available.
- You want the perf-analysis toolbox (clang-tidy / hyperfine / llvm-objdump / iwyu) inline in a tool that doesn't need mcphub, provided the underlying binaries are on PATH.

Manifests can target either shape — switch `command: mcphub` to
`command: godbolt` / `command: lldb-bridge` / `command: perftools` if the standalone
binary is on `PATH`.

### context7 (no daemon)

Available at `https://mcp.context7.com/mcp` as a remote HTTPS endpoint.
Codex CLI, Gemini CLI, Antigravity, Cursor, VS Code, and Qwen may have their
own preferred registry or built-in setup for this kind of remote entry.
For Claude Code, add it manually:

```bash
claude mcp add --transport http context7 https://mcp.context7.com/mcp
```

## Uninstall & rollback

```bash
# Remove scheduler tasks and client entries
./mcphub.exe uninstall --server serena

# Restore client configs from the latest backup (pre-install state)
./mcphub.exe rollback
```

Backups are named `<config>.bak-mcp-local-hub-YYYYMMDD-HHMMSS` and live next to each client config. Uninstall does NOT delete them — keep as long as you want or clean up manually.

### Install-time atomicity

`install --server X` freezes a mutation plan, persists supervisor-owned daemon intent, backs up and updates selected client entries, and asks the supervisor to reconcile the new target. Receipt-backed compensation removes only side effects committed by that invocation; backups remain available for explicit client-config rollback.

The command fails loudly when mutation settlement or readiness cannot be proven. Inspect `mcphub status`; if the target remains partial, run `uninstall --server X` and then repeat the install.

`uninstall` settles the supervisor-owned target before removing its ownership
state. If a port remains bound, inspect `mcphub status` and exact process
identity before cleanup; never kill Python or Node processes by broad name.

## Secrets

For servers that need API keys (wolfram, paper-search-mcp, any OAuth-bearer server):

```bash
./bin/mcphub.exe secrets init                         # generate .age-key + empty secrets.age
./bin/mcphub.exe secrets set WOLFRAM_APP_ID           # interactive prompt
# scripted: printf '%s' "$VAL" | ./bin/mcphub.exe secrets set WOLFRAM_APP_ID --from-stdin
./bin/mcphub.exe secrets list                         # shows keys, not values
./bin/mcphub.exe secrets get WOLFRAM_APP_ID           # copies to clipboard by default
./bin/mcphub.exe secrets get WOLFRAM_APP_ID --show    # prints to stdout
./bin/mcphub.exe secrets edit                         # open decrypted vault in $EDITOR
./bin/mcphub.exe secrets migrate --from-client codex-cli   # scan existing config for API keys, interactively import
```

### Where the secret files live

Both files live in the per-user data directory, **independent of where the repo or mcphub.exe is installed**:

| OS | Path |
|---|---|
| Windows | `%LOCALAPPDATA%\mcp-local-hub\` — typically `C:\Users\<you>\AppData\Local\mcp-local-hub\` |
| Linux | `$XDG_DATA_HOME/mcp-local-hub/` — default `~/.local/share/mcp-local-hub/` |
| macOS | `~/Library/Application Support/mcp-local-hub/` |

Two files are stored there:

- `.age-key` — private identity file, ~75 bytes. **Never commit, never email in plaintext.** Treat like an SSH private key.
- `secrets.age` — encrypted vault containing your actual secret values. Opaque ciphertext without `.age-key`.

### Transferring to another machine

1. Install `mcp-local-hub` on the new machine (clone + `./build.sh`)
2. Copy both files from the old machine's data dir to the new machine's data dir (path from the table above):
   - Through a password manager (Bitwarden secure notes, 1Password, etc.)
   - Through an encrypted USB stick
   - Through `scp` / `rsync` / `rclone` with a trusted transport
   - Through a **private** GitHub repository (public repos with `.age-key` is a critical leak)
3. Run `./bin/mcphub.exe secrets list` on the new machine — should print your keys without error. If it errors with "failed to decrypt", the `.age-key` or `secrets.age` didn't copy correctly.

### Manifest env references use prefixes

- `secret:KEY` — look up in encrypted vault
- `file:KEY` — look up in `config.local.yaml` (gitignored)
- `$VAR` — read OS environment variable
- anything else — literal value

### Backup

Losing `.age-key` means the vault is unreadable — there is no recovery path. Keep at least one copy outside the primary machine (password manager is ideal).

## Troubleshooting

### `port 9121 already in use`

Preflight caught another listener on the port Serena wants. Either:
- Another managed Serena instance is running: use `mcphub stop --server serena`
  or the matching uninstall/restart lifecycle command. For an unmanaged stale
  listener, resolve the port's owning PID, inspect that PID's executable path,
  command line, parent, and Serena workspace, then terminate only that exact
  verified PID. Never stop every Python/uvx process by name.
- A different local service is using 9121 — change the port in `servers/serena/manifest.yaml` and re-install

### `command "uvx" not found on PATH`

Install `uv` (see Prerequisites). Restart your shell afterwards so `PATH` picks up the new binary.

### `error: create task ...: schtasks /Create: exit status 1`

If the error mentions a specific XML element (`(N,M):ElementName:`), it's a schema violation in `scheduler_windows.go`. Please file an issue with the exact message — both known XML bugs (`RestartInterval` flat, `WeeklyTrigger` direct child) are already fixed, any new one would be a regression or Windows version difference.

### Serena installs but client doesn't see it

- Did you restart the client session? Many MCP clients cache the MCP list at startup; see per-client notes above.
- Is port 9121 / 9122 actually listening? `powershell "Get-NetTCPConnection -LocalPort 9121"`
- Does `<client> mcp get serena` report Connected? If yes but tools aren't used, it's a prompt-interpretation issue — try `"use mcp__serena__find_symbol with name=main"` instead of `"use serena find_symbol"`.

### Antigravity's `RefreshMcpServers: loading already in progress` loop

This is an Antigravity refresh failure, not a reason to kill every matching
process. Close Antigravity through its Exit/Quit action and relaunch it normally.
If it cannot close, verify the exact UI PID by executable path and command line,
then terminate only that PID; preserve relay, MCP daemon, and unrelated editor
processes.

### Logs

Daemon output lives in `%LOCALAPPDATA%\mcp-local-hub\logs\<server>-<daemon>.log`. Rotates at 10 MB, keeps the last 5 rotations.

Scheduler view: `%SystemRoot%\System32\Tasks\mcp-local-hub-*` are the XML task definitions; `taskschd.msc` opens the GUI.

## Next steps

- Read [docs/phase-1-verification.md](docs/phase-1-verification.md) for the full live-test matrix and the nine post-plan fixes applied during real testing.
- Read [docs/superpowers/specs/2026-04-16-mcp-local-hub-design.md](docs/superpowers/specs/2026-04-16-mcp-local-hub-design.md) for the architectural rationale (global vs workspace-scoped daemons, port pool allocation, transport choice, secrets handling).
- If you want to add a new MCP server beyond Serena, copy `servers/serena/manifest.yaml` to `servers/<your-server>/manifest.yaml`, adjust fields, then `mcphub install --server <your-server>`. Port must be in 9121–9139 (global range) or 9200–9299 (workspace-scoped) and registered in `configs/ports.yaml`.

## Terms and Abbreviations

- `CLI`: Command-Line Interface; `mcphub.exe` and external clients such as
  Claude Code, Codex CLI, and Qwen Code CLI.
- `MCP`: Model Context Protocol; the protocol used by the managed clients and
  servers.
- `Qwen Code CLI`: Qwen command-line agent client; opt-in install target.
- `VS Code`: Visual Studio Code; opt-in install target through the user-profile
  `mcp.json`.
