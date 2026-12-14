//go:build windows && amd64 && cgo && ffi_native_faults && ffi_faults

package caller

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This opt-in test combines actual protected CloseHandle failures with one
// deliberately malformed Release response. The ordinary native algorithms,
// owner allocation/deallocation, Go bridge and existing test helpers are intact.
func TestNativeCleanupReleaseMetadataPreservesCustody(t *testing.T) {
	if os.Getenv("MCPHUB_FFI_NATIVE_FAULT") != "protected-close" ||
		os.Getenv("MCPHUB_FFI_FAULT") != "release-metadata" {
		t.Fatal("explicit owned combination qualification DLL required")
	}
	for _, mode := range []string{"finite", "context"} {
		if !t.Run(mode, func(t *testing.T) {
			lib, child, dir, closeLibrary := setupWithClose(t)
			probe := loadSlotProbe(t)
			owner, _, err := lib.New(child, dir, []string{"exit", filepath.Join(dir, "combination"), "259", "done"})
			releaseAttempted := false
			if owner != nil {
				// Preserve the ordinary fallback before the first explicit Release,
				// but never retry Release after that call, even if its slot is not
				// cleared. protectSlots registers its original recovery after this
				// cleanup, so exact protected resources are received first.
				t.Cleanup(func() {
					owner.mu.Lock()
					retained := owner.raw != nil
					owner.mu.Unlock()
					if !retained {
						return
					}
					if releaseAttempted {
						t.Error("Release returned with retained allocation; no second Release or unload attempt")
						return
					}
					t.Error("test ended before its explicit Release; receiving owned fallback")
					out, e := owner.Finish(0)
					if e != nil || out.State == pending {
						_, _ = owner.Stop(123)
						out, e = owner.Finish(3000)
					}
					if e != nil || (out.State != complete && out.State != cleanupFailed) {
						t.Errorf("fallback did not settle: %+v %v", out, e)
						return
					}
					releaseAttempted = true
					if e = owner.Release(); e != nil {
						t.Errorf("fallback Release result (never retried): %v", e)
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if owner == nil {
				t.Fatal("successful New omitted owner")
			}
			guard := protectSlots(t, owner, probe, 7)
			if _, err = owner.AdmitChecked(func(ProcessObservation) error { return nil }); err != nil {
				t.Fatal(err)
			}
			var first Outcome
			if mode == "context" {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				first, err = owner.FinishContext(ctx)
			} else {
				first, err = owner.Finish(3000)
			}
			if err != nil {
				t.Fatalf("original finish: %+v %v", first, err)
			}
			combinationRecord(t, mode, "finish", map[string]interface{}{
				"outcome": first, "expected_native_codes": guard.expected,
			})
			assertCleanupOutcome(t, first, 7, guard.expected)
			guard.assertDetached(t)
			guard.assertProtected(t)
			cached, err := owner.Finish(0)
			if err != nil || cached != first {
				t.Fatalf("cached terminal result changed: %+v %v", cached, err)
			}
			guard.assertProtected(t)
			combinationRecord(t, mode, "cached", map[string]interface{}{
				"outcome": cached, "detached_slots": guard.detached,
				"all_original_handles_still_protected": true,
			})
			lib.mu.Lock()
			liveBefore := lib.live
			lib.mu.Unlock()
			if liveBefore != 1 {
				t.Fatalf("pre-Release live allocation count: %d", liveBefore)
			}
			// This is the sole explicit Release attempt. Disarm fallback before
			// entry, independently of the eventual decoder or pointer outcome.
			releaseAttempted = true
			err = owner.Release()
			owner.mu.Lock()
			slotCleared := owner.raw == nil
			owner.mu.Unlock()
			lib.mu.Lock()
			liveAfter := lib.live
			lib.mu.Unlock()
			var call *CallError
			invalid := errors.Is(err, ErrInvalidOutcome)
			callError := errors.As(err, &call)
			errorText := ""
			if err != nil {
				errorText = err.Error()
			}
			combinationRecord(t, mode, "release", map[string]interface{}{
				"error": errorText, "invalid_outcome": invalid, "call_error": callError,
				"slot_cleared": slotCleared, "library_live_before": liveBefore,
				"library_live_after": liveAfter, "release_attempts": 1,
				"retained_original_outcome": first,
			})
			if !invalid || callError || !slotCleared || liveAfter != 0 {
				t.Fatalf("malformed Release lost independent deallocation: error=%v slot_cleared=%t live=%d",
					err, slotCleared, liveAfter)
			}
			// No second Release and no accessor call after allocation release.
			// This guard was proved detached while the allocation was still live.
			guard.assertProtected(t)
			guard.recover(t)
			if t.Failed() {
				return
			}
			if guard.protected != ([3]bool{}) {
				t.Fatal("fixture recovery left protected original handles")
			}
			assertCleanupOutcome(t, first, 7, guard.expected)
			combinationRecord(t, mode, "fixture-recovery", map[string]interface{}{
				"protected_remaining": guard.protected, "retained_original_outcome": first,
				"recovery_is_separate_from_original_failure": true,
			})
			err = closeLibrary()
			lib.mu.Lock()
			libraryCleared, liveAtClose := lib.raw == nil, lib.live
			lib.mu.Unlock()
			combinationRecord(t, mode, "library-close", map[string]interface{}{
				"close_succeeded": err == nil, "library_slot_cleared": libraryCleared,
				"library_live": liveAtClose, "slot_probe_reference_cleanup_pending": true,
			})
			if err != nil || !libraryCleared || liveAtClose != 0 {
				t.Fatalf("explicit primary library Close: error=%v cleared=%t live=%d", err, libraryCleared, liveAtClose)
			}
			// The slot probe has its own genuine LoadDLL reference. Its unchanged
			// registered cleanup releases it once; a primary Close is not evidence
			// that the DLL has already been unmapped.
		}) {
			return // preserve the first failed case; do not proceed to another one
		}
	}
}

func combinationRecord(t *testing.T, mode, phase string, value map[string]interface{}) {
	t.Helper()
	value["schema"] = "native-cleanup-release-metadata-v1"
	value["mode"] = mode
	value["phase"] = phase
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("C_NATIVE_COMBINATION %s", raw)
}
