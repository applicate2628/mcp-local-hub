package api

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofrs/flock"
)

func TestSecretsInitRecoveryLockSettlement(t *testing.T) {
	primary := errors.New("initial operation failed")
	recovery := errors.New("recovery operation failed")
	releaseFailure := errors.New("recovery lock release failed")
	for _, operation := range []struct {
		name string
		err  error
	}{
		{"success", nil},
		{"primary", primary},
		{"primary-and-recovery", errors.Join(primary, recovery)},
	} {
		for _, failRelease := range []bool{false, true} {
			name := operation.name + "/release-success"
			if failRelease {
				name = operation.name + "/release-failure"
			}
			t.Run(name, func(t *testing.T) {
				owner, _ := recoveryFixture(t)
				lockPath := filepath.Join(owner.root, "secrets-init-recovery.lock")
				previous := flockUnlockFn
				var retained *flock.Flock
				unlockCalls := 0
				flockUnlockFn = func(lock *flock.Flock) error {
					if lock.Path() != lockPath {
						return previous(lock)
					}
					unlockCalls++
					if failRelease {
						retained = lock
						return releaseFailure
					}
					return previous(lock)
				}
				t.Cleanup(func() {
					flockUnlockFn = previous
					if retained != nil {
						if err := retained.Unlock(); err != nil {
							t.Errorf("release retained fixture lock: %v", err)
						}
					}
					unconfirmedLockReleasesMu.Lock()
					delete(unconfirmedLockReleases, lockPath)
					unconfirmedLockReleasesMu.Unlock()
				})
				called := 0
				err := owner.locked(func() error { called++; return operation.err })
				if called != 1 {
					t.Fatalf("operation calls = %d, want 1; err=%v", called, err)
				}
				for _, cause := range []error{primary, recovery} {
					if errors.Is(err, cause) != errors.Is(operation.err, cause) {
						t.Fatalf("operation cause %v changed: %v", cause, err)
					}
				}
				if errors.Is(err, releaseFailure) != failRelease || errors.Is(err, ErrLockReleaseUnconfirmed) != failRelease {
					t.Fatalf("release outcome=%v, failure=%t", err, failRelease)
				}
				if IsAppliedLockReleaseUnconfirmed(err) {
					t.Fatalf("generic recovery lock claimed a durable mutation: %v", err)
				}
				if err != nil {
					// The API's recovery envelope must retain the release cause even
					// when the initialization failure already occupies InitError.
					routed := recoveryPersistenceFailure(err, primary, PublicRecoveryReference{Status: "incomplete"})
					if !errors.Is(routed, primary) || errors.Is(routed, recovery) != errors.Is(operation.err, recovery) ||
						errors.Is(routed, releaseFailure) != failRelease || errors.Is(routed, ErrLockReleaseUnconfirmed) != failRelease {
						t.Fatalf("API recovery envelope lost causes: %v", routed)
					}
				}
				if !failRelease {
					if err != operation.err {
						t.Fatalf("successful release changed original result: %v", err)
					}
					if again := owner.locked(func() error { return nil }); again != nil {
						t.Fatalf("released leaf cannot be acquired: %v", again)
					}
					return
				}
				// Failure left the exact native lock retained. The next request must
				// observe that ledger entry before trying the operating-system lock.
				againCalled := false
				again := owner.locked(func() error { againCalled = true; return nil })
				if againCalled || unlockCalls != 1 || !errors.Is(again, ErrLockReleaseUnconfirmed) || !errors.Is(again, releaseFailure) {
					t.Fatalf("reentry after failed release: called=%t unlocks=%d err=%v", againCalled, unlockCalls, again)
				}
			})
		}
	}
}

