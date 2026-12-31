package clients

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

// configMutexes holds one *sync.Mutex per config file path, created on first
// use. It serializes the read-modify-write of a single client config file
// WITHIN one process — the multi-tab GUI case where two AddEntry/RemoveEntry
// requests for the same client race. sync.Map is the right structure here:
// the key set (one entry per supported client config path) is tiny and
// effectively write-once, so LoadOrStore contention is negligible.
var configMutexes sync.Map // map[string]*sync.Mutex

// perPathMutex returns the process-wide *sync.Mutex for configPath, creating
// it on first request. Two callers racing on the same new path agree on a
// single mutex via LoadOrStore (the loser's freshly-allocated mutex is
// discarded), so the lock identity is stable for a given path.
func perPathMutex(configPath string) *sync.Mutex {
	if m, ok := configMutexes.Load(configPath); ok {
		return m.(*sync.Mutex)
	}
	m, _ := configMutexes.LoadOrStore(configPath, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// withConfigLock runs fn while holding BOTH an in-process per-path mutex and a
// cross-process advisory file lock ("<configPath>.lock"), so a single client
// config file's read-modify-write is serialized against every other writer —
// other goroutines in this process (multiple GUI tabs) AND other processes
// (the CLI and the GUI mutating the same client config concurrently).
//
// Lock order: in-process mutex FIRST, then flock. Release is reverse
// (flock unlocked by its deferred call, then the mutex), so the acquire/
// release ordering is symmetric and a panic in fn still unwinds both. Only
// ONE config file is ever locked per withConfigLock call, and the decorator
// never nests withConfigLock (the concrete adapter's internal cross-method
// calls bypass the decorator — see lockingClient), so no two config locks are
// ever held at once for ordinary decorators. The optional attachment policy
// transaction is the sole composition exception: global mutex/flock first,
// then the injected project identity owner, with no decorator reentry.
//
// The flock is BLOCKING (mirrors api.Registry.Lock at
// internal/api/workspace_registry.go:200): the live GUI + CLI client-config
// write paths depend on these critical sections staying tight, so each
// mutating adapter method does exactly one open → mutate → atomic-write under
// the lock and nothing interactive. The mcp-front recovery flow is the one
// deliberate extension: ConditionalEntryMutation may persist its prepared
// recovery row while the lock is held. Its lock order is operation lock ->
// config lock -> recovery state-file lock, and the callback must never mutate
// this client or retain the unwrapped adapter.
//
// configLockExecution records the two independently observable phases of a
// config-lock operation. A caller that only needs the historical error-shaped
// contract uses withConfigLock; mutation wrappers additionally use this record
// to distinguish a failed body from a successful body whose lock release could
// not be confirmed.
type configLockExecution struct {
	bodyEntered      bool
	bodyErr          error
	primaryErr       error
	releaseErr       error
	releaseConfirmed bool
	releaseDefined   bool
}

func (e configLockExecution) bodyApplied() bool {
	return e.bodyEntered && e.bodyErr == nil
}

func withConfigLockExecution(configPath string, fn func() error) (execution configLockExecution, err error) {
	return withConfigLockExecutionContext(configPath, nil, fn)
}

// A non-nil context bounds only attach's acquisition of the established
// per-path mutex and flock. Legacy callers keep their blocking semantics.
func withConfigLockExecutionContext(configPath string, ctx context.Context, fn func() error) (execution configLockExecution, err error) {
	return withConfigLockExecutionContextMode(configPath, ctx, fn, true)
}

func withConfigLockExecutionContextMode(configPath string, ctx context.Context, fn func() error, createParent bool) (execution configLockExecution, err error) {
	return withConfigLockExecutionContextPolicy(configPath, ctx, fn, createParent, false)
}

// lockConfigProcessMutex acquires only the existing, process-local owner.
// It neither opens a file nor provides cross-process exclusion.
func lockConfigProcessMutex(configPath string, ctx context.Context) (func(), error) {
	mu := perPathMutex(configPath)
	if ctx == nil {
		mu.Lock()
	} else {
		for !mu.TryLock() {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return mu.Unlock, nil
}

func withConfigLockExecutionContextPolicy(configPath string, ctx context.Context, fn func() error, createParent, requireFlock bool, afterAcquire ...func()) (execution configLockExecution, err error) {
	defer func() {
		if !execution.releaseDefined {
			execution.primaryErr = err
		}
	}()
	unlock, lockErr := lockConfigProcessMutex(configPath, ctx)
	if lockErr != nil {
		return execution, lockErr
	}
	defer unlock()
	if ctx != nil && ctx.Err() != nil {
		return execution, ctx.Err()
	}
	if !createParent {
		if SecureVerifyParentDir == nil {
			return execution, errors.New("config read lock parent verification capability unavailable")
		}
		dir, resolveErr := filepath.Abs(filepath.Dir(configPath))
		if resolveErr != nil {
			return execution, resolveErr
		}
		exists, verifyErr := SecureVerifyParentDir(ctx, dir)
		if verifyErr != nil {
			return execution, verifyErr
		}
		if ctx != nil && ctx.Err() != nil {
			return execution, ctx.Err()
		}
		if !exists {
			if requireFlock {
				return execution, errors.New("attachment policy exclusion requires an existing global parent")
			}
			execution.bodyEntered = true
			execution.bodyErr = fn()
			execution.releaseConfirmed = true
			return execution, execution.bodyErr
		}
	}

	// Ensure the write-target parent dir exists BEFORE creating the advisory
	// flock (bot PR #420 finding 3, r15). The flock file lives at
	// "<configPath>.lock" INSIDE the write-target dir, so flock.New(...).Lock()
	// fails outright when that dir is absent — BEFORE any mutating adapter method
	// body (e.g. BackupKeep's own os.MkdirAll, mimocode.go) ever runs, leaving the
	// adapter-internal create structurally unreachable through this wrapper. A
	// MiMoCode profile active ONLY via a MIMOCODE_CONFIG_DIR overlay (or
	// MIMOCODE_CONFIG / inline content) with the GLOBAL ~/.config/mimocode dir
	// absent reports Exists()==true, so install / register / GUI Apply proceed to a
	// mutating call here — and without this create they would fail at the lock and
	// abort. This is the SINGLE owner of "the flock needs its parent dir to exist"
	// on the WRITE side; the READ side already handles the same constraint in
	// withConfigReadLock below.
	//
	// Runs under the per-path mutex already held above, so intra-process racers on
	// a new path are serialized (the create is idempotent for the cross-process
	// case). The production SecureCreateParentDirForConfigLock creates missing
	// components mode 0o700 (NOT 0o755): a fresh mcphub-created config dir with no
	// operator mode to preserve, and the secure-write parent-dir gate rejects
	// group/world bits on POSIX — a 0o755 dir would make a subsequent strict-mode
	// (MCPHUB_REQUIRE_SINGLE_USER_HOME=1) SecureWriteClientConfig reject the very
	// dir just created. The FILE write itself stays hardened by the unchanged
	// WriteConfigFile / SecureWriteClientConfig pipeline (handle-relative DACL/mode,
	// atomic rename, symlink refusal); this governs only the parent dir.
	//
	// SECURITY (bot PR #420 finding 1 + r16 P1 + r17 finding P2a): the create/verify
	// goes through SecureCreateParentDir, NOT a blind os.MkdirAll. In production
	// internal/api/init() swaps SecureCreateParentDir to
	// api.SecureCreateParentDirForConfigLock, which descends the parent chain from
	// the VOLUME ROOT component-by-component, refusing any symlink / reparse-point
	// component (existing OR missing). It is called UNCONDITIONALLY — NOT only when
	// the dir is absent (the r17 P2a fix). The earlier IsNotExist-guarded form
	// skipped the descent when the parent dir ALREADY EXISTED, so an existing
	// SYMLINKED / reparse-point parent dir was never refused: flock.New(configPath +
	// ".lock") below would then create the lock file THROUGH the symlinked parent
	// (at an attacker-chosen target) before the later hardened SecureWriteClientConfig
	// could refuse it. Running the secure descent unconditionally verifies every
	// EXISTING component O_NOFOLLOW-relative and refuses a symlinked parent up front,
	// closing that pre-flock TOCTOU. The descent is idempotent for a clean existing
	// real-dir chain (every component opens as a real dir and returns nil). The test
	// default (fallbackSecureCreateParentDir) stays a plain idempotent MkdirAll,
	// safe only in the t.TempDir() sandboxes adapter tests use.
	// Normalize the write-target parent to an ABSOLUTE path BEFORE the secure
	// create (bot PR #420 r18 LOW/MEDIUM finding). Two adapters have a documented
	// BARE-RELATIVE fallback config path — copilot-cli's "mcp-config.json" and
	// qoder's "mcp-settings.json" (their defaultXConfigPath() degrades to a bare
	// basename when os.UserHomeDir() fails, matching the fail-safe posture
	// AllClients uses). For such a path filepath.Dir(configPath) is ".", and the
	// PRODUCTION secure creator (api.SecureCreateParentDirForConfigLock →
	// secureCreateParentDirAnywhereImpl) rejects "." / any non-absolute dir up
	// front ("no volume name" / "not absolute"), so r18's unconditional-secure-
	// create (the P2a symlink-gap fix) regressed those adapters' writes to a hard
	// failure at this chokepoint. filepath.Abs resolves the bare-relative dir
	// against the process cwd so the secure descent runs against a real absolute
	// chain — which restores copilot-cli/qoder writes WITHOUT weakening the P2a
	// guarantee for real absolute config paths: filepath.Abs is a Clean-only
	// no-op on an already-absolute dir, so the symlink-refusing volume-root descent
	// still applies unchanged to every absolute parent (no IsNotExist re-guard, no
	// skip — the gap stays closed). The flock + the actual file write below use the
	// SAME process cwd to resolve the original relative configPath, so the secured
	// absolute dir and the lock/write target are the same physical directory.
	if dir := filepath.Dir(configPath); createParent && dir != "" {
		absDir, absErr := filepath.Abs(dir)
		if absErr != nil {
			return execution, fmt.Errorf("config lock %s: resolve parent dir %q to absolute: %w", configPath+".lock", dir, absErr)
		}
		if mkErr := SecureCreateParentDir(absDir); mkErr != nil {
			return execution, fmt.Errorf("config lock %s: create parent dir: %w", configPath+".lock", mkErr)
		}
	}

	lockPath := configPath + ".lock"
	if ghost := unconfirmedConfigLockRelease(lockPath); ghost != nil {
		return execution, fmt.Errorf("config lock %s: %w", lockPath, ghost)
	}
	fl := flock.New(lockPath)
	// An observation must not create a lock leaf merely because the parent
	// exists. Reuse an existing leaf read-only and share-lock it against writers.
	// Required policy exclusion and mutations retain their creating lock owner.
	readOnly := !createParent && !requireFlock
	if readOnly {
		fl = flock.New(lockPath, flock.SetFlag(os.O_RDONLY))
	}
	if ctx == nil {
		if readOnly {
			err = fl.RLock()
		} else {
			err = fl.Lock()
		}
	} else {
		var acquired bool
		if readOnly {
			acquired, err = fl.TryRLockContext(ctx, 10*time.Millisecond)
		} else {
			acquired, err = fl.TryLockContext(ctx, 10*time.Millisecond)
		}
		if err == nil && !acquired {
			err = ctx.Err()
			if err == nil {
				err = errors.New("config lock acquisition returned without ownership")
			}
		}
	}
	if err != nil {
		if readOnly && os.IsNotExist(err) {
			// No lock existed when opened. As with an absent parent, this is
			// only a point-in-time observation under the process mutex: a
			// first writer can race from another process. Removal validates
			// its source token again under the creating mutation lock.
			if ctx != nil && ctx.Err() != nil {
				return execution, ctx.Err()
			}
			execution.bodyEntered = true
			execution.bodyErr = fn()
			execution.releaseConfirmed = true
			return execution, execution.bodyErr
		}
		return execution, fmt.Errorf("config lock %s: %w", lockPath, err)
	}
	release := newConfigLockRelease(fl, lockPath)
	execution.releaseDefined = true
	defer func() {
		execution.primaryErr = err
		if releaseErr := release(); releaseErr != nil {
			execution.releaseErr = releaseErr
			err = errors.Join(err, fmt.Errorf("release config lock %s: %w", lockPath, releaseErr))
		} else {
			execution.releaseConfirmed = true
		}
	}()
	for _, observe := range afterAcquire {
		if observe != nil {
			observe()
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return execution, ctx.Err()
	}

	execution.bodyEntered = true
	execution.bodyErr = fn()
	return execution, execution.bodyErr
}

// withConfigLock retains the error-only contract used by non-mutation lock
// clients such as backup selection and pruning.
func withConfigLock(configPath string, fn func() error) error {
	_, err := withConfigLockExecution(configPath, fn)
	return err
}

// withManagedRegistrationMutationLock is the context-aware conditional-mutation
// variant. It keeps the established lock and release accounting unchanged while
// preventing a cancelled managed operation from entering its backup/create or
// adapter-write body after the lock is acquired.
func (l *lockingClient) withManagedRegistrationMutationLock(ctx context.Context, fn func() error) (configLockExecution, error) {
	if l == nil || l.Client == nil || ctx == nil {
		return configLockExecution{}, context.Canceled
	}
	return l.withMutationLockExecution(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn()
	})
}

// withConfigReadLock is the read-selection variant of withConfigLock used by
// the backup-READ paths (LatestBackupPath / BackupsNewestFirst /
// LegacyBackupsNewestFirst / the backup-file predicates). It serializes those
// reads against the backup-WRITE path on the same key.
//
// Difference from withConfigLock: when configPath's parent directory does not
// exist, the advisory flock cannot be created (its file lives in that missing
// dir). A missing parent dir means there are no backup files AND no writer can
// be mid-write (writeBackup's callers create the dir before writing), so there
// is nothing to serialize against — run fn under the in-process mutex only and
// let its own os.IsNotExist handling return the documented empty/absent result.
// The in-process mutex is still taken so two goroutines in this process agree
// on ordering even in the missing-dir case.
func withConfigReadLock(configPath string, fn func() error) error {
	if _, err := os.Stat(filepath.Dir(configPath)); err != nil && os.IsNotExist(err) {
		mu := perPathMutex(configPath)
		mu.Lock()
		defer mu.Unlock()
		return fn()
	}
	return withConfigLock(configPath, fn)
}

// lockingClient decorates a Client so every config-entry mutation serializes
// its read-modify-write and settlement result through the selected lock owner.
// Global clients retain the adjacent config lock; project-bound Codex uses its
// injected full-project-identity runner. Global InitEmpty, Backup, and
// BackupKeep retain the error-only withConfigLock path, while project legacy
// backup methods refuse before either lock owner.
// The backup-READ selection/inspection methods (LatestBackupPath,
// BackupContainsEntry, BackupEntryIsHubManaged) are ALSO serialized under the
// same per-path lock so the demigrate selection cannot observe a backup
// directory/file mid-write (b1). The remaining read-only methods (Name,
// ConfigPath, Exists, GetEntry, AllStdioEntries, FindStdioLanguageServerEntries)
// are NOT overridden — they pass through to the embedded Client unchanged.
//
// Re-entrancy safety: each override calls the CONCRETE adapter (l.Client),
// whose own internal cross-method calls (e.g. cursor/vscode/qwen/zed
// BackupKeep internally calling InitEmpty) dispatch on the concrete struct
// directly, NOT through this decorator — so they never re-enter either lock
// wrapper and there is no self-deadlock on the same per-path mutex.
type lockingClient struct {
	Client             // embedded: read-only methods + everything not overridden pass through
	codexProjectRunner CodexProjectConfigLockRunner
}

// withGlobalCodexReadOwner serializes with the exact process-local writer.
// A native reader must still own and release the existing physical sidecar.
func (l *lockingClient) withGlobalCodexReadOwner(ctx context.Context, body func(*codexCLI) error) error {
	if l == nil || ctx == nil || body == nil || ctx.Value(projectPolicyTransactionContextKey{}) != nil {
		return managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	c, ok := l.Client.(*codexCLI)
	if !ok || c == nil || c.isProjectBound() || !filepath.IsAbs(c.ConfigPath()) {
		return managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	path := c.ConfigPath() // exactly the same mutex key as the ordinary writer
	unlock, err := lockConfigProcessMutex(path, ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return body(c)
}

// globalCodexSnapshotFromOwnedRead returns only a point-in-time projection.
func (l *lockingClient) globalCodexSnapshotFromOwnedRead(ctx context.Context, name string, read func(context.Context, string) ([]byte, error)) (ManagedRegistrationEntrySnapshot, error) {
	var snapshot ManagedRegistrationEntrySnapshot
	if name == "" || read == nil {
		return snapshot, managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	err := l.withGlobalCodexReadOwner(ctx, func(c *codexCLI) error {
		path := c.ConfigPath()
		lockPath := path + ".lock"
		if err := unconfirmedConfigLockRelease(lockPath); err != nil {
			return err
		}
		data, err := read(ctx, path)
		if err != nil {
			if errors.Is(err, ErrConfigLockReleaseUnconfirmed) {
				err = recordUnconfirmedConfigLockRelease(lockPath, err)
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, snapshot, err = c.managedRegistrationSnapshotFromConfigBytes(name, data)
		if err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		return ManagedRegistrationEntrySnapshot{}, err
	}
	return snapshot, nil
}

// VisitGlobalCodexManagedAliasSnapshot projects one originally owned native
// image while the real writer mutex and native shared sidecar are live. read
// synchronously lends bytes inside that sidecar and confirms release on return.
// visit observes data only. It must not reenter a client decorator or mutate
// state. Neither a snapshot nor a nil result authorizes a later action.
func VisitGlobalCodexManagedAliasSnapshot(ctx context.Context, client Client, logical string, desired MCPEntry, read func(context.Context, string, func([]byte) error) error, visit func(string, ManagedRegistrationEntrySnapshot) error) error {
	l, ok := client.(*lockingClient)
	if !ok || logical == "" || desired.Name != logical+"-mcphub" || read == nil || visit == nil {
		return managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	return l.withGlobalCodexReadOwner(ctx, func(c *codexCLI) error {
		path := c.ConfigPath()
		lockPath := path + ".lock"
		if err := unconfirmedConfigLockRelease(lockPath); err != nil {
			return err
		}
		active, entered := true, false
		var bodyErr error
		readErr := read(ctx, path, func(data []byte) error {
			if !active {
				return managedRegistrationError(ManagedRegistrationFailureSafeProjection)
			}
			if entered {
				bodyErr = errors.Join(bodyErr, managedRegistrationError(ManagedRegistrationFailureSafeProjection))
				return nil
			}
			entered = true
			bodyErr = func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				servers, err := codexLayerServersFromBytes(data)
				if err != nil {
					return err
				}
				if _, present := servers[logical]; present {
					return managedRegistrationError(ManagedRegistrationFailurePreconditionConflict)
				}
				table, present, err := codexRawLayerEntry(servers, desired.Name)
				if err != nil || !present {
					return errors.Join(err, managedRegistrationError(ManagedRegistrationFailurePreconditionConflict))
				}
				raw, snapshot, err := c.managedRegistrationSnapshotFromTable(desired.Name, data, table)
				if err != nil {
					return err
				}
				if raw.entry == nil || raw.entry.URL != desired.URL || len(raw.entry.Headers) != 0 {
					return managedRegistrationError(ManagedRegistrationFailurePreconditionConflict)
				}
				want := desired
				want.Disabled = snapshot.EnabledState == ManagedRegistrationDisabled
				match, err := l.managedRegistrationDesiredMatchesProjection(want.Name, want, raw, snapshot)
				if err != nil || !match {
					return errors.Join(err, managedRegistrationError(ManagedRegistrationFailurePreconditionConflict))
				}
				return visit(path, snapshot)
			}()
			// A nested observer's refusal must not poison the global lock key.
			// Only this native scope's own release result goes to its ledger.
			return nil
		})
		active = false
		if errors.Is(readErr, ErrConfigLockReleaseUnconfirmed) {
			readErr = recordUnconfirmedConfigLockRelease(lockPath, readErr)
		}
		if readErr == nil && !entered {
			return managedRegistrationError(ManagedRegistrationFailureSafeProjection)
		}
		return errors.Join(readErr, bodyErr, ctx.Err())
	})
}

func (l *lockingClient) projectCodex() (*codexCLI, bool) {
	if l == nil {
		return nil, false
	}
	codex, ok := l.Client.(*codexCLI)
	return codex, ok && codex.isProjectBound()
}

func (l *lockingClient) projectRunner() (CodexProjectConfigLockRunner, error) {
	if _, projectBound := l.projectCodex(); !projectBound {
		return nil, nil
	}
	if codexProjectConfigLockRunnerIsNil(l.codexProjectRunner) {
		return nil, fmt.Errorf("%w: project-bound client has no config lock runner", ErrCodexProjectConfigLockUnavailable)
	}
	return l.codexProjectRunner, nil
}

func (l *lockingClient) withProjectLockExecution(mutation bool, fn func() error) (execution configLockExecution, err error) {
	runner, runnerErr := l.projectRunner()
	if runnerErr != nil {
		return execution, runnerErr
	}
	if runner == nil {
		return execution, fmt.Errorf("%w: project config lock runner was requested for a global client", ErrCodexProjectConfigLockUnavailable)
	}
	body := func() error {
		execution.bodyEntered = true
		execution.bodyErr = fn()
		return execution.bodyErr
	}
	if mutation {
		err = runner.RunMutation(body)
	} else {
		err = runner.RunRead(body)
	}
	if errors.Is(err, ErrCodexProjectConfigLockReleaseUnconfirmed) && !errors.Is(execution.bodyErr, ErrCodexProjectConfigLockReleaseUnconfirmed) {
		execution.releaseErr = err
	}
	return execution, err
}

func (l *lockingClient) withMutationLockExecution(fn func() error) (configLockExecution, error) {
	if _, projectBound := l.projectCodex(); projectBound {
		return l.withProjectLockExecution(true, fn)
	}
	return withConfigLockExecution(l.Client.ConfigPath(), fn)
}

func (l *lockingClient) withMutationLock(fn func() error) error {
	if _, projectBound := l.projectCodex(); !projectBound {
		return withConfigMutationLock(l.Client.ConfigPath(), fn)
	}
	execution, err := l.withProjectLockExecution(true, fn)
	if execution.bodyApplied() && execution.releaseErr != nil {
		return &appliedReleaseUnconfirmedError{err: err}
	}
	return err
}

func (l *lockingClient) withPlainMutationLock(fn func() error) error {
	if _, projectBound := l.projectCodex(); projectBound {
		return l.withMutationLock(fn)
	}
	return withConfigLock(l.Client.ConfigPath(), fn)
}

func (l *lockingClient) withReadLock(fn func() error) error {
	if _, projectBound := l.projectCodex(); !projectBound {
		return withConfigReadLock(l.Client.ConfigPath(), fn)
	}
	_, err := l.withProjectLockExecution(false, fn)
	return err
}

func (l *lockingClient) rejectProjectLegacyBackup() error {
	if _, projectBound := l.projectCodex(); projectBound {
		return ErrCodexProjectLegacyBackupUnsupported
	}
	return nil
}

// EntryMutationOperation is the single typed operation accepted by
// ConditionalEntryMutator.
type EntryMutationOperation string

const (
	EntryMutationAdd    EntryMutationOperation = "add"
	EntryMutationRemove EntryMutationOperation = "remove"
)

// ErrEntryMutationPreconditionConflict means the exact live entry observed
// under the config lock did not match the caller's captured pre-state.
var ErrEntryMutationPreconditionConflict = errors.New("clients: conditional entry mutation precondition conflict")

// EntryMutationPreparation is passed to BeforeMutation while the config lock
// is still held and before the adapter mutation is invoked.
type EntryMutationPreparation struct {
	Before     *MCPEntry
	BackupPath string
}

// ConditionalEntryMutationRequest describes one compare-backup-prepare-mutate
// transaction. BackupKeepN=nil means no backup; a non-nil value passes the
// pointed retention value to the concrete adapter.
type ConditionalEntryMutationRequest struct {
	EntryName      string
	ExpectedLive   func(*MCPEntry) bool
	BackupKeepN    *int
	Operation      EntryMutationOperation
	Entry          MCPEntry
	BeforeMutation func(EntryMutationPreparation) error
	// Context and ConfigWriter are opt-in attach-only controls. A nil value
	// preserves every legacy caller's lock and concrete writer behavior.
	Context         context.Context
	LockWaitTimeout time.Duration
	ConfigWriter    WriteConfigFileFunc
	// RemovalSourceToken opts explicit removal into the physical compare/splice
	// owner. It grants no historical restore or stdio cleanup capability.
	RemovalSourceToken string
	// For format-owned removal without a physical token, bind the concrete
	// serializer to the same guarded publisher. Only the lock owner supplies it.
	removalSnapshot *ConfigWriteSnapshot
}

// EntryMutationDependency is one additional live-entry predicate that must
// hold under the target mutation's config lock. The wrapper derives the shared
// ConfigPath; callers cannot supply a second path or a second mutation.
type EntryMutationDependency struct {
	EntryName    string
	ExpectedLive func(*MCPEntry) bool
}

// EntryMutationDependencyObserved is one dependency observation made while
// the target mutation's config lock was held. After is populated after an
// invoked target mutation, even when that mutation returned an error.
type EntryMutationDependencyObserved struct {
	EntryName            string
	Before               *MCPEntry
	After                *MCPEntry
	AfterMatchesExpected *bool
	ObservationErr       error
}

// EntryMutationDependencyFailurePhase identifies the point in the one-lock
// transaction where a dependency became unverifiable. The post-mutation cases
// are deliberately distinct from a precondition conflict: the target may
// already have been invoked, so callers must treat them as ownership unknown.
type EntryMutationDependencyFailurePhase string

const (
	EntryMutationDependencyFailureBeforeRead             EntryMutationDependencyFailurePhase = "before-read"
	EntryMutationDependencyFailureAfterRead              EntryMutationDependencyFailurePhase = "after-read"
	EntryMutationDependencyFailureAfterPredicateMismatch EntryMutationDependencyFailurePhase = "after-predicate-mismatch"
)

// EntryMutationDependencyFailureKind distinguishes an unreadable dependency
// from a readable dependency whose request-owned predicate no longer holds.
type EntryMutationDependencyFailureKind string

const (
	EntryMutationDependencyFailureObservation       EntryMutationDependencyFailureKind = "observation"
	EntryMutationDependencyFailurePredicateMismatch EntryMutationDependencyFailureKind = "predicate-mismatch"
)

// EntryMutationDependencyFailure is the typed, first-in-request-order
// dependency failure. Cause is set only for an observation failure.
type EntryMutationDependencyFailure struct {
	Phase     EntryMutationDependencyFailurePhase
	Kind      EntryMutationDependencyFailureKind
	EntryName string
	Cause     error
}

// ConditionalEntryGroupMutationRequest authorizes one existing target
// Add/Remove operation against its target predicate and ordered dependency
// predicates in one config-lock critical section.
type ConditionalEntryGroupMutationRequest struct {
	ConditionalEntryMutationRequest
	Dependencies []EntryMutationDependency
}

// EntryMutationObserved is the complete same-critical-section observation.
// Invoked is true only when AddEntry/RemoveEntry was actually called.
type EntryMutationObserved struct {
	Invoked              bool
	Before               *MCPEntry
	After                *MCPEntry
	BackupPath           string
	PreconditionConflict bool
	PreparationErr       error
	MutationErr          error
	ObservationErr       error
	ReleaseConfirmed     bool
	ReleaseErr           error
	RemovalInverse       *physicalEntryInverse
}

// ConditionalEntryGroupMutationObserved retains the target observation and
// adds the ordered dependency observations plus the exact failed predicate.
// PreconditionConflict remains true for either target or dependency mismatch.
type ConditionalEntryGroupMutationObserved struct {
	EntryMutationObserved
	Dependencies      []EntryMutationDependencyObserved
	ConflictScope     string // "target" | "dependency"
	ConflictEntryName string
	DependencyFailure *EntryMutationDependencyFailure
}

// ConditionalEntryMutator is implemented only by lockingClient. Concrete
// adapters intentionally do not carry this method: the wrapper is the owner of
// the cross-process critical section.
type ConditionalEntryMutator interface {
	ConditionalEntryMutation(ConditionalEntryMutationRequest) EntryMutationObserved
}

// ConditionalEntryGroupMutator is implemented only by lockingClient. Concrete
// adapters cannot bypass the single config-lock owner for dependency checks.
type ConditionalEntryGroupMutator interface {
	ConditionalEntryGroupMutation(ConditionalEntryGroupMutationRequest) ConditionalEntryGroupMutationObserved
}

var _ ConditionalEntryMutator = (*lockingClient)(nil)
var _ ConditionalEntryGroupMutator = (*lockingClient)(nil)

// newLockingClient wraps c so its mutating methods are config-file-locked.
// Every clients factory (NewX / AllClients) returns the wrapped adapter so the
// lock is in force for both the GUI (api) and CLI write paths.
func newLockingClient(c Client) Client {
	return &lockingClient{Client: c}
}

func newProjectLockingClient(c Client, runner CodexProjectConfigLockRunner) Client {
	return &lockingClient{Client: c, codexProjectRunner: runner}
}

// ConditionalEntryMutation performs the exact read/check/backup/prepare/write/
// readback sequence under one selected lock call. Every pre-invocation failure
// returns Invoked=false; a post-invocation readback is attempted even when the
// adapter mutation itself returns an error.
func (l *lockingClient) ConditionalEntryMutation(req ConditionalEntryMutationRequest) (observed EntryMutationObserved) {
	return l.conditionalEntryMutationLocked(ConditionalEntryGroupMutationRequest{
		ConditionalEntryMutationRequest: req,
	}).EntryMutationObserved
}

// ConditionalEntryGroupMutation performs one target mutation only after the
// target and every ordered dependency predicate pass under the same config
// lock. It never accepts a caller-supplied path or performs a dependency write.
func (l *lockingClient) ConditionalEntryGroupMutation(req ConditionalEntryGroupMutationRequest) ConditionalEntryGroupMutationObserved {
	return l.conditionalEntryMutationLocked(req)
}

func (l *lockingClient) conditionalEntryMutationLocked(req ConditionalEntryGroupMutationRequest) (observed ConditionalEntryGroupMutationObserved) {
	physicalRemoval := req.Operation == EntryMutationRemove && req.RemovalSourceToken != ""
	if req.Context != nil && req.ConfigWriter == nil && !physicalRemoval {
		observed.PreparationErr = errors.New("conditional entry mutation: bounded lock requires scoped writer")
		return observed
	}
	if req.ConfigWriter != nil {
		if req.Operation != EntryMutationAdd || req.Context == nil || req.LockWaitTimeout <= 0 {
			observed.PreparationErr = errors.New("conditional entry mutation: scoped writer requires bounded add")
			return observed
		}
		if _, ok := l.Client.(*mimoCodeClient); !ok {
			observed.PreparationErr = errors.New("conditional entry mutation: scoped writer unsupported by client")
			return observed
		}
	}
	if req.EntryName == "" {
		observed.PreparationErr = errors.New("conditional entry mutation: entry name is empty")
		return observed
	}
	if req.ExpectedLive == nil {
		observed.PreparationErr = errors.New("conditional entry mutation: expected-live matcher is nil")
		return observed
	}
	switch req.Operation {
	case EntryMutationAdd:
		if req.Entry.Name != req.EntryName {
			observed.PreparationErr = fmt.Errorf(
				"conditional entry mutation: add entry name %q does not match target %q",
				req.Entry.Name, req.EntryName)
			return observed
		}
	case EntryMutationRemove:
	default:
		observed.PreparationErr = fmt.Errorf(
			"conditional entry mutation: unsupported operation %q", req.Operation)
		return observed
	}
	seen := map[string]struct{}{req.EntryName: {}}
	observed.Dependencies = make([]EntryMutationDependencyObserved, len(req.Dependencies))
	for i, dependency := range req.Dependencies {
		if dependency.EntryName == "" {
			observed.PreparationErr = errors.New("conditional entry mutation: dependency entry name is empty")
			return observed
		}
		if dependency.ExpectedLive == nil {
			observed.PreparationErr = fmt.Errorf("conditional entry mutation: dependency %q expected-live matcher is nil", dependency.EntryName)
			return observed
		}
		if _, duplicate := seen[dependency.EntryName]; duplicate {
			observed.PreparationErr = fmt.Errorf("conditional entry mutation: dependency %q is duplicate or equals target", dependency.EntryName)
			return observed
		}
		seen[dependency.EntryName] = struct{}{}
		observed.Dependencies[i].EntryName = dependency.EntryName
	}

	var removalSource *entryRemovalSource
	var removalReadbackErr error
	body := func() error {
		before, readErr := l.Client.GetEntry(req.EntryName)
		observed.Before = before
		if readErr != nil {
			observed.ObservationErr = readErr
			return nil
		}
		if !req.ExpectedLive(before) {
			observed.PreconditionConflict = true
			observed.PreparationErr = ErrEntryMutationPreconditionConflict
			observed.ConflictScope = "target"
			observed.ConflictEntryName = req.EntryName
			return nil
		}
		if physicalRemoval {
			data, err := l.readConfigBytesForLockedOperation()
			if err == nil {
				removalSource, err = l.resolveEntryRemovalSource(data, req.EntryName)
			}
			if err != nil || removalSource.fingerprint != req.RemovalSourceToken {
				if removalSource != nil {
					removalSource.release()
				}
				observed.PreconditionConflict = err == nil || errors.Is(err, ErrEntryMutationPreconditionConflict)
				if observed.PreconditionConflict {
					observed.PreparationErr = ErrEntryMutationPreconditionConflict
				} else if errors.Is(err, ErrEntryRemovalUnsupportedSource) {
					observed.PreparationErr = err
				} else {
					observed.PreparationErr = errors.Join(ErrEntryRemovalInspection, err)
				}
				return nil
			}
			defer removalSource.release()
			observed.RemovalInverse = &physicalEntryInverse{client: l, token: removalSource.token, ancestors: removalSource.ancestors, guarded: true}
		}
		for i, dependency := range req.Dependencies {
			dependencyBefore, dependencyErr := l.Client.GetEntry(dependency.EntryName)
			observed.Dependencies[i].Before = dependencyBefore
			if dependencyErr != nil {
				observed.Dependencies[i].ObservationErr = dependencyErr
				observed.ObservationErr = dependencyErr
				observed.DependencyFailure = &EntryMutationDependencyFailure{
					Phase:     EntryMutationDependencyFailureBeforeRead,
					Kind:      EntryMutationDependencyFailureObservation,
					EntryName: dependency.EntryName,
					Cause:     dependencyErr,
				}
				return nil
			}
			if !dependency.ExpectedLive(dependencyBefore) {
				observed.PreconditionConflict = true
				observed.PreparationErr = ErrEntryMutationPreconditionConflict
				observed.ConflictScope = "dependency"
				observed.ConflictEntryName = dependency.EntryName
				return nil
			}
		}
		if req.BackupKeepN != nil {
			backupPath, backupErr := l.Client.BackupKeep(*req.BackupKeepN)
			if backupErr != nil {
				observed.PreparationErr = backupErr
				return nil
			}
			observed.BackupPath = backupPath
		}
		if req.BeforeMutation != nil {
			if prepareErr := req.BeforeMutation(EntryMutationPreparation{
				Before: before, BackupPath: observed.BackupPath,
			}); prepareErr != nil {
				observed.PreparationErr = prepareErr
				return nil
			}
		}

		if req.Context != nil && req.Context.Err() != nil {
			observed.PreparationErr = req.Context.Err()
			return nil
		}
		observed.Invoked = true
		switch req.Operation {
		case EntryMutationAdd:
			observed.MutationErr = AddEntryWithConfigWriter(l.Client, req.Entry, req.ConfigWriter)
		case EntryMutationRemove:
			if physicalRemoval {
				data, err := l.readConfigBytesForLockedOperation()
				var fresh *entryRemovalSource
				if err == nil {
					fresh, err = l.resolveEntryRemovalSource(data, req.EntryName)
				}
				if err != nil || fresh.fingerprint != removalSource.fingerprint || !os.SameFile(fresh.fileInfo, removalSource.fileInfo) {
					if fresh != nil {
						fresh.release()
					}
					observed.Invoked = false
					observed.PreconditionConflict = err == nil || errors.Is(err, ErrEntryMutationPreconditionConflict)
					if observed.PreconditionConflict {
						observed.PreparationErr = ErrEntryMutationPreconditionConflict
					} else if errors.Is(err, ErrEntryRemovalUnsupportedSource) {
						observed.PreparationErr = err
					} else {
						observed.PreparationErr = errors.Join(ErrEntryRemovalInspection, err)
					}
					return nil
				}
				defer fresh.release()
				snapshot, snapshotErr := l.newConfigWriteSnapshot(data, fresh.fileInfo, fresh.ancestors, fresh.parentHandle)
				if snapshotErr != nil {
					observed.Invoked = false
					observed.PreparationErr = snapshotErr
					return nil
				}
				observed.MutationErr = writePhysicalRemoval(l.Client, nil, data, fresh.token, ConfigWriteRequest{Context: req.Context, Path: l.Client.ConfigPath(), ExpectedSnapshot: snapshot})
				// The writer's success and the projected GetEntry view alone do
				// not establish physical absence (malformed/scalar members can
				// disappear from that projection). Re-open the committed source.
				actual, readErr := l.readConfigBytesForLockedOperation()
				if readErr != nil {
					removalReadbackErr = readErr
				} else {
					owner := l.Client.(physicalEntryTokenOwner)
					afterToken, present, extractErr := owner.EntryPhysicalToken(actual, req.EntryName)
					if extractErr != nil {
						removalReadbackErr = extractErr
					} else if present || afterToken != nil {
						removalReadbackErr = errors.New("physical removal readback retained selected member")
					}
				}
			} else {
				observed.MutationErr = l.removeEntryWithSnapshot(req.EntryName, req.removalSnapshot)
			}
		}
		observed.After, observed.ObservationErr = l.Client.GetEntry(req.EntryName)
		if removalReadbackErr != nil {
			observed.ObservationErr = errors.Join(observed.ObservationErr, removalReadbackErr)
		}
		for i, dependency := range req.Dependencies {
			dependencyAfter, dependencyErr := l.Client.GetEntry(dependency.EntryName)
			observed.Dependencies[i].After = dependencyAfter
			observed.Dependencies[i].ObservationErr = dependencyErr
			if dependencyErr == nil {
				matches := dependency.ExpectedLive(dependencyAfter)
				observed.Dependencies[i].AfterMatchesExpected = &matches
				if !matches && observed.DependencyFailure == nil {
					observed.DependencyFailure = &EntryMutationDependencyFailure{
						Phase:     EntryMutationDependencyFailureAfterPredicateMismatch,
						Kind:      EntryMutationDependencyFailurePredicateMismatch,
						EntryName: dependency.EntryName,
					}
				}
			} else if observed.DependencyFailure == nil {
				observed.DependencyFailure = &EntryMutationDependencyFailure{
					Phase:     EntryMutationDependencyFailureAfterRead,
					Kind:      EntryMutationDependencyFailureObservation,
					EntryName: dependency.EntryName,
					Cause:     dependencyErr,
				}
			}
			if observed.ObservationErr == nil && dependencyErr != nil {
				observed.ObservationErr = dependencyErr
			}
		}
		return nil
	}
	var lockErr error
	if req.Context == nil {
		if _, projectBound := l.projectCodex(); projectBound {
			lockErr = l.withPlainMutationLock(body)
		} else {
			var execution configLockExecution
			execution, lockErr = withConfigLockExecution(l.Client.ConfigPath(), body)
			observed.ReleaseConfirmed = execution.releaseConfirmed
			observed.ReleaseErr = execution.releaseErr
		}
	} else if _, projectBound := l.projectCodex(); projectBound {
		observed.PreparationErr = errors.New("conditional entry mutation: bounded project lock unsupported")
		return observed
	} else {
		var execution configLockExecution
		lockContext, cancel := context.WithTimeout(req.Context, req.LockWaitTimeout)
		execution, lockErr = withConfigLockExecutionContext(l.Client.ConfigPath(), lockContext, body)
		cancel()
		observed.ReleaseConfirmed = execution.releaseConfirmed
		observed.ReleaseErr = execution.releaseErr
	}
	if lockErr != nil && observed.ObservationErr == nil && observed.PreparationErr == nil {
		observed.PreparationErr = lockErr
	}
	return observed
}

func (l *lockingClient) InitEmpty() (created bool, err error) {
	werr := l.withPlainMutationLock(func() error {
		created, err = l.Client.InitEmpty()
		return err
	})
	return created, werr
}

func (l *lockingClient) Backup() (string, error) {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return "", err
	}
	var path string
	err := withConfigLock(l.Client.ConfigPath(), func() error {
		var e error
		path, e = l.Client.Backup()
		return e
	})
	return path, err
}

func (l *lockingClient) BackupKeep(keepN int) (string, error) {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return "", err
	}
	var path string
	err := withConfigLock(l.Client.ConfigPath(), func() error {
		var e error
		path, e = l.Client.BackupKeep(keepN)
		return e
	})
	return path, err
}

func (l *lockingClient) Restore(backupPath string) error {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return err
	}
	return l.withMutationLock(func() error {
		return l.Client.Restore(backupPath)
	})
}

func (l *lockingClient) AddEntry(entry MCPEntry) error {
	return l.withMutationLock(func() error {
		return l.Client.AddEntry(entry)
	})
}

func (l *lockingClient) AddEntryWithConfigWriter(entry MCPEntry, writer WriteConfigFileFunc) error {
	return l.withMutationLock(func() error {
		scoped, ok := l.Client.(interface {
			AddEntryWithConfigWriter(MCPEntry, WriteConfigFileFunc) error
		})
		if !ok {
			return fmt.Errorf("client %s does not support scoped config writer", l.Client.Name())
		}
		return scoped.AddEntryWithConfigWriter(entry, writer)
	})
}

// ResolveTransportTarget is read-only and therefore does not acquire the
// mutation lock. It forwards only when the concrete adapter owns the Codex
// project-layer reader; other client adapters intentionally do not grow this
// transport-specific surface.
func (l *lockingClient) ResolveTransportTarget(req CodexTransportTargetRequest) (CodexTransportTarget, error) {
	codex, ok := l.Client.(interface {
		ResolveTransportTarget(CodexTransportTargetRequest) (CodexTransportTarget, error)
	})
	if !ok {
		return CodexTransportTarget{}, fmt.Errorf("client %s does not support Codex transport inspection", l.Client.Name())
	}
	return codex.ResolveTransportTarget(req)
}

func (l *lockingClient) ListProviderMCPEntries(ctx context.Context) ([]ProviderMCPEntryV1, error) {
	provider, ok := l.Client.(interface {
		ListProviderMCPEntries(context.Context) ([]ProviderMCPEntryV1, error)
	})
	if !ok {
		return nil, fmt.Errorf("%w: client %s", ErrProviderCapabilityUnsupported, l.Client.Name())
	}
	entries, err := provider.ListProviderMCPEntries(ctx)
	if err != nil {
		return nil, err
	}
	return cloneProviderMCPEntries(entries), nil
}

func (l *lockingClient) CompareAndSetProviderMCPActivation(ctx context.Context, req ProviderMCPActivationCASV1) (result ProviderMCPActivationResultV1, err error) {
	err = l.withMutationLock(func() error {
		provider, ok := l.Client.(interface {
			CompareAndSetProviderMCPActivation(context.Context, ProviderMCPActivationCASV1) (ProviderMCPActivationResultV1, error)
		})
		if !ok {
			return fmt.Errorf("%w: client %s", ErrProviderCapabilityUnsupported, l.Client.Name())
		}
		result, err = provider.CompareAndSetProviderMCPActivation(ctx, req)
		return err
	})
	return result, err
}

// RelocateHTTPEntry holds the selected global or project-identity config lock
// around the Codex adapter's relocate/add/readback operation. The concrete body
// never nests a config lock.
func (l *lockingClient) RelocateHTTPEntry(req CodexHTTPRelocation) (result CodexHTTPRelocationResult, err error) {
	err = l.withMutationLock(func() error {
		codex, ok := l.Client.(interface {
			RelocateHTTPEntry(CodexHTTPRelocation) (CodexHTTPRelocationResult, error)
		})
		if !ok {
			return fmt.Errorf("client %s does not support Codex HTTP relocation", l.Client.Name())
		}
		result, err = codex.RelocateHTTPEntry(req)
		return err
	})
	if err != nil {
		result = CodexHTTPRelocationResult{}
	}
	return result, err
}

func (l *lockingClient) RestoreRelocatedHTTPEntry(req CodexHTTPInverseRelocation) (result CodexHTTPInverseResult, err error) {
	err = l.withMutationLock(func() error {
		codex, ok := l.Client.(interface {
			RestoreRelocatedHTTPEntry(CodexHTTPInverseRelocation) (CodexHTTPInverseResult, error)
		})
		if !ok {
			return fmt.Errorf("client %s does not support Codex HTTP inverse relocation", l.Client.Name())
		}
		result, err = codex.RestoreRelocatedHTTPEntry(req)
		return err
	})
	return result, err
}

func (l *lockingClient) RestoreRelocatedHTTPEntryFromProvenance(req CodexHTTPInverseRelocation, pinnedOriginal []byte, originalSHA256 string) (result CodexHTTPInverseResult, err error) {
	err = l.withMutationLock(func() error {
		codex, ok := l.Client.(interface {
			RestoreRelocatedHTTPEntryFromProvenance(CodexHTTPInverseRelocation, []byte, string) (CodexHTTPInverseResult, error)
		})
		if !ok {
			return fmt.Errorf("client %s does not support Codex provenance inverse", l.Client.Name())
		}
		result, err = codex.RestoreRelocatedHTTPEntryFromProvenance(req, pinnedOriginal, originalSHA256)
		return err
	})
	if err != nil {
		result = CodexHTTPInverseResult{}
	}
	return result, err
}

func (l *lockingClient) RemoveEntry(name string) error {
	return l.withMutationLock(func() error {
		return l.Client.RemoveEntry(name)
	})
}

func (l *lockingClient) RestoreEntryFromBackup(backupPath, name string) error {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return err
	}
	return l.withMutationLock(func() error {
		return l.Client.RestoreEntryFromBackup(backupPath, name)
	})
}

func (l *lockingClient) RestoreEntryFromBackupForRollback(backupPath, name string) error {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return err
	}
	return l.withMutationLock(func() error {
		return l.Client.RestoreEntryFromBackupForRollback(backupPath, name)
	})
}

func (l *lockingClient) RestoreEntryFromBackupForRollbackWithConfigWriter(backupPath, name string, writer WriteConfigFileFunc) error {
	if err := l.rejectProjectLegacyBackup(); err != nil {
		return err
	}
	return l.withMutationLock(func() error {
		scoped, ok := l.Client.(interface {
			RestoreEntryFromBackupForRollbackWithConfigWriter(string, string, WriteConfigFileFunc) error
		})
		if !ok {
			return fmt.Errorf("client %s does not support scoped config writer rollback", l.Client.Name())
		}
		return scoped.RestoreEntryFromBackupForRollbackWithConfigWriter(backupPath, name, writer)
	})
}

// The three backup-READ overrides below close the b1 residual race: the
// backup-write path (Backup/BackupKeep/writeBackup) is already serialized by
// the decorator, but the backup-read SELECTION + per-file inspection used by
// the demigrate flow (LatestBackupPath to pick a path; BackupContainsEntry /
// BackupEntryIsHubManaged to classify it) read the same backup directory and
// files with no lock. Concurrent with a Backup/BackupKeep writer those reads
// could observe a half-written timestamped backup or a mid-pruned directory
// view, so the demigrate selection could pick (or classify) a torn file.
//
// Re-entrancy is safe: no locked WRITE method on this decorator calls these
// read methods (each write override calls only the same-named concrete
// method, whose body never re-enters the read selection), so wrapping them in
// withConfigLock cannot self-deadlock on the same per-path mutex.

func (l *lockingClient) LatestBackupPath() (path string, ok bool, err error) {
	if rejectErr := l.rejectProjectLegacyBackup(); rejectErr != nil {
		return "", false, rejectErr
	}
	werr := withConfigReadLock(l.Client.ConfigPath(), func() error {
		path, ok, err = l.Client.LatestBackupPath()
		return err
	})
	return path, ok, werr
}

func (l *lockingClient) BackupContainsEntry(backupPath, name string) (has bool, err error) {
	if rejectErr := l.rejectProjectLegacyBackup(); rejectErr != nil {
		return false, rejectErr
	}
	werr := withConfigReadLock(l.Client.ConfigPath(), func() error {
		has, err = l.Client.BackupContainsEntry(backupPath, name)
		return err
	})
	return has, werr
}

func (l *lockingClient) BackupEntryIsHubManaged(backupPath, name string) (managed bool, err error) {
	if rejectErr := l.rejectProjectLegacyBackup(); rejectErr != nil {
		return false, rejectErr
	}
	werr := withConfigReadLock(l.Client.ConfigPath(), func() error {
		managed, err = l.Client.BackupEntryIsHubManaged(backupPath, name)
		return err
	})
	return managed, werr
}

// RemovableStdioEntries forwards the OPTIONAL Client method of the same name to
// the wrapped concrete client, so the register-path inner type-assert
// (realClientAdapter.RemovableStdioEntries: a.c.(interface{ RemovableStdioEntries... }))
// actually reaches it. Without this forwarder the assert is made against the
// lockingClient, which embeds the Client INTERFACE — and RemovableStdioEntries is
// NOT on that interface (only *mimoCodeClient implements it) — so the assert
// failed and the cleanup path silently fell back to the merged-view
// AllStdioEntries(), making the write-target/effective-enabled removability
// discrimination INERT for the production (NewMimoCode → newLockingClient) chain.
//
// It is a plain pass-through (NO config lock): the wrapped method it forwards to
// (AllStdioEntries / RemovableStdioEntries) is a read-only method that the
// decorator does not lock — same posture as the embedded AllStdioEntries
// pass-through — so wrapping it in withConfigReadLock would add no consistency
// the un-overridden AllStdioEntries already lacks. It dispatches on the CONCRETE
// l.Client, not the embedded interface, so it routes to *mimoCodeClient's own
// RemovableStdioEntries. Non-mimo clients have no such method → fall back to
// their own AllStdioEntries (backward-compatible: identical to pre-forwarder
// behavior, where the register inner assert also fell back to AllStdioEntries).
func (l *lockingClient) RemovableStdioEntries() ([]StdioEntry, error) {
	if c, ok := l.Client.(interface {
		RemovableStdioEntries() ([]StdioEntry, error)
	}); ok {
		return c.RemovableStdioEntries()
	}
	return l.Client.AllStdioEntries()
}

// ActiveStdioEntriesExcludingWriteTarget / ActiveLanguageServerEntriesExcludingWriteTarget
// forward the two OPTIONAL post-removal active readers to the wrapped concrete
// client so the register-path inner type-assert reaches *mimoCodeClient's own
// methods (same forwarding reason as RemovableStdioEntries above; without these
// the assert is made against the embedded Client interface and silently fails).
// Plain pass-through, no config lock — read-only, same posture as
// RemovableStdioEntries. NON-mimo clients have no such method → return (nil, nil):
// an EMPTY post-removal survivor set means "nothing re-emerges", the correct
// default for a single-file adapter where RemoveEntry deletes the sole definition.
// The caller-side workspace-scoped recheck (register.go) then never blocks for a
// non-mimo client — behavior-unchanged.
func (l *lockingClient) ActiveStdioEntriesExcludingWriteTarget(name string) ([]StdioEntry, error) {
	if c, ok := l.Client.(interface {
		ActiveStdioEntriesExcludingWriteTarget(string) ([]StdioEntry, error)
	}); ok {
		return c.ActiveStdioEntriesExcludingWriteTarget(name)
	}
	return nil, nil
}

func (l *lockingClient) ActiveLanguageServerEntriesExcludingWriteTarget(name string) ([]LanguageServerStdioEntry, error) {
	if c, ok := l.Client.(interface {
		ActiveLanguageServerEntriesExcludingWriteTarget(string) ([]LanguageServerStdioEntry, error)
	}); ok {
		return c.ActiveLanguageServerEntriesExcludingWriteTarget(name)
	}
	return nil, nil
}

// RemovableStdioCandidatesWriteTargetOwned / FindStdioLanguageServerCandidatesWriteTargetOwned
// forward the OPTIONAL workspace-aware register-grain candidate sources (branch (a)
// + managed-only) to the wrapped concrete client (only *mimoCodeClient implements
// them; same forwarding reason as RemovableStdioEntries above). Plain pass-through,
// no config lock (read-only). The register grain's removableStdioEntriesForDirectCleanup /
// findStdioLanguageServerCandidatesForDirectCleanup wrappers fall back to the
// conservative full-survivor methods for any client lacking these, so a non-mimo
// adapter is behavior-unchanged.
func (l *lockingClient) RemovableStdioCandidatesWriteTargetOwned() ([]StdioEntry, error) {
	if c, ok := l.Client.(interface {
		RemovableStdioCandidatesWriteTargetOwned() ([]StdioEntry, error)
	}); ok {
		return c.RemovableStdioCandidatesWriteTargetOwned()
	}
	return l.Client.AllStdioEntries()
}

func (l *lockingClient) FindStdioLanguageServerCandidatesWriteTargetOwned() ([]LanguageServerStdioEntry, error) {
	if c, ok := l.Client.(interface {
		FindStdioLanguageServerCandidatesWriteTargetOwned() ([]LanguageServerStdioEntry, error)
	}); ok {
		return c.FindStdioLanguageServerCandidatesWriteTargetOwned()
	}
	return l.Client.FindStdioLanguageServerEntries()
}

func (l *lockingClient) RelocateSharedStdioEntry(ctx context.Context, req CodexSharedStdioRelocation, scope CodexSharedStdioWriteScope) (CodexSharedStdioMutationResult, error) {
	req.Evidence = CloneCodexSharedStdioReplayEvidence(req.Evidence)
	req.CurrentSources = append([]*CodexConfiguredProjectProfile(nil), req.CurrentSources...)
	return l.withSharedStdioReplay(ctx, req.SourceEntryName, req.TargetEntryName, req.Target, req.Evidence, req.CurrentSources, scope, CodexSharedStdioApplied)
}
func (l *lockingClient) RestoreSharedStdioEntryFromProvenance(ctx context.Context, req CodexSharedStdioInverseRelocation, scope CodexSharedStdioWriteScope) (CodexSharedStdioMutationResult, error) {
	req.Evidence = CloneCodexSharedStdioReplayEvidence(req.Evidence)
	req.CurrentSources = append([]*CodexConfiguredProjectProfile(nil), req.CurrentSources...)
	return l.withSharedStdioReplay(ctx, req.SourceEntryName, req.TargetEntryName, req.Target, req.Evidence, req.CurrentSources, scope, CodexSharedStdioBefore)
}
