// internal/gui/backups_actions.go
//
// Per-timestamp backup actions for the Settings → Backups section:
//
//   - POST /api/backups/restore  — overwrite a client's live config from
//     one of its recognized backup files. Snapshots the current live
//     config under the same lock so a mistaken restore is
//     itself reversible.
//   - POST /api/backups/delete   — remove ONE recognized backup file.
//
// Both are DESTRUCTIVE and operate on a filesystem PATH supplied by the
// caller, so the security posture is the load-bearing part. The
// validateBackupTarget gate below pins the requested path to the
// resolving client's own config directory AND the
// `<liveName>.bak-mcp-local-hub-` naming convention, refusing anything
// else — no path traversal, no arbitrary-file write/delete. This mirrors
// the isKnownClient (400 vs 500) split already used by the clean handlers
// in backups.go.
package gui

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"
)

// backupActionsAPI is the narrow seam the restore/delete handlers need.
// Both methods take the ALREADY-VALIDATED absolute backup path (the
// handler runs validateBackupTarget before calling these) so the adapter
// surface stays free of path-validation duties. Behind an interface so
// the handler tests inject a fake and never touch a live client config or
// the real filesystem.
type backupActionsAPI interface {
	// Restore overwrites the named client's live config from backupPath.
	// It first snapshots the CURRENT live config to a fresh timestamped
	// backup (so a mistaken restore is itself undoable), then copies the
	// chosen backup over the live file. backupPath is pre-validated by
	// the handler. The result includes any completed snapshot and records
	// whether replacement completed, even when lock release fails.
	Restore(client, backupPath string) (clients.BackupRestoreResult, error)
	// Delete removes the single backup file at backupPath. backupPath is
	// pre-validated by the handler.
	Delete(backupPath string) error
}

type realBackupActionsAPI struct{}

// Restore resolves the authoritative client and uses its config lock for
// both the safety snapshot and the replacement.
func (realBackupActionsAPI) Restore(client, backupPath string) (clients.BackupRestoreResult, error) {
	c, err := clients.ClientForName(client)
	if err != nil {
		return clients.BackupRestoreResult{}, err
	}
	return clients.RestoreConfigBackup(c, clients.BackupRestoreRequest{
		Source:                clients.RestoreSelectedBackup,
		Path:                  backupPath,
		SnapshotBeforeRestore: true,
	})
}

func (realBackupActionsAPI) Delete(backupPath string) error {
	return os.Remove(backupPath)
}

// backupRestoreRequest / backupDeleteRequest are the JSON bodies. Both
// carry the client id (so we can resolve the authoritative config dir)
// and the absolute backup path the operator chose from the list.
type backupRestoreRequest struct {
	Client string `json:"client"`
	Path   string `json:"path"`
}

type backupDeleteRequest struct {
	Client string `json:"client"`
	Path   string `json:"path"`
}

// registerBackupsActionsRoutes wires the two per-timestamp backup action
// routes. Registered separately from registerBackupsRoutes so this lane
// owns its own file; the central server wiring just needs to call this.
func registerBackupsActionsRoutes(s *Server) {
	s.mux.HandleFunc("/api/backups/restore", s.requireSameOrigin(s.backupsRestoreHandler))
	s.mux.HandleFunc("/api/backups/delete", s.requireSameOrigin(s.backupsDeleteHandler))
}

