package api

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// TestClassifyWorkspaceOrphan is the table test for the single orphan-
// classification owner. It exercises the four shipped signals plus the
// healthy-and-disabled cases against real on-disk paths.
func TestClassifyWorkspaceOrphan(t *testing.T) {
	live := t.TempDir() // an existing directory (not an agent worktree)
	deleted := filepath.Join(t.TempDir(), "no-such", "ws")
	agent := filepath.Join(t.TempDir(), ".claude", "worktrees", "agent-abc", "sub")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(live, "not-a-directory")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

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
	stale := ClassifyOpts{IdleThreshold: time.Hour, LastToolsCallAt: now.Add(-2 * time.Hour), Now: now}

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
			name:       "agent worktree wins over deleted-dir",
			path:       filepath.Join(agent, "missing"),
			opts:       ClassifyOpts{Now: now},
			wantReason: OrphanReasonAgentWorktree,
			wantOrphan: true,
		},
		{name: "regular file is unavailable even when idle", path: file, opts: stale},
		{name: "existing relative path is unavailable", path: ".", opts: stale},
		{name: "missing relative path is unavailable", path: "no-such-relative-workspace", opts: stale},
		{name: "malformed absolute path is unavailable", path: file + "\x00", opts: stale},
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
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "missing-parent", "workspace")
	resolved := resolveSymlinksBestEffort(path)
	root := filepath.VolumeName(resolved) + string(filepath.Separator)
	now := time.Unix(1_000_000, 0)
	opts := ClassifyOpts{
		IdleThreshold:   time.Hour,
		LastToolsCallAt: now.Add(-2 * time.Hour),
		Now:             now,
	}

	for _, tc := range []struct {
		name     string
		pathErr  error
		rootErr  error
		rootInfo os.FileInfo
		want     WorkspaceOrphanReason
	}{
		{name: "permission error is not idle", pathErr: os.ErrPermission},
		{name: "I/O error is not idle", pathErr: syscall.EIO},
		{name: "missing root is not a deleted workspace", pathErr: os.ErrNotExist, rootErr: os.ErrNotExist},
		{name: "unreadable root is not a deleted workspace", pathErr: os.ErrNotExist, rootErr: os.ErrPermission},
		{name: "file at root is not a deleted workspace", pathErr: os.ErrNotExist, rootInfo: fileInfo},
		{name: "missing nested workspace on a reachable root", pathErr: os.ErrNotExist, rootInfo: dirInfo, want: OrphanReasonDeletedDir},
		{name: "observed directory can be idle", want: OrphanReasonIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCalls := []string{resolved}
			if os.IsNotExist(tc.pathErr) {
				wantCalls = append(wantCalls, root)
			}
			var calls []string
			stat := func(p string) (os.FileInfo, error) {
				index := len(calls)
				if index >= len(wantCalls) || p != wantCalls[index] {
					t.Fatalf("unexpected stat of %q after %q; wanted %q", p, calls, wantCalls)
				}
				calls = append(calls, p)
				info, err := dirInfo, tc.pathErr
				if p == root {
					info, err = tc.rootInfo, tc.rootErr
				}
				if err != nil {
					return nil, &os.PathError{Op: "stat", Path: p, Err: err}
				}
				return info, nil
			}
			got, orphan := classifyWorkspaceOrphan(path, opts, stat)
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("stat calls = %q, want %q", calls, wantCalls)
			}
			if got != tc.want || orphan != (tc.want != "") {
				t.Errorf("classification = (%q, %v), want (%q, %v)", got, orphan, tc.want, tc.want != "")
			}
		})
	}

	t.Run("missing root is never itself a deleted workspace", func(t *testing.T) {
		calls := 0
		stat := func(p string) (os.FileInfo, error) {
			calls++
			if p != root || calls != 1 {
				t.Fatalf("unexpected stat of %q on call %d", p, calls)
			}
			return nil, &os.PathError{Op: "stat", Path: p, Err: os.ErrNotExist}
		}
		if reason, orphan := classifyWorkspaceOrphan(root, opts, stat); reason != "" || orphan || calls != 1 {
			t.Errorf("classification = (%q, %v), calls = %d; want preserved root and one observation", reason, orphan, calls)
		}
	})
}
