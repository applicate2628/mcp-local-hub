package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

type testTrailInitSettlement func(context.Context) (bool, error, error)

func (f testTrailInitSettlement) settleOriginal(ctx context.Context) (bool, error, error) {
	return f(ctx)
}

func TestConnectedTrailInitCustodyRetainsInputsUntilOriginalSettles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := NewAPI()
	unconfirmed := errors.New("original exit unconfirmed")
	missingLoaderReceipt := errors.New("loader receipt unavailable")
	confirmed := false
	settlements, closes := 0, 0
	entry := &stdioBridgeAdmissionOwner{task: "connected-trail-init:fixture", trailInit: &connectedTrailInitOperation{
		cancel: func() {},
		original: testTrailInitSettlement(func(context.Context) (bool, error, error) {
			settlements++
			if !confirmed {
				return false, nil, unconfirmed
			}
			return true, missingLoaderReceipt, nil
		}),
		closeInputs: func() error {
			closes++
			return nil
		},
	}}
	a.stdioBridgeAdmissions.entries = map[string]*stdioBridgeAdmissionOwner{entry.task: entry}

	var pending *connectedTrailInitUnsettledError
	if err := a.CloseOwnedOperations(ctx); !errors.As(err, &pending) || !errors.Is(err, unconfirmed) {
		t.Fatalf("unconfirmed close = %v, want original custody pending", err)
	}
	if current := a.stdioBridgeAdmissions.entries[entry.task]; current != entry || settlements != 1 || closes != 0 {
		t.Fatalf("unconfirmed result replaced the owner or closed its inputs: current=%p attempts=%d closes=%d", current, settlements, closes)
	}

	confirmed = true
	if err := a.CloseOwnedOperations(ctx); !errors.Is(err, missingLoaderReceipt) {
		t.Fatalf("confirmed close = %v, want loader receipt failure", err)
	}
	if err := a.CloseOwnedOperations(ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.stdioBridgeAdmissions.entries) != 0 || settlements != 2 || closes != 1 {
		t.Fatalf("settled result was retained or closed again: entries=%d attempts=%d closes=%d",
			len(a.stdioBridgeAdmissions.entries), settlements, closes)
	}
}
