package api

import (
	"context"
	"errors"
	"testing"
)

func TestLSPMutationOwnerCompatibility(t *testing.T) {
	original := SupervisorLockOwner{PID: 42, StartedAt: "2026-01-01T00:00:00Z"}
	replacement := SupervisorLockOwner{PID: original.PID, StartedAt: "2026-01-01T00:00:01Z"}

	for _, tc := range []struct {
		name       string
		alive      bool
		probeOwner SupervisorLockOwner
		hasLease   bool
		wantErr    error
	}{
		{name: "offline"},
		{name: "online-same-pid-later-generation", alive: true, probeOwner: original, hasLease: true},
		{name: "old-owner-without-lease", alive: true, probeOwner: original, wantErr: ErrSupervisorCapabilityIncomplete},
		{name: "probe-owner-mismatch", alive: true, probeOwner: replacement, hasLease: true, wantErr: ErrSupervisorControlGenerationChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := original
			if !tc.alive {
				owner = SupervisorLockOwner{}
			}
			probes := 0
			guard, err := acquireLSPMutationOwnerWith(context.Background(),
				func() (bool, SupervisorLockOwner, error) {
					return tc.alive, owner, nil
				},
				func(context.Context) (SupervisorControlProbe, error) {
					probes++
					return SupervisorControlProbe{
						Owner: tc.probeOwner,
						Capabilities: SupervisorControlCapabilities{
							LSPRegistrationLease: tc.hasLease,
						},
					}, nil
				},
			)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("acquire error = %v, want %v", err, tc.wantErr)
			}
			if (probes > 0) != tc.alive {
				t.Fatalf("acquire made %d probes with alive = %t", probes, tc.alive)
			}
			if tc.wantErr != nil {
				return
			}
			if guard == nil {
				if tc.alive {
					t.Fatal("online acquisition returned no generation guard")
				}
				return
			}

			probesAtAcquire := probes
			if err := guard.verify(); err != nil {
				t.Fatalf("unchanged lock: guard error = %v", err)
			}
			if tc.alive {
				owner = replacement
				if err := guard.verify(); !errors.Is(err, ErrSupervisorControlGenerationChanged) {
					t.Errorf("same PID, later generation: guard error = %v, want %v", err, ErrSupervisorControlGenerationChanged)
				}
			}
			if probes != probesAtAcquire {
				t.Errorf("generation guard made %d additional probes", probes-probesAtAcquire)
			}
		})
	}

	t.Run("caller-cancels-during-probe", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		_, err := acquireLSPMutationOwnerWith(ctx,
			func() (bool, SupervisorLockOwner, error) {
				return true, original, nil
			},
			func(probeCtx context.Context) (SupervisorControlProbe, error) {
				cancel()
				return SupervisorControlProbe{
					Owner: original,
					Capabilities: SupervisorControlCapabilities{
						LSPRegistrationLease: true,
					},
				}, probeCtx.Err()
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire error = %v, want %v", err, context.Canceled)
		}
	})
}

func TestRegistrationTransactionGenerationGuard(t *testing.T) {
	for _, tc := range []struct {
		name     string
		guardErr error
		wantUndo int
	}{
		{name: "matching-generation", wantUndo: 2},
		{name: "changed-generation", guardErr: ErrSupervisorControlGenerationChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := errors.New("registration failed")
			tx := newRegistrationTransaction()
			firstCheck := true
			tx.lspOwner = &lspMutationOwner{check: func() error {
				if firstCheck {
					firstCheck = false
					return tc.guardErr
				}
				return nil // a later successful sample cannot prove continuous ownership
			}}

			undos, finalizations := 0, 0
			undo := func() error {
				undos++
				return nil
			}
			tx.AddCompensation("first mutation", undo)
			tx.AddCompensation("second mutation", undo)
			tx.AddFinalizer("release resource", func() error {
				finalizations++
				return nil
			})

			out := tx.Fail(primary)
			if out.State != registrationTransactionRolledBack {
				t.Errorf("state = %q, want %q", out.State, registrationTransactionRolledBack)
			}
			if !errors.Is(out.Err, primary) {
				t.Errorf("rollback error %v lost primary error %v", out.Err, primary)
			}
			if errors.Is(out.Err, ErrSupervisorControlGenerationChanged) != (tc.guardErr != nil) {
				t.Errorf("rollback error = %v, generation guard error = %v", out.Err, tc.guardErr)
			}
			if undos != tc.wantUndo || finalizations != 1 {
				t.Errorf("undo calls = %d, finalizer calls = %d; want %d and 1", undos, finalizations, tc.wantUndo)
			}
		})
	}
}

func TestLSPMutationOwnerOfflineDoesNotDialLaterSupervisor(t *testing.T) {
	guard := &lspMutationOwner{check: func() error { return nil }}
	_, err := guard.reconcile(t.Context(), registrationReconcileFallback(true))
	if !errors.Is(err, ErrSupervisorIPCUnavailable) {
		t.Fatalf("offline reconcile returned %v", err)
	}
}
