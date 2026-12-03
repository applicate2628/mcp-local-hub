package clients

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MCPEntry describes one MCP server entry in a client's config.
// The hub uses this to add/update/remove entries idempotently.
//
// Most adapters consume the URL directly (clients that speak HTTP MCP
// natively). Adapters for stdio-only clients — currently only Antigravity —
// consume the RelayServer/RelayDaemon/RelayExePath triple instead and
// write a 'command'+'args' entry invoking `mcphub.exe relay`. Install.go
// populates all fields so individual adapters ignore what they don't need.
type MCPEntry struct {
	Name    string            // server name, e.g., "serena"
	URL     string            // full URL, e.g., "http://localhost:9121/mcp"
	Headers map[string]string // optional HTTP headers
	Env     map[string]string // only used by stdio entries (for rollback); URL entries leave this nil
	// ToolTimeoutSec is the optional per-client MCP tool-call timeout. Zero
	// preserves each adapter's historical serialized shape.
	ToolTimeoutSec int

	// Relay-based stdio adapters (Antigravity): these three fields identify
	// the manifest lookup the stdio client should perform when it spawns
	// mcphub.exe relay as its child process.
	RelayServer  string // server name in manifest, e.g., "serena"
	RelayDaemon  string // daemon name within that manifest, e.g., "claude"
	RelayExePath string // absolute path to mcphub.exe (from os.Executable() at install time)

	// RelayURL, when non-empty, makes the relay-based stdio adapter
	// (Antigravity) emit a direct `relay --url <RelayURL>` invocation
	// instead of the manifest-lookup `relay --server <s> --daemon <d>`
	// form. The relay's --url escape hatch is mutually exclusive with
	// --server/--daemon (see internal/cli/relay.go resolveRelayURL), so
	// the adapter emits ONLY --url when this is set. Used by the serena
	// dynamic-pool client-reconcile to point the Antigravity relay at the
	// constant /serena/mcp router endpoint (which has no per-daemon
	// manifest port to resolve), per the descriptor-proxy design §5.
	// Empty preserves the legacy --server/--daemon behavior for every
	// existing caller.
	RelayURL string

	// Raw, when non-nil, carries an adapter's verbatim on-disk entry value
	// (the parsed JSON/TOML map under the server's name) so an entry shape the
	// lean MCPEntry CANNOT represent — currently MiMoCode/OpenCode LOCAL entries
	// (type:"local", `command` as an ARRAY, env under `environment`) and
	// same-shape disabled/rich remote entries — survives a GetEntry → AddEntry
	// rollback round-trip byte-identical instead of being projected onto a lossy
	// {URL,Headers} shape (which would rewrite the operator's local entry as a
	// broken `url:""` remote) or skipped entirely (which makes the install
	// rollback's nil-prior else-branch RemoveEntry DELETE the operator's
	// original entry).
	//
	// CONTRACT: Raw is ADDITIVE and defaults nil. The hub's normal install path
	// (install.go / register.go) builds MCPEntry WITHOUT Raw, so every adapter
	// that ignores Raw is byte-unchanged. MiMoCode/OpenCode read it: GetEntry sets
	// Raw for non-representable entries; AddEntry, when Raw != nil, writes Raw
	// verbatim and IGNORES URL/Headers (Raw wins). For clean URL entries these
	// adapters leave Raw nil and return {URL,Headers} as before, so the normal
	// hub-install/restore polarity is unchanged.
	Raw map[string]any

	// SourceBelowWriteTarget, when true, marks that this entry was projected by a
	// MULTI-LAYER adapter (currently only MiMoCode) from a layer the hub never
	// writes and never clobbered — i.e. STRICTLY BELOW the write target
	// (config.json) or the ~/.claude.json mcpServers IMPORT (skip-if-name-exists,
	// also never hub-written). It exists so GetEntry can report read-membership
	// (return a NON-nil entry so discovery/idempotency callers see the server as
	// present) while still telling the install/register ROLLBACK path NOT to copy
	// this entry UP into the hub's write target — which for an import-sourced prior
	// would leak ~/.claude.json credentials into mimocode.json and shadow the
	// operator's import forever (bot PR #420 r14 finding 1).
	//
	// CONTRACT: SourceBelowWriteTarget is ADDITIVE and defaults FALSE =
	// "writable at/above the write target ⇒ copy-up on rollback is correct" — the
	// historical behavior of EVERY adapter. Only MiMoCode's GetEntry sets it true;
	// every other adapter leaves it zero, so their rollback polarity
	// (AddEntry(*prior) when prior != nil) is byte-unchanged. The 3 rollback sites
	// (install.go, register.go, register_supervisor.go) are the ONLY consumers; the
	// read-membership GetEntry callers ignore it.
	SourceBelowWriteTarget bool

	// Disabled, when true, marks that this entry is present in the client config
	// but in a DISABLED state the client will NOT load (currently
	// MiMoCode/OpenCode's `enabled:false`). It exists so a read-membership
	// consumer can keep SEEING
	// the entry (GetEntry returns a non-nil entry so discovery/idempotency/rollback
	// callers behave) while GATING consumers that ask "is this an ACTIVE entry
	// the client actually loads" can exclude it. api.GatedOnClients uses this for
	// the `mcphub gui --reset-port` footgun guard: a DISABLED `mcphub-hub`
	// aggregate must NOT count as gate-on, because the client never loads it, so
	// resetting the hub port would orphan nothing — blocking the reset on a
	// disabled aggregate is a false positive (bot PR #420 finding 5). The LSP
	// router's opt-in evidence gate also uses this flag so disabled hub entries do
	// not cause setup to add active router entries for an otherwise opt-in client.
	// This mirrors the scan paths' shapeMimoCodeEntry/shapeOpenCodeEntry, which
	// classify an enabled:false entry as Transport "absent" (absent for gating).
	//
	// CONTRACT: Disabled is ADDITIVE and defaults FALSE = "active / loaded" — the
	// historical behavior of EVERY adapter. Only MiMoCode/OpenCode GetEntry sets
	// it true (for an enabled:false projected entry); every other adapter leaves
	// it zero, so their gating behavior is byte-unchanged. Non-gating GetEntry
	// callers ignore it.
	Disabled bool
}