// validateBackupTarget is the SECURITY GATE for both actions. It proves
// the (client, path) pair names a real, recognized mcp-local-hub backup
// file belonging to that client, and returns the cleaned absolute path
// to operate on.
//
// The checks, in order:
//
//  1. client must be a member of the supported-clients registry (pure
//     membership check — splits "unknown client" 400 from a runtime 500).
//  2. Resolve the client's authoritative live-config path. The ONLY
//     directory a backup may live in is filepath.Dir(configPath); the
//     ONLY filenames allowed start with `<liveBase>.bak-mcp-local-hub-`.
//  3. Clean the requested path and require that filepath.Dir(cleaned)
//     equals the expected backup dir AND filepath.Base(cleaned) carries
//     the expected prefix. filepath.Base strips any `../` traversal
//     components, and the dir-equality check pins the parent directory,
//     so a crafted `path` cannot escape the client's config dir.
//  4. Lstat the resolved path: it must exist and be a REGULAR file (no
//     symlink/reparse-point, no directory) — closes the symlink-redirect
//     hole that a plain os.Stat would follow.
//
// On any failure it returns (cleanedPath, httpStatus, code, error) with
// the caller-appropriate envelope; on success status is 0.
func validateBackupTarget(client, rawPath string) (string, int, string, error) {
	if strings.TrimSpace(client) == "" {
		return "", http.StatusBadRequest, "BACKUPS_TARGET_BAD_PARAM", fmt.Errorf("client required")
	}
	if strings.TrimSpace(rawPath) == "" {
		return "", http.StatusBadRequest, "BACKUPS_TARGET_BAD_PARAM", fmt.Errorf("path required")
	}
	if !isKnownClient(client) {
		return "", http.StatusBadRequest, "BACKUPS_TARGET_UNKNOWN_CLIENT",
			fmt.Errorf("unknown client %q (expected %s)", client, strings.Join(clients.SupportedClientNames(), " | "))
	}
	cfgPath, err := clients.ConfigPathForName(client)
	if err != nil {
		// Runtime fault resolving the config path (e.g. os.UserHomeDir
		// failure) — server-side, not an input bug.
		return "", http.StatusInternalServerError, "BACKUPS_TARGET_RESOLVE_FAILED", err
	}
	expectedDir := filepath.Dir(cfgPath)
	liveBase := filepath.Base(cfgPath)
	prefix := liveBase + ".bak-mcp-local-hub-"

	cleaned := filepath.Clean(rawPath)
	gotDir := filepath.Dir(cleaned)
	gotBase := filepath.Base(cleaned)

	// Pin both the directory and the filename convention. Comparing the
	// cleaned dir to the expected dir defeats `../` traversal; requiring
	// the backup-naming prefix defeats targeting the live config itself
	// or any other sibling file.
	if !pathsEqual(gotDir, expectedDir) || !strings.HasPrefix(gotBase, prefix) {
		return cleaned, http.StatusBadRequest, "BACKUPS_TARGET_NOT_A_BACKUP",
			fmt.Errorf("path %q is not a recognized backup for client %q", rawPath, client)
	}

	// Refuse symlinks / non-regular entries and confirm existence. Lstat
	// does NOT follow a final symlink, so an attacker-planted symlink at
	// the backup path cannot redirect the restore/delete to another file.
	fi, err := os.Lstat(cleaned)
	if err != nil {
		if os.IsNotExist(err) {
			return cleaned, http.StatusNotFound, "BACKUPS_TARGET_NOT_FOUND",
				fmt.Errorf("backup not found: %s", cleaned)
		}
		return cleaned, http.StatusInternalServerError, "BACKUPS_TARGET_STAT_FAILED", err
	}
	if !fi.Mode().IsRegular() {
		return cleaned, http.StatusBadRequest, "BACKUPS_TARGET_NOT_A_BACKUP",
			fmt.Errorf("backup path is not a regular file: %s", cleaned)
	}
	return cleaned, 0, "", nil
}

// pathsEqual compares two filesystem paths for equality after cleaning.
// On Windows path comparison is case-insensitive (the filesystem is), so
// the gate cannot be bypassed by case-flipping a directory component.
func pathsEqual(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if filepath.Separator == '\\' { // Windows
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (s *Server) backupsRestoreHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req backupRestoreRequest
	if err := decodeJSONBodyLimited(w, r, &req, maxControlBodyBytes); err != nil {
		writeDecodeBodyError(w, err, "BAD_REQUEST")
		return
	}
	cleaned, status, code, verr := validateBackupTarget(req.Client, req.Path)
	if status != 0 {
		writeAPIError(w, verr, status, code)
		return
	}
	result, err := s.backupActions.Restore(req.Client, cleaned)
	if err == nil || result.Applied {
		// A failed lock release does not undo a committed replacement.
		s.events.PublishOperatorAction("backup-restore", api.CurrentOSUser(), map[string]any{
			"client":   req.Client,
			"restored": filepath.Base(cleaned),
		})
	}
	if err != nil {
		const code = "BACKUPS_RESTORE_FAILED"
		if !result.Applied && result.SnapshotPath == "" {
			writeAPIError(w, err, http.StatusInternalServerError, code)
			return
		}
		message := err.Error()
		if result.Applied {
			message = "Config restored, but lock release could not be confirmed: " + message
		}
		if result.SnapshotPath != "" {
			message += fmt.Sprintf(". Recovery snapshot: %s", result.SnapshotPath)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":    message,
			"code":     code,
			"applied":  result.Applied,
			"snapshot": result.SnapshotPath,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"restored": cleaned,
		"client":   req.Client,
		"snapshot": result.SnapshotPath,
	})
}
func (s *Server) backupsDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req backupDeleteRequest
	if err := decodeJSONBodyLimited(w, r, &req, maxControlBodyBytes); err != nil {
		writeDecodeBodyError(w, err, "BAD_REQUEST")
		return
	}
	cleaned, status, code, verr := validateBackupTarget(req.Client, req.Path)
	if status != 0 {
		writeAPIError(w, verr, status, code)
		return
	}
	// Never delete the pristine one-shot `-original` sentinel — it captures the
	// user's pre-hub config so a full uninstall can always reach a clean slate
	// (writeBackup in internal/clients). Losing it is unrecoverable. (PR #360.)
	if strings.HasSuffix(filepath.Base(cleaned), "-original") {
		writeAPIError(
			w,
			fmt.Errorf("refusing to delete pristine original backup: %s", cleaned),
			http.StatusBadRequest,
			"BACKUPS_DELETE_ORIGINAL_FORBIDDEN",
		)
		return
	}
	if err := s.backupActions.Delete(cleaned); err != nil {
		writeAPIError(w, err, http.StatusInternalServerError, "BACKUPS_DELETE_FAILED")
		return
	}
	// gui-events.log audit row (deep-review P3 finding): emit only after
	// Delete committed. Identifiers are the client name + deleted
	// backup's basename (not the full absolute path).
	s.events.PublishOperatorAction("backup-delete", api.CurrentOSUser(), map[string]any{
		"client":  req.Client,
		"deleted": filepath.Base(cleaned),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": cleaned,
		"client":  req.Client,
	})
}
