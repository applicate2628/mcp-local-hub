//go:build windows

package api

import (
	"bytes"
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

// Exercise actual Windows sharing rules while the original generation owner
// retains DELETE access. The strict external reader must remain strict; only
// the original opaque generation can read below its own retained root.
func TestSerenaPreparedGenerationFileKeepsOriginalRoot(t *testing.T) {
	namespace := apitest.ShortHardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(namespace))
	work, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	deadline, _ := work.Deadline()
	request := SerenaOwnedTreeRequest{
		Namespace: namespace, PackageIdentitySHA256: strings.Repeat("a", 64),
		OperationID: "borrowed-file", GenerationID: "generation-borrowed-file",
		Kind: "generation", Limits: DefaultSerenaTreeLimits(),
	}
	tree, err := acquireSerenaPreparationTree(work, deadline.Add(10*time.Second), request)
	if tree != nil {
		t.Cleanup(func() {
			closed, closeErr := tree.Close()
			if closeErr != nil || !closed.Attempted || !closed.Closed {
				t.Error("original generation close", closeErr)
			}
		})
	}
	if err != nil || tree == nil {
		t.Fatal("original generation acquisition", err)
	}
	root, err := tree.WorkingDirectory(work)
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(root, "tools", "fixture")
	if err = os.MkdirAll(tool, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tool, "uv-receipt.toml")
	before := []byte("original receipt")
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	checkStrict := func() {
		t.Helper()
		_, _, readErr := qualifyPreparedSerenaFile(work, path, 1<<20)
		if !errors.Is(readErr, windows.ERROR_SHARING_VIOLATION) && !errors.Is(readErr, windows.STATUS_SHARING_VIOLATION) {
			t.Fatal("strict reader did not observe the retained DELETE root", readErr)
		}
	}
	checkStrict()
	identity, raw, err := tree.qualifyFile(work, path, 1<<20)
	if err != nil || !bytes.Equal(raw, before) || identity.SHA256 != preparedSerenaHash(before) {
		t.Fatalf("original-root read: identity=%+v raw=%q err=%v", identity, raw, err)
	}
	if err = tree.revalidateFile(work, identity); err != nil {
		t.Fatal("same original file revalidation", err)
	}
	checkStrict()
	for _, outside := range []string{root, filepath.Join(namespace, "outside"), filepath.Join(root+"-other", "uv-receipt.toml")} {
		if _, _, err := tree.qualifyFile(work, outside, 1<<20); err == nil || !strings.Contains(err.Error(), "SERENA_PREPARED_FILE_OUTSIDE_GENERATION") {
			t.Fatal("owned reader accepted an outside/root pathname", outside, err)
		}
	}
	if _, _, err := tree.qualifyFile(work, path, int64(len(before)-1)); err == nil {
		t.Fatal("owned reader ignored its byte limit")
	}
	if err = os.WriteFile(path, []byte("modified receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = tree.revalidateFile(work, identity); err == nil || !strings.Contains(err.Error(), "SERENA_PREPARED_FILE_IDENTITY_DRIFT") {
		t.Fatal("owned reader accepted changed file content", err)
	}
	// A copied inert command exercises the metadata-executable invocation path.
	// Its original native/IO closure is also the only removal admission below.
	_, commandRaw, err := qualifyPreparedSerenaFile(work, os.Getenv("COMSPEC"), 64<<20)
	if err != nil {
		t.Fatal("strict external command fixture", err)
	}
	commandPath := filepath.Join(tool, "probe.exe")
	if err = os.WriteFile(commandPath, commandRaw, 0600); err != nil {
		t.Fatal(err)
	}
	commandFile, _, err := tree.qualifyFile(work, commandPath, 64<<20)
	if err != nil {
		t.Fatal("owned command fixture", err)
	}
	policySHA, err := DefaultSerenaPreparationPolicy().IdentitySHA256()
	if err != nil {
		t.Fatal(err)
	}
	invocation := preparedSerenaInvocation{
		OperationID: request.OperationID, Executable: commandFile, generation: tree,
		Args: []string{"/d", "/c", "exit", "0"}, Environment: os.Environ(), WorkingDir: root,
		PolicySHA256: policySHA, CleanupLimit: 10 * time.Second,
		AbsoluteCleanupDeadline: deadline.Add(10 * time.Second),
		StdoutLimit:             1 << 20, StderrLimit: 1 << 20,
	}
	for _, mode := range []string{"missing-generation", "wrong-operation", "wrong-working-directory"} {
		refused := invocation
		switch mode {
		case "missing-generation":
			refused.generation = nil
		case "wrong-operation":
			refused.OperationID = "other-operation"
		case "wrong-working-directory":
			refused.WorkingDir = namespace
		}
		result, refusal := runPreparedSerenaInvocation(work, refused)
		if refusal == nil || result.Closure.nativeEvidence != nil {
			t.Fatal("invalid generation invocation reached the native factory", mode, refusal)
		}
		if mode == "missing-generation" {
			if !errors.Is(refusal, windows.ERROR_SHARING_VIOLATION) && !errors.Is(refusal, windows.STATUS_SHARING_VIOLATION) {
				t.Fatal("nil generation bypassed the strict reader", refusal)
			}
		} else if !strings.Contains(refusal.Error(), "SERENA_PREPARED_INVOCATION_GENERATION_DRIFT") {
			t.Fatal("wrong generation invocation was not rejected at binding", mode, refusal)
		}
	}
	command, err := runPreparedSerenaInvocation(work, invocation)
	if err != nil || !command.Closure.complete(request.OperationID) || !command.Closure.RootExitKnown || command.Closure.RootExitCode != 0 {
		t.Fatal("borrowed original executable invocation did not close successfully", err)
	}
	checkStrict()
	cleanup, cancelCleanup := context.WithDeadline(context.WithoutCancel(work), deadline.Add(10*time.Second))
	defer cancelCleanup()
	removed, err := tree.RemoveOwned(cleanup, true, command.Closure)
	if err != nil || !removed.Complete() {
		t.Fatal("temporary read handles or original generation did not settle", err)
	}
	if _, err = os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("removed original generation remains", err)
	}
	if _, _, err = tree.qualifyFile(cleanup, path, 1<<20); err == nil || !strings.Contains(err.Error(), "SERENA_TREE_ROOT_UNAVAILABLE") {
		t.Fatal("closed original capability was reused", err)
	}
}

