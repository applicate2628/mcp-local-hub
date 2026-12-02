package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOrphanPreviewCancelStopsBeforeConfigScan(t *testing.T) {
	calls := 0
	prev := scanClientConfigsFailClosedFn
	scanClientConfigsFailClosedFn = func() ([]string, []string) { calls++; return nil, nil }
	t.Cleanup(func() { scanClientConfigsFailClosedFn = prev })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	snapshotCalled := false
	_, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "filesystem", DryRun: true}, func(probe context.Context) (string, error) {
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
	rows, err := (&API{}).cleanupOrphans(t.Context(), CleanupOpts{Server: "filesystem", DryRun: true}, func(context.Context) (string, error) {
		return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
	})
	if err != nil || len(rows) != 0 || calls != 1 {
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
	rows, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "filesystem", DryRun: true}, func(context.Context) (string, error) {
		return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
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
	rows, err := (&API{}).cleanupOrphans(ctx, CleanupOpts{Server: "filesystem", DryRun: true}, func(context.Context) (string, error) {
		cancel()
		return "Node,CommandLine,CreationDate,ExecutablePath,ParentProcessId,ProcessId,WorkingSetSize\n", nil
	})
	if scans != 0 || rows != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("scans=%d rows=%d err=%v", scans, len(rows), err)
	}
}
