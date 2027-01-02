package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/gofrs/flock"
)

func enrollProjectDemandFixture(ctx context.Context, root, selector, language string, owner ProjectEnrollmentOwner) (func(context.Context) error, error) {
	if runtime.GOOS == "windows" {
		return EnrollProjectDemand(ctx, root, selector, language, owner)
	}
	intentPath, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		return nil, err
	}
	return enrollProjectDemand(ctx, root, selector, language, owner, func(ctx context.Context, path string) (*SupervisorIntentFile, error) {
		if path != intentPath {
			return nil, errors.New("project enrollment fixture intent path changed")
		}
		return readProjectEnrollmentFixtureIntent(ctx, path)
	})
}

// The private fixture uses the real POSIX inode-anchored read and the normal
// intent decoder. Its reader makes no native Known Folder claim.
func readProjectEnrollmentFixtureIntent(ctx context.Context, path string) (*SupervisorIntentFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := readSupervisorIntentFileInodeAnchored(path)
	if canceled := ctx.Err(); canceled != nil {
		return nil, errors.Join(err, canceled)
	}
	if err != nil {
		// The POSIX core identifies the path actually opened. A missing
		// parent or a joined error is not a clean missing intent leaf.
		if missing, ok := err.(*os.PathError); ok && missing.Op == "open" && missing.Path == path && missing.Err == os.ErrNotExist {
			return nil, nil
		}
		return nil, err
	}
	intent, _, err := decodeSupervisorIntentFile(path, raw)
	return intent, err
}

func TestEnrollProjectDemandPublishesAfterReadyAndJoins(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	var id string
	var port, activations, releases int
	owner := ProjectEnrollmentOwner{
		Executable: testCanonicalMcphubPathOverride,
		Verify:     func(context.Context) error { return nil },
		Activate: func(ctx context.Context, row WorkspaceEntry, descriptor SupervisorDaemon, lookup func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
			activations++
			durable := demandEnrollmentTestRow(t, h.regPath, root)
			if activations == 1 {
				if durable.ProjectSelector != "" || durable.LSPRegistrationID == "" {
					t.Fatalf("initial activation did not receive a provisional row: %+v", durable)
				}
				id, port = durable.LSPRegistrationID, durable.Port
				// A launched proxy updates lifecycle while the transaction waits.
				reg := NewRegistry(h.regPath)
				unlock, acquired, err := reg.TryLock()
				if err != nil || !acquired {
					t.Fatalf("registry is locked during activation: acquired=%t err=%v", acquired, err)
				}
				err = reg.Load()
				if err == nil {
					durable.Lifecycle = LifecycleActive
					err = reg.PutLSP(durable)
				}
				if err == nil {
					err = reg.Save()
				}
				if err := errors.Join(err, unlock()); err != nil {
					t.Fatal(err)
				}
			} else if durable.ProjectSelector != selector {
				t.Fatalf("join did not read the committed binding: %+v", durable)
			}
			got, err := lookup(ctx)
			if err != nil || got.LSPRegistrationID != id || got.Port != port || got.ProjectSelector != selector || got.Lifecycle != LifecycleActive {
				t.Fatalf("projected lookup: row=%+v err=%v", got, err)
			}
			if row.ProjectSelector != durable.ProjectSelector || !MatchProjectDemandBinding(got, descriptor) || descriptor.ProjectDemandSelector != selector {
				t.Fatal("activation received unrelated registry or intent identity")
			}
			return func(context.Context) error { releases++; return nil }, nil
		},
	}
	for range 2 {
		release, err := enrollProjectDemandFixture(t.Context(), root, selector, "go", owner)
		if err != nil {
			t.Fatal(err)
		}
		row := demandEnrollmentTestRow(t, h.regPath, root)
		if row.ProjectSelector != selector || row.LSPRegistrationID != id || row.Port != port || row.Lifecycle != LifecycleActive || len(row.ClientEntries) != 0 {
			t.Fatalf("unexpected committed row: %+v", row)
		}
		if err := release(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if activations != 2 || releases != 2 || countEntries(h.fakeClients) != 0 {
		t.Fatalf("activations=%d releases=%d client entries=%d", activations, releases, countEntries(h.fakeClients))
	}
}

func TestEnrollProjectDemandSettlesBeforeRollback(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		name := "confirmed exit rolls back"
		if uncertain {
			name = "uncertain exit retains exact draft"
		}
		t.Run(name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
			selector := projectBindingFixtureSelector(t, root)
			if err := BlessDefaultTrustedRoot(root); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var drained bool
			var id string
			owner := ProjectEnrollmentOwner{
				Executable: testCanonicalMcphubPathOverride,
				Verify:     func(context.Context) error { return nil },
				Activate: func(_ context.Context, row WorkspaceEntry, _ SupervisorDaemon, _ func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
					id = row.LSPRegistrationID
					cancel()
					return func(cleanup context.Context) error {
						drained = true
						if err := cleanup.Err(); err != nil {
							t.Fatalf("cleanup inherited request cancellation: %v", err)
						}
						if row := demandEnrollmentTestRow(t, h.regPath, root); row.LSPRegistrationID != id || row.ProjectSelector != "" {
							t.Fatalf("draft was changed before exact drain: %+v", row)
						}
						if uncertain {
							return ErrProjectEnrollmentActivationUncertain
						}
						return nil
					}, nil
				},
			}
			release, err := enrollProjectDemandFixture(ctx, root, selector, "go", owner)
			if release != nil || !errors.Is(err, context.Canceled) || !drained || errors.Is(err, ErrProjectEnrollmentActivationUncertain) != uncertain {
				t.Fatalf("settlement: release=%t drained=%t err=%v", release != nil, drained, err)
			}
			reg := NewRegistry(h.regPath)
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			row, found := reg.Get(WorkspaceKey(root), "go")
			descriptor, marked, err := supervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(WorkspaceKey(root), "go"))
			if err != nil || found != uncertain || marked != uncertain {
				t.Fatalf("settled custody: row=%t descriptor=%t err=%v", found, marked, err)
			}
			if uncertain && (row.ProjectSelector != "" || row.LSPRegistrationID != id || descriptor.LSPRegistrationID != id || descriptor.ProjectDemandSelector != selector) {
				t.Fatalf("draft identity changed: row=%+v descriptor=%+v", row, descriptor)
			}
		})
	}
}