// Client is the OS-/format-abstracted interface for a single MCP client config file.
// Implementations live in one file per client.
type Client interface {
	// Name returns a stable identifier such as "claude-code" or "codex-cli"
	// used in manifest client_bindings.
	Name() string

	// IsRelayStdio reports whether this adapter is a relay-stdio client —
	// one whose AddEntry REQUIRES relay context (RelayExePath, and for the
	// manifest-lookup form RelayServer/RelayDaemon) to build a stdio-bridge
	// `command`+`args` entry, and which REJECTS a URL-only entry. The only
	// such adapters are Antigravity and Zed; every URL-native HTTP adapter
	// returns false.
	//
	// This is the single owner of the "is this adapter relay-stdio" fact.
	// Call sites that previously hard-coded a name check (or a denylist map)
	// must consult this predicate (or the package-level IsRelayStdio helper
	// for name-only contexts) so a future relay adapter is classified
	// correctly at every site without touching each one. Each adapter
	// declares its own truth next to the rest of its implementation.
	IsRelayStdio() bool

	// ConfigPath returns the absolute path to the config file this client reads.
	// Used for display, backup, and existence checks.
	ConfigPath() string

	// Exists reports whether the config file is present. If false, AddEntry/RemoveEntry
	// are no-ops and Backup returns ErrClientNotInstalled.
	Exists() bool

	// InitEmpty creates the config file with an empty client-shaped stub
	// (e.g. `{"mcpServers": {}}` for JSON-based clients, `[mcp_servers]\n`
	// for codex-cli's TOML) if and only if no regular file exists at
	// the destination. Used by the Servers matrix "Initialize"
	// affordance (v0.4.5) so an operator who has the client installed
	// but has never created an MCP config can prepare it from the GUI
	// without leaving the app.
	//
	// Returns (created, err):
	//
	//   - created=true, err=nil: this call wrote the stub bytes.
	//   - created=false, err=nil: a regular file already existed
	//     (idempotent success — covers the second-click and
	//     concurrent-writer race-lost cases).
	//   - created=false, err!=nil: destination is a symlink or
	//     other non-regular entry (refused), or an I/O failure
	//     surfaced from the underlying create.
	//
	// The call routes through clients.EnsureClientConfigStub which
	// uses an atomic temp-then-hardlink publish pattern and refuses
	// to follow symlinks/reparse points at the destination — see
	// that helper for the security rationale.
	//
	// Adapters do NOT mkdir-p the parent directory. Callers must
	// ensure the parent exists before invoking. The
	// /api/init-client-config endpoint enforces this with its own
	// pre-write stat. BackupKeep adapter wrappers (vscode, cursor,
	// qwen-cli) MkdirAll explicitly before calling InitEmpty since
	// their seed-then-backup path is the documented "create from
	// scratch on a fresh host" surface.
	InitEmpty() (created bool, err error)

	// Backup copies the current config to a sibling file ending in
	// ".bak-mcp-local-hub-<timestamp>" or a collision suffix for the same
	// timestamp-second, and returns the path.
	//
	// As a side effect, the first ever Backup call also writes a one-shot pristine
	// sentinel "<path>.bak-mcp-local-hub-original" that captures the config as it
	// existed before mcp-local-hub touched it. The sentinel is never overwritten
	// on subsequent calls — it stays pointing at the user's pre-hub state so a
	// full uninstall can always reach a clean slate regardless of how many
	// install/migrate cycles have happened in between.
	//
	// Backup does NOT prune older timestamped backups. Use BackupKeep for that.
	Backup() (string, error)

	// BackupKeep behaves like Backup (sentinel + timestamped copy) but, after
	// writing the new timestamped backup, prunes older timestamped backups so
	// that at most keepN of them remain on disk. The pristine `-original`
	// sentinel is never pruned. If keepN <= 0, no pruning happens (same
	// behavior as Backup).
	BackupKeep(keepN int) (string, error)

	// Restore copies the named backup over the live config, overwriting current content.
	Restore(backupPath string) error

	// AddEntry adds or replaces the MCP server entry named entry.Name.
	// Creates parent `mcpServers` / `[mcp_servers.*]` section if missing.
	AddEntry(entry MCPEntry) error

	// RemoveEntry removes the MCP server entry with the given name.
	// Returns nil if the entry does not exist (idempotent).
	RemoveEntry(name string) error

	// GetEntry returns the current value of the named entry, or nil if missing.
	GetEntry(name string) (*MCPEntry, error)

	// LatestBackupPath returns the absolute path to the most recent
	// mcp-local-hub backup of this client's config. Timestamped backups
	// (.bak-mcp-local-hub-<YYYYMMDD-HHMMSS> with an optional collision
	// suffix) take precedence over the pristine -original sentinel.
	// Returns (path, true, nil)
	// when a backup exists, ("", false, nil) when none do, (_, _, err)
	// on a filesystem error.
	LatestBackupPath() (string, bool, error)

	// RestoreEntryFromBackup reads the backup file at backupPath,
	// extracts the entry named `name`, and writes that raw pre-migrate
	// shape to the live config — overwriting any current entry with
	// the same name. If the backup does NOT contain the entry (i.e.
	// migrate added it from scratch and there was no prior entry),
	// removes the current entry. Returns an error if the backup file
	// cannot be opened or parsed. Idempotent if the live config is
	// already in the backup's shape. Other entries in the live config
	// are untouched.
	//
	// Defensively refuses (ErrBackupEntryAlreadyMigrated) when the
	// backup's copy of the entry is itself already in hub-managed shape
	// — the demigrate guard that prevents restoring a hub-HTTP /
	// hub-relay entry as if it were the pre-hub form. This is the
	// correct behavior for the normal demigrate flow.
	RestoreEntryFromBackup(backupPath, name string) error

	// RestoreEntryFromBackupForRollback is RestoreEntryFromBackup with
	// the ErrBackupEntryAlreadyMigrated demigrate guard BYPASSED: it
	// writes the backup's copy of the named entry to the live config
	// verbatim even when that copy is in hub-managed shape (a loopback
	// hub-HTTP URL for URL clients, or an mcphub `relay` invocation for
	// Antigravity). Every other behavior is identical to
	// RestoreEntryFromBackup (restore the snapshotted entry, or remove
	// the live entry when the backup lacks it; other entries untouched).
	//
	// This exists for abort-rollback paths that have just taken a
	// timestamped backup and must put that exact entry state back. Examples:
	// the shared install rollback restores a direct stdio prior after a
	// later client or intent write fails, and the serena dynamic-pool
	// migrate rollback restores a pre-reconcile legacy hub entry. The
	// demigrate guard stays in force for the normal demigrate flow.
	RestoreEntryFromBackupForRollback(backupPath, name string) error

	// BackupContainsEntry reports whether the backup file at backupPath
	// has a parsed server entry named `name`. Used by Demigrate's
	// sentinel-fallback path to distinguish "entry absent from sentinel"
	// (the server was added AFTER the sentinel was written, so
	// RestoreEntryFromBackup would silently delete it — destructive)
	// from "entry present in sentinel" (safe to restore). Returns
	// (false, nil) on present-but-malformed and on absent; returns
	// (_, err) only for I/O or parse errors.
	BackupContainsEntry(backupPath, name string) (bool, error)

	// BackupEntryIsHubManaged reports whether the backup file at
	// backupPath holds the entry named `name` in this adapter's
	// hub-managed shape — the same shape detection RestoreEntryFromBackup
	// uses to refuse a hub entry with ErrBackupEntryAlreadyMigrated, but
	// surfaced as a side-effect-free predicate:
	//
	//   - URL-native JSON / TOML clients: entry has a hub loopback URL
	//     (IsHubHTTPURL) AND no `command` field.
	//   - Antigravity: entry's `command` is the mcphub binary AND
	//     args[0] == "relay".
	//
	// Returns (true, nil) only when the entry is present AND in
	// hub-managed shape; (false, nil) when the entry is present in a
	// pre-hub (direct/stdio) form, absent, or present-but-malformed;
	// (_, err) only for I/O or parse errors.
	//
	// Demigrate uses this in the legacy-codename backup fallback to
	// distinguish "this legacy backup holds the entry in hub-managed
	// form" (skip — no pre-hub state) from "this legacy backup holds the
	// entry in its true pre-hub form" (restore from THIS backup) WITHOUT
	// the delete-on-entry-absent side effect that RestoreEntryFromBackup
	// carries. Mirrors the always-restore-over-delete invariant in
	// work-items/bugs/2026-05-15-demigrate-fallback-when-no-pre-hub-form.md
	// §"Failed attempt: PR #218".
	BackupEntryIsHubManaged(backupPath, name string) (bool, error)

	// AllStdioEntries returns every stdio MCP server entry currently
	// present in this client's config — that is, every entry where the
	// adapter's format-specific shape contains a non-empty `command`
	// field (and therefore corresponds to a stdio-spawned subprocess).
	// HTTP-only entries (no `command`, just `url`) are skipped.
	//
	// Used by `mcphub cleanup --scan-clients` (A6) to extract cmdline
	// patterns for reverse-lookup orphan detection: a running process
	// whose cmdline matches one of these (command, args) signatures
	// but whose ancestor chain contains neither a live mcphub daemon
	// nor a known client launcher process is treated as a leaked
	// stdio child (typically: the spawning client exited or the entry
	// was migrated to HTTP and the user has not restarted the client
	// yet).
	//
	// Returns nil with nil error when the config does not exist or has
	// no stdio entries. Read/parse failures propagate so callers can
	// distinguish "no entries" from "config broken".
	AllStdioEntries() ([]StdioEntry, error)

	// FindStdioLanguageServerEntries scans the client's config for
	// stdio entries that look like mcp-language-server invocations and
	// returns them. Used by `mcphub language-server cleanup` to
	// surface legacy stdio entries that should be removed AFTER the
	// user has run `mcphub register` to install the HTTP-backed
	// language-server daemons. With both stdio and HTTP entries live
	// in the same client config, the agent spawns two parallel LSP
	// processes per language — defeating mcphub's process-tail
	// compression value prop.
	//
	// An entry qualifies if:
	//   1. its `command` basename equals "mcp-language-server" (case-
	//      insensitive, .exe suffix stripped), AND
	//   2. its `args` contain either "--lsp <language>" (two tokens)
	//      or "--lsp=<language>" (single token).
	//
	// HTTP-shaped entries (no `command`, has `url`) are silently
	// skipped, so the mcphub-written `mcp-language-server-<lang>`
	// entries are NEVER returned. Returns nil with nil error when no
	// such entries exist; returns an error only on read/parse
	// failure. Idempotent: re-running after cleanup returns nil.
	FindStdioLanguageServerEntries() ([]LanguageServerStdioEntry, error)
}

// ScopedConfigWriterClient is implemented by the locking client wrapper for
// call sites that need one specific write to use an already-authorized writer
// without mutating the process-global WriteConfigFile hook.
type ScopedConfigWriterClient interface {
	AddEntryWithConfigWriter(entry MCPEntry, writer WriteConfigFileFunc) error
	RestoreEntryFromBackupForRollbackWithConfigWriter(backupPath, name string, writer WriteConfigFileFunc) error
}

// CodexTransportClient is the narrow Codex-only seam used by adopt planning and
// execution. ResolveTransportTarget is read-only; RelocateHTTPEntry is one
// locked transaction against the adapter's constructor-bound config and never
// accepts a config path. NewCodexCLI preserves the global binding, while
// NewCodexCLIForProject supplies one validated fixed project binding.
type CodexTransportClient interface {
	RelocateSharedStdioEntry(context.Context, CodexSharedStdioRelocation, CodexSharedStdioWriteScope) (CodexSharedStdioMutationResult, error)
	RestoreSharedStdioEntryFromProvenance(context.Context, CodexSharedStdioInverseRelocation, CodexSharedStdioWriteScope) (CodexSharedStdioMutationResult, error)
	ResolveTransportTarget(CodexTransportTargetRequest) (CodexTransportTarget, error)
	RelocateHTTPEntry(CodexHTTPRelocation) (CodexHTTPRelocationResult, error)
	RestoreRelocatedHTTPEntry(CodexHTTPInverseRelocation) (CodexHTTPInverseResult, error)
	RestoreRelocatedHTTPEntryFromProvenance(CodexHTTPInverseRelocation, []byte, string) (CodexHTTPInverseResult, error)
}

