//go:build !windows || !serena_qualification || !test_state_path_env

package cli

import (
	"context"
	"testing"
)

// These positive tests require the real prepared-package and intent pipeline.
// A normal test binary must report the missing prerequisite instead of skipping
// the integration gate or substituting synthetic publication authority.
func migrateSerenaPreparedTestEnv(t *testing.T) (context.Context, string, string) {
	t.Helper()
	t.Fatal("SERENA_QUALIFICATION_REQUIRED: positive Serena installation requires the source-verified Windows serena_qualification,test_state_path_env test binary, a private qualification run root, and an admitted runtime Product")
	return nil, "", ""
}

// The environment guard above terminates before any workspace allocation.
func migrateSerenaPreparedWorkspace(t *testing.T, _ string) string {
	t.Helper()
	t.Fatal("SERENA_QUALIFICATION_REQUIRED: workspace requires a private Serena qualification namespace")
	return ""
}