func TestSecretsInitRecoveryProducerReleaseOutcome(t *testing.T) {
	primary := errors.New("fixture initialization failure")
	release := errors.New("fixture terminal lock release failure")
	for _, tt := range []struct {
		name                 string
		releaseAt            int
		initErr              error
		wantInit             int
		wantOK               bool
		unverifiedRetirement bool
	}{
		{"settled", 0, nil, 1, true, false},
		{"verified_retirement", 2, nil, 1, true, false},
		{"primary_and_release", 2, primary, 1, false, false},
		{"reserve_release_unknown", 1, nil, 0, false, false},
		{"retired_readback_missing_and_release_unknown", 2, nil, 1, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			owner, _ := recoveryFixture(t)
			lockPath := filepath.Join(owner.root, "secrets-init-recovery.lock")
			retirementWrites := 0
			if tt.unverifiedRetirement {
				write := owner.write
				owner.write = func(path string, data []byte) error {
					if strings.HasSuffix(path, ".retired.json") {
						retirementWrites++
						return nil // simulate a write acknowledgement without a readable record
					}
					return write(path, data)
				}
			}
			priorInit, priorUnlock := initVaultFn, flockUnlockFn
			var retained *flock.Flock
			initCalls, releaseCalls, removeCalls := 0, 0, 0
			initVaultFn = func(string, string) error {
				initCalls++
				return tt.initErr
			}
			flockUnlockFn = func(lock *flock.Flock) error {
				if lock.Path() == lockPath {
					releaseCalls++
					if releaseCalls == tt.releaseAt {
						retained = lock
						return release
					}
				}
				return priorUnlock(lock)
			}
			t.Cleanup(func() {
				initVaultFn, flockUnlockFn = priorInit, priorUnlock
				if retained != nil {
					if err := retained.Unlock(); err != nil {
						t.Errorf("release retained fixture lock: %v", err)
					}
				}
				unconfirmedLockReleasesMu.Lock()
				delete(unconfirmedLockReleases, lockPath)
				unconfirmedLockReleasesMu.Unlock()
			})

			res, err := (&API{}).secretsInitWithRecovery(func(string) error {
				removeCalls++
				return os.ErrNotExist
			}, func() (*secretsInitRecoveryOwner, error) { return owner, nil })
			wantRemoves := 0
			if tt.initErr != nil {
				wantRemoves = 2
			}
			if initCalls != tt.wantInit || removeCalls != wantRemoves {
				t.Fatalf("init calls=%d, removes=%d; want %d, %d", initCalls, removeCalls, tt.wantInit, wantRemoves)
			}
			if (res.VaultState == "ok") != tt.wantOK || !tt.wantOK && res != (SecretsInitResult{}) {
				t.Fatalf("initialization result=%+v, err=%v", res, err)
			}
			if tt.releaseAt == 0 {
				if err != nil || releaseCalls != 2 {
					t.Fatalf("settled initialization: releases=%d, err=%v", releaseCalls, err)
				}
				return
			}
			var routed *SecretsRecoveryPersistenceError
			if !errors.As(err, &routed) || !errors.Is(err, release) || !errors.Is(err, ErrLockReleaseUnconfirmed) ||
				errors.Is(err, primary) != (tt.initErr != nil) || IsAppliedLockReleaseUnconfirmed(err) != tt.wantOK ||
				releaseCalls != tt.releaseAt {
				t.Fatalf("recovery result lost its disposition: releases=%d, err=%v", releaseCalls, err)
			}
			if tt.unverifiedRetirement && (retirementWrites != 1 || routed.RecoveryReference().Status != "incomplete" ||
				routed.InitError != nil || !errors.Is(routed.PersistenceCause, os.ErrNotExist)) {
				t.Fatalf("unverified retirement changed its disposition: writes=%d, err=%v", retirementWrites, err)
			}
			if tt.wantOK {
				if _, _, err := owner.readStage(routed.RecoveryReference().ID, "retired"); err != nil {
					t.Fatalf("verified retirement is not readable: %v", err)
				}
			}
		})
	}
}

func TestSecretsInitRecoveryLockAcquireFailure(t *testing.T) {
	owner, _ := recoveryFixture(t)
	lockPath := filepath.Join(owner.root, "secrets-init-recovery.lock")
	if err := os.Mkdir(lockPath, 0700); err != nil {
		t.Fatal(err)
	}
	called := false
	err := owner.locked(func() error { called = true; return nil })
	if err == nil || called || errors.Is(err, ErrLockReleaseUnconfirmed) {
		t.Fatalf("failed acquisition = %v, operation called=%t", err, called)
	}
}

func TestSecretsInitRecoveryLockReleasesOnPanic(t *testing.T) {
	owner, _ := recoveryFixture(t)
	marker := new(int)
	func() {
		defer func() {
			if got := recover(); got != marker {
				t.Errorf("panic = %v, want original marker", got)
			}
		}()
		_ = owner.locked(func() error { panic(marker) })
	}()
	if err := owner.locked(func() error { return nil }); err != nil {
		t.Fatalf("panic stranded recovery lock: %v", err)
	}
}
