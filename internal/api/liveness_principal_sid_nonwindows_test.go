//go:build !windows

package api

import (
	"errors"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

func TestLivenessPrincipalSIDNonWindowsPreservesSchedulerNotImplemented(t *testing.T) {
	_, err := livenessPrincipalSID()
	if !errors.Is(err, scheduler.ErrNotImplemented) {
		t.Fatalf("livenessPrincipalSID error = %v, want scheduler.ErrNotImplemented", err)
	}
}

func TestEnsureLivenessTaskDefaultNonWindowsRefusesBeforeScheduler(t *testing.T) {
	t.Cleanup(SetTestCanonicalMcphubPathFn(func() (string, error) { return "mcphub.exe", nil }))
	t.Cleanup(SetTestCurrentWindowsUserFn(func() (string, error) { return "fixture-user", nil }))
	called := false
	t.Cleanup(SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
		called = true
		return nil, errors.New("unexpected scheduler access without a platform SID")
	}))
	_, err := NewAPI().EnsureLivenessTask()
	if called || !errors.Is(err, scheduler.ErrNotImplemented) {
		t.Fatalf("unsupported platform touched scheduler or changed its error: called=%v err=%v", called, err)
	}
}
