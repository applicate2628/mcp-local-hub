//go:build windows

package api

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The public entry must reject the ordinary test-root override using its real
// native resolver. Resolution uses no create flag; the rejected call stops
// before registry/intent capture or canonical-root state-file access.
func TestTargetedSerenaRepair_PublicNativeRootRejectsFixtureOverride(t *testing.T) {
	root, target, lock := targetedSerenaRepairFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), DefaultTargetedReconcileTimeout)
	defer cancel()
	ordinaryRoot, err := DaemonStateDir()
	if err != nil || ordinaryRoot != root {
		t.Fatalf("ordinary fixture root: got %q, want %q, error %v", ordinaryRoot, root, err)
	}
	nativeRoot, observation, err := ResolveDaemonStateDirObserved(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = observation.Validate(ctx, nativeRoot); err != nil {
		t.Fatal(err)
	}
	if nativeRoot == root {
		t.Fatal("private fixture unexpectedly equals the native canonical root")
	}
	paths := []string{filepath.Join(root, "workspaces.yaml"), filepath.Join(root, supervisorIntentFileLeaf)}
	before := make(map[string][]byte, len(paths))
	for _, path := range paths {
		before[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	result, invocation, cause := NewAPI().ReconcileSerenaIntentForSupervisor(ctx, root, lock, target, true)
	if cause == nil || cause.Error() != "SERENA_REPAIR_STATE_ROOT_DRIFT" ||
		result.Outcome != SerenaIntentRepairOutcomeError || result.Repaired != 0 || invocation != nil {
		t.Fatalf("public native-root refusal: result=%+v invocation=%v cause=%v", result, invocation, cause)
	}
	for _, path := range paths {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before[path], after) {
			t.Fatalf("native-root refusal changed fixture file %s: %v", path, err)
		}
	}
}