func AsCodexTransportClient(client Client) (CodexTransportClient, bool) {
	codex, ok := client.(CodexTransportClient)
	return codex, ok
}

func AddEntryWithConfigWriter(client Client, entry MCPEntry, writer WriteConfigFileFunc) error {
	if writer == nil {
		return client.AddEntry(entry)
	}
	scoped, ok := client.(ScopedConfigWriterClient)
	if !ok {
		return fmt.Errorf("client %s does not support scoped config writer", client.Name())
	}
	return scoped.AddEntryWithConfigWriter(entry, writer)
}

func RestoreEntryFromBackupForRollbackWithConfigWriter(client Client, backupPath, name string, writer WriteConfigFileFunc) error {
	if writer == nil {
		return client.RestoreEntryFromBackupForRollback(backupPath, name)
	}
	scoped, ok := client.(ScopedConfigWriterClient)
	if !ok {
		return fmt.Errorf("client %s does not support scoped config writer rollback", client.Name())
	}
	return scoped.RestoreEntryFromBackupForRollbackWithConfigWriter(backupPath, name, writer)
}

// entryRestoreIsNoop is the single owner of the presence-aware, entry-scoped
// skip-if-unchanged predicate the rollback-restore bodies fold in: it reports
// whether restoring the backup's copy of a named entry over the live config
// would be a no-op — the live write-target already holds exactly the backup's
// entry value, or both agree the entry is absent.
//
// Compare is by PARSED VALUE deep-equal of the target entry ONLY, so (a) a
// formatting/comment/sibling-entry difference elsewhere in the file never forces
// a restore (closes the round-3 sibling-edit false-restore), and (b) a mutated
// entry (AddEntry rewrote stdio→url) never deep-equals its stdio backup, so a
// mutated client is never skipped. Presence-aware so an absent-vs-present entry
// (a #1-removed / delete case) is correctly a non-noop that must restore.
func entryRestoreIsNoop(liveEntry any, livePresent bool, backupEntry any, backupPresent bool) bool {
	if livePresent != backupPresent {
		return false
	}
	if !livePresent {
		return true
	}
	return reflect.DeepEqual(liveEntry, backupEntry)
}

// wholeFileRestoreIfWriteTargetGone is the rollback-only whole-file recovery for
// SecureWriteClientConfig post-rename path #1: a definitive owner/mode/DACL verify
// failure REMOVES the just-published config file, taking the restore target entry
// AND every sibling entry with it. The surgical entry-scoped restore body cannot
// recover the siblings once the file is gone (it base-reads the now-missing live
// config, so a set/delete of the one target entry writes back a file with only that
// entry), and the entry-scoped skip would FALSE-skip the both-absent case — so this
// runs FIRST, ahead of entryRestoreIsNoop, inside each restore body's allowHubEntry
// (rollback) gate.
//
// When the write-target FILE at path is absent (os.IsNotExist) while backupData
// holds bytes, it publishes the WHOLE backup file — recovering the target entry and
// all siblings — through the ATOMIC create-if-absent seam CreateConfigFileIfMissing
// (design round-6). That production seam is a no-replace create (Windows:
// NtCreateFile FILE_CREATE + rename-no-replace + owner-only DACL at create; POSIX:
// O_CREAT|O_EXCL|O_NOFOLLOW 0600), so publication is race-free with any external
// process (non-lock-honoring client app / editor / sync) that might recreate the
// file: the no-replace create is the AUTHORITATIVE publish. If the file reappears in
// the stat→create window the create returns EEXIST, the backup bytes are NEVER
// written, and this returns (false, nil) so the body falls through to the surgical
// restore (which re-reads the now-live file and preserves the external sibling).
//
// The os.Stat below is therefore NOT a TOCTOU: it is a non-authoritative fast-path
// gate answering only "are we in the file-gone branch?". The create — not the stat —
// decides whether the whole backup is published, and it does so atomically. This
// closes Sol round-5 P1 (the round-5 stat-then-writeConfigFile publish could clobber
// a concurrently-recreated sibling with stale backup bytes and report false success).
//
// Branch map:
//
//   - len(backupData)==0 -> (false, nil): nothing to recover from (an empty backup
//     would only truncate the file).
//   - os.Stat(path) ok -> (false, nil): file present (the common path #2 mutated /
//     unmutated cases) -> let the surgical body / entry-scoped skip run unchanged.
//     NO create is attempted on any file-present path.
//   - os.Stat(path) non-ENOENT error -> (false, nil): fail-safe — never manufacture
//     a whole-file write off an ambiguous stat error.
//   - os.Stat==ENOENT, create returns err -> (true, err): a no-replace-create refusal
//     (symlink/reparse) or hard I/O failure. The error propagates so the caller's
//     rollback sentinel PRESERVES provenance rather than reporting a false success.
//   - os.Stat==ENOENT, created==true -> (true, nil): the whole backup file was
//     published race-free; recovery complete.
//   - os.Stat==ENOENT, created==false (EEXIST) -> (false, nil): an external process
//     recreated the file between the stat and the no-replace create. The backup bytes
//     were NOT published; fall through to the surgical restore, which re-reads the
//     live file and preserves whatever the external process wrote.
func wholeFileRestoreIfWriteTargetGone(path string, backupData []byte) (handled bool, err error) {
	if len(backupData) == 0 {
		return false, nil
	}
	if _, statErr := os.Stat(path); statErr == nil || !os.IsNotExist(statErr) {
		return false, nil
	}
	created, cerr := CreateConfigFileIfMissing(path, backupData)
	if cerr != nil {
		return true, cerr
	}
	if created {
		return true, nil
	}
	return false, nil
}

// StdioEntry is the format-agnostic shape of one stdio MCP server
// entry surfaced by AllStdioEntries. Name is the entry key in the
// client config; Command is the raw `command` value; Args is the
// raw `args` slice (string elements only — non-string members of
// the parsed JSON/TOML array are dropped because they cannot
// participate in cmdline-substring matching).
type StdioEntry struct {
	Name    string
	Command string
	Args    []string
}

