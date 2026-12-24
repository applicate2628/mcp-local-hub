package api

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestInstallManifestLeaseObservesOriginalRoot(t *testing.T) {
	const manifest = "install-lease-root-borrow"
	_, _, root := setupAdoptTestEnv(t, manifest, "[mcp_servers]\n")
	opts := InstallOpts{Server: manifest, Writer: io.Discard}
	noLease := func(_ InstallOpts, _ *installManifestLeaseBorrow) error {
		t.Error("existing-only manifest owner visited absent state")
		return nil
	}
	missing := filepath.Join(root, "missing", "state")
	func() {
		restore := SetDaemonStateRootForTest(missing)
		defer restore()
		if err := withOriginalPosixInstallManifestLease(t.Context(), opts, noLease); !hasLeaseFailureID(err, adoptLeaseFailureNamespaceRefused) || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing state root did not refuse: %v", err)
		}
	}()
	if _, err := os.Lstat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing-only manifest owner created an ancestor: %v", err)
	}
	slotPath := filepath.Join(root, adoptProvenanceSnapshotSubdir, manifest+adoptManifestLeaseSuffix)
	if err := withOriginalPosixInstallManifestLease(t.Context(), opts, noLease); !hasLeaseFailureID(err, adoptLeaseFailureNamespaceRefused) {
		t.Fatalf("absent original manifest slot did not refuse: %v", err)
	}
	if _, err := os.Lstat(slotPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing-only manifest owner created a slot: %v", err)
	}
	// Prepare the two real ordinary owners only in this synthetic fixture.
	lease, acquired, err := tryAcquireManifestMutationLease(manifest)
	if err != nil || !acquired {
		t.Fatalf("seed ordinary manifest lease: acquired=%v err=%v", acquired, err)
	}
	if err := lease.Unlock(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, supervisorIntentFileLeaf)
	data := []byte(`{"version":1,"intent_generation":7,"owner_mode":"supervise"}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	unlockIntent, err := lockSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := unlockIntent(); err != nil {
		t.Fatal(err)
	}
	otherRoot := hardenedTempDir(t)
	fixtureID := func(path string) posixManifestDirectoryIdentity {
		t.Helper()
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		return posixManifestDirectoryIdentity{device: uint64(st.Dev), inode: st.Ino}
	}
	wantRoot := fixtureID(root)
	var (
		borrowed *installManifestLeaseBorrow
		retained *posixManifestLeaseRoot
	)
	stopped := errors.New("stop after the original intent observation")
	visits := 0
	err = withOriginalPosixInstallManifestLease(t.Context(), opts, func(_ InstallOpts, borrow *installManifestLeaseBorrow) error {
		if !borrow.holds(manifest) {
			t.Fatal("original manifest lease was not borrowed")
		}
		borrowed = borrow
		holder := borrow.original.impl.(*posixAdoptLease)
		retained = holder.readRoot
		got, err := borrow.observeOriginalPosixManifestRoot(t.Context(), manifest)
		want := posixManifestRootObservation{root: wantRoot, namespace: fixtureID(filepath.Join(root, adoptProvenanceSnapshotSubdir))}
		if err != nil || got != want {
			t.Fatalf("original root and its relative namespace were not confirmed: %v", err)
		}
		// The operation must not rediscover intent from a different fixture root.
		restore := SetDaemonStateRootForTest(otherRoot)
		defer restore()
		if err := borrow.withOriginalSupervisorIntentObservation(t.Context(), manifest+"-other", func(*SupervisorIntentFile, string) error {
			t.Error("a different manifest acquired the original intent")
			return nil
		}); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) {
			t.Fatalf("different manifest did not refuse: %v", err)
		}
		return borrow.withOriginalSupervisorIntentObservation(t.Context(), manifest, func(intent *SupervisorIntentFile, digest string) error {
			visits++
			if intent.IntentGeneration != 7 || intent.OwnerMode != OwnerModeSupervise || digest != stateFileReadObservationDigest(data) {
				t.Error("intent did not come from the original held state root")
			}
			release, gotWriter, err := tryLockSupervisorIntent(path)
			if gotWriter {
				if release != nil {
					err = errors.Join(err, release())
				}
				return errors.Join(errors.New("ordinary intent writer was not excluded"), err)
			}
			if err != nil {
				return err
			}
			return stopped
		})
	})
	if visits != 1 || !errors.Is(err, stopped) || !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) || borrowed.holds(manifest) || retained == nil || retained.fd != -1 {
		t.Fatalf("original borrow and root did not settle with the original callback error: %v", err)
	}
	if got, err := borrowed.observeOriginalPosixManifestRoot(t.Context(), manifest); got != (posixManifestRootObservation{}) || !hasLeaseFailureID(err, adoptLeaseFailureNamespaceRefused) {
		t.Fatalf("settled borrow reported a root observation: %v", err)
	}
	if err := borrowed.withOriginalSupervisorIntentObservation(t.Context(), manifest, func(*SupervisorIntentFile, string) error {
		t.Error("settled borrow exposed the original intent")
		return nil
	}); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) {
		t.Fatalf("settled intent borrow did not refuse: %v", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(data) {
		t.Fatalf("intent observation changed its source: %v", err)
	}
	if _, err := os.Lstat(slotPath); err != nil {
		t.Fatalf("intent observation removed its original manifest slot: %v", err)
	}
	release, gotWriter, err := tryLockSupervisorIntent(path)
	if !gotWriter || err != nil {
		t.Fatalf("original intent writer did not reacquire after closure: held=%v err=%v", gotWriter, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}