func TestSerenaPreparedGenerationFilePolicyBounds(t *testing.T) {
	for _, mode := range []string{"handles", "encoded-path"} {
		t.Run(mode, func(t *testing.T) {
			namespace := hardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(namespace))
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			limits := DefaultSerenaTreeLimits()
			good, refused, cause := "x", filepath.Join("d", "x"), "SERENA_TREE_DEPTH_HANDLE_LIMIT"
			if mode == "handles" {
				limits.OpenHandles = 4
			} else {
				// One supplementary Unicode character occupies two UTF-16
				// code units. The exact relative-name boundary is four bytes.
				limits.EncodedPathBytes = 4
				good, refused, cause = "\U0001F600", "\U0001F600x", "SERENA_TREE_RECORD_LIMIT"
			}
			request := SerenaOwnedTreeRequest{
				Namespace: namespace, PackageIdentitySHA256: strings.Repeat("b", 64),
				OperationID: "file-policy-" + mode, GenerationID: "generation-" + mode,
				Kind: "generation", Limits: limits,
			}
			tree, err := acquireSerenaPreparationTree(ctx, deadline.Add(10*time.Second), request)
			if tree != nil {
				t.Cleanup(func() {
					closed, closeErr := tree.Close()
					if closeErr != nil || !closed.Attempted || !closed.Closed {
						t.Error("original generation close", closeErr)
					}
				})
			}
			if err != nil || tree == nil {
				t.Fatal("original bounded generation acquisition", err)
			}
			root, err := tree.WorkingDirectory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, relative := range []string{good, refused} {
				path := filepath.Join(root, relative)
				if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, raw, err := tree.qualifyFile(ctx, filepath.Join(root, good), 1<<20); err != nil || string(raw) != "fixture" {
				t.Fatal("owned reader refused an exact allowed boundary", mode, err)
			}
			if _, _, err := tree.qualifyFile(ctx, filepath.Join(root, refused), 1<<20); err == nil || !strings.Contains(err.Error(), cause) {
				t.Fatal("owned reader exceeded its original policy", mode, err)
			}
		})
	}
}
