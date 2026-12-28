package api

import (
	"errors"
	"fmt"
	"mcp-local-hub/internal/clients"
	"os"
	"path/filepath"
	"strings"
)

// BackupsList returns all mcp-local-hub backups found next to managed client
// config files, classified as "original" (sentinel) or "timestamped". Missing
// directories are empty. An incomplete inventory returns an error and no rows.
func (a *API) BackupsList() ([]BackupInfo, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	files, err := clientFiles(home)
	if err != nil {
		return nil, err
	}
	var all []BackupInfo
	for _, c := range files {
		rows, err := a.BackupsListIn(filepath.Dir(c.Path), filepath.Base(c.Path))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.Client, &backupListError{err})
		}
		for i := range rows {
			rows[i].Client = c.Client
		}
		all = append(all, rows...)
	}
	return all, nil
}

// The GUI publishes the error text. Preserve the cause without exposing paths.
type backupListError struct{ cause error }

func (e *backupListError) Error() string { return "backup inventory incomplete" }
func (e *backupListError) Unwrap() error { return e.cause }

// BackupsListIn treats a missing directory as empty. Once a matching entry
// has been observed, even a not-found error from Info invalidates the list.
func (a *API) BackupsListIn(dir, liveName string) ([]BackupInfo, error) {
	entries, err := os.ReadDir(dir)
	if entries == nil && errors.Is(err, os.ErrNotExist) {
		// Windows can also report path not found for an existing regular file.
		if _, statErr := os.Lstat(dir); errors.Is(statErr, os.ErrNotExist) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return backupRows(dir, liveName, entries)
}

func backupRows(dir, liveName string, entries []os.DirEntry) ([]BackupInfo, error) {
	prefix := liveName + ".bak-mcp-local-hub-"
	var out []BackupInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		kind := "timestamped"
		if strings.HasSuffix(name, "-original") {
			kind = "original"
		}
		fi, err := e.Info()
		if err != nil {
			return nil, fmt.Errorf("read backup metadata: %w", err)
		}
		out = append(out, BackupInfo{
			Client:   clientNameFromLive(liveName),
			Path:     filepath.Join(dir, name),
			Kind:     kind,
			ModTime:  fi.ModTime(),
			SizeByte: fi.Size(),
		})
	}
	return out, nil
}

// BackupsClean prunes timestamped backups for managed clients, keeping only
// keepN most recent per client. Sentinels never touched.
// A lock error can accompany paths removed before or despite the failure.
func (a *API) BackupsClean(keepN int) ([]string, error) {
	return a.backupsCleanAll(keepN, false)
}

// BackupsCleanPreview returns the list of backup files that would be removed
// by BackupsClean(keepN) without actually deleting them. Used by the CLI's
// `backups clean --dry-run` flag so users can audit the prune list before
// committing to the deletion.
func (a *API) BackupsCleanPreview(keepN int) ([]string, error) {
	return a.backupsCleanAll(keepN, true)
}

