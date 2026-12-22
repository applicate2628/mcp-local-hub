//go:build windows

package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

// Exercise the command's real composition with native original/staged files.
// Both starts deliberately fail before any child is created: the successor
// rejects its closed original owner, and the prior rejects the namespace.
// Only the legacy metadata lookup is supplied so the readiness branch remains
// observable; this test grants no process-control or successful health proof.
func TestUpgradeSupervisorReadinessFollowsStartedBranchForIdenticalProduct(t *testing.T) {
	f := newQualifiedUpgradeGUICommandWithPrior(t, true)
	api.EnableSupervisorIPCTestPipeIsolation()
	if !strings.Contains(api.SupervisorIPCAddress(f.stateDir), "-test-") {
		t.Fatal("readiness dispatch test requires an isolated absent pipe")
	}
	if !f.current {
		source, err := binaryadmission.CanonicalEntryTargetsV1(filepath.Join(filepath.Dir(filepath.Dir(f.candidate)), binaryadmission.WindowsCanonicalEntryRelativePathV1))
		if err != nil {
			t.Fatal(err)
		}
		targets, err := binaryadmission.CanonicalEntryTargetsV1(f.target)
		if err != nil {
			t.Fatal(err)
		}
		apitest.HardenedDir(t, filepath.Dir(targets.ProductPath))
		for _, pair := range [][2]string{
			{source.CanonicalEntryPath, targets.CanonicalEntryPath},
			{source.ProductPath, targets.ProductPath},
			{source.IdentityPath, targets.IdentityPath},
		} {
			body, err := os.ReadFile(pair[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pair[1], body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	stop := errors.New("readiness composition exercised before transaction construction")
	factoryCalls := 0
	priorFactory, priorLookup := newWindowsProductTxnFn, processLookupIdentityFn
	t.Cleanup(func() {
		newWindowsProductTxnFn, processLookupIdentityFn = priorFactory, priorLookup
	})
	newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
		factoryCalls++
		var original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1
		var stagedSHA string
		var closePrior func() error
		var err error
		if f.current {
			if req.EntrySet != nil || req.EntryBundle == nil || req.EntryBundle.original == nil || req.EntryBundle.prior == nil {
				t.Fatal("current command did not retain its native bundle and prior")
			}
			staged, snapshotErr := req.EntryBundle.original.Snapshot()
			if snapshotErr != nil {
				t.Fatal(snapshotErr)
			}
			stagedSHA = staged.Product.SHA256
			original, err = req.EntryBundle.prior.RuntimeProduct(req.Context)
			closePrior = req.EntryBundle.prior.Close
		} else {
			if req.EntryBundle != nil || req.EntrySet == nil || req.EntrySet.original == nil || req.EntrySet.prior == nil {
				t.Fatal("command did not retain its native set and prior")
			}
			staged, snapshotErr := req.EntrySet.original.Snapshot()
			if snapshotErr != nil {
				t.Fatal(snapshotErr)
			}
			stagedSHA = staged.Product.SHA256
			original, err = req.EntrySet.prior.RuntimeProduct(req.Context)
			closePrior = req.EntrySet.prior.Close
		}
		if err != nil || original == nil {
			t.Fatalf("receive original runtime: %v", err)
		}
		artifact := original.Artifact()
		if artifact.Path != req.ProductPath || artifact.SHA256 != stagedSHA {
			t.Fatal("test must use identical prior/successor Product path and digest")
		}
		if err := closePrior(); err != nil {
			t.Fatal(err)
		}
		retainedPath := filepath.Join(filepath.Dir(req.ProductPath), "prior-kept.exe")
		if err := os.Rename(req.ProductPath, retainedPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(req.ProductPath, f.priorBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		// Windows FileInfo may resolve its file ID lazily in SameFile. Keep
		// both distinct objects addressable at the paths recorded by Stat.
		before, err := os.Stat(retainedPath)
		if err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(req.ProductPath)
		if err != nil || os.SameFile(before, after) {
			t.Fatalf("same-byte successor did not become a different native object: %v", err)
		}
		started := time.Now().UTC()
		owner := api.SupervisorLockOwner{PID: 4242, StartedAt: started.Format(time.RFC3339Nano)}
		if err := api.WriteStateFileAtomic(filepath.Join(req.StateDir, "supervisor.lock.owner.json"), owner); err != nil {
			t.Fatal(err)
		}
		createdUnix := started.Add(-time.Second).Unix()
		processLookupIdentityFn = func(int) (process.ProcessIdentity, error) {
			return process.ProcessIdentity{ExecutablePath: req.ProductPath, CommandLine: `"` + req.ProductPath + `" supervise`, CreationDateUnix: createdUnix}, nil
		}
		// Neither branch may start after these original owners were closed.
		// Readiness must still follow the selected branch after its start error.
		restoreState := api.SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
		defer restoreState()
		for _, branch := range []string{"successor", "prior", "successor"} {
			var launch SupervisorLaunch
			var startErr error
			if branch == "prior" {
				launch, startErr = req.RestartPrior(t.Context(), req.ProductPath)
			} else {
				launch, startErr = req.StartSupervisor(req.ProductPath)
			}
			wantStart := "receive original successor runtime"
			if branch == "prior" {
				wantStart = "namespace/target differs"
			}
			if launch != nil || startErr == nil || !strings.Contains(startErr.Error(), wantStart) {
				if launch != nil {
					retainCanonicalGUIReplayCleanup(t, launch)
				}
				t.Fatalf("%s start crossed the no-process namespace boundary: %v", branch, startErr)
			}
			readyCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			readyErr := req.WaitSupervisorReady(readyCtx, req.ProductPath, artifact)
			cancel()
			want := "DialPipe"
			if branch == "prior" {
				want = "validate original supervisor runtime"
			}
			if readyErr == nil || !strings.Contains(readyErr.Error(), want) {
				t.Fatalf("%s readiness selected the wrong image authority: %v", branch, readyErr)
			}
		}
		return nil, stop
	}
	cmd := newUpgradeCmdReal()
	cmd.SetContext(t.Context())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, upgradeGUIFencedDeps{}, f.input)
	if !errors.Is(err, stop) || err.Error() != stop.Error() || factoryCalls != 1 {
		t.Fatalf("command composition/cleanup=(%v, factory calls %d)", err, factoryCalls)
	}
}
