//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"

	"golang.org/x/sys/windows"
)

func TestSerenaOwnedTreeReadonlyCleanup(t *testing.T) {
	qualification, cancelQualification := context.WithTimeout(context.Background(), time.Minute)
	defer cancelQualification()
	executable, imageBytes, err := qualifyPreparedSerenaFile(qualification, os.Getenv("COMSPEC"), 64<<20)
	if err != nil {
		t.Fatal("qualify original inert command", err)
	}
	policySHA, err := DefaultSerenaPreparationPolicy().IdentitySHA256()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"readonly-file", "readonly-survivor", "foreign-hardlink", "mapped-image"} {
		t.Run(mode, func(t *testing.T) {
			namespace := apitest.ShortHardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(namespace))
			work, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			workDeadline, _ := work.Deadline()
			cleanupDeadline := workDeadline.Add(10 * time.Second)
			request := SerenaOwnedTreeRequest{
				Namespace: namespace, PackageIdentitySHA256: strings.Repeat("c", 64),
				OperationID: "readonly-" + mode, GenerationID: "generation",
				Kind: "attempt", Limits: DefaultSerenaTreeLimits(),
			}
			acquire := func(r SerenaOwnedTreeRequest) *SerenaOwnedTree {
				t.Helper()
				tree, err := acquireSerenaPreparationTree(work, cleanupDeadline, r)
				if tree != nil {
					t.Cleanup(func() {
						closed, err := tree.Close()
						if err != nil || !closed.Attempted || !closed.Closed {
							t.Error("original tree handles did not close", err)
						}
					})
				}
				if err != nil || tree == nil {
					t.Fatal("acquire original tree", err)
				}
				return tree
			}
			var survivor *SerenaOwnedTree
			var survivorRoot string
			if mode == "readonly-survivor" {
				generation := request
				generation.Kind = "generation"
				survivor = acquire(generation)
				survivorRoot, err = survivor.WorkingDirectory(work)
				if err != nil {
					t.Fatal(err)
				}
				request.survivors = []*SerenaOwnedTree{survivor}
			}
			tree := acquire(request)
			root, err := tree.WorkingDirectory(work)
			if err != nil {
				t.Fatal(err)
			}
			cache := filepath.Join(root, "git-cache")
			if err := os.Mkdir(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			leaf := filepath.Join(cache, "object")
			payload := []byte("immutable git cache object\n")
			if mode == "mapped-image" {
				payload = imageBytes
			}
			if err := os.WriteFile(leaf, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			var survivingLink string
			if survivor != nil {
				survivingLink = filepath.Join(survivorRoot, "installed-object")
			} else if mode == "foreign-hardlink" {
				survivingLink = filepath.Join(namespace, "foreign-object")
			}
			if survivingLink != "" {
				if err := os.Link(leaf, survivingLink); err != nil {
					t.Fatal("create hardlink fixture", err)
				}
			}
			attributes := func(path string) uint32 {
				t.Helper()
				name, err := windows.UTF16PtrFromString(path)
				if err != nil {
					t.Fatal(err)
				}
				value, err := windows.GetFileAttributes(name)
				if err != nil {
					t.Fatal("read native fixture attributes", err)
				}
				return value
			}
			// These exact, newly created test fixtures alone receive READONLY.
			// The production deletion must preserve attributes on any survivor.
			for _, path := range []string{leaf, cache, root} {
				name, err := windows.UTF16PtrFromString(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := windows.SetFileAttributes(name, attributes(path)|windows.FILE_ATTRIBUTE_READONLY); err != nil {
					t.Fatal("mark fixture readonly", err)
				}
			}
			if attributes(leaf)&windows.FILE_ATTRIBUTE_READONLY == 0 {
				t.Fatal("fixture has no native READONLY attribute")
			}
			if mode == "readonly-file" {
				name, err := windows.UTF16PtrFromString(root)
				if err != nil {
					t.Fatal(err)
				}
				other, err := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				if err == nil {
					closeErr := windows.CloseHandle(other)
					t.Fatal("original root no longer excludes foreign delete handles", closeErr)
				}
				if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatal("root custody probe did not reach the sharing check", err)
				}
			}
			var survivorBefore SerenaTreeInventory
			if survivor != nil {
				survivorBefore, err = survivor.Inventory(work)
				if err != nil || len(survivorBefore.Objects) != 1 || survivorBefore.Objects[0].Links != 2 {
					t.Fatal("observe original generation survivor", err)
				}
			}
			if mode == "mapped-image" {
				name, err := windows.UTF16PtrFromString(leaf)
				if err != nil {
					t.Fatal(err)
				}
				file, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					t.Fatal("open owned image fixture", err)
				}
				const secImage = 0x01000000
				mapping, mapErr := windows.CreateFileMapping(file, nil, windows.PAGE_READONLY|secImage, 0, 0, nil)
				closeErr := windows.CloseHandle(file)
				if mapErr != nil || closeErr != nil {
					if mapErr == nil {
						closeErr = errors.Join(closeErr, windows.CloseHandle(mapping))
					}
					t.Fatal("create native image section", errors.Join(mapErr, closeErr))
				}
				t.Cleanup(func() {
					if err := windows.CloseHandle(mapping); err != nil {
						t.Error("close original image section", err)
					}
				})
				view, err := windows.MapViewOfFile(mapping, windows.FILE_MAP_READ, 0, 0, 0)
				if err != nil {
					t.Fatal("map original image section", err)
				}
				t.Cleanup(func() {
					if err := windows.UnmapViewOfFile(view); err != nil {
						t.Error("unmap original image view", err)
					}
				})
			}
			// Removal uses an actual successfully closed contained invocation
			// with this operation identity, never synthetic native evidence.
			command, err := runPreparedSerenaInvocation(work, preparedSerenaInvocation{
				OperationID: request.OperationID, Executable: executable, Args: []string{"/d", "/c", "exit", "0"},
				Environment: os.Environ(), WorkingDir: root, PolicySHA256: policySHA,
				CleanupLimit: 10 * time.Second, AbsoluteCleanupDeadline: cleanupDeadline,
				StdoutLimit: 1 << 20, StderrLimit: 1 << 20,
			})
			if err != nil || !command.Closure.complete(request.OperationID) || !command.Closure.RootExitKnown || command.Closure.RootExitCode != 0 {
				t.Fatal("original inert command did not close successfully", err)
			}
			cleanup, cancelCleanup := context.WithDeadline(context.WithoutCancel(work), cleanupDeadline)
			defer cancelCleanup()
			receipt, err := tree.RemoveOwned(cleanup, true, command.Closure)
			switch mode {
			case "foreign-hardlink":
				if err == nil || !strings.Contains(err.Error(), "SERENA_TREE_FOREIGN_HARDLINK") || receipt.Complete() || receipt.DeleteAttempts != 0 {
					t.Fatal("foreign hardlink was admitted for cleanup", err)
				}
			case "mapped-image":
				if !errors.Is(err, windows.STATUS_CANNOT_DELETE) || receipt.Complete() {
					t.Fatal("mapped image section was not refused", err)
				}
			default:
				if err != nil || !receipt.Complete() {
					t.Fatal("readonly owned cleanup did not complete", err)
				}
				if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("owned root remains after completed cleanup", err)
				}
			}
			if mode == "foreign-hardlink" || mode == "mapped-image" {
				if attributes(leaf)&windows.FILE_ATTRIBUTE_READONLY == 0 {
					t.Fatal("refused deletion changed the readonly object")
				}
				if got, err := os.ReadFile(leaf); err != nil || string(got) != string(payload) {
					t.Fatal("refused deletion changed the original file", err)
				}
			}
			if survivingLink != "" {
				if attributes(survivingLink)&windows.FILE_ATTRIBUTE_READONLY == 0 {
					t.Fatal("cleanup cleared the survivor's readonly attribute")
				}
				if got, err := os.ReadFile(survivingLink); err != nil || string(got) != string(payload) {
					t.Fatal("cleanup changed surviving hardlink content", err)
				}
			}
			if survivor != nil {
				after, err := survivor.Inventory(cleanup)
				if err != nil || len(after.Objects) != 1 {
					t.Fatal("observe surviving generation", err)
				}
				beforeObject, afterObject := survivorBefore.Objects[0], after.Objects[0]
				if beforeObject.Device != afterObject.Device || beforeObject.FileID != afterObject.FileID || beforeObject.ContentSHA256 != afterObject.ContentSHA256 || afterObject.Links != 1 {
					t.Fatal("survivor identity, bytes or link count changed unexpectedly")
				}
				receipt, err := survivor.RemoveOwned(cleanup, true, command.Closure)
				if err != nil || !receipt.Complete() {
					t.Fatal("remaining owned generation cleanup did not complete", err)
				}
			}
		})
	}
}
