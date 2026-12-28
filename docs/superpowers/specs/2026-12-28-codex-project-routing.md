# Codex project routing

`mcphub workspace codex-profile` prepares a Codex project configuration for one existing workspace. Codex uses it to route CBuild and language server calls automatically when it runs in that project. Two checkouts with the same directory name can use the same tool names and reach different workspaces.

## Profile creation

The command is read-only by default. `--apply` creates `.codex/config.toml` only when the file is absent. An identical profile is a successful no-op. A different file, including an empty one, is preserved and the command reports a conflict. The command uses existing workspace registrations and leaves Codex project trust and user configuration to their owners.

A profile uses the following endpoints on the existing Hub loopback listeners.

| Tool | Project endpoint |
| --- | --- |
| CBuild | `/mcp/project/{selector}` |
| Language server | `/lsp/{language}/mcp/project/{selector}` |

A selector is a 64-character lowercase hexadecimal value. Its prefix narrows lookup by canonical path, and the remainder binds the full path identity to the physical directory identity. Regular edits inside the directory leave the selector valid. The physical identity includes the native directory identifier and creation time. If the filesystem cannot provide the required identity, the Hub refuses the binding. A changed path or identity requires a new selector. The selector carries routing information. Access remains subject to the existing loopback and registration checks.

## Request handling

The Hub resolves the selector through the existing read-only workspace registry. Language server routing requires an exact language registration. CBuild can use a project registered for several languages when those rows identify the same root. A malformed selector, an unavailable registry, a missing or replaced root, and ambiguous or conflicting registrations are refusals. The Hub does not register or trust a project as a consequence of a tool request.

The selected route and root belong to the existing HTTP session from initialization through close. A request using a mismatched endpoint or session is refused. Closing one session releases its association with the root while other sessions keep theirs. A delayed response cannot restore a closed association.

CBuild uses the selected root when the caller omits `working_dir` and refuses an explicit directory that resolves elsewhere before forwarding the call. Scoped sessions share the current CBuild process, project operation locks, and configure state. Language server calls resolve relative paths from the selected root, use that root for pathless calls, and refuse paths that resolve to another workspace, including mixed-workspace requests.

The language proxy checks the selected directory identity and language again at the receiving port. The scoped route requires a matching proxy build. Older proxies must reject the private handoff before starting a backend.

CBuild retains one pending slot for an admitted operation if the HTTP waiter disconnects. Its owning session can still cancel that operation. A stale session is limited to cancellation and cleanup. Closing the session removes cancellation authority. The child reply or host shutdown releases the pending slot.

## Compatibility and removal

The existing unscoped URLs and standalone CBuild launch-directory default remain available. Existing registrations and global client settings require no migration. The project endpoint limits which root a call can select. CMake and its scripts still run with their existing permissions. The routing check provides no filesystem sandbox or guarantee against filesystem changes after admission.

To retire a profile, close its Codex sessions and remove its project entries from `.codex/config.toml`. An unmodified file created solely for this profile can be removed. Keep other settings if the file has since been edited. To adopt a new selector after moving or replacing a directory, use the normal registration workflow and update the project entries. Profile removal leaves the shared Hub listeners and workspace registrations available.

## Terms and Abbreviations

- **CBuild** is the Hub service for CMake build and test operations.
- **LSP** is the Language Server Protocol.
- **MCP** is the Model Context Protocol that connects Codex to the tools.