// collectStdioEntries iterates servers (a parsed client-config map
// from any adapter's format) and returns every ACTIVE stdio entry
// with a non-empty `command` field as a StdioEntry. Entries that are
// either HTTP (no `command`, has `url`) or explicitly marked
// `"disabled": true` are skipped. Stable sort by Name keeps CLI
// output and test fixtures deterministic.
//
// The `disabled` flag is supported by several client schemas
// (Antigravity, Cursor, VS Code, jsonMCPClient-based adapters).
// Codex bot r3 P2 on PR #190: a user who turns off an entry
// without removing it is signaling "this is not running" — the
// reverse-lookup orphan detector must not derive kill-patterns from
// those entries, or it could match unrelated workstation processes
// that happen to share the same signature.
func collectStdioEntries(servers map[string]any) []StdioEntry {
	if len(servers) == 0 {
		return nil
	}
	var out []StdioEntry
	for name, raw := range servers {
		entryMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cmd, _ := entryMap["command"].(string)
		if cmd == "" {
			continue
		}
		if disabled, _ := entryMap["disabled"].(bool); disabled {
			continue
		}
		// Codex CLI uses `enabled: false` (default true) instead
		// of `disabled`. An entry with enabled=false is configured
		// but not active — treat as disabled so its (command, args)
		// don't contribute to A6 kill-pattern derivation.
		if enabled, present := entryMap["enabled"]; present {
			if b, ok := enabled.(bool); ok && !b {
				continue
			}
		}
		args := extractStringSlice(entryMap["args"])
		out = append(out, StdioEntry{
			Name:    name,
			Command: cmd,
			Args:    args,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// extractStringSlice returns the string members of a parsed JSON
// or TOML array, in original order. Non-string elements are
// dropped (e.g. numbers, booleans, nested objects). nil/non-list
// input returns nil.
func extractStringSlice(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, a := range list {
		if s, ok := a.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// LanguageServerStdioEntry describes one stdio mcp-language-server
// entry surfaced by FindStdioLanguageServerEntries. Name is the
// adapter-format-specific entry key (e.g. TOML table name for codex,
// JSON object key for claude/gemini/cursor/vscode/qwen); Command is the
// raw `command` value from the entry (for diagnostic display);
// Language is the value extracted from "--lsp <X>" or "--lsp=<X>" in
// the args list, or "" when the args list does not declare one. Args is
// retained so cleanup callers can scope destructive direct-entry removal
// to the workspace the entry was originally configured for.
type LanguageServerStdioEntry struct {
	Name     string
	Command  string
	Language string
	Args     []string
}

// matchLanguageServerStdio classifies one parsed entry map as a stdio
// mcp-language-server invocation. Returns the raw command string, the
// extracted language (always non-empty when ok=true), and ok=true
// only when BOTH:
//   - the command basename matches the LSP binary (case-insensitive,
//     .exe stripped, separator-agnostic), AND
//   - the args list declares "--lsp <X>" or "--lsp=X".
//
// Refusing matches without an explicit --lsp arg keeps cleanup from
// deleting standalone or experimental `mcp-language-server` entries
// that operators may have configured for purposes other than
// language-routed LSP (codex bot r1 P1.2).
func matchLanguageServerStdio(raw map[string]any) (cmd, language string, ok bool) {
	cmd, _ = raw["command"].(string)
	if !isLanguageServerBinary(cmd) {
		return "", "", false
	}
	language = extractLspLanguageArg(raw["args"])
	if language == "" {
		return "", "", false
	}
	return cmd, language, true
}

// isLanguageServerBinary reports whether cmd's basename (case-
// insensitive, .exe suffix stripped) equals "mcp-language-server".
// Empty string never matches. Used to keep the matcher specific to
// the well-known LSP binary and avoid catching unrelated stdio MCP
// servers the user may have named "clangd" / "fortran" / etc.
//
// Path separators are normalized via basenameAcrossSeparators so a
// Windows-style absolute path like `C:\Users\<user>\.local\bin\mcp-
// language-server.exe` matches on POSIX hosts too. Cross-environment
// configs (e.g. WSL pointing at a shared Windows dotfile) and
// regression tests on Linux CI both depend on that normalization
// (codex bot r1 P1.1).
func isLanguageServerBinary(cmd string) bool {
	if cmd == "" {
		return false
	}
	base := strings.ToLower(basenameAcrossSeparators(cmd))
	base = strings.TrimSuffix(base, ".exe")
	return base == "mcp-language-server"
}

// basenameAcrossSeparators returns the trailing path component of p
// regardless of separator. filepath.Base recognizes only the host
// OS's separator, so a Windows path on POSIX (or vice versa) is
// returned verbatim as one segment. This helper folds backslashes to
// forward slashes first, then takes the substring after the last
// slash. Empty string returns empty; trailing separators collapse to
// "".
func basenameAcrossSeparators(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// extractLspLanguageArg scans the args slice for "--lsp <X>" (two-
// token form) or "--lsp=<X>" (single-token form) and returns X.
// Returns "" when args is not a slice, the flag is absent, or the
// value following the two-token "--lsp" is not a string. Non-string
// elements between/around the flag are ignored gracefully.
func extractLspLanguageArg(args any) string {
	list, ok := args.([]any)
	if !ok {
		return ""
	}
	for i, a := range list {
		s, ok := a.(string)
		if !ok {
			continue
		}
		if s == "--lsp" && i+1 < len(list) {
			if next, ok := list[i+1].(string); ok {
				return next
			}
		}
		if rest, ok := strings.CutPrefix(s, "--lsp="); ok {
			return rest
		}
	}
	return ""
}

// findLanguageServerStdioInMap iterates servers (a map of
// entry-name -> entry-data parsed from any adapter's config format)
// and returns every entry that classifies as stdio mcp-language-
// server per matchLanguageServerStdio. Results are sorted by Name for
// stable CLI output. nil/empty servers yields a nil slice.
func findLanguageServerStdioInMap(servers map[string]any) []LanguageServerStdioEntry {
	if len(servers) == 0 {
		return nil
	}
	var out []LanguageServerStdioEntry
	for name, raw := range servers {
		entryMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cmd, lang, ok := matchLanguageServerStdio(entryMap)
		if !ok {
			continue
		}
		out = append(out, LanguageServerStdioEntry{
			Name:     name,
			Command:  cmd,
			Language: lang,
			Args:     extractStringSlice(entryMap["args"]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ClassifyLanguageServerStdioEntry classifies a StdioEntry as a stdio
// mcp-language-server invocation and returns the extracted --lsp language.
// It is the StdioEntry-shaped front door to the SINGLE canonical classifier
// matchLanguageServerStdio (isLanguageServerBinary + extractLspLanguageArg) —
// it reconstructs the raw map shape that classifier consumes so callers in
// other packages reuse the exact same binary-basename + --lsp gate instead of
// re-deriving any shape logic. Returns ("", false) for a non-LSP stdio entry
// (npx, gopls-mcp, a binary without an explicit --lsp arg). Used by the
// post-register direct-LSP cleanup's shared cross-kind survivor predicate
// (bot PR #425 follow-up FINDING 2, architect GATE PASS).
func ClassifyLanguageServerStdioEntry(e StdioEntry) (language string, ok bool) {
	args := make([]any, 0, len(e.Args))
	for _, a := range e.Args {
		args = append(args, a)
	}
	_, lang, isLSP := matchLanguageServerStdio(map[string]any{
		"command": e.Command,
		"args":    args,
	})
	return lang, isLSP
}

// ErrClientNotInstalled signals the client's config file does not exist on this machine.
type ErrClientNotInstalled struct{ Client string }

func (e *ErrClientNotInstalled) Error() string {
	return "client not installed: " + e.Client
}

// ErrBackupEntryAlreadyMigrated is returned by RestoreEntryFromBackup
// when the backup file's copy of the named entry is already in
// hub-HTTP form (for JSON/TOML clients) or hub-relay form (for
// Antigravity). This happens when a backup was taken AFTER an earlier
// migrate of the same client had already rewritten the entry — the
// common case being a second migrate of a different server which
// snapshots the live file while the first server is already in hub
// form. Restoring from such a backup would silently re-write the
// hub-managed form, defeating demigrate. Callers (Demigrate) must
// surface this as a Failed row and instruct the operator to restore
// manually from the `-original` sentinel (the one-shot pre-hub
// snapshot; never overwritten). Demigrate itself can only auto-
// restore the most-recently-migrated server per client; earlier
// servers in the same client require the sentinel.
var ErrBackupEntryAlreadyMigrated = errors.New("clients: backup copy of entry is already in hub-managed shape")

// IsHubHTTPURL reports whether urlStr looks like a mcp-local-hub
// managed loopback URL (`http://localhost:<port>/...`,
// `http://127.0.0.1:<port>/...`, or `http://[::1]:<port>/...`).
// Used by the per-adapter defensive
// check in RestoreEntryFromBackup to distinguish hub-managed entries
// from legitimate user-configured remote HTTP MCP servers (e.g. a
// context7-style `https://api.example.com/mcp`). A naïve "has url,
// no command" check would false-reject those. Loopback-only is a
// narrow-enough heuristic: user-run local MCP HTTP servers are rare
// and even then their backup-original shape was HTTP anyway, so
// refusing to restore them is at worst a no-op (same HTTP → same
// HTTP), never data corruption.
func IsHubHTTPURL(urlStr string) bool {
	return strings.HasPrefix(urlStr, "http://localhost:") ||
		strings.HasPrefix(urlStr, "http://127.0.0.1:") ||
		strings.HasPrefix(urlStr, "http://[::1]:")
}

// HubLoopbackHost is the loopback host every hub client-binding URL is written
// with. Hardcoded IPv4 — NOT "localhost" — so a client connection never pays
// the ~2 s IPv6 ::1 connect-timeout fallback (daemons bind 127.0.0.1 only) and
// is immune to VPN / hosts-file rerouting of "localhost" (measured: localhost
// round-trip 2008 ms vs 127.0.0.1 18 ms).
const HubLoopbackHost = "127.0.0.1"

// HubLoopbackURL builds a URL that reaches a hub daemon over the loopback:
// http://127.0.0.1:<port><path>. path must already start with "/" (e.g. "/mcp"
// or "/clients/<name>/mcp"). It is the SINGLE OWNER of the loopback-host literal
// for every daemon-reaching URL — a client-config binding written to disk, an
// install-time daemon health probe, and the relay dial target — so the
// localhost->127.0.0.1 fix can never silently regress one builder site at a
// time. (Recognition of EXISTING entries across loopback spellings stays with
// the IsHubHTTPURL matcher above, which deliberately still accepts "localhost".)
func HubLoopbackURL(port int, path string) string {
	return fmt.Sprintf("http://%s:%d%s", HubLoopbackHost, port, path)
}

// isHubURLShapeEntry reports whether a parsed client-config entry map
// is in mcphub's hub-HTTP shape for URL-native clients: the entry's
// urlField value is a hub loopback URL (IsHubHTTPURL) AND the entry has
// no `command` key. User-configured remote HTTP MCP servers (non-loopback
// url) and stdio entries (have `command`) are NOT hub-managed. This is
// the single owner of the URL-shape detection rule shared by every
// URL-native adapter's RestoreEntryFromBackup guard and by
// BackupEntryIsHubManaged. urlField is the adapter's URL key ("url" or
// "httpUrl").
func isHubURLShapeEntry(rawMap map[string]any, urlField string) bool {
	// Recognize the hub-HTTP shape under the adapter's CURRENT url key AND the
	// legacy "httpUrl" key. Gemini migrated its schema httpUrl -> url, so a
	// legacy mcp-sync backup may store the hub loopback URL under "httpUrl"
	// even though Gemini's current urlField is "url" — without this, that
	// legacy hub backup is mis-classified as pre-hub and wrongly RESTORED,
	// leaving the client still hub-routed while reporting success. (bot PR #257 r3)
	keys := []string{urlField}
	if urlField != "httpUrl" {
		keys = append(keys, "httpUrl")
	}
	for _, key := range keys {
		if urlStr, _ := rawMap[key].(string); IsHubHTTPURL(urlStr) {
			if _, hasCmd := rawMap["command"]; !hasCmd {
				return true
			}
		}
	}
	return false
}

// isHubRelayShapeEntry reports whether a parsed client-config entry map
// is in mcphub's hub-relay shape for Antigravity: `command` is the
// mcphub binary AND args[0] == "relay". This is the single owner of the
// relay-shape detection rule shared by the Antigravity
// RestoreEntryFromBackup guard and BackupEntryIsHubManaged.
func isHubRelayShapeEntry(rawMap map[string]any) bool {
	if cmd, _ := rawMap["command"].(string); IsMcphubBinary(cmd) {
		if args, ok := rawMap["args"].([]any); ok && len(args) > 0 {
			if first, _ := args[0].(string); first == "relay" {
				return true
			}
		}
	}
	return false
}

// IsMcphubBinary reports whether cmd's basename matches our CLI
// binary name. Accepts the current names (mcphub / mcphub.exe) AND
// the legacy names (mcp / mcp.exe) that early installations may
// still have persisted into Antigravity client configs — matches
// the existing isOurRelayBinary classifier at internal/api/scan.go:99
// and the cleanup allowlist at internal/api/cleanup.go:38. Without
// the legacy names, the Antigravity relay-reject in
// ExtractManifestFromClient (internal/api/scan.go) would silently
// accept legacy mcp.exe relay entries as "user stdio" and happily
// draft a manifest pointing at the legacy binary. The adapter
// RestoreEntryFromBackup hub-relay detection uses the same helper,
// so one widening covers both call sites. Case-insensitive basename
// match. Exported so internal/api/scan.go (package api) can call it
// via clients.IsMcphubBinary; within package clients it is called
// as the unqualified IsMcphubBinary.
func IsMcphubBinary(cmd string) bool {
	if cmd == "" {
		return false
	}
	// Normalize Windows separators FIRST so a command written on Windows
	// (e.g. "C:\bin\mcphub.exe") is basenamed correctly when this check
	// runs on Linux/macOS — filepath.Base does NOT split backslashes on
	// POSIX, so a backup created on Windows but inspected on Linux CI (or a
	// migrated home) would otherwise mis-classify the relay binary. On
	// Windows filepath.Base already handles both separators, so the
	// replace is a harmless no-op there. (bot PR #257 P1)
	normalized := strings.ReplaceAll(cmd, `\`, "/")
	base := strings.ToLower(filepath.Base(normalized))
	return base == "mcphub" || base == "mcphub.exe" ||
		base == "mcp" || base == "mcp.exe"
}

// clientDescriptor is one row of the canonical client registry. It is the
// SINGLE source of truth for the set of supported clients: every accessor
// below (SupportedClientNames, DefaultInstallClientNames, ConfigPathForName,
// AllClients) derives from clientRegistry, so adding a new client means
// adding exactly ONE descriptor here — there is no parallel list to keep in
// sync. (ROADMAP §9.2: this collapses the former three independent
// 15-element enumerations that caused the scan/migrate drift in ab80309.)
type clientDescriptor struct {
	// name is the stable client id used in manifest client_bindings, CLI
	// help, docs, and tests (e.g. "claude-code", "codex-cli").
	name string
	// defaultInstall reports whether install touches this client when the
	// user does not request a narrower/wider target. Heavy/experimental
	// clients leave this false so a fresh install stays minimal.
	defaultInstall bool
	// relayStdio is registry metadata because it must remain knowable even when
	// factory construction fails before an adapter value exists. The concrete
	// adapter method is parity-checked for every constructable client.
	relayStdio bool
	// factory constructs the adapter. May return an error (e.g. UserHomeDir
	// failure); AllClients() silently skips a factory that errors. The
	// constructed adapter's ConfigPath() is the SINGLE owner of this client's
	// config-file path — ConfigPathForName resolves through it, so there is no
	// parallel path literal in the descriptor to drift against the adapter.
	factory func() (Client, error)
}

// clientRegistry returns the canonical, order-stable list of every client
// this build understands. The order is load-bearing: SupportedClientNames(),
// ConfigPathForName()'s error message, and AllClients()'s construction order
// all reproduce it, and CLI help / docs / tests assert against it. The first
// 7 are the original clients (stable order); then the 8 Wave 2 opt-in clients;
// then the 4 agent-skills-reconciliation opt-in clients (copilot-cli, amazon-q,
// openhands, aider). None of the opt-in entries set defaultInstall — every one
// stays opt-in, so a fresh install touches only the 2 defaultInstall clients.
//
// This is a function, not a package-level var, on purpose: the descriptors
// reference the New* factories, and some factories (e.g. NewCursor) call
// ConfigPathForName, which reads this registry — a package-var initializer
// would form an initialization cycle. A function body is evaluated lazily at
// call time, so no cycle exists.
func clientRegistry() []clientDescriptor {
	return []clientDescriptor{
		{name: "claude-code", defaultInstall: true, factory: NewClaudeCode},
		{name: "codex-cli", defaultInstall: true, factory: NewCodexCLI},
		// cursor is a SUPPORTED client but OPT-IN (no defaultInstall) — a fresh
		// install touches only claude-code + codex-cli; target cursor explicitly
		// via --clients cursor (matches vscode / gemini-cli below).
		{name: "cursor", factory: NewCursor},
		{name: "vscode", factory: NewVSCode},
		{name: "gemini-cli", factory: NewGeminiCLI},
		{name: "qwen-cli", factory: NewQwenCLI},
		{name: "antigravity", relayStdio: true, factory: NewAntigravity},
		// Wave 2: 8 additional opt-in clients.
		{name: "zed", relayStdio: true, factory: NewZed},
		{name: "kiro", factory: NewKiro},
		{name: "windsurf", factory: NewWindsurf},
		{name: "cline", factory: NewCline},
		{name: "kilocode", factory: NewKiloCode},
		{name: "opencode", factory: NewOpenCode},
		// mimocode is a FORK of opencode and reuses opencode's MCP config
		// shape verbatim (top-level `mcp` object, type:local/remote); only the
		// config path differs (~/.config/mimocode/mimocode.json). Placed next
		// to opencode so the relationship is visible in the registry order.
		{name: "mimocode", factory: NewMimoCode},
		{name: "hermes", factory: NewHermes},
		{name: "openclaw", factory: NewOpenClaw},
		// agent-skills vendor reconciliation (2026-06-17): 4 more opt-in clients
		// matching the vendor set TheQtCompanyRnD/agent-skills installs into
		// (GitHub Copilot CLI, Amazon Q) plus the other major file-config agents
		// (OpenHands, Aider). All opt-in (no defaultInstall).
		{name: "copilot-cli", factory: NewCopilotCLI},
		{name: "amazon-q", factory: NewAmazonQ},
		{name: "openhands", factory: NewOpenHands},
		{name: "aider", relayStdio: true, factory: NewAider},
		// skills-CLI vendor reconciliation TIER-1 (2026-06-17): 19 more opt-in
		// clients with a verified file-based mcpServers config.
		{name: "bob", factory: NewBob},
		{name: "codebuddy", factory: NewCodeBuddy},
		{name: "command-code", factory: NewCommandCode},
		{name: "cortex", factory: NewCortex},
		{name: "deepagents", factory: NewDeepAgents},
		{name: "devin", factory: NewDevin},
		{name: "droid", factory: NewDroid},
		{name: "firebender", factory: NewFirebender},
		{name: "iflow-cli", factory: NewIFlowCLI},
		{name: "junie", factory: NewJunie},
		{name: "kimi-code-cli", factory: NewKimiCodeCLI},
		{name: "kode", factory: NewKode},
		{name: "ona", factory: NewOna},
		{name: "pi", relayStdio: true, factory: NewPi},
		{name: "qoder", factory: NewQoder},
		{name: "qoder-cn", factory: NewQoderCN},
		{name: "roo", factory: NewRoo},
		{name: "rovodev", factory: NewRovoDev},
		{name: "tabnine-cli", factory: NewTabnineCLI},
		// skills-CLI vendor reconciliation TIER-2 (2026-06-17): vendors with a
		// verified writable global config (object-map mcpServers, type:http).
		{name: "warp", factory: NewWarp},
		{name: "continue", factory: NewContinue},
		{name: "goose", factory: NewGoose},
		// skills-CLI vendor reconciliation TIER-2 bespoke (2026-06-17): vendors
		// whose writable config lives under a NON-standard top-level key. All
		// five embed the jsonMCPClient parameterized with serversKey, so a new
		// key needed no Client re-implementation. neovate uses the standard
		// `mcpServers`; crush + pochi use `mcp`; amp + zencoder use VS Code
		// settings.json flat dotted keys (`amp.mcpServers` / `zencoder.mcpServers`).
		// pochi + zencoder are relay-stdio (stdio-only documented hand-edit form).
		{name: "neovate", factory: NewNeovate},
		{name: "crush", factory: NewCrush},
		{name: "pochi", relayStdio: true, factory: NewPochi},
		{name: "amp", factory: NewAmp},
		{name: "zencoder", relayStdio: true, factory: NewZencoder},
	}
}

// SupportedClientNames returns every client id understood by this build.
// The order is stable for CLI help, docs, and tests — it is the order of
// clientRegistry.
func SupportedClientNames() []string {
	registry := clientRegistry()
	names := make([]string, 0, len(registry))
	for _, d := range registry {
		names = append(names, d.name)
	}
	return names
}

// DefaultInstallClientNames returns the clients touched by install when the
// user does not request a narrower or wider target set. Heavy/experimental
// clients remain opt-in so a fresh install does not silently mutate every
// assistant on the workstation. Derived from clientRegistry's defaultInstall
// flag, preserving registry order.
func DefaultInstallClientNames() []string {
	names := []string{}
	for _, d := range clientRegistry() {
		if d.defaultInstall {
			names = append(names, d.name)
		}
	}
	return names
}

// ConfigPathForName returns the default config path for a supported client.
//
// The path is resolved through the constructed adapter's ConfigPath(), so the
// adapter is the SINGLE owner of its config-path derivation and a scan/probe
// site (which reads via this resolver) can never read a different file than the
// install write surface (the adapter) writes. This mirrors how IsRelayStdio
// delegates name → adapter → method, and replaces the former descriptor-level
// configPath closure that duplicated each adapter's literal (e.g. copilot-cli's
// COPILOT_HOME logic was re-implemented inline; that drift class is now closed).
//
// Init-cycle note: the resolver builds the adapter via its factory. The three
// factories that historically derived their path through ConfigPathForName
// (NewCursor, NewQwenCLI, NewVSCode) now call their own shared path helper
// (defaultCursorConfigPath / defaultQwenCLIConfigPath / defaultVSCodeConfigPath)
// directly, so building them here does NOT re-enter ConfigPathForName. The
// reconcile guard TestConfigPathForName_MatchesAdapterConfigPath pins the
// adapter==resolver invariant for every client.
func ConfigPathForName(name string) (string, error) {
	for _, d := range clientRegistry() {
		if d.name == name {
			c, err := d.factory()
			if err != nil {
				return "", err
			}
			// One of the two construction seams the sandbox audit hooks; no-op
			// in production. See config_path_sandbox_audit.go.
			auditConstructedClient(d.name, c)
			return c.ConfigPath(), nil
		}
	}
	return "", fmt.Errorf("unknown client %q (expected %s)", name, strings.Join(SupportedClientNames(), " | "))
}

func defaultVSCodeConfigPath(home string) string {
	switch runtime.GOOS {
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "Code", "User", "mcp.json")
		}
		return filepath.Join(home, "AppData", "Roaming", "Code", "User", "mcp.json")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Code", "User", "mcp.json")
	default:
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			return filepath.Join(xdg, "Code", "User", "mcp.json")
		}
		return filepath.Join(home, ".config", "Code", "User", "mcp.json")
	}
}

// AllClients returns the map of {client-name -> Client} for every supported
// adapter. Factories that return an error (e.g. UserHomeDir failure) are
// silently skipped, so callers that iterate the map see only adapters that
// could be constructed on the current host. This is the shared accessor
// used by both internal/api and internal/cli.
func AllClients() map[string]Client {
	m, _ := AllClientsWithErrors()
	return m
}

// AllClientsWithErrors is AllClients plus the names of every REGISTERED client
// whose factory failed to construct (e.g. a UserHomeDir / config-path
// resolution failure). AllClients drops those silently, which is fine for
// display but UNSAFE for a fail-closed path: the orphan reaper's config-absence
// gate must treat a failed factory as DEGRADED — it cannot even determine where
// that client's config lives, so it cannot prove a candidate's signature is
// absent from it, and silently omitting the client would let the gate fail OPEN
// and kill a still-referenced process (bot PR #520 P2). failedNames is nil when
// every factory constructed.
func AllClientsWithErrors() (constructed map[string]Client, failedNames []string) {
	constructed = map[string]Client{}
	for _, d := range clientRegistry() {
		c, err := d.factory()
		if err != nil {
			failedNames = append(failedNames, d.name)
			continue
		}
		// One of the two construction seams the sandbox audit hooks; no-op in
		// production. This is the seam that covers adapters the PRODUCTION CODE
		// UNDER TEST constructs (e.g. `language-server cleanup`'s unfiltered
		// AllClients()), not just the ones a fixture built itself. See
		// config_path_sandbox_audit.go.
		auditConstructedClient(d.name, c)
		constructed[c.Name()] = c
	}
	return constructed, failedNames
}

// IsRelayStdio reports whether the supported client identified by name is a
// relay-stdio adapter (its AddEntry requires relay context and rejects a
// URL-only entry) — see Client.IsRelayStdio for the per-adapter contract.
// This is the name-only entry point for call sites (e.g. the hub-reconcile
// planner) that hold a client id string rather than a constructed adapter.
//
// The registry metadata is construction-independent so fail-closed callers
// can classify a registered client even when its factory cannot resolve a
// config path. Returns false for an unknown name.
func IsRelayStdio(name string) bool {
	for _, d := range clientRegistry() {
		if d.name == name {
			return d.relayStdio
		}
	}
	return false
}

// RelayStdioClientNames returns the set of client ids whose adapter is a
// relay-stdio adapter. It derives from construction-independent registry
// metadata, so factory failures cannot erase a known relay classification.
func RelayStdioClientNames() map[string]bool {
	out := make(map[string]bool)
	for _, d := range clientRegistry() {
		if d.relayStdio {
			out[d.name] = true
		}
	}
	return out
}

// backupSuffixPrefix is the shared filename fragment that identifies every
// backup file produced by mcp-local-hub. Both the pristine sentinel and the
// rolling timestamped copies start with this prefix.
const backupSuffixPrefix = ".bak-mcp-local-hub-"
const backupTimestampLayout = "20060102-150405"

// originalSentinelSuffix names the one-shot pristine backup written the very
// first time an adapter backs up a config file. It captures the user's
// pre-hub state so a full uninstall can always reach a clean slate.
const originalSentinelSuffix = backupSuffixPrefix + "original"

// writeBackup is the shared Backup implementation for every adapter. It
// reads livePath, writes (exactly once) the pristine `-original` sentinel
// if it does not already exist, writes a fresh timestamped backup, and
// optionally prunes older timestamped backups so only keepN remain.
//
// If livePath does not exist, returns ErrClientNotInstalled{Client: clientName}
// to preserve the error contract every adapter already had.
//
// If keepN <= 0, pruning is skipped (matching the pre-rotation Backup()
// contract used by install.go / migrate.go).
func writeBackup(livePath, clientName string, keepN int) (string, error) {
	if _, err := os.Stat(livePath); err != nil {
		if os.IsNotExist(err) {
			return "", &ErrClientNotInstalled{Client: clientName}
		}
		return "", err
	}

	// One-shot pristine sentinel: written only when missing, never overwritten.
	// This is what makes a full uninstall reversible even after many rolling
	// backups have aged out.
	sentinel := livePath + originalSentinelSuffix
	if _, err := os.Stat(sentinel); os.IsNotExist(err) {
		if err := copyFile(livePath, sentinel, 0600); err != nil {
			return "", fmt.Errorf("write sentinel: %w", err)
		}
	}

	bakPath, err := nextBackupPath(livePath)
	if err != nil {
		return "", err
	}
	if err := copyFile(livePath, bakPath, 0600); err != nil {
		return "", err
	}

	if keepN > 0 {
		// The caller relies on the path returned by this operation. Reserve its
		// slot before ranking older copies, even if their file times run ahead.
		pruneOldTimestamped(livePath, keepN, bakPath)
	}
	info, err := os.Lstat(bakPath)
	if err != nil {
		return "", fmt.Errorf("verify returned backup: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("verify returned backup: not a regular file")
	}
	return bakPath, nil
}

func nextBackupPath(livePath string) (string, error) {
	stamp := time.Now().Format(backupTimestampLayout)
	base := livePath + backupSuffixPrefix + stamp
	dir := filepath.Dir(livePath)
	prefix := filepath.Base(livePath) + backupSuffixPrefix + stamp
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return base, nil
		}
		return "", err
	}

	maxCounter := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		counter, ok := sameSecondBackupCounter(entry.Name(), prefix)
		if ok && counter > maxCounter {
			maxCounter = counter
		}
	}
	if maxCounter == 0 {
		return base, nil
	}
	for i := maxCounter + 1; ; i++ {
		candidate := fmt.Sprintf("%s-%09d", base, i)
		if _, err := os.Stat(candidate); err != nil {
			if os.IsNotExist(err) {
				return candidate, nil
			}
			return "", err
		}
	}
}

func sameSecondBackupCounter(name, prefix string) (int, bool) {
	if name == prefix {
		return 1, true
	}
	suffix, ok := strings.CutPrefix(name, prefix+"-")
	if !ok || len(suffix) != 9 {
		return 0, false
	}
	for _, digit := range suffix {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	counter, err := strconv.Atoi(suffix)
	if err != nil || counter < 2 {
		return 0, false
	}
	return counter, true
}

// copyFileTornWindowHook, when non-nil (tests only), is invoked AFTER the
// destination file has been truncate-opened (so it exists on disk as zero
// bytes) but BEFORE its content is copied in. It gives the b1 concurrency
// regression test a deterministically large torn-write window: while the
// hook blocks, a concurrent backup-READ that is NOT serialized against this
// write would observe the destination as an empty/invalid file. Production
// leaves it nil, so this is a zero-cost branch off the hot path.
var copyFileTornWindowHook func(dst string)

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if h := copyFileTornWindowHook; h != nil {
		h(dst)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	// Close explicitly so flush/commit errors (disk full, NFS fsync failure)
	// surface here instead of being swallowed by a deferred Close — otherwise
	// writeBackup reports success on a truncated backup file.
	if err := out.Close(); err != nil {
		return err
	}
	return nil
}

// pruneOldTimestamped keeps only the keepN most recent timestamped backups
// of livePath. The pristine `-original` sentinel is always preserved.
// Errors during listing or removal are intentionally swallowed — pruning is
// best-effort; a failed unlink must not break a successful Backup call.
func pruneOldTimestamped(livePath string, keepN int, protectedPath string) {
	pruneOldTimestampedWithRemove(livePath, keepN, protectedPath, os.Remove)
}

func pruneOldTimestampedWithRemove(livePath string, keepN int, protectedPath string, remove func(string) error, promisedNames ...string) {
	paths, err := timestampedBackupRetentionCandidates(livePath, keepN, protectedPath, promisedNames...)
	if err != nil {
		return
	}
	for _, path := range paths {
		_ = remove(path)
	}
}

// TimestampedBackupRetentionCandidates plans retention for one live config.
// It enumerates only recognized regular timestamped backups. The pristine
// sentinel, protected checkpoints, and unclassified names stay outside the
// set. Callers still own serialization, removal, and outcome reporting.
func TimestampedBackupRetentionCandidates(livePath string, keepN int) ([]string, error) {
	return timestampedBackupRetentionCandidates(livePath, keepN, "")
}

func timestampedBackupRetentionCandidates(livePath string, keepN int, protectedPath string, promisedNames ...string) ([]string, error) {
	if protectedPath != "" {
		if keepN <= 0 {
			return nil, fmt.Errorf("protecting a backup requires a retained slot")
		}
		protectedPath = filepath.Clean(protectedPath)
	}
	if keepN < 0 {
		return nil, fmt.Errorf("keepN must be >= 0")
	}
	dir, base := filepath.Dir(livePath), filepath.Base(livePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	prefix := base + backupSuffixPrefix
	type row struct {
		path    string
		modTime time.Time
	}
	var candidates []row
	protectedSeen := protectedPath == ""
	for _, e := range entries {
		suffix, hasPrefix := strings.CutPrefix(e.Name(), prefix)
		if !hasPrefix || !isTimestampedBackupSuffix(suffix) {
			continue
		}
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		candidate := filepath.Join(dir, e.Name())
		if candidate == protectedPath {
			protectedSeen = true
			keepN--
			continue
		}
		// A match in another directory may retain an extra copy, but
		// an alternate spelling of this directory cannot lose a promise.
		if slices.ContainsFunc(promisedNames, func(name string) bool {
			return strings.EqualFold(e.Name(), name)
		}) {
			keepN--
			continue
		}
		candidates = append(candidates, row{candidate, fi.ModTime()})
	}
	if !protectedSeen {
		return nil, fmt.Errorf("newly created backup not in retention inventory")
	}
	if keepN < 0 || len(candidates) <= keepN {
		return nil, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.modTime.Equal(b.modTime) {
			return a.path > b.path
		}
		return a.modTime.After(b.modTime)
	})
	out := make([]string, 0, len(candidates)-keepN)
	for _, row := range candidates[keepN:] {
		out = append(out, row.path)
	}
	return out, nil
}

// PruneBackupsForBackupPath applies the rolling timestamped-backup retention
// cap for the live config that produced backupPath. It is best-effort like
// BackupKeep pruning: malformed/non-mcphub paths and remove/list failures do
// not fail the already-successful caller. The named backup and names promised
// in the same transaction are excluded from pruning in every visited series.
func PruneBackupsForBackupPath(backupPath string, keepN int, otherPromisedPaths ...string) error {
	if keepN <= 0 {
		return nil
	}
	livePath, ok := livePathFromTimestampedBackupPath(backupPath)
	if !ok {
		return nil
	}
	return withConfigLock(livePath, func() error {
		names := make([]string, 0, len(otherPromisedPaths))
		for _, p := range otherPromisedPaths {
			if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() {
				return nil // Preserve fallbacks if any advertised copy is unobservable.
			}
			names = append(names, filepath.Base(p))
		}
		pruneOldTimestampedWithRemove(livePath, keepN, backupPath, os.Remove, names...)
		return nil
	})
}

func livePathFromTimestampedBackupPath(backupPath string) (string, bool) {
	dir := filepath.Dir(backupPath)
	name := filepath.Base(backupPath)
	idx := strings.LastIndex(name, backupSuffixPrefix)
	if idx < 0 {
		return "", false
	}
	suffix := name[idx+len(backupSuffixPrefix):]
	if !isTimestampedBackupSuffix(suffix) {
		return "", false
	}
	return filepath.Join(dir, name[:idx]), true
}

func isTimestampedBackupSuffix(suffix string) bool {
	if len(suffix) < len(backupTimestampLayout) {
		return false
	}
	if _, err := time.Parse(backupTimestampLayout, suffix[:len(backupTimestampLayout)]); err != nil {
		return false
	}
	_, ok := sameSecondBackupCounter(suffix, suffix[:len(backupTimestampLayout)])
	return ok
}

// BackupsNewestFirst returns every mcp-local-hub backup path for
// livePath, sorted newest-first. Timestamped copies
// (livePath + ".bak-mcp-local-hub-<ts>[-n]") come first in
// lexicographic-reverse order (timestamps use the 20060102-150405
// layout and same-second collision suffixes sort after the base name),
// then the pristine
// "-original" sentinel (semantically the oldest snapshot — taken
// on first Backup() call before any timestamped backup).
// Directories with matching names are ignored.
//
// Used by the demigrate flow to iterate through every backup
// candidate when the latest backup is in hub-managed form but
// older backups may contain the pre-hub form of the entry —
// closing the gap documented in
// work-items/bugs/2026-05-15-demigrate-fallback-when-no-pre-hub-form.md
// §"Quality: Iterate timestamped backups newest-first".
//
// Returns an empty slice (not nil) when no backups exist. Returns
// an error only on filesystem read errors.
//
// The directory enumeration runs under withConfigLock keyed on livePath, so
// the backup-read SELECTION is serialized against the backup-WRITE path
// (writeBackup, which adds a new timestamped file and prunes old ones under
// the same lock via the lockingClient decorator). Without this, a concurrent
// Backup/BackupKeep could expose a half-written or mid-pruned directory view
// to the demigrate selection loop (b1 residual race).
func BackupsNewestFirst(livePath, clientName string) ([]string, error) {
	var out []string
	err := withConfigReadLock(livePath, func() error {
		var e error
		out, e = backupsNewestFirstLocked(livePath, clientName)
		return e
	})
	return out, err
}

func backupsNewestFirstLocked(livePath, _ string) ([]string, error) {
	dir := filepath.Dir(livePath)
	prefix := filepath.Base(livePath) + ".bak-mcp-local-hub-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var timestamped []string
	var sentinel string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(name, prefix)
		if suffix == "original" {
			sentinel = filepath.Join(dir, name)
			continue
		}
		timestamped = append(timestamped, filepath.Join(dir, name))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(timestamped)))
	out := make([]string, 0, len(timestamped)+1)
	out = append(out, timestamped...)
	if sentinel != "" {
		out = append(out, sentinel)
	}
	return out, nil
}

// legacyBackupTimeLayouts are the best-effort time layouts used to order
// legacy-codename backups newest-first. A filename that matches none of
// these still participates (with zero time, sorting last within its
// bucket) — ordering is a heuristic, presence is not.
var legacyBackupTimeLayouts = []string{
	"20060102-150405",     // plain bak-YYYYMMDD-HHMMSS
	"2006-01-02_15-04-05", // older underscore-date format
	"2006-01-02",          // date-only (e.g. bak-2026-04-15-mcp-sync)
}

// legacyBackupPrefixOrder lists the legacy-codename backup buckets in the
// priority order Demigrate consults them, per
// work-items/bugs/2026-05-15-demigrate-fallback-when-no-pre-hub-form.md
// §"Quality: Legacy-codename prefix fallback". Lower index = consulted
// first. Each entry is a bucket classifier over the filename suffix that
// follows "<base>.bak-".
//
//	mcp-sync : pre-rename codename. The real on-disk artifact observed in
//	           the bug (e.g. settings.json.bak-2026-04-15-mcp-sync) carries
//	           "mcp-sync" as a SUFFIX after a date, not the idealized
//	           "mcp-sync-<ts>" prefix — so the classifier matches any
//	           non-mcp-local-hub backup whose suffix contains "mcp-sync".
//	plain    : bak-YYYYMMDD-HHMMSS with no codename token at all.
//	phase2   : bak-phase2-* install artifact.
//	dashdate : bak-YYYY-MM-DD_HH-MM-SS older underscore-date format.
const (
	legacyBucketMcpSync = iota
	legacyBucketPlain
	legacyBucketPhase2
	legacyBucketDashDate
	legacyBucketCount
)

// classifyLegacyBackupSuffix maps a backup filename suffix (the part
// after "<base>.bak-") to one of the legacy buckets, or returns ok=false
// when the suffix does not look like any known legacy-codename backup.
// The mcp-local-hub-prefixed suffixes are filtered out by the caller
// before this is reached, so they never classify here.
func classifyLegacyBackupSuffix(suffix string) (bucket int, ok bool) {
	switch {
	case strings.Contains(suffix, "mcp-sync"):
		return legacyBucketMcpSync, true
	case strings.HasPrefix(suffix, "phase2"):
		return legacyBucketPhase2, true
	case matchesPlainTimestampSuffix(suffix):
		return legacyBucketPlain, true
	case matchesUnderscoreDateSuffix(suffix):
		return legacyBucketDashDate, true
	default:
		return 0, false
	}
}

// matchesPlainTimestampSuffix reports whether suffix is exactly the
// bak-YYYYMMDD-HHMMSS shape (8 digits, dash, 6 digits) with no trailing
// codename token.
func matchesPlainTimestampSuffix(suffix string) bool {
	_, err := time.Parse("20060102-150405", suffix)
	return err == nil
}

// matchesUnderscoreDateSuffix reports whether suffix is exactly the
// older bak-YYYY-MM-DD_HH-MM-SS shape.
func matchesUnderscoreDateSuffix(suffix string) bool {
	_, err := time.Parse("2006-01-02_15-04-05", suffix)
	return err == nil
}

// parseLegacyBackupTime extracts a best-effort time from a legacy backup
// filename suffix for newest-first ordering. It tries the whole suffix
// against each known layout, then falls back to scanning for an embedded
// date/timestamp token (covers suffixes like "2026-04-15-mcp-sync" where
// the codename trails the date). Returns the zero time when nothing
// parses — such files still sort, just last within their bucket.
func parseLegacyBackupTime(suffix string) time.Time {
	for _, layout := range legacyBackupTimeLayouts {
		if ts, err := time.Parse(layout, suffix); err == nil {
			return ts
		}
	}
	// Embedded-token fallback: try a leading YYYYMMDD-HHMMSS or
	// YYYY-MM-DD prefix of the suffix (the common "date then codename"
	// real-world shape).
	for _, n := range []int{len("20060102-150405"), len("2006-01-02_15-04-05"), len("2006-01-02")} {
		if len(suffix) < n {
			continue
		}
		head := suffix[:n]
		for _, layout := range legacyBackupTimeLayouts {
			if ts, err := time.Parse(layout, head); err == nil {
				return ts
			}
		}
	}
	return time.Time{}
}

// LegacyBackupsNewestFirst returns every legacy-codename backup of
// livePath — backups written under prefixes that predate the current
// ".bak-mcp-local-hub-<ts>" naming (the April-2026 mcp-sync→mcp-local-hub
// codename rename and earlier install artifacts). Results are grouped by
// bucket priority (mcp-sync, plain-timestamp, phase2, underscore-date)
// and ordered newest-first within each bucket by a best-effort timestamp
// parsed from the filename.
//
// The current "-mcp-local-hub-" backups and the "-original" sentinel are
// NEVER included — those are handled by BackupsNewestFirst. Returns an
// empty slice (not nil) when no legacy backups exist; an error only on a
// filesystem read failure. The clientName parameter is reserved for
// future per-client diagnostic context (unused today, mirroring
// BackupsNewestFirst).
//
// Demigrate consults this AFTER exhausting every mcp-local-hub backup
// without finding a pre-hub form, and BEFORE the RemoveEntry last resort,
// so a user who upgraded across the codename rename recovers their true
// pre-hub state instead of having the entry deleted — see
// work-items/bugs/2026-05-15-demigrate-fallback-when-no-pre-hub-form.md.
//
// Like BackupsNewestFirst, the directory enumeration runs under
// withConfigLock keyed on livePath so the legacy-backup selection is
// serialized against concurrent backup writes (b1 residual race).
func LegacyBackupsNewestFirst(livePath, clientName string) ([]string, error) {
	var out []string
	err := withConfigReadLock(livePath, func() error {
		var e error
		out, e = legacyBackupsNewestFirstLocked(livePath, clientName)
		return e
	})
	return out, err
}

func legacyBackupsNewestFirstLocked(livePath, _ string) ([]string, error) {
	dir := filepath.Dir(livePath)
	base := filepath.Base(livePath)
	bakPrefix := base + ".bak-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	type legacyBak struct {
		path   string
		bucket int
		ts     time.Time
	}
	var found []legacyBak
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, bakPrefix) {
			continue
		}
		suffix := strings.TrimPrefix(name, bakPrefix)
		// Exclude every current-codename backup (timestamped + sentinel).
		// "mcp-local-hub-..." suffixes belong to BackupsNewestFirst.
		if strings.HasPrefix(suffix, "mcp-local-hub-") {
			continue
		}
		bucket, ok := classifyLegacyBackupSuffix(suffix)
		if !ok {
			continue
		}
		found = append(found, legacyBak{
			path:   filepath.Join(dir, name),
			bucket: bucket,
			ts:     parseLegacyBackupTime(suffix),
		})
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].bucket != found[j].bucket {
			return found[i].bucket < found[j].bucket
		}
		// Newest first within a bucket. Equal/zero timestamps fall back
		// to reverse-lexicographic path for deterministic ordering.
		if !found[i].ts.Equal(found[j].ts) {
			return found[i].ts.After(found[j].ts)
		}
		return found[i].path > found[j].path
	})
	out := make([]string, 0, len(found))
	for _, b := range found {
		out = append(out, b.path)
	}
	return out, nil
}

// latestBackup returns the most recent mcp-local-hub backup path for
// livePath. Timestamped copies (livePath + ".bak-mcp-local-hub-<ts>[-n]")
// take precedence over the pristine "-original" sentinel; within
// timestamped copies the lexicographically-largest name wins (timestamps
// use the 20060102-150405 layout and same-second collision suffixes sort
// after the base name).
// Directories with matching names are ignored. Returns ("", false, nil)
// when no backup files are present and (_, _, err) on filesystem error.
// The second parameter (clientName) is currently unused but reserved for
// future per-client log/diagnostic context.
//
// Kept for callers that only need the single newest path; new code
// iterating through every candidate should use BackupsNewestFirst
// instead (see demigrate.go).
func latestBackup(livePath, _ string) (string, bool, error) {
	dir := filepath.Dir(livePath)
	prefix := filepath.Base(livePath) + ".bak-mcp-local-hub-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	var timestamped []string
	var original string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(name, prefix)
		if suffix == "original" {
			original = filepath.Join(dir, name)
			continue
		}
		timestamped = append(timestamped, filepath.Join(dir, name))
	}
	if len(timestamped) > 0 {
		sort.Strings(timestamped)
		return timestamped[len(timestamped)-1], true, nil
	}
	if original != "" {
		return original, true, nil
	}
	return "", false, nil
}

// extractHeaders pulls a string-keyed string map out of a parsed JSON/TOML
// node at the given field name. Returns nil when the field is missing,
// the wrong type, or contains no string values. Used by adapter GetEntry
// implementations so install rollback's priorEntry snapshot round-trips
// Headers losslessly.
func extractHeaders(raw map[string]any, field string) map[string]string {
	rawMap, ok := raw[field].(map[string]any)
	if !ok {
		return nil
	}
	hdrs := make(map[string]string, len(rawMap))
	for k, v := range rawMap {
		if s, ok := v.(string); ok {
			hdrs[k] = s
		}
	}
	if len(hdrs) == 0 {
		return nil
	}
	return hdrs
}

// mcpEntryDisabled reports whether a parsed client entry is configured but
// inactive. Most JSON-family clients use disabled:true; OpenCode/MiMoCode-style
// clients use enabled:false. Missing flags preserve the historical active
// default.
func mcpEntryDisabled(raw map[string]any) bool {
	if disabled, ok := raw["disabled"].(bool); ok && disabled {
		return true
	}
	if enabled, present := raw["enabled"]; present {
		if b, ok := enabled.(bool); ok && !b {
			return true
		}
	}
	return false
}
