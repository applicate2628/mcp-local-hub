//go:build windows

package api

import (
	"context"
	"crypto/sha512"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectProviderPackStageClosesAfterForwardCancellation(t *testing.T) {
	for _, point := range []string{"before output receipt", "during output receipt", "before archive verification", "canceled wait with settled zero exit", "canceled wait with failed exit"} {
		t.Run(point, func(t *testing.T) {
			root, executable := makeTrailPackageFixture(t)
			integrity := writeTrailFirstInstallFixture(t, root)
			tar, err := os.ReadFile(filepath.Join(root, "fixture-tar"))
			if err != nil {
				t.Fatal(err)
			}
			entry := MarketplaceEntry{ID: "trail", Service: "trail", Kind: MarketplaceProjectProviderKind,
				Package: &MarketplaceProjectPackage{Manager: "npm", Name: "@trailhq/trail-code", Bin: "trail", Channel: "latest"}}
			release := &projectProviderRelease{name: entry.Package.Name, version: "1.2.3", bin: entry.Package.Bin,
				binPath: "cli.js", integrity: integrity, digest: sha512.Sum512(tar)}
			a := NewAPI()
			workCtx, cancelWork := context.WithCancel(context.Background())
			defer cancelWork()
			runtime := &windowsGlobalProjectProviderRuntime{executable: executable, workingDir: root, failed: true,
				prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
					if err := run.openCaptureRoot(ctx, root); err != nil {
						return err
					}
					return run.createFiles(ctx, root)
				},
			}
			op := &projectProviderPackageOperation{api: a, ctx: workCtx, cancel: cancelWork, intent: projectProviderPrepareMissing,
				request: ProjectProviderPackageRequest{EntryID: entry.ID}, entry: entry,
				key: projectProviderPackageKey(entry.Package.Name), settler: runtime}
			op.self = op
			runtime.operation = op
			reservation, err := a.reserveProjectProviderPackage(workCtx, op)
			if err != nil {
				t.Fatal(err)
			}
			pack, err := runtime.prepareCommand(workCtx, "pack")
			if err != nil {
				t.Fatal(err)
			}
			attempt := &projectProviderReleaseAttempt{pack: pack, release: release}
			runtime.releaseAttempt = attempt
			t.Cleanup(func() {
				if attempt.archive != nil && !attempt.stage.dispositionAttempted {
					if err := attempt.archive.Close(); err != nil {
						t.Error(err)
					}
				}
				for _, resource := range pack.recorder.resources {
					if resource.view.Acquired && !resource.view.CloseAttempted {
						if err := pack.recorder.closeResource(resource.view.Slot); err != nil {
							t.Errorf("fixture close %s: %v", resource.view.Slot, err)
						}
					}
				}
			})
			if err := attempt.stage.create(workCtx, pack); err != nil {
				t.Fatal(err)
			}
			failedExit := point == "canceled wait with failed exit"
			if failedExit {
				// The fixture stages the tarball before trying to write its
				// shim. Force that write to fail and report a native nonzero exit.
				if err := os.WriteFile(filepath.Join(root, "fixture-shim-drift"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(root, "trail.cmd"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			pack.args = attempt.packArgs()
			if err := pack.execute(workCtx, executable, root, pack.args...); err != nil {
				t.Fatal(err)
			}
			p := &pack.result
			if !p.Root.Known || (p.Root.ExitCode != 0) != failedExit || !p.Native.MembersExited || !p.Settlement.Complete() {
				t.Fatalf("fixture did not settle the expected native exit: known=%t code=%d members exited=%t settled=%t",
					p.Root.Known, p.Root.ExitCode, p.Native.MembersExited, p.Settlement.Complete())
			}
			switch point {
			case "before output receipt":
				cancelWork()
			case "during output receipt":
				pack.readFile = func(file *os.File, buffer []byte) (int, error) {
					n, err := file.Read(buffer)
					cancelWork()
					return n, err
				}
				if err := pack.receiveOutputs(workCtx); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted output receipt returned %v", err)
				}
				pack.readFile = nil
			case "before archive verification":
				if err := pack.receiveOutputs(workCtx); err != nil {
					t.Fatal(err)
				}
				cancelWork()
				if _, err := openProjectProviderArchive(workCtx, attempt.stage.path, pack.stdoutData, release); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted archive verification returned %v", err)
				}
			case "canceled wait with settled zero exit", "canceled wait with failed exit":
				// Use the native fixture's real exit, settlement, and files.
				// Inject only the caller's earlier canceled wait so the two
				// observations arrive in a deterministic order.
				cancelWork()
				p.Cancelled = true
				pack.runErr = errors.Join(workCtx.Err(), errors.New("original foreground exit unproved"), workCtx.Err())
			}
			forwardErr := pack.runErr
			if err := a.finishProjectProviderPackage(reservation, workCtx.Err()); err != nil {
				t.Fatal(err)
			}
			if err := a.CloseOwnedOperations(workCtx); !errors.Is(err, context.Canceled) {
				t.Fatalf("expired close returned %v", err)
			}
			leaf := filepath.Join(attempt.stage.path, "trailhq-trail-code-1.2.3.tgz")
			if _, err := os.Stat(leaf); err != nil || attempt.stage.dispositionAttempted {
				t.Fatalf("expired close entered archive disposition: %v", err)
			}
			closeErr := a.CloseOwnedOperations(context.Background())
			if failedExit {
				if closeErr == nil || attempt.stage.disposed || attempt.stage.leafName != "" || attempt.stage.qualificationErr != nil {
					t.Fatalf("failed pack was eligible for archive qualification or cleanup: %v", closeErr)
				}
				if _, err := os.Stat(leaf); err != nil {
					t.Fatalf("failed pack lost its staged evidence: %v", err)
				}
			} else {
				if closeErr != nil {
					t.Fatalf("fresh close could not settle original pack: %v", closeErr)
				}
				if !attempt.stage.disposed || !pack.preserved {
					t.Fatal("close did not settle the stage and retain the original captures")
				}
				if _, err := os.Stat(attempt.stage.path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("original pack stage remains: %v", err)
				}
			}
			if attempt.install != nil || pack.runErr != forwardErr || forwardErr != nil && projectProviderRunSucceeded(pack) {
				t.Fatal("cleanup replaced the forward error or qualified a forward install")
			}
			a.stdioBridgeAdmissions.mu.Lock()
			pending := len(a.stdioBridgeAdmissions.entries)
			a.stdioBridgeAdmissions.mu.Unlock()
			calls, err := os.ReadFile(filepath.Join(root, "calls"))
			if err != nil || strings.Count(strings.TrimSpace(string(calls)), "\n") != 0 ||
				!strings.HasPrefix(string(calls), "pack ") || (pending == 1) != failedExit || pending > 1 {
				t.Fatalf("cleanup invoked another command or retained the reservation: calls=%q pending=%d error=%v", calls, pending, err)
			}
		})
	}
}
