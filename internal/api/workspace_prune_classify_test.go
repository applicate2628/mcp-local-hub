package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestClassifyWorkspaceOrphan is the table test for the single orphan-
// classification owner. It exercises the three shipped signals plus the
// healthy-and-disabled cases against real on-disk paths.
func TestClassifyWorkspaceOrphan(t *testing.T) {
	live := t.TempDir() // an existing directory (not an agent worktree)
	deleted := filepath.Join(t.TempDir(), "no-such", "ws")
	agent := "d:/dev/x/.claude/worktrees/agent-abc/sub"

	// deadWT: an existing dir that is a leftover git linked worktree whose admin
	// dir is gone → IsDeadGitWorktreePath true (gated by opts.PruneDeadWorktrees).
	// REALISTIC `git worktree remove` shape: the parent `.git/worktrees/` dir
	// survives; only the `<name>` leaf is gone (the Finding-2 parent-exists guard
	// requires the parent present before treating ENOENT as a genuine removal).
	deadWT := t.TempDir()
	deadWorktreesParent := filepath.Join(t.TempDir(), "main", ".git", "worktrees")
	if err := os.MkdirAll(deadWorktreesParent, 0o755); err != nil {
		t.Fatalf("mkdir dead worktrees parent: %v", err)
	}
	deadAdmin := filepath.Join(deadWorktreesParent, "gone") // parent exists; leaf never created
	if err := os.WriteFile(filepath.Join(deadWT, ".git"), []byte("gitdir: "+deadAdmin+"\n"), 0o600); err != nil {
		t.Fatalf("write .git file: %v", err)
	}

	now := time.Now()

	tests := []struct {
		name       string
		path       string
		opts       ClassifyOpts
		wantReason WorkspaceOrphanReason
		wantOrphan bool
	}{
		{
			name:       "agent worktree → agent-worktree",
			path:       agent,
			opts:       ClassifyOpts{Now: now},
			wantReason: OrphanReasonAgentWorktree,
			wantOrphan: true,
		},
		{
			name:       "deleted dir → deleted-dir",
			path:       deleted,
			opts:       ClassifyOpts{Now: now},
			wantReason: OrphanReasonDeletedDir,
			wantOrphan: true,
		},
		{
			name:       "dead worktree, gate ON → dead-worktree",
			path:       deadWT,
			opts:       ClassifyOpts{PruneDeadWorktrees: true, Now: now},
			wantReason: OrphanReasonDeadWorktree,
			wantOrphan: true,
		},
		{
			name:       "dead worktree, gate OFF → healthy (signal disabled)",
			path:       deadWT,
			opts:       ClassifyOpts{PruneDeadWorktrees: false, Now: now},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name:       "live dir, no idle threshold → healthy",
			path:       live,
			opts:       ClassifyOpts{Now: now},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name: "idle past threshold → idle",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-72 * time.Hour),
				Now:             now,
			},
			wantReason: OrphanReasonIdle,
			wantOrphan: true,
		},
		{
			name: "activity exactly at threshold → healthy",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-48 * time.Hour),
				Now:             now,
			},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name: "idle threshold 0 disables idle → healthy",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   0,
				LastToolsCallAt: now.Add(-72 * time.Hour),
				Now:             now,
			},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name: "recently active within threshold → healthy",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-1 * time.Hour),
				Now:             now,
			},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name: "zero activity timestamp never idle-pruned",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: time.Time{},
				Now:             now,
			},
			wantReason: "",
			wantOrphan: false,
		},
		{
			name: "agent worktree wins over idle (priority)",
			path: agent,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-72 * time.Hour),
				Now:             now,
			},
			wantReason: OrphanReasonAgentWorktree,
			wantOrphan: true,
		},
		{
			name: "deleted dir wins over idle (priority)",
			path: deleted,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-72 * time.Hour),
				Now:             now,
			},
			wantReason: OrphanReasonDeletedDir,
			wantOrphan: true,
		},
		{
			// A deleted dir with the dead-worktree gate ON still classifies as
			// deleted-dir: WorkspaceDirDeleted (ENOENT) fires before the
			// dead-worktree case, and IsDeadGitWorktreePath requires the dir to
			// still exist, so the two are mutually exclusive — deleted-dir wins.
			name: "deleted dir wins over dead-worktree (priority + mutual exclusion)",
			path: deleted,
			opts: ClassifyOpts{
				PruneDeadWorktrees: true,
				Now:                now,
			},
			wantReason: OrphanReasonDeletedDir,
			wantOrphan: true,
		},
		{
			name: "dead worktree wins over idle (priority)",
			path: deadWT,
			opts: ClassifyOpts{
				PruneDeadWorktrees: true,
				IdleThreshold:      48 * time.Hour,
				LastToolsCallAt:    now.Add(-72 * time.Hour),
				Now:                now,
			},
			wantReason: OrphanReasonDeadWorktree,
			wantOrphan: true,
		},
		{
			name: "idle with zero Now disables idle → healthy",
			path: live,
			opts: ClassifyOpts{
				IdleThreshold:   48 * time.Hour,
				LastToolsCallAt: now.Add(-72 * time.Hour),
				Now:             time.Time{},
			},
			wantReason: "",
			wantOrphan: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotReason, gotOrphan := ClassifyWorkspaceOrphan(tc.path, tc.opts)
			if gotOrphan != tc.wantOrphan {
				t.Fatalf("isOrphan = %v, want %v (reason %q)", gotOrphan, tc.wantOrphan, gotReason)
			}
			if gotReason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", gotReason, tc.wantReason)
			}
		})
	}
}

func TestClassifyWorkspaceOrphanRequiresWorkspaceAvailability(t *testing.T) {
	dir := t.TempDir()
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "missing-parent", "workspace")
	resolved := resolveSymlinksBestEffort(path)
	root := filepath.Clean(filepath.VolumeName(resolved) + string(filepath.Separator))
	now := time.Unix(1_000_000, 0)

	for _, tc := range []struct {
		name    string
		pathErr error
		rootErr error
		want    WorkspaceOrphanReason
	}{
		{name: "permission error is not idle", pathErr: os.ErrPermission},
		{name: "I/O error is not idle", pathErr: syscall.EIO},
		{name: "missing root is not a deleted workspace", pathErr: os.ErrNotExist, rootErr: os.ErrNotExist},
		{name: "unreadable root is not a deleted workspace", pathErr: os.ErrNotExist, rootErr: os.ErrPermission},
		{name: "missing nested workspace on a reachable root", pathErr: os.ErrNotExist, want: OrphanReasonDeletedDir},
		{name: "observed directory can be idle", want: OrphanReasonIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stat := func(p string) (os.FileInfo, error) {
				var err error
				switch filepath.Clean(p) {
				case filepath.Clean(resolved):
					err = tc.pathErr
				case root:
					err = tc.rootErr
				default:
					t.Fatalf("unexpected stat of %q", p)
				}
				if err != nil {
					return nil, &os.PathError{Op: "stat", Path: p, Err: err}
				}
				return dirInfo, nil
			}
			got, orphan := classifyWorkspaceOrphan(path, ClassifyOpts{
				IdleThreshold:   time.Hour,
				LastToolsCallAt: now.Add(-2 * time.Hour),
				Now:             now,
			}, stat)
			if got != tc.want || orphan != (tc.want != "") {
				t.Errorf("classification = (%q, %v), want (%q, %v)", got, orphan, tc.want, tc.want != "")
			}
		})
	}
}
