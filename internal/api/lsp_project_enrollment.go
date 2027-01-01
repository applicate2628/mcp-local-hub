package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"mcp-local-hub/internal/config"
)

// ErrProjectEnrollmentActivationUncertain means that activation or drain
// could not account for the exact child. Its dormant registration is retained.
var ErrProjectEnrollmentActivationUncertain = errors.New("project enrollment activation could not be settled")

// ProjectEnrollmentOwner is the trusted local Supervisor continuation.
// Verify rechecks the original Route and Supervisor and the project marker,
// without acquiring the trust or registry lock. Activate receives an unbound
// row for a new draft, or the bound row for a concurrent join. Its lookup
// projects the selector for private use during activation. On failure, Activate
// returns an exact hold to drain, proves no child needs draining, or reports
// ErrProjectEnrollmentActivationUncertain.
type ProjectEnrollmentOwner struct {
	Executable string
	Verify     func(context.Context) error
	Activate   func(context.Context, WorkspaceEntry, SupervisorDaemon, func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error)
}

type projectDemandEnrollment struct {
	root, selector, language string
	key, alias, backend      string
	pool                     config.PortPool
	owner                    ProjectEnrollmentOwner
	readIntent               projectEnrollmentIntentReader
}

type projectEnrollmentIntentReader func(context.Context, string) (*SupervisorIntentFile, error)

type projectDemandEnrollmentDraft struct {
	entry    WorkspaceEntry
	registry *registrationRegistryRowChange
	intent   *projectDemandIntentChange
}

// EnrollProjectDemand activates one first-use registration for a trusted,
// located Route tools call. The returned function releases the exact hold.
// On error the operation settles the hold or reports uncertain custody.
func EnrollProjectDemand(ctx context.Context, root, selector, language string, owner ProjectEnrollmentOwner) (func(context.Context) error, error) {
	return enrollProjectDemand(ctx, root, selector, language, owner, ReadSupervisorIntentIfPresentObserved)
}

func enrollProjectDemand(ctx context.Context, root, selector, language string, owner ProjectEnrollmentOwner, readIntent projectEnrollmentIntentReader) (release func(context.Context) error, err error) {
	if ctx == nil || readIntent == nil || owner.Verify == nil || owner.Activate == nil || !filepath.IsAbs(owner.Executable) || filepath.Clean(owner.Executable) != owner.Executable {
		return nil, errors.New("project enrollment requires a context and the local Supervisor owner")
	}
	if !validProjectDemandLanguage(language) {
		return nil, errProjectDemandLanguage
	}
	if !validProjectBindingSelector(selector) {
		return nil, errProjectBindingSelector
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) {
		return nil, errProjectBindingRoot
	}
	canonical, err := CanonicalWorkspacePath(root)
	if err != nil {
		return nil, err
	}
	if err := CheckProjectDemandTrust(canonical); err != nil {
		return nil, err
	}
	startup := EffectiveStartupBindDeadlineSeconds(BuildSupervisorDaemonForLSP(WorkspaceEntry{}, owner.Executable))
	ctx, cancel := context.WithTimeout(ctx, time.Duration(startup)*time.Second+DefaultReconcileTimeout)
	defer cancel()
	e := projectDemandEnrollment{root: canonical, selector: selector, language: language, key: WorkspaceKey(canonical), owner: owner, readIntent: readIntent}
	if err := e.verify(ctx); err != nil {
		return nil, err
	}
	manifest, spec, err := loadAdmittedLSPRegisterManifest(language)
	if err != nil {
		return nil, err
	}
	e.pool, e.backend = *manifest.PortPool, spec.Backend
	if e.alias, err = lspRegistrationLeaseAlias(root); err != nil {
		return nil, err
	}
	path, err := registryPathForRegister()
	if err != nil {
		return nil, err
	}
	reg := NewRegistry(path)
	lease, err := reg.claimLSPRegistration(ctx, e.key, e.alias, []string{language})
	if err != nil {
		return nil, err
	}
	defer func() {
		releaseAndJoinApplied(&err, lease.Release, "release project enrollment lease", err == nil)
		if err != nil && release != nil {
			err = errors.Join(err, drainProjectEnrollment(ctx, release))
			release = nil
		}
	}()
	return e.enroll(ctx, reg)
}

