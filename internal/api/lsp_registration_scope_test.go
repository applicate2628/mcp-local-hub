package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
)

func TestLSPRegistrationLeaseCallerHonorsExistingLease(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	for client := range h.fakeClients.exists {
		h.fakeClients.exists[client] = false
	}

	workspace := mustCanonical(t, t.TempDir())
	key := WorkspaceKey(workspace)
	reg := NewRegistry(h.regPath)
	manifest, api := nineLanguageManifest(), mustNewAPI(t)
	langs := []string{"go"}
	opts := RegisterOpts{
		SupervisedProxy:       true,
		WeeklyRefreshExplicit: true,
		Writer:                io.Discard,
		supervisorPostWriteDeps: supervisorPostWriteDeps{
			reconcile: func(context.Context, bool) (ReconcileResponse, error) {
				return ReconcileResponse{}, nil
			},
		},
	}

	report, err := api.registerWithManifest(manifest, workspace, langs, opts)
	if err != nil {
		t.Fatalf("seed Go registration: %v", err)
	}
	if report == nil || len(report.Entries) != 1 || report.Entries[0].LSPRegistrationID == "" {
		t.Fatal("seed registration did not report exactly one entry with an LSP registration ID")
	}

	goKey := LSPRegistrationKey{WorkspaceKey: key, Language: "go"}
	lease, ok, err := reg.TryLSPRegistrationLease(goKey)
	if err != nil || !ok {
		t.Fatalf("acquire Go lease: ok=%v, err=%v", ok, err)
	}
	release := func(fn func() error) {
		t.Helper()
		if err := fn(); err != nil {
			t.Fatalf("release Go lease: %v", err)
		}
	}
	defer release(lease.Release)

	before, err := os.ReadFile(h.regPath)
	if err != nil {
		t.Fatalf("read registry before blocked operations: %v", err)
	}
	checkBusy := func(operation string) func(...any) {
		return func(results ...any) {
			t.Helper()
			err, _ := results[len(results)-1].(error)
			if !errors.Is(err, ErrLSPRegistrationBusy) {
				t.Fatalf("%s: got %v, want ErrLSPRegistrationBusy", operation, err)
			}
			after, err := os.ReadFile(h.regPath)
			if err != nil {
				t.Fatalf("%s: read registry: %v", operation, err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("%s changed the registry while the Go lease was held", operation)
			}
		}
	}

	checkBusy("register Go")(api.registerWithManifest(manifest, workspace, langs, opts))
	checkBusy("unregister all languages")(api.unregisterWorkspace(workspace, nil, io.Discard, nil))
	checkBusy("unregister Go")(api.unregisterWorkspace(workspace, langs, io.Discard, nil))

	release(lease.Release)
	reacquired, ok, err := reg.TryLSPRegistrationLease(goKey)
	if err != nil || !ok {
		t.Fatalf("reacquire Go lease after release: ok=%v, err=%v", ok, err)
	}
	release(reacquired.Release)
}

func TestLSPRegistrationLeaseCallerHoldsLeaseDuringReconcile(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	for client := range h.fakeClients.exists {
		h.fakeClients.exists[client] = false
	}

	workspace := mustCanonical(t, t.TempDir())
	key := WorkspaceKey(workspace)
	reg := NewRegistry(h.regPath)
	manifest, api := nineLanguageManifest(), mustNewAPI(t)
	goKey := LSPRegistrationKey{WorkspaceKey: key, Language: "go"}
	rustKey := LSPRegistrationKey{WorkspaceKey: key, Language: "rust"}

	checkLeases := func() error {
		lease, ok, err := reg.TryLSPRegistrationLease(goKey)
		if err != nil {
			return fmt.Errorf("probe Go lease: %w", err)
		}
		if ok {
			if err := lease.Release(); err != nil {
				return fmt.Errorf("release unexpectedly acquired Go lease: %w", err)
			}
			return errors.New("Go lease was acquirable during reconcile")
		}

		lease, ok, err = reg.TryLSPRegistrationLease(rustKey)
		if err != nil {
			return fmt.Errorf("acquire Rust lease: %w", err)
		}
		if !ok {
			return errors.New("Rust lease was busy during Go reconcile")
		}
		if err := lease.Release(); err != nil {
			return fmt.Errorf("release Rust lease: %w", err)
		}
		return nil
	}

	sentinel := errors.New("deliberate reconcile failure")
	var called bool
	var probeErr error
	_, err := api.registerWithManifest(manifest, workspace, []string{"go"}, RegisterOpts{
		SupervisedProxy:       true,
		WeeklyRefreshExplicit: true,
		Writer:                io.Discard,
		supervisorPostWriteDeps: supervisorPostWriteDeps{
			reconcile: func(context.Context, bool) (ReconcileResponse, error) {
				called = true
				probeErr = checkLeases()
				if probeErr != nil {
					return ReconcileResponse{}, probeErr
				}
				return ReconcileResponse{}, sentinel
			},
		},
	})
	if !called {
		t.Fatalf("register did not call reconcile: %v", err)
	}
	if probeErr != nil {
		t.Fatalf("lease checks during reconcile: %v", probeErr)
	}
	if err == nil {
		t.Fatal("register succeeded despite the reconcile failure")
	}

	lease, ok, err := reg.TryLSPRegistrationLease(goKey)
	if err != nil || !ok {
		t.Fatalf("acquire Go lease after failed registration: ok=%v, err=%v", ok, err)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("release Go lease after failed registration: %v", err)
	}
}
