//go:build windows

package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/api/apitest"
)

func acquireSerenaRegressionGeneration(t *testing.T) (context.Context, *SerenaOwnedTree, string) {
	t.Helper()
	namespace := apitest.HardenedTempDir(t)
	deadline := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	t.Cleanup(cancel)

	tree, err := AcquireSerenaOwnedTree(ctx, SerenaOwnedTreeRequest{
		Namespace:               namespace,
		PackageIdentitySHA256:   strings.Repeat("a", 64),
		OperationID:             strings.Repeat("b", 32),
		GenerationID:            strings.Repeat("c", 32),
		Kind:                    "generation",
		Limits:                  DefaultSerenaTreeLimits(),
		AbsoluteCleanupDeadline: deadline,
	})
	if tree != nil {
		t.Cleanup(func() {
			if _, err := tree.Close(); err != nil {
				t.Errorf("close generation: %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("acquire generation: %v", err)
	}
	dir, err := tree.WorkingDirectory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, tree, dir
}

func TestSerenaAttemptCleanupPreservesQualifiedReadOnlySurvivor(t *testing.T) {
	ctx, generation, generationDir := acquireSerenaRegressionGeneration(t)
	owner := generation.platform.(*windowsSerenaOwnedTree)
	retained := owner.root
	request := generation.request
	request.Kind = "attempt"
	request.survivors = []*SerenaOwnedTree{generation}
	attempt, err := AcquireSerenaOwnedTree(ctx, request)
	removed := false
	t.Cleanup(func() {
		if attempt != nil && !removed {
			if _, err := attempt.Close(); err != nil {
				t.Errorf("close attempt: %v", err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	attemptDir, err := attempt.WorkingDirectory(ctx)
	if err != nil {
		t.Fatal(err)
	}

	markerDir := filepath.Join(attemptDir, "marker-holder")
	if err := os.Mkdir(markerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(markerDir, "marker.bin"), []byte("ordinary marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	const payload = "read-only survivor bytes"
	survivor := filepath.Join(generationDir, "survivor.bin")
	if err := os.WriteFile(survivor, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(survivor, filepath.Join(attemptDir, "partner.bin")); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(survivor)
	if err != nil {
		t.Fatal(err)
	}
	attrs, err := windows.GetFileAttributes(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.SetFileAttributes(name, attrs); err != nil {
			t.Errorf("restore fixture attributes: %v", err)
		}
	})
	if err := windows.SetFileAttributes(name, attrs&^windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}

	original, raw, err := qualifyPreparedSerenaOwnedFile(ctx, generation, survivor, int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != payload || original.SHA256 != preparedSerenaHash([]byte(payload)) {
		t.Fatal("unexpected original survivor content")
	}
	before := survivorFileInfo(t, generation, survivor)
	if before.NumberOfLinks != 2 || before.FileAttributes&windows.FILE_ATTRIBUTE_READONLY == 0 {
		t.Fatal("expected a read-only file with two names")
	}

	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	executable, _, err := qualifyPreparedSerenaFile(ctx, filepath.Join(systemDir, "cmd.exe"), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	run, err := runPreparedSerenaInvocation(ctx, preparedSerenaInvocation{
		OperationID:             request.OperationID,
		Executable:              executable,
		Args:                    []string{"/d", "/c", "exit", "0"},
		Environment:             []string{"SystemRoot=" + filepath.Dir(systemDir), "TEMP=" + workDir, "TMP=" + workDir},
		WorkingDir:              workDir,
		PolicySHA256:            preparedSerenaHash([]byte("attempt-cleanup-regression")),
		CleanupLimit:            5 * time.Second,
		AbsoluteCleanupDeadline: request.AbsoluteCleanupDeadline,
		StdoutLimit:             4096,
		StderrLimit:             4096,
	})
	if err != nil {
		t.Fatalf("execute system cmd.exe: %v", err)
	}
	if c := run.Closure; !c.complete(request.OperationID) || !c.RootExitKnown || c.RootExitCode != 0 || !c.MembersExited {
		t.Fatal("expected a complete native closure with exit code zero")
	}

	receipt, err := attempt.RemoveOwned(ctx, true, run.Closure)
	if err != nil || !receipt.Complete() {
		t.Fatalf("attempt cleanup incomplete: removed=%t absent=%t pending=%v err=%v",
			receipt.Removed, receipt.Absent, receipt.Pending, err)
	}
	removed = true
	if _, err := os.Lstat(attemptDir); !os.IsNotExist(err) {
		t.Fatalf("expected the attempt directory to be absent: %v", err)
	}

	qualified, raw, err := qualifyPreparedSerenaOwnedFile(ctx, generation, survivor, int64(len(payload)))
	if err != nil {
		t.Fatalf("qualify survivor after cleanup: %v", err)
	}
	if qualified.Path != survivor || qualified.Device != original.Device || qualified.FileID != original.FileID ||
		qualified.SHA256 != original.SHA256 || string(raw) != payload {
		t.Fatal("survivor identity or content changed")
	}
	if generation.platform != owner || owner.root != retained || retained.close.Attempted {
		t.Fatal("generation handle changed during cleanup")
	}
	after := survivorFileInfo(t, generation, survivor)
	if after.FileAttributes != before.FileAttributes || after.NumberOfLinks != before.NumberOfLinks-1 {
		t.Fatalf("survivor attributes or link count: attributes=%#x, links=%d", after.FileAttributes, after.NumberOfLinks)
	}
}

func survivorFileInfo(t *testing.T, tree *SerenaOwnedTree, path string) windows.ByHandleFileInformation {
	t.Helper()
	w := tree.platform.(*windowsSerenaOwnedTree)
	h, err := w.openEntry(w.root.handle, filepath.Base(path), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := h.closeOnce(); err != nil {
			t.Error(err)
		}
	}()
	var info windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h.handle, &info); err != nil {
		t.Fatal(err)
	}
	return info
}
