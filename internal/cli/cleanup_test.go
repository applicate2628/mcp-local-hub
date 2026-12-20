package cli

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestCleanupRejectsDryRunFalseWithoutConfirm(t *testing.T) {
	cmd := newCleanupCmdReal()
	cmd.SetArgs([]string{"--dry-run=false"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when kill mode is requested without --confirm")
	}
	if !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("expected error to mention --confirm, got: %v", err)
	}
}

func TestCleanupPreviewReportsUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("orphan preview is supported on Windows")
	}
	if api.CleanupOrphansSupported() {
		t.Fatal("expected orphan preview to be unsupported on this platform")
	}

	var stdout bytes.Buffer
	cmd := newCleanupCmdReal()
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dry-run cleanup: %v", err)
	}
	const want = "Orphan preview is not available on this platform. Nothing changed.\n"
	if got := stdout.String(); got != want {
		t.Fatalf("dry-run cleanup output = %q, want %q", got, want)
	}
}
