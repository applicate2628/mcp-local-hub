package process

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClosedOriginalJobMemberChange(t *testing.T) {
	other := errors.New("independent observation failure")
	for _, tc := range []struct {
		name    string
		primary error
		cleanup error
		retry   bool
	}{
		{"membership changed", errOriginalJobMemberSetChanged, nil, true},
		{"other failure", other, nil, false},
		{"combined failure", errors.Join(errOriginalJobMemberSetChanged, other), nil, false},
		{"original handle did not close", errOriginalJobMemberSetChanged, other, false},
		{"complete acquisition", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
			defer cancel()
			closes := 0
			source := &originalMemberSource{gate: newOriginalMemberCustody()}
			source.gate.source = source
			source.acquire = func(_ context.Context, o *OriginalJobMemberObservation) error {
				o.resources = append(o.resources, &originalMemberResource{
					view: OriginalJobMemberResourceV1{PID: 7, Acquired: true},
					close: func() error {
						closes++
						return tc.cleanup
					},
				})
				return tc.primary
			}
			source.revalidate = func(context.Context, *OriginalJobMemberObservation, uint32) error { return nil }
			first, err := source.ObserveOriginalMembers(ctx)
			if first == nil || (err == nil) != (tc.primary == nil) {
				t.Fatalf("original acquisition: %v", err)
			}
			proof := first.ClosedMembershipChange(source)
			if (proof != nil) != tc.retry || first.ClosedMembershipChange(&originalMemberSource{}) != nil {
				t.Fatalf("unexpected original close qualification: %+v", proof)
			}
			closed, closeErr := first.CloseObserved()
			if closes != 1 || !errors.Is(closeErr, tc.cleanup) {
				t.Fatalf("original close count=%d, error=%v", closes, closeErr)
			}
			if proof != nil {
				if proof != closed || proof.Validate(source) != nil || first.ValidateSource(ctx, source) == nil {
					t.Fatal("failed acquisition must keep its own finalized close and remain invalid")
				}
				source.acquire = func(context.Context, *OriginalJobMemberObservation) error { return nil }
				next, err := source.ObserveOriginalMembers(ctx)
				if err != nil || next == nil || next == first || next.ValidateSource(ctx, source) != nil {
					t.Fatalf("fresh observation on same original: %v", err)
				}
				nextClose, err := next.CloseObserved()
				if err != nil || nextClose == proof || proof != first.ClosedMembershipChange(source) {
					t.Fatal("the observations must retain distinct original closes")
				}
			}
		})
	}
}