func TestEnrollProjectDemandCanceledAfterPublishRetainsBinding(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var id string
	var published bool
	var unlockReadErr error
	registryLock := NewRegistry(h.regPath).LockPath()
	previousUnlock := flockUnlockFn
	t.Cleanup(func() { flockUnlockFn = previousUnlock })
	flockUnlockFn = func(lock *flock.Flock) error {
		if lock.Path() == registryLock && id != "" && !published {
			reg := NewRegistry(h.regPath)
			unlockReadErr = reg.Load()
			if row, ok := reg.Get(WorkspaceKey(root), "go"); ok && row.ProjectSelector == selector && row.LSPRegistrationID == id {
				published = true
				cancel()
			}
		}
		return previousUnlock(lock)
	}
	var drained int
	owner := ProjectEnrollmentOwner{
		Executable: testCanonicalMcphubPathOverride,
		Verify:     func(context.Context) error { return nil },
		Activate: func(_ context.Context, row WorkspaceEntry, _ SupervisorDaemon, _ func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
			id = row.LSPRegistrationID
			return func(cleanup context.Context) error {
				drained++
				return cleanup.Err()
			}, nil
		},
	}
	release, err := enrollProjectDemandFixture(ctx, root, selector, "go", owner)
	if release != nil || !errors.Is(err, context.Canceled) || !published || drained != 1 || unlockReadErr != nil {
		t.Fatalf("late cancellation: release=%t published=%t drained=%d read=%v err=%v", release != nil, published, drained, unlockReadErr, err)
	}
	row := demandEnrollmentTestRow(t, h.regPath, root)
	descriptor, exists, err := supervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(WorkspaceKey(root), "go"))
	if err != nil || !exists || row.ProjectSelector != selector || !MatchProjectDemandBinding(row, descriptor) {
		t.Fatalf("published pair lost after cancellation: descriptor=%t err=%v", exists, err)
	}
}

func demandEnrollmentTestRow(t *testing.T, path, root string) WorkspaceEntry {
	t.Helper()
	reg := NewRegistry(path)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	row, ok := reg.Get(WorkspaceKey(root), "go")
	if !ok {
		t.Fatal("missing workspace registry row")
	}
	return row
}

func TestEnrollProjectDemandRollbackWaitsForSiblingWriter(t *testing.T) {
	for _, store := range []string{"registry", "intent"} {
		t.Run(store, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newRegisterHarness(t)
				defer h.restore()
				base := t.TempDir()
				root := projectBindingFixtureDir(t, filepath.Join(base, "project"))
				selector := projectBindingFixtureSelector(t, root)
				if err := BlessDefaultTrustedRoot(root); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				draining, exited := make(chan struct{}), make(chan struct{})
				allowExit := sync.OnceFunc(func() { close(exited) })
				defer allowExit()
				done := make(chan error, 1)
				owner := ProjectEnrollmentOwner{
					Executable: testCanonicalMcphubPathOverride,
					Verify:     func(context.Context) error { return nil },
					Activate: func(context.Context, WorkspaceEntry, SupervisorDaemon, func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
						cancel()
						return func(cleanup context.Context) error {
							close(draining)
							<-exited
							return cleanup.Err()
						}, nil
					},
				}
				go func() {
					_, err := enrollProjectDemandFixture(ctx, root, selector, "go", owner)
					done <- err
				}()
				select {
				case <-draining:
				case err := <-done:
					t.Fatalf("registration ended before reaching exact drain: %v", err)
				}
				reg := NewRegistry(h.regPath)
				siblingRoot := projectBindingFixtureDir(t, filepath.Join(base, "sibling"))
				sibling := newEnsuredLSPRegistration(WorkspaceKey(siblingRoot), siblingRoot, "go", "mcp-language-server", 65000)
				beginRegistrationRegistryRowChange(&sibling, WorkspaceEntry{}, false)
				descriptor := BuildSupervisorDaemonForLSP(sibling, owner.Executable)
				unlock := holdEnrollmentSiblingWrite(t, store, reg, sibling, descriptor)
				defer unlock()
				allowExit()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("rollback returned while the sibling still held the %s lock: %v", store, err)
				default:
				}
				if err := unlock(); err != nil {
					t.Fatal(err)
				}
				if err := <-done; !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
					t.Fatalf("expected only the original request cancellation: %v", err)
				}
				if err := reg.Load(); err != nil {
					t.Fatal(err)
				}
				if _, found := reg.Get(WorkspaceKey(root), "go"); found {
					t.Fatal("provisional registry row remained after rollback")
				}
				if _, found, err := supervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(WorkspaceKey(root), "go")); err != nil || found {
					t.Fatalf("provisional intent remained after rollback: found=%t err=%v", found, err)
				}
				if store == "registry" {
					if current, ok := reg.Get(sibling.WorkspaceKey, "go"); !ok || !registrationRegistryRowsMatch(current, sibling) {
						t.Fatal("rollback changed the sibling registry row")
					}
				} else if current, ok, err := supervisorIntentDescriptorForTask(descriptor.TaskName); err != nil || !ok || !SameLSPReallocationDescriptor(current, descriptor) {
					t.Fatalf("rollback changed the sibling intent: found=%t err=%v", ok, err)
				}
			})
		})
	}
}

