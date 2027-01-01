# Codex project routing

Project-scoped CBuild and language server endpoints let MCP clients select one registered workspace. Two checkouts with the same directory name can use the same tool names and reach different workspaces. The client needs a project configuration pointing at the URLs for its own checkout.

## Endpoint discovery and client configuration

Use `mcphub workspace endpoints` to get JSON URLs for ready Hub listeners. Configure those URLs at the project level in a client that supports HTTP MCP endpoints. Discovery runs headlessly, reads the Hub registry and Supervisor status, and leaves client configuration, registration, and service state untouched. The result is a point-in-time observation of the shared listeners. A language backend may still start on the first tool call and can fail then if its executable is missing.

For Codex, `mcphub workspace codex-profile` prints TOML for CBuild and all registered languages by default. Both commands resolve the nearest project first, then apply any repeated `--language` filters within that project. A nested project never borrows a parent registration just because a language is missing. It can use configured or explicitly supplied ports to prepare a profile before startup. With `--apply`, it creates the project's `.codex/config.toml` when absent. Identical contents succeed without a write. Different contents, including an empty file, are preserved and reported as a conflict. If the file already contains settings, review the generated TOML and update the project entries yourself. Load the configuration from a trusted Codex project. See the [CLI reference](../../cli-reference.md#project-endpoints-and-codex-profiles) for command flags.

Both commands use the following paths on the Hub's loopback listeners.

| Tool | Project endpoint |
| --- | --- |
| CBuild | `/mcp/project/{selector}` |
| Language server | `/lsp/{language}/mcp/project/{selector}` |

A selector is a 64-character lowercase hexadecimal value. Its prefix narrows lookup by canonical path, and the remainder binds the full path identity to the physical directory identity. Regular edits inside the directory leave the selector valid. The physical identity includes the native directory identifier and creation time. If the filesystem cannot provide the required identity, the Hub refuses the binding. A changed path or identity requires a new selector. The selector carries routing information. Access remains subject to the existing loopback and registration checks.

## Request handling

An explicit language server registration records the selector after the lazy proxy is ready. The Hub resolves the selector against that stored binding in the workspace registry and checks the physical directory again. Language server routing requires an exact language registration. CBuild can use a project registered for several languages when the verified rows identify the same root. A malformed selector, an unavailable registry, a missing or replaced root, and ambiguous or conflicting registrations are refusals. The Hub does not register or trust a project as a consequence of a tool request.

The selected route and root belong to the existing HTTP session from initialization through close. A request using a mismatched endpoint or session is refused. Closing one session releases its association with the root while other sessions keep theirs. A delayed response cannot restore a closed association.

CBuild uses the selected root when the caller omits `working_dir` and refuses an explicit directory that resolves elsewhere before forwarding the call. Scoped sessions share the current CBuild process, project operation locks, and configure state. Language server calls resolve relative paths from the selected root, use that root for pathless calls, and refuse paths that resolve to another workspace, including mixed-workspace requests.

The language proxy checks the selected directory identity and language again at the receiving port. The scoped route requires a matching proxy build. Older proxies must reject the private handoff before starting a backend.

CBuild retains one pending slot for an admitted operation if the HTTP waiter disconnects. Its owning session can still cancel that operation. A stale session is limited to cancellation and cleanup. Closing the session removes cancellation authority. The child reply or host shutdown releases the pending slot.

## Compatibility and removal

The existing unscoped URLs and standalone CBuild launch-directory default remain available. Existing path-only registrations, including ones created by automatic language server registration, can continue serving unscoped routes. To use them with project URLs, explicitly unregister each affected language with `mcphub unregister <workspace> <language>`, then register it again with `mcphub register <workspace> <language>`. Use a Hub build and workspace proxy that support project routing. The registration commands manage the proxy, the registry row, and the associated managed client entries. On filesystems that lack the required directory identity, unscoped routing remains available.

After a project directory moves or is replaced, unregister the stale rows using the previously registered path, register the intended directory, then refresh the project URLs in each affected client. A Codex profile can be previewed again and the affected entries updated in place. Global client configuration is outside the project profile workflow. CMake and its scripts still run with their existing permissions. The routing check selects the project root and provides no filesystem sandbox or guarantee against filesystem changes after admission.

To retire a Codex profile, close its sessions and remove its project entries from `.codex/config.toml`. An unmodified file created solely for this profile can be removed. Keep other settings if the file has since been edited. Profile removal leaves the shared Hub listeners and workspace registrations available.

## Terms and Abbreviations

- **CBuild** is the Hub service for CMake build and test operations.
- **LSP** is the Language Server Protocol.
- **MCP** is the Model Context Protocol that connects Codex to the tools.
