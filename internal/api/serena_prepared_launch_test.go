package api

import (
	"context"
	"errors"
	"testing"
)

func TestPreparedSerenaLaunchRetainsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if launch, err := NewAPI().ObservePreparedSerenaLaunch(ctx, "serena-test"); launch != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("launch lost cancellation: %v", err)
	}
	if _, err := new(PreparedSerenaLaunchObservation).Descriptor(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("descriptor lost cancellation: %v", err)
	}
}