func holdEnrollmentSiblingWrite(t *testing.T, store string, reg *Registry, sibling WorkspaceEntry, descriptor SupervisorDaemon) (unlock func() error) {
	t.Helper()
	var err error
	if store == "registry" {
		unlock, err = reg.Lock()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unlock() })
		if err := reg.Load(); err != nil {
			t.Fatal(err)
		}
		if err := reg.PutLSP(sibling); err != nil {
			t.Fatal(err)
		}
		if err := reg.Save(); err != nil {
			t.Fatal(err)
		}
		return unlock
	}
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	unlock, err = lockSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unlock() })
	intent, _, err := readProjectDemandIntentForStage(path)
	if err != nil {
		t.Fatal(err)
	}
	intent.Daemons = append(intent.Daemons, descriptor)
	if err := writeSupervisorIntentLockHeld(path, intent); err != nil {
		t.Fatal(err)
	}
	return unlock
}

func TestEnrollProjectDemandVerifiesOwnerUnderIntentLockBeforeDraft(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	owner := ProjectEnrollmentOwner{
		Executable: testCanonicalMcphubPathOverride,
		Verify: func(context.Context) error {
			if free, err := enrollmentTestIntentLockFree(path); err != nil {
				return err
			} else if !free {
				return ErrSupervisorControlGenerationChanged
			}
			return nil
		},
		Activate: func(context.Context, WorkspaceEntry, SupervisorDaemon, func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
			t.Fatal("activation followed owner loss at the draft write")
			return nil, nil
		},
	}
	if _, err := enrollProjectDemandFixture(t.Context(), root, selector, "go", owner); !errors.Is(err, ErrSupervisorControlGenerationChanged) {
		t.Fatalf("expected owner loss before the draft write: %v", err)
	}
	reg := NewRegistry(h.regPath)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	if _, found := reg.Get(WorkspaceKey(root), "go"); found {
		t.Fatal("draft row written after owner loss")
	}
	if _, found, err := supervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(WorkspaceKey(root), "go")); err != nil || found {
		t.Fatalf("draft intent written after owner loss: found=%t err=%v", found, err)
	}
}

func TestEnrollProjectDemandHoldsIntentLockThroughPublication(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	task := WorkspaceKey(root)
	var activated, publishedUnderLock bool
	beforeUnlock := flockUnlockFn
	t.Cleanup(func() { flockUnlockFn = beforeUnlock })
	flockUnlockFn = func(lock *flock.Flock) error {
		var readErr error
		if lock.Path() == supervisorIntentLockPath(path) && activated {
			reg := NewRegistry(h.regPath)
			readErr = reg.Load()
			row, found := reg.Get(task, "go")
			publishedUnderLock = readErr == nil && found && row.ProjectSelector == selector
		}
		return errors.Join(readErr, beforeUnlock(lock))
	}
	owner := ProjectEnrollmentOwner{
		Executable: testCanonicalMcphubPathOverride,
		Verify: func(context.Context) error {
			if !activated {
				return nil
			}
			free, err := enrollmentTestIntentLockFree(path)
			if err != nil {
				return err
			}
			if free {
				return errors.New("publication rechecked owner with the intent lock free")
			}
			return nil
		},
		Activate: func(context.Context, WorkspaceEntry, SupervisorDaemon, func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
			activated = true
			return func(context.Context) error { return nil }, nil
		},
	}
	release, err := enrollProjectDemandFixture(t.Context(), root, selector, "go", owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !publishedUnderLock {
		t.Fatal("intent lock was released before the selector save")
	}
}

func enrollmentTestIntentLockFree(path string) (bool, error) {
	release, locked, err := tryLockSupervisorIntent(path)
	if err != nil || !locked {
		return false, err
	}
	return true, release()
}