// backupsCleanAll is the shared implementation of BackupsClean and
// BackupsCleanPreview. dryRun=true returns candidate paths without deleting.
func (a *API) backupsCleanAll(keepN int, dryRun bool) ([]string, error) {
	if keepN < 0 {
		return nil, fmt.Errorf("keepN must be >= 0")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var removed []string
	var applyErr error
	files, _ := clientFiles(home) // Cleanup remains best-effort for unresolved clients.
	for _, c := range files {
		paths, err := a.BackupsCleanPreviewIn(filepath.Dir(c.Path), filepath.Base(c.Path), keepN)
		if err != nil || len(paths) == 0 {
			continue // Missing or unreadable client configs have always been skipped.
		}
		if !dryRun {
			paths, err = applyBackupCleanup(c.Path, keepN)
			if err != nil {
				applyErr = errors.Join(applyErr, fmt.Errorf("%s: %w", c.Client, err))
			}
		}
		removed = append(removed, paths...)
	}
	return removed, applyErr
}

// BackupsCleanIn is the tempdir-capable form of BackupsClean.
func (a *API) BackupsCleanIn(dir, liveName string, keepN int) ([]string, error) {
	if keepN < 0 {
		return nil, fmt.Errorf("keepN must be >= 0")
	}
	// Skip the creating lock for empty series. Never apply this unlocked plan.
	paths, err := a.BackupsCleanPreviewIn(dir, liveName, keepN)
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	return applyBackupCleanup(filepath.Join(dir, liveName), keepN)
}

// BackupsCleanPreviewIn previews the same per-client plan used by apply.
func (a *API) BackupsCleanPreviewIn(dir, liveName string, keepN int) ([]string, error) {
	if liveName == "" || liveName == "." || liveName == ".." || filepath.Base(liveName) != liveName || filepath.VolumeName(liveName) != "" || strings.ContainsAny(liveName, "/\\") {
		return nil, fmt.Errorf("backup live name must be a single file name")
	}
	return clients.TimestampedBackupRetentionCandidates(filepath.Join(dir, liveName), keepN)
}

// Configuration-lock errors can embed absolute paths. Keep their causes for
// errors.Is/As without forwarding those paths to the GUI error response.
type backupCleanupError struct{ cause error }

func (e *backupCleanupError) Error() string {
	if errors.Is(e.cause, clients.ErrConfigLockReleaseUnconfirmed) {
		return "backup cleanup lock release unconfirmed"
	}
	return "backup cleanup failed during lock acquisition or inventory"
}

func (e *backupCleanupError) Unwrap() error { return e.cause }

func applyBackupCleanup(livePath string, keepN int) ([]string, error) {
	removed, failures, err := clients.CleanTimestampedBackups(livePath, keepN)
	for _, failure := range failures {
		_ = LogHubMcpEvent("warn", "backup-clean-remove-failed", map[string]any{"path": failure.Path, "err": failure.Err.Error()})
	}
	if err != nil {
		return removed, &backupCleanupError{cause: err}
	}
	return removed, nil
}

// BackupShow returns the contents of the backup file at path.
func (a *API) BackupShow(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// RollbackOriginal restores each client config from its pristine-sentinel
// backup (if present). Returns per-client result so CLI/GUI can report.
func (a *API) RollbackOriginal() ([]RollbackResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var results []RollbackResult
	files, _ := clientFiles(home) // Rollback operates on resolved clients only.
	for _, live := range files {
		sentinel := live.Path + ".bak-mcp-local-hub-original"
		client := live.Client
		if _, err := os.Stat(sentinel); os.IsNotExist(err) {
			results = append(results, RollbackResult{Client: client, Err: "no original backup"})
			continue
		}
		data, err := os.ReadFile(sentinel)
		if err != nil {
			results = append(results, RollbackResult{Client: client, Err: err.Error()})
			continue
		}
		if err := os.WriteFile(live.Path, data, 0600); err != nil {
			results = append(results, RollbackResult{Client: client, Err: err.Error()})
			continue
		}
		results = append(results, RollbackResult{Client: client, Restored: live.Path})
	}
	return results, nil
}

// RollbackResult is one row in a RollbackOriginal report.
type RollbackResult struct {
	Client   string
	Restored string
	Err      string
}

type clientFile struct {
	Client string
	Path   string
}

// clientFiles returns absolute paths to all managed client configs. The home
// argument is retained for call-site symmetry (every caller already resolves
// it) but is unused: config paths resolve through clients.ConfigPathForName.
func clientFiles(_ string) ([]clientFile, error) {
	var resolveErr error
	var out []clientFile
	for _, name := range clients.SupportedClientNames() {
		path, err := clients.ConfigPathForName(name)
		if err != nil {
			resolveErr = errors.Join(resolveErr, fmt.Errorf("%s: %w", name, &backupListError{err}))
			continue
		}
		out = append(out, clientFile{Client: name, Path: path})
	}
	return out, resolveErr
}

// clientNameFromLive maps a live config filename to the canonical client id.
func clientNameFromLive(name string) string {
	switch name {
	case ".claude.json":
		return "claude-code"
	case "config.toml":
		return "codex-cli"
	case "settings.json":
		return "gemini-cli"
	case "mcp_config.json":
		return "antigravity"
	}
	return name
}
