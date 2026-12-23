//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestOrphanPreviewCancelStopsBeforeConfigScan(t *testing.T) {
	calls := 0
	prev := scanClientConfigsFailClosedFn
	scanClientConfigsFailClosedFn = func() ([]string, []string) { calls++; return nil, nil }
	t.Cleanup(func() { scanClientConfigsFailClosedFn = prev })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	snapshotCalled := false
	_, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "filesystem", ManifestDir: t.TempDir(), DryRun: true}, func(probe context.Context) (string, error) {
		snapshotCalled = true
		cancel()
		select {
		case <-probe.Done():
			return "", probe.Err()
		case <-time.After(50 * time.Millisecond):
			return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
		}
	})
	if !snapshotCalled || !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("snapshotCalled=%t err=%v configScans=%d; want cancellation before config scan", snapshotCalled, err, calls)
	}
	rows, err := (&API{}).cleanupOrphans(t.Context(), CleanupOpts{Server: "filesystem", ManifestDir: t.TempDir(), DryRun: true}, func(context.Context) (string, error) {
		return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
	})
	if err != nil || len(rows) != 0 || calls != 0 {
		t.Fatalf("fresh preview rows=%d err=%v scans=%d", len(rows), err, calls)
	}
}

func TestOrphanPreviewCancellationDuringConfigScanCannotReturnResults(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	prev := scanClientConfigsFailClosedFn
	scanClientConfigsFailClosedFn = func() ([]string, []string) { calls++; cancel(); return nil, nil }
	t.Cleanup(func() { scanClientConfigsFailClosedFn = prev })
	swapOrphanParentState(t, deadParent)
	swapOrphanTerminator(t, func(process.PIDIdentityProof) error {
		t.Fatal("preview reached process action")
		return nil
	})
	dir := t.TempDir()
	manifestDir := filepath.Join(dir, "cleanup-fixture")
	if err := os.Mkdir(manifestDir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `name: cleanup-fixture
kind: global
command: cleanup-fixture-provider.exe
transport: stdio-bridge
daemons:
  - name: default
    port: 9133
`
	if err := os.WriteFile(filepath.Join(manifestDir, "manifest.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	const candidate = "HOST,cleanup-fixture-provider.exe,20250101120000.000000+000,C:/fixture/cleanup-fixture-provider.exe,4000,5000,80000000\n"
	rows, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "cleanup-fixture", ManifestDir: dir, DryRun: true}, func(context.Context) (string, error) {
		return walkCSVHeader + "\n" + candidate, nil
	})
	if calls != 1 || rows != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("scan calls=%d rows=%d err=%v; want cancellation and no result", calls, len(rows), err)
	}
}

func TestOrphanPreviewStopsWhenCanceledCensusReturnsRows(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scans := 0
	prev := scanClientConfigsFailClosedFn
	scanClientConfigsFailClosedFn = func() ([]string, []string) { scans++; return nil, nil }
	t.Cleanup(func() { scanClientConfigsFailClosedFn = prev })
	rows, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "filesystem", ManifestDir: t.TempDir(), DryRun: true}, func(context.Context) (string, error) {
		cancel()
		return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
	})
	if scans != 0 || rows != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("scans=%d rows=%d err=%v", scans, len(rows), err)
	}
}

func TestEmptyOrphanCleanupSkipsConfigScan(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		name := "apply"
		if dryRun {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			scans, kills := 0, 0
			swapScanClientConfigsFailClosed(t, func() ([]string, []string) { scans++; return nil, nil })
			swapOrphanTerminator(t, func(process.PIDIdentityProof) error { kills++; return nil })
			rows, err := (&API{}).cleanupOrphans(t.Context(), CleanupOpts{Server: "filesystem", ManifestDir: t.TempDir(), DryRun: dryRun}, func(context.Context) (string, error) {
				return walkCSVHeader + "\n", nil
			})
			if err != nil || len(rows) != 0 || scans != 0 || kills != 0 {
				t.Fatalf("rows=%d err=%v scans=%d kills=%d; want empty result and no eligibility work", len(rows), err, scans, kills)
			}
		})
	}
}
