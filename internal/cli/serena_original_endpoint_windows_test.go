//go:build windows

package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestSerenaOriginalEndpointClosesRefusedMemberSample(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host, _ := stdioCLICustodyHost(t, ctx, false)
	source, err := host.OriginalMemberSource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	members, err := source.ObserveOriginalMembers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Fail between receiving the original members and starting the TCP scan.
	// No listener or connection may be inferred from the closed handles.
	endpoint := &serenaOriginalEndpoint{
		members: members, source: source, startSHA: "start", endpointSHA: "endpoint",
		primary: errors.New("failed to receive original member identities"),
	}
	proof, err := endpoint.CloseObserved(ctx)
	if err != nil || proof.Validate(source) != nil {
		t.Fatalf("original member close: %v", err)
	}
	if err := endpoint.ValidateOriginalClose(ctx, proof, "start"); err != nil {
		t.Errorf("a refusal before scanning lost the original member close: %v", err)
	}
	if endpoint.ValidateOriginalEndpoint(ctx, "endpoint", "start") == nil {
		t.Error("failed observation qualified a listener")
	}
	if endpoint.ValidateOriginalClose(ctx, &process.OriginalJobMemberCloseObservation{}, "start") == nil ||
		endpoint.ValidateOriginalClose(ctx, proof, "other") == nil {
		t.Error("foreign proof or start accepted")
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if endpoint.ValidateOriginalClose(canceled, proof, "start") == nil {
		t.Error("canceled close accepted")
	}
	endpoint.source = nil
	if endpoint.ValidateOriginalClose(ctx, proof, "start") == nil {
		t.Error("close accepted without its issuing source")
	}
	endpoint.source = source
	endpoint.scanAttempted = true
	if endpoint.ValidateOriginalClose(ctx, proof, "start") == nil {
		t.Error("missing closure of an attempted TCP scan accepted")
	}
	endpoint.primary = nil
	if endpoint.ValidateOriginalClose(ctx, proof, "start") == nil {
		t.Error("missing successful TCP scan accepted")
	}
	settled, err := host.StopObserved(ctx)
	if err != nil || !settled.Complete() {
		t.Fatalf("test owner settlement: %v", err)
	}
}