func (e projectDemandEnrollment) verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyProjectBindingRoot(e.root, e.selector); err != nil {
		return err
	}
	if err := e.owner.Verify(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func (e projectDemandEnrollment) enroll(ctx context.Context, reg *Registry) (release func(context.Context) error, err error) {
	transaction := newRegistrationTransaction()
	var draft projectDemandEnrollmentDraft
	defer func() {
		if err == nil {
			return
		}
		if release != nil {
			err = errors.Join(err, drainProjectEnrollment(ctx, release))
			release = nil
		}
		if transaction.state != registrationTransactionOpen {
			return
		}
		if errors.Is(err, ErrProjectEnrollmentActivationUncertain) || errors.Is(err, ErrSupervisorControlGenerationChanged) ||
			errors.Is(err, ErrLockReleaseUnconfirmed) || IsAppliedLockReleaseUnconfirmed(err) {
			err = errors.Join(err, transaction.CommitForward().Err)
			return
		}
		if draft.intent != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultReconcileTimeout)
			defer cancel()
			transaction.AddCompensation("remove owned project enrollment draft", func() error {
				if err := draft.intent.checkRollback(cleanup); err != nil {
					return err
				}
				if err := draft.registry.rollbackProjectEnrollment(cleanup, NewRegistry(reg.path)); err != nil {
					return err
				}
				return draft.intent.rollback(cleanup)
			})
		}
		err = transaction.Fail(err).Err
	}()

	err = WithTrustedProjectLaunch(ctx, e.root, func() error {
		var prepareErr error
		draft, prepareErr = e.prepare(ctx, reg)
		return prepareErr
	})
	if err != nil {
		return nil, err
	}
	entry, change := draft.entry, draft.registry
	lookup := func(lookupCtx context.Context) (WorkspaceEntry, error) {
		if lookupCtx == nil {
			return WorkspaceEntry{}, errors.New("project enrollment lookup requires a context")
		}
		if err := lookupCtx.Err(); err != nil {
			return WorkspaceEntry{}, err
		}
		current, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(lookupCtx, cancel)
		defer stop()
		return e.lookup(current, reg.path, entry)
	}
	projected, err := lookup(ctx)
	if err != nil {
		return nil, err
	}
	descriptor, err := e.descriptor(ctx, projected)
	if err != nil {
		return nil, err
	}
	release, err = e.owner.Activate(ctx, entry, descriptor, lookup)
	if err != nil {
		return release, err
	}
	if release == nil {
		return nil, ErrProjectEnrollmentActivationUncertain
	}

	var publicationAttempted bool
	err = WithTrustedProjectLaunch(ctx, e.root, func() error {
		intentPath, err := DefaultSupervisorIntentPathReadOnly()
		if err != nil {
			return err
		}
		check := lspBindingPublicationCheck{ctx: ctx, lockIntent: func() (func() error, error) {
			return tryProjectDemandIntentLock(intentPath)
		}, verify: func(currentRegistry *Registry) error {
			if err := e.checkRegistry(currentRegistry); err != nil {
				return err
			}
			current, err := e.descriptorAtPath(ctx, intentPath, projected)
			if err != nil {
				return err
			}
			if !SameLSPReallocationDescriptor(descriptor, current) {
				return errProjectDemandRegistration
			}
			return e.verify(ctx)
		}}
		bound, err := publishLSPProjectBindingAfterReadiness(reg.path, entry, e.selector, change, check)
		// Once Save is attempted, a bound row may already be observable even
		// if the write or readback reports an error. Another Route can join it.
		publicationAttempted = bound.ProjectSelector == e.selector || (change != nil && change.attempted.ProjectSelector == e.selector)
		return errors.Join(err, ctx.Err())
	})
	if publicationAttempted {
		err = errors.Join(err, transaction.CommitForward().Err)
	}
	return release, err
}

// prepare runs under the tuple lease and shared trust lock. Holding the
// registry lock reserves an allocated port across the two draft writes.
func (e projectDemandEnrollment) prepare(ctx context.Context, reg *Registry) (draft projectDemandEnrollmentDraft, err error) {
	unlock, err := lockLSPRegistrationRegistry(ctx, reg)
	if err != nil {
		return draft, err
	}
	defer ReleaseAndJoin(&err, unlock, "release project enrollment registry lock")
	if err := reg.Load(); err != nil {
		return draft, err
	}
	if err := e.checkRegistry(reg); err != nil {
		return draft, err
	}
	if row, exists := reg.Get(e.key, e.language); exists {
		if row.ProjectSelector != e.selector || row.LSPRegistrationID == "" {
			return draft, errUnverifiedProjectRegistration
		}
		draft.entry = row
		return draft, nil
	}
	if err := e.checkOrphans(ctx); err != nil {
		return draft, err
	}
	port, err := AllocatePort(reg, e.pool)
	if err != nil {
		return draft, err
	}
	entry := newEnsuredLSPRegistration(e.key, e.root, e.language, e.backend, port)
	change := beginRegistrationRegistryRowChange(&entry, WorkspaceEntry{}, false)
	if err := e.verify(ctx); err != nil {
		return draft, err
	}
	draft.entry, draft.registry = entry, &change
	_, draft.intent, err = prepareProjectDemandIntentChange(entry, e.owner.Executable, e.selector, func() error { return e.verify(ctx) })
	if err != nil {
		return draft, err
	}
	if draft.intent == nil {
		return draft, errors.New("project enrollment intent has no owned compensation")
	}
	if err := e.verify(ctx); err != nil {
		return draft, err
	}
	if err := reg.PutLSP(entry); err != nil {
		return draft, err
	}
	if err := change.save(reg, entry); err != nil {
		return draft, fmt.Errorf("persist provisional project enrollment: %w", err)
	}
	return draft, nil
}

