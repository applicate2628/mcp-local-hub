//go:build !windows

package cli

import (
	"context"
	"errors"
	"io"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
)

func beginMigrateSerenaIntegrationChild(cliTestHelperDispatch) error { return nil }
func prepareMigrateSerenaIntegrationRun() error                      { return nil }
func finishMigrateSerenaIntegrationChild(int) error                  { return nil }
func retainSerenaIntegrationUnknown()                                {}
func runSerenaIntegrationChild(*testing.T) bool                      { return false }
func serenaIntegrationStateDir(t *testing.T) string                  { return apitest.HardenedTempDir(t) }
func serenaIntegrationStateDirWithParent(t *testing.T, _ string) string {
	t.Helper()
	t.Fatal("Windows integration child required")
	return ""
}
func serenaIntegrationNamespaceClosedForTest(*testing.T) bool { return false }
func serenaIntegrationFixtureActive() bool                    { return false }
func serenaIntegrationAPIForTest(*testing.T, context.Context) (*api.API, error) {
	return nil, errors.New("Windows integration child required")
}
func serenaIntegrationCommandProductForTest(*testing.T) (*binaryadmission.WindowsCanonicalEntrySetV1, error) {
	return nil, errors.New("Windows integration child required")
}
func serenaIntegrationWorkContext(context.Context) (context.Context, context.CancelFunc, error) {
	return nil, nil, errors.New("Windows integration child required")
}
func runMigrateSerenaIntegrationFixture(t *testing.T, ctx context.Context, w io.Writer) error {
	t.Helper()
	return runMigrateSerenaDynamicPool(ctx, w)
}
func runMigrateSerenaIntegrationFixtureWithDeps(t *testing.T, ctx context.Context, w io.Writer, deps migrateSerenaRunDeps, _ bool) error {
	t.Helper()
	return runMigrateSerenaDynamicPoolWithDeps(ctx, w, deps)
}
