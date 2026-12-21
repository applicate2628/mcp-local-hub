package cli

import (
	"bytes"
	"context"
	"io"
	"mcp-local-hub/internal/api"
	"os"
	"strings"
	"testing"
)

// The real spec-bearing intent write needs the Windows prepared-state owner.
// Keep this test in ordinary Windows coverage as well as applicable tagged runs.
func TestMigrateSerena_DrivesSupervisorRestart(t *testing.T) {
	intentPath := setupMigrateSerenaSupervisorRestartTest(t)

	t.Run("reap fires BEFORE the intent write; start fires AFTER", func(t *testing.T) {
		// Reset any intent from a prior subtest run.
		_ = os.Remove(intentPath)

		reapCalled := false
		startCalled := false
		intentAbsentAtReap := false
		intentSpecBearingAtStart := false
		var order []string
		restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
			reapCalled = true
			order = append(order, "reap")
			// REAP-FIRST: the spec-bearing intent must NOT be on disk yet.
			if _, statErr := os.Stat(intentPath); os.IsNotExist(statErr) {
				intentAbsentAtReap = true
			}
			return nil
		})
		defer restoreReap()
		restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
			startCalled = true
			order = append(order, "start")
			// START-AFTER: the spec-bearing intent must already be committed.
			if intent, err := api.ReadSupervisorIntent(intentPath); err == nil && intent.HasRuntimeSpecRow() {
				intentSpecBearingAtStart = true
			}
			return nil
		})
		defer restoreStart()

		var buf bytes.Buffer
		if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
			t.Fatalf("migrate must succeed: %v (out=%s)", err, buf.String())
		}
		if !reapCalled || !startCalled {
			t.Fatalf("a spec-bearing migrate must reap then start (reap=%v start=%v)", reapCalled, startCalled)
		}
		if len(order) != 2 || order[0] != "reap" || order[1] != "start" {
			t.Fatalf("ordering must be reap → (write) → start; got %v", order)
		}
		if !intentAbsentAtReap {
			t.Errorf("reap-first violated: the spec-bearing intent was already on disk when the reap fired")
		}
		if !intentSpecBearingAtStart {
			t.Errorf("the start must fire AFTER the spec-bearing intent write (intent not present/spec-bearing at start time)")
		}
		// Fix 6: a real cutover prints the operator outage NOTE up front.
		if !strings.Contains(buf.String(), "briefly takes serena OFFLINE") {
			t.Errorf("Fix 6: a cutover must print the operator outage warning; got %q", buf.String())
		}
	})
}