func (e projectDemandEnrollment) checkOrphans(ctx context.Context) error {
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		return err
	}
	intent, err := e.readIntent(ctx, path)
	if err != nil {
		return err
	}
	// The draft writer repeats its exact task check under the intent lock.
	observed := func(task string) (bool, error) {
		if intent != nil {
			for _, daemon := range intent.Daemons {
				if canonicalIntentTaskKey(daemon.TaskName) == task {
					return true, nil
				}
			}
		}
		return false, ctx.Err()
	}
	scheduler, err := schedulerNewForRegister()
	if schedulerUnavailableError(err) {
		scheduler = legacyTaskUnavailableScheduler{}
	} else if err != nil {
		return err
	}
	if err := checkNewLSPProjectRegistration(scheduler, e.key, e.language, observed); err != nil {
		return err
	}
	if e.alias != e.key {
		return checkNewLSPProjectRegistration(scheduler, e.alias, e.language, observed)
	}
	return ctx.Err()
}

func (e projectDemandEnrollment) checkRegistry(reg *Registry) error {
	pathIdentity := projectBindingPathIdentity(e.root)
	var selected bool
	for _, row := range reg.Workspaces {
		if row.Language == SerenaLanguageSentinel {
			continue
		}
		sameKey := row.WorkspaceKey == e.key || row.WorkspaceKey == e.alias
		sameSelector := row.ProjectSelector == e.selector
		samePath := projectBindingPathIdentity(row.WorkspacePath) == pathIdentity
		if (sameSelector && !sameKey) || (sameKey && (!samePath || (row.ProjectSelector != "" && !sameSelector))) {
			return errProjectBindingWorkspaceKey
		}
		if row.Language == "" && (sameKey || sameSelector || samePath) {
			return errProjectDemandRegistration
		}
		if !strings.EqualFold(strings.TrimSpace(row.Language), e.language) {
			continue
		}
		if !sameKey && !sameSelector && !samePath {
			// Old registrations could store an alias key and path without a
			// selector. Inspect only candidates for the requested language.
			physical, err := ResolveRegisteredProjectDirectory(e.root, row.WorkspacePath)
			if err != nil || projectBindingPathIdentity(physical) != pathIdentity {
				continue
			}
		}
		if row.Language != e.language || row.WorkspaceKey != e.key || selected {
			return errProjectBindingAmbiguous
		}
		selected = true
	}
	return verifyProjectBindingRoot(e.root, e.selector)
}

func (e projectDemandEnrollment) lookup(ctx context.Context, path string, expected WorkspaceEntry) (_ WorkspaceEntry, err error) {
	reg := NewRegistry(path)
	unlock, err := lockLSPRegistrationRegistry(ctx, reg)
	if err != nil {
		return WorkspaceEntry{}, err
	}
	defer ReleaseAndJoin(&err, unlock, "release project enrollment lookup lock")
	if err := reg.Load(); err != nil {
		return WorkspaceEntry{}, err
	}
	if err := e.checkRegistry(reg); err != nil {
		return WorkspaceEntry{}, err
	}
	row, err := reg.registrationRegistryRow(expected)
	if err != nil {
		return WorkspaceEntry{}, err
	}
	if err := CheckProjectDemandTrust(e.root); err != nil {
		return WorkspaceEntry{}, err
	}
	if err := e.verify(ctx); err != nil {
		return WorkspaceEntry{}, err
	}
	row.ProjectSelector = e.selector
	return row, nil
}

func (e projectDemandEnrollment) descriptor(ctx context.Context, row WorkspaceEntry) (SupervisorDaemon, error) {
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		return SupervisorDaemon{}, err
	}
	return e.descriptorAtPath(ctx, path, row)
}

func (e projectDemandEnrollment) descriptorAtPath(ctx context.Context, path string, row WorkspaceEntry) (SupervisorDaemon, error) {
	intent, err := e.readIntent(ctx, path)
	if err != nil {
		return SupervisorDaemon{}, err
	}
	descriptor, err := SelectProjectDemandDescriptor(intent, row)
	if err != nil {
		return SupervisorDaemon{}, err
	}
	if descriptor == nil || descriptor.ProjectDemandSelector != e.selector || descriptor.Command != e.owner.Executable {
		return SupervisorDaemon{}, errProjectDemandRegistration
	}
	if err := CheckProjectDemandStop(intent.Stops, descriptor.TaskName); err != nil {
		return SupervisorDaemon{}, err
	}
	return *descriptor, nil
}

func lockLSPRegistrationRegistry(ctx context.Context, reg *Registry) (func() error, error) {
	return lockLSPRegistrationState(ctx, reg.TryLock)
}

func lockLSPRegistrationState(ctx context.Context, tryLock func() (func() error, bool, error)) (func() error, error) {
	if ctx == nil {
		return nil, errors.New("registration registry lock requires a context")
	}
	for ctx.Err() == nil {
		unlock, locked, err := tryLock()
		if err != nil || locked {
			return unlock, err
		}
		timer := time.NewTimer(stateFileLockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil, ctx.Err()
}

func drainProjectEnrollment(ctx context.Context, release func(context.Context) error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultReconcileTimeout+SupervisorAggregateStatusTimeout)
	defer cancel()
	if err := release(cleanup); err != nil {
		return errors.Join(ErrProjectEnrollmentActivationUncertain, err)
	}
	return nil
}
