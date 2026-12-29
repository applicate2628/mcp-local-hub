package clients

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// BackupRestoreSource selects which sibling backup the locked restore reads.
type BackupRestoreSource uint8

const (
	RestoreOriginalBackup BackupRestoreSource = iota + 1
	RestoreLatestBackup
	RestoreSelectedBackup
)

type BackupRestoreRequest struct {
	Source                BackupRestoreSource
	Path                  string // Only used for an explicitly selected backup.
	SnapshotBeforeRestore bool
}

type BackupRestoreResult struct {
	BackupPath   string // Set once a source is selected, even if replacement fails.
	SnapshotPath string // If created, remains available on replacement failure.
	Applied      bool   // The writer completed, even if lock release later failed.
}

// RestoreConfigBackup selects and reads the backup, optionally saves the
// current physical config, and replaces it through the normal config writer
// while holding one client mutation lock. No match in either automatic
// selection mode returns an empty result.
func RestoreConfigBackup(client Client, req BackupRestoreRequest) (result BackupRestoreResult, err error) {
	l, ok := client.(*lockingClient)
	if !ok || l == nil || l.Client == nil {
		return result, errors.New("client config restore requires a locking client")
	}
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return result, err
	}
	live := l.Client.ConfigPath()
	switch req.Source {
	case RestoreOriginalBackup, RestoreLatestBackup:
		if req.Path != "" {
			return result, errors.New("automatic backup selection does not accept a path")
		}
		// No sibling backups can exist in a missing directory. Avoid creating
		// client profile directories during a rollback that has nothing to do.
		if _, err := os.Stat(filepath.Dir(live)); os.IsNotExist(err) {
			return result, nil
		} else if err != nil {
			return result, err
		}
	case RestoreSelectedBackup:
		parent := filepath.Dir(live)
		resultPath := filepath.Clean(req.Path)
		gotParent := filepath.Dir(resultPath)
		sameParent := gotParent == parent || (runtime.GOOS == "windows" && strings.EqualFold(gotParent, parent))
		if !sameParent || !strings.HasPrefix(filepath.Base(resultPath), filepath.Base(live)+backupSuffixPrefix) {
			return result, fmt.Errorf("path %q is not a recognized backup for client %q", req.Path, l.Client.Name())
		}
		req.Path = resultPath
	default:
		return result, errors.New("unknown client backup restore source")
	}

	err = l.withMutationLock(func() error {
		var backupPath string
		switch req.Source {
		case RestoreOriginalBackup:
			backupPath = live + originalSentinelSuffix
		case RestoreLatestBackup:
			var err error
			backupPath, err = findLatestBackup(live)
			if err != nil || backupPath == "" {
				return err
			}
		case RestoreSelectedBackup:
			backupPath = req.Path
		}
		info, err := os.Lstat(backupPath)
		if req.Source == RestoreOriginalBackup && os.IsNotExist(err) {
			return nil
		}
		result.BackupPath = backupPath
		if err != nil {
			return err
		}
		// Some adapters share a generic path with unrelated applications.
		// Reuse their ownership guard before either snapshot or replacement.
		if guard, ok := l.Client.(interface{ requireOwnedConfigIfExists() error }); ok {
			if err := guard.requireOwnedConfigIfExists(); err != nil {
				return err
			}
		}
		data, err := readRestoreBackup(backupPath, info)
		if err != nil {
			return err
		}
		if req.SnapshotBeforeRestore {
			result.SnapshotPath, err = writeBackup(live, l.Client.Name(), 0)
			var notInstalled *ErrClientNotInstalled
			if err != nil && !errors.As(err, &notInstalled) {
				return fmt.Errorf("snapshot current config before restore: %w", err)
			}
		}
		if err := WriteConfigFile(live, data); err != nil {
			return err
		}
		result.Applied = true
		return nil
	})
	return result, err
}

func readRestoreBackup(path string, info os.FileInfo) (_ []byte, err error) {
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup path is not a regular file: %s", path)
	}
	f, err := openRemovalSourceFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("backup changed before it could be read: %s", path)
	}
	return io.ReadAll(f)
}

// findLatestBackup picks the newest regular timestamped backup by name.
// A collision suffix sorts after the bare timestamp. The pristine sentinel
// and filenames outside the historical timestamp syntax never participate.
func findLatestBackup(live string) (string, error) {
	dir := filepath.Dir(live)
	prefix := filepath.Base(live) + backupSuffixPrefix
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var latest string
	for _, entry := range entries {
		name := entry.Name()
		suffix, ok := strings.CutPrefix(name, prefix)
		if !ok || name <= latest || len(suffix) < len(backupTimestampLayout) {
			continue
		}
		stamp, counter := suffix[:len(backupTimestampLayout)], suffix[len(backupTimestampLayout):]
		if counter != "" && (len(counter) != 10 || counter[0] != '-' || strings.Trim(counter[1:], "0123456789") != "") {
			continue
		}
		if _, err := time.Parse(backupTimestampLayout, stamp); err != nil {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			latest = name
		}
	}
	if latest == "" {
		return "", nil
	}
	return filepath.Join(dir, latest), nil
}
