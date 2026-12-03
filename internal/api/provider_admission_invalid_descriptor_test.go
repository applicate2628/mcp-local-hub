package api

import (
	"context"
	"os/exec"
	"testing"

	"mcp-local-hub/internal/process"
)

func TestProviderAdmissionNoSpawnReviewInvalidDescriptor(t *testing.T) {
	previous := startStdioBridgeProvisionalFn
	t.Cleanup(func() { startStdioBridgeProvisionalFn = previous })
	startStdioBridgeProvisionalFn = func(*exec.Cmd) (*process.ProvisionalProcess, error) {
		t.Fatal("invalid descriptor reached process owner")
		return nil, nil
	}
	err := admitFrozenStdioBridgeRequest(context.Background(), FrozenStdioBridgeAdmissionRequest{})
	if err == nil {
		t.Fatal("empty descriptor was accepted")
	}
	if _, proof := err.(*stdioBridgeAdmissionReapedError); proof {
		t.Fatalf("invalid descriptor acquired owner cleanup proof: %v", err)
	}
}
