package clients

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// RestoreWithSnapshot makes a restore undoable by saving the displaced live
// bytes before the overwrite, under the same lock used by other Hub writers.
// A missing live config needs no snapshot. On restore failure, a completed
// snapshot remains available to the caller.
func RestoreWithSnapshot(client Client, backupPath string) (string, error) {
	l, ok := client.(*lockingClient)
	if !ok || l == nil || l.Client == nil {
		return "", errors.New("restore with snapshot requires a lock-owned client")
	}
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return "", err
	}
	var snapshot string
	err := l.withMutationLock(func() error {
		// Use the concrete adapter twice; the decorator would re-enter the lock.
		path, err := l.Client.Backup()
		if err != nil {
			var notInstalled *ErrClientNotInstalled
			if !errors.As(err, &notInstalled) {
				return fmt.Errorf("snapshot current config before restore: %w", err)
			}
		} else {
			snapshot = path
		}
		return l.Client.Restore(backupPath)
	})
	return snapshot, err
}

// pruneOldTimestamped removes excess unprotected timestamped backups.
// A protected backup occupies a retained slot. The pristine sentinel stays outside rotation.
// Errors during listing or removal are intentionally swallowed — pruning is
// best-effort; a failed unlink must not break a successful Backup call.
func pruneOldTimestamped(livePath string, keepN int, protectedPath string) {
	pruneOldTimestampedWithRemove(livePath, keepN, protectedPath, os.Remove)
}

// The caller holds the config lock. Automatic rotation ignores the outcome,
// while explicit cleanup reports completed removals and individual failures.
func pruneOldTimestampedWithRemove(livePath string, keepN int, protectedPath string, remove func(string) error, promisedNames ...string) (removed []string, failures []BackupRemovalFailure, err error) {
	paths, err := timestampedBackupRetentionCandidates(livePath, keepN, protectedPath, promisedNames...)
	if err != nil {
		return nil, nil, err
	}
	// Compact successes in plan order. The output can never overtake the input.
	removed = paths[:0]
	for _, path := range paths {
		if err := remove(path); err != nil {
			failures = append(failures, BackupRemovalFailure{path, err})
			continue
		}
		removed = append(removed, path)
	}
	return removed, failures, nil
}

// BackupRemovalFailure identifies a failed unlink for the operator log.
type BackupRemovalFailure struct {
	Path string
	Err  error
}

// CleanTimestampedBackups applies an explicit cleanup to a live config.
// Recompute the entire plan under the writer lock. A preview can go stale
// while another process is publishing a backup or changing the retained set.
// As before, individual unlink failures are best-effort. A lock release
// error does not undo files already removed.
func CleanTimestampedBackups(livePath string, keepN int) (removed []string, failures []BackupRemovalFailure, err error) {
	err = withConfigLock(livePath, func() error {
		removed, failures, err = pruneOldTimestampedWithRemove(livePath, keepN, "", os.Remove)
		return err
	})
	return removed, failures, err
}

// TimestampedBackupRetentionCandidates plans retention for one live config.
// It enumerates only recognized regular timestamped backups. The pristine
// sentinel, protected checkpoints, and unclassified names stay outside the
// set. Use this only for preview. CleanTimestampedBackups owns deletion.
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
