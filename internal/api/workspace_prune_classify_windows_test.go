//go:build windows

package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestClassifyWorkspaceOrphanUnavailableDriveSuppressesFallbacks(t *testing.T) {
	driveRoot := firstUnallocatedDriveRoot(t)
	now := time.Now().UTC()
	suffix := now.Format("20060102T150405.000000000")
	paths := []struct {
		name string
		path string
	}{
		{
			name: "stale activity",
			path: filepath.Join(driveRoot, "mcphub-unavailable-"+suffix),
		},
		{
			name: "agent-worktree path",
			path: filepath.Join(driveRoot, ".claude", "worktrees", "agent-"+suffix),
		},
	}
	opts := ClassifyOpts{
		PruneDeadWorktrees: true,
		IdleThreshold:      48 * time.Hour,
		LastToolsCallAt:    now.Add(-72 * time.Hour),
		Now:                now,
	}
	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			if reason, orphan := ClassifyWorkspaceOrphan(tc.path, opts); orphan {
				t.Fatalf("ClassifyWorkspaceOrphan(%q) = %q, true; unavailable storage must be preserved", tc.path, reason)
			}
		})
	}
}

func firstUnallocatedDriveRoot(t *testing.T) string {
	t.Helper()
	getLogicalDrives := syscall.NewLazyDLL("kernel32.dll").NewProc("GetLogicalDrives")
	mask, _, callErr := getLogicalDrives.Call()
	if mask == 0 {
		t.Fatalf("GetLogicalDrives failed: %v", callErr)
	}
	for index := 0; index < 26; index++ {
		if mask&(uintptr(1)<<uint(index)) == 0 {
			return string(rune('A'+index)) + ":" + string(os.PathSeparator)
		}
	}
	t.Skip("all drive letters are allocated")
	return ""
}
