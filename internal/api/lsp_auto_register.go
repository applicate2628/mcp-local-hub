package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/scheduler"
)

// loadLSPRegisterManifestFn is the test seam for the embedded-manifest load in
// EnsureLSPRegistered. Production wires the real loadLSPRegisterManifest (loads
// the shipped mcp-language-server manifest); tests inject a synthetic manifest
// (e.g. an inert availability=watch row) to exercise the D-3 admission gate
// hermetically without a catalog edit. Mirrors the package's other `…Fn` seams
// (proxyReadinessFn, registerSupervisorReconcileFn).
var loadLSPRegisterManifestFn = loadLSPRegisterManifest

const lspExistingProxyProbeTimeout = 500 * time.Millisecond

// EnsureLSPRegistered idempotently creates the supervised workspace-proxy row
// for one (workspaceKey, language) tuple without writing any client configs.
// Calls with a deadline can wait for a competing registration. Without one,
// contention returns ErrLSPRegistrationBusy unless the same bound listener is ready.
// The per-tuple lock spans registry write, supervisor intent write, reconcile,
// and proxy readiness so concurrent first-touch calls cannot route to an
// unready port or allocate two ports for the same language.
func (a *API) EnsureLSPRegistered(ctx context.Context, workspaceKey, workspacePath, language string) (WorkspaceEntry, error) {
	return a.ensureLSPRegistered(ctx, workspaceKey, workspacePath, language, false)
}

// RegisterLSPProject is the explicit operator entry point for supervised LSP
// registration. Successful readiness permits enrollment of the current project.
func (a *API) RegisterLSPProject(ctx context.Context, workspaceKey, workspacePath, language string) (WorkspaceEntry, error) {
	return a.ensureLSPRegistered(ctx, workspaceKey, workspacePath, language, true)
}

func (a *API) ensureLSPRegistered(ctx context.Context, workspaceKey, workspacePath, language string, bindProject bool) (result WorkspaceEntry, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if language == "" {
		return WorkspaceEntry{}, fmt.Errorf("language is required")
	}
	canonical, err := CanonicalWorkspacePath(workspacePath)
	if err != nil {
		return WorkspaceEntry{}, err
	}
	var requestedSelector string
	if bindProject {
		requestedSelector, err = explicitLSPProjectSelector(canonical)
		if err != nil {
			return WorkspaceEntry{}, err
		}
	}
	computedKey := WorkspaceKey(canonical)
	if workspaceKey == "" {
		workspaceKey = computedKey
	}
	keyMismatchErr := error(nil)
	if workspaceKey != computedKey {
		keyMismatchErr = fmt.Errorf("workspace key %q does not match canonical workspace %q key %q", workspaceKey, canonical, computedKey)
	}

	if err := ctx.Err(); err != nil {
		return WorkspaceEntry{}, err
	}

	m, spec, err := loadAdmittedLSPRegisterManifest(language)
	if err != nil {
		return WorkspaceEntry{}, err
	}

	regPath, err := registryPathForRegister()
	if err != nil {
		return WorkspaceEntry{}, err
	}
	reg := NewRegistry(regPath)
	alias := workspaceKey
	if workspaceKey == computedKey {
		alias, err = lspRegistrationLeaseAlias(workspacePath)
		if err != nil {
			return WorkspaceEntry{}, err
		}
	}
	languages := []string{language}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return WorkspaceEntry{}, ctxErr
	}
	lease, claimErr := reg.claimLSPRegistration(context.Background(), computedKey, alias, languages)
	if claimErr != nil {
		if claimErr != ErrLSPRegistrationBusy {
			return WorkspaceEntry{}, claimErr
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return WorkspaceEntry{}, ctxErr
		}
		if !bindProject && workspaceKey == computedKey {
			current, ready, snapshotErr := readyContendedLSPRegistration(ctx, reg, workspaceKey, canonical, language)
			if snapshotErr != nil {
				return WorkspaceEntry{}, snapshotErr
			}
			if ready {
				return current, nil
			}
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			return WorkspaceEntry{}, claimErr
		}
		lease, claimErr = reg.claimLSPRegistration(ctx, computedKey, alias, languages)
		if claimErr != nil {
			return WorkspaceEntry{}, claimErr
		}
	}
	defer func() {
		releaseAndJoinApplied(&err, lease.Release, "release LSP registration lease", err == nil || IsAppliedLockReleaseUnconfirmed(err))
	}()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return WorkspaceEntry{}, ctxErr
	}
	transaction := newRegistrationTransaction()
	transaction.lspOwner, err = acquireLSPMutationOwner(ctx)
	if err != nil {
		if !bindProject && workspaceKey == computedKey && ctx.Err() == nil {
			current, ready, readErr := readyContendedLSPRegistration(ctx, reg, workspaceKey, canonical, language)
			if readErr != nil {
				return WorkspaceEntry{}, errors.Join(err, readErr)
			}
			if ready {
				return current, nil
			}
		}
		return WorkspaceEntry{}, err
	}
	fail := func(cause error) (WorkspaceEntry, error) {
		outcome := transaction.Fail(cause)
		return WorkspaceEntry{}, outcome.Err
	}
	commit := func(entry WorkspaceEntry) (WorkspaceEntry, error) {
		outcome := transaction.Commit()
		if !outcome.Committed() {
			return WorkspaceEntry{}, outcome.Err
		}
		return entry, nil
	}
	commitForward := func(entry WorkspaceEntry, cause error) (WorkspaceEntry, error) {
		outcome := transaction.CommitForward()
		if outcome.State != registrationTransactionCommitted {
			cause = errors.Join(cause, outcome.Err)
		}
		return entry, cause
	}
	var forwardCause error
	recordForward := func(cause error) {
		forwardCause = errors.Join(forwardCause, cause)
	}
	finishFailure := func(entry WorkspaceEntry, cause error) (WorkspaceEntry, error) {
		if forwardCause != nil {
			return commitForward(entry, errors.Join(forwardCause, cause))
		}
		return fail(cause)
	}
	finishSuccess := func(entry WorkspaceEntry, change *registrationRegistryRowChange) (WorkspaceEntry, error) {
		if err := verifyProjectBindingRoot(canonical, entry.ProjectSelector); err != nil {
			return finishFailure(entry, err)
		}
		if forwardCause != nil {
			return commitForward(entry, forwardCause)
		}
		if err := transaction.checkLSPMutation(); err != nil {
			return finishFailure(entry, err)
		}
		bound, err := publishLSPProjectBindingAfterReadiness(regPath, entry, requestedSelector, change)
		if IsAppliedLockReleaseUnconfirmed(err) {
			return commitForward(bound, err)
		}
		if err != nil {
			return fail(err)
		}
		return commit(bound)
	}
	reconcileBaseContext := func() context.Context {
		if forwardCause != nil {
			return context.WithoutCancel(ctx)
		}
		return ctx
	}
	releaseRegistry, err := reg.Lock()
	if err != nil {
		return WorkspaceEntry{}, fmt.Errorf("acquire registry lock: %w", err)
	}
	registryLockToken := transaction.AddFinalizer("release ensure registry lock", releaseRegistry)
	if err := reg.Load(); err != nil {
		return fail(fmt.Errorf("load registry: %w", err))
	}
	if err := reg.checkLSPRegistrationProject(workspaceKey, canonical, requestedSelector); err != nil {
		return fail(err)
	}
	if err := reg.checkLSPProjectEnrollment(workspaceKey, language, requestedSelector); err != nil {
		return fail(err)
	}
	var unverifiedRollbackStop error
	if prior, ok := reg.Get(workspaceKey, language); ok {
		selector := prior.ProjectSelector
		if requestedSelector != "" {
			if err := registrationStoredWorkspaceMatches(prior.TaskName, prior.WorkspacePath, canonical); err != nil {
				return fail(err)
			}
			selector = requestedSelector
		}
		if err := transaction.Release(registryLockToken); err != nil {
			recordForward(fmt.Errorf("release registry lock before existing-row promotion: %w", err))
		}
		if err := verifyProjectBindingRoot(canonical, selector); err != nil {
			return finishFailure(prior, err)
		}
		portReady := proxyReadinessFn(prior.Port, lspExistingProxyProbeTimeout) == nil
		owned, err := lspSupervisorIntentDescriptorExists(prior.WorkspaceKey, prior.Language)
		if err != nil {
			if IsAppliedLockReleaseUnconfirmed(err) {
				recordForward(err)
			} else {
				return finishFailure(prior, err)
			}
		}
		if portReady && owned {
			return finishSuccess(prior, nil)
		}
		if err := ctx.Err(); err != nil && forwardCause == nil {
			return fail(err)
		}
		canonicalExe, err := canonicalMcphubPath()
		if err != nil {
			return finishFailure(prior, err)
		}
		if _, err := os.Stat(canonicalExe); err != nil {
			return finishFailure(prior, fmt.Errorf("%s not present — run `mcphub setup` once: %w", canonicalExe, err))
		}
		if err := verifyProjectBindingRoot(canonical, selector); err != nil {
			return finishFailure(prior, err)
		}
		if err := transaction.checkLSPMutation(); err != nil {
			return finishFailure(prior, err)
		}
		if !owned {
			if err := registrationStoredWorkspaceMatches(prior.TaskName, prior.WorkspacePath, canonical); err != nil {
				return finishFailure(prior, err)
			}
			if sch, schErr := newScheduler(); schErr == nil {
				if err := settleLegacyRegistrationProxy(sch, prior.TaskName, prior.WorkspacePath, prior.Language, prior.Port); err != nil {
					return finishFailure(prior, err)
				}
				var legacyXML []byte
				if xml, xerr := sch.ExportXML(prior.TaskName); xerr == nil {
					legacyXML = xml
				} else if !errors.Is(xerr, scheduler.ErrTaskNotFound) {
					return finishFailure(prior, fmt.Errorf("export legacy LSP task %s: %w", prior.TaskName, xerr))
				}
				if len(legacyXML) > 0 {
					capturedXML := legacyXML
					transaction.AddCompensation("restore promoted legacy LSP task "+prior.TaskName, retainRegistrationOnUnverifiedStop(func() error {
						if err := requireRegistrationPortVacant(prior.TaskName, prior.Port); err != nil {
							return err
						}
						return errors.Join(
							labeledTransactionError("compensation", "import legacy LSP task "+prior.TaskName, sch.ImportXML(prior.TaskName, capturedXML)),
							labeledTransactionError("compensation", "run restored legacy LSP task "+prior.TaskName, sch.Run(prior.TaskName)),
						)
					}, &unverifiedRollbackStop))
					if derr := sch.Delete(prior.TaskName); derr != nil && !errors.Is(derr, scheduler.ErrTaskNotFound) {
						return finishFailure(prior, fmt.Errorf("delete legacy LSP task %s before promote: %w", prior.TaskName, derr))
					}
				}
			} else if !schedulerUnavailableError(schErr) {
				return finishFailure(prior, schErr)
			} else if err := requireRegistrationPortVacant(prior.TaskName, prior.Port); err != nil {
				return finishFailure(prior, err)
			}
		}
		if err := verifyProjectBindingRoot(canonical, selector); err != nil {
			return finishFailure(prior, err)
		}
		if err := transaction.checkLSPMutation(); err != nil {
			return finishFailure(prior, err)
		}
		restoreIntent, err := a.upsertLSPSupervisorIntent(prior, canonicalExe)
		enrollSupervisorIntentUndo(
			transaction,
			"restore existing-row LSP supervisor intent "+prior.TaskName,
			retainRegistrationOnUnverifiedStop(restoreIntent, &unverifiedRollbackStop),
		)
		if err != nil {
			if IsAppliedLockReleaseUnconfirmed(err) {
				recordForward(err)
			} else {
				return finishFailure(prior, err)
			}
		}
		if err := transaction.checkLSPMutation(); err != nil {
			return finishFailure(prior, err)
		}
		launched := BuildSupervisorDaemonForLSP(prior, canonicalExe)
		transaction.AddCompensation("settle possible promoted LSP proxy "+prior.TaskName, func() error {
			unverifiedRollbackStop = settleOptionalRegistrationDescriptor(launched, transaction.lspOwner)
			return unverifiedRollbackStop
		})

		reconcileCtx, cancel := context.WithTimeout(reconcileBaseContext(), DefaultReconcileTimeout)
		if _, err := transaction.lspOwner.reconcile(reconcileCtx, registrationReconcileFallback(true)); err != nil {
			cancel()
			return finishFailure(prior, fmt.Errorf("supervisor reconcile after LSP intent write: %w", err))
		}
		cancel()

		if err := proxyReadinessFn(prior.Port, 10*time.Second); err != nil {
			return finishFailure(prior, fmt.Errorf("proxy readiness on port %d: %w", prior.Port, err))
		}
		return finishSuccess(prior, nil)
	}
	if keyMismatchErr != nil {
		return fail(keyMismatchErr)
	}
	if requestedSelector != "" {
		sch, err := schedulerNewForRegister()
		if schedulerUnavailableError(err) {
			sch = legacyTaskUnavailableScheduler{}
		} else if err != nil {
			return fail(err)
		}
		if err := checkNewLSPProjectRegistration(sch, workspaceKey, language); err != nil {
			return fail(err)
		}
	}

	port, err := AllocatePort(reg, *m.PortPool)
	if err != nil {
		return fail(err)
	}
	canonicalExe, err := canonicalMcphubPath()
	if err != nil {
		return fail(err)
	}
	if _, err := os.Stat(canonicalExe); err != nil {
		return fail(fmt.Errorf("%s not present — run `mcphub setup` once: %w", canonicalExe, err))
	}

	if err := reg.checkLSPRegistrationProject(workspaceKey, canonical, requestedSelector); err != nil {
		return fail(err)
	}
	entry := newEnsuredLSPRegistration(workspaceKey, canonical, language, spec.Backend, port)
	entry.WeeklyRefresh = resolveWeeklyRefresh(a, RegisterOpts{})
	registryChange := beginRegistrationRegistryRowChange(&entry, WorkspaceEntry{}, false)
	transaction.AddCompensation(
		"remove ensured LSP registry row "+entry.TaskName,
		retainRegistrationOnUnverifiedStop(func() error {
			return registryChange.rollback(NewRegistry(regPath))
		}, &unverifiedRollbackStop),
	)
	if err := reg.PutLSP(entry); err != nil {
		releaseErr := transaction.Release(registryLockToken)
		return fail(errors.Join(
			fmt.Errorf("ensure LSP register: row write rejected: %w", err),
			releaseErr,
		))
	}
	if err := transaction.checkLSPMutation(); err != nil {
		return finishFailure(entry, err)
	}
	if err := registryChange.save(reg, entry); err != nil {
		releaseErr := transaction.Release(registryLockToken)
		return fail(errors.Join(fmt.Errorf("persist registry: %w", err), releaseErr))
	}
	if err := transaction.Release(registryLockToken); err != nil {
		recordForward(fmt.Errorf("release registry lock after ensure row write: %w", err))
	}

	if err := ctx.Err(); err != nil && forwardCause == nil {
		return fail(err)
	}
	if err := verifyProjectBindingRoot(canonical, requestedSelector); err != nil {
		return finishFailure(entry, err)
	}
	if err := transaction.checkLSPMutation(); err != nil {
		return finishFailure(entry, err)
	}
	restoreIntent, err := a.upsertLSPSupervisorIntent(entry, canonicalExe)
	enrollSupervisorIntentUndo(
		transaction,
		"restore ensured LSP supervisor intent "+entry.TaskName,
		retainRegistrationOnUnverifiedStop(restoreIntent, &unverifiedRollbackStop),
	)
	if err != nil {
		if IsAppliedLockReleaseUnconfirmed(err) {
			recordForward(err)
		} else {
			return finishFailure(entry, err)
		}
	}
	if err := transaction.checkLSPMutation(); err != nil {
		return finishFailure(entry, err)
	}
	launched := BuildSupervisorDaemonForLSP(entry, canonicalExe)
	transaction.AddCompensation("settle possible ensured LSP proxy "+entry.TaskName, func() error {
		unverifiedRollbackStop = settleOptionalRegistrationDescriptor(launched, transaction.lspOwner)
		return unverifiedRollbackStop
	})

	reconcileCtx, cancel := context.WithTimeout(reconcileBaseContext(), DefaultReconcileTimeout)
	if _, err := transaction.lspOwner.reconcile(reconcileCtx, registrationReconcileFallback(true)); err != nil {
		cancel()
		return finishFailure(entry, fmt.Errorf("supervisor reconcile after LSP intent write: %w", err))
	}
	cancel()

	if err := proxyReadinessFn(port, 10*time.Second); err != nil {
		return finishFailure(entry, fmt.Errorf("proxy readiness on port %d: %w", port, err))
	}

	return finishSuccess(entry, &registryChange)
}

var contendedLSPReadiness = verifyProxyReadyForServerNamesContext

func lspRegistrationLeaseAlias(workspacePath string) (string, error) {
	legacyCanonical, err := CanonicalWorkspacePathLegacyCompat(workspacePath)
	if err != nil {
		return "", fmt.Errorf("derive LSP registration lease alias: %w", err)
	}
	return WorkspaceKey(legacyCanonical), nil
}

func newEnsuredLSPRegistration(key, path, language, backend string, port int) WorkspaceEntry {
	return WorkspaceEntry{
		WorkspaceKey:  key,
		WorkspacePath: path,
		Language:      language,
		Backend:       backend,
		Port:          port,
		TaskName:      LSPTaskNameForWorkspaceLanguage(key, language),
		ClientEntries: map[string]string{},
		Lifecycle:     LifecycleConfigured,
	}
}

// An existing bound listener may serve a read while a writer owns its tuple.
// Recheck the registration after probing without holding the registry lock.
func readyContendedLSPRegistration(ctx context.Context, r *Registry, workspaceKey, canonical, language string) (WorkspaceEntry, bool, error) {
	snapshot := func() (row WorkspaceEntry, ok bool, err error) {
		release, locked, lockErr := r.TryLock()
		if lockErr != nil {
			return WorkspaceEntry{}, false, lockErr
		}
		if !locked {
			return WorkspaceEntry{}, false, nil
		}
		defer ReleaseAndJoin(&err, release, "release LSP registration snapshot lock")
		if loadErr := r.Load(); loadErr != nil {
			return WorkspaceEntry{}, false, loadErr
		}
		row, ok = r.Get(workspaceKey, language)
		if !ok || row.ProjectSelector == "" || row.LSPRegistrationID == "" {
			return WorkspaceEntry{}, false, nil
		}
		if projectErr := r.checkLSPRegistrationProject(workspaceKey, canonical, ""); projectErr != nil {
			return WorkspaceEntry{}, false, projectErr
		}
		return row, true, nil
	}

	prior, ok, err := snapshot()
	if err != nil {
		return WorkspaceEntry{}, false, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil || !ok {
		return WorkspaceEntry{}, false, ctxErr
	}
	if projectErr := verifyProjectBindingRoot(canonical, prior.ProjectSelector); projectErr != nil {
		return WorkspaceEntry{}, false, projectErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return WorkspaceEntry{}, false, ctxErr
	}
	probeErr := contendedLSPReadiness(ctx, prior.Port, lspExistingProxyProbeTimeout, nil)
	if ctxErr := ctx.Err(); ctxErr != nil || probeErr != nil {
		return WorkspaceEntry{}, false, ctxErr
	}
	exists, descriptorErr := lspSupervisorIntentDescriptorExists(workspaceKey, language)
	if descriptorErr != nil {
		return WorkspaceEntry{}, false, descriptorErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil || !exists {
		return WorkspaceEntry{}, false, ctxErr
	}
	current, ok, err := snapshot()
	if err != nil {
		return WorkspaceEntry{}, false, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil || !ok || !registrationRegistryRowsMatch(current, prior) {
		return WorkspaceEntry{}, false, ctxErr
	}
	return current, true, nil
}

// Gate both new and existing LSP registration paths before any mutation.
func loadAdmittedLSPRegisterManifest(language string) (*config.ServerManifest, config.LanguageSpec, error) {
	m, spec, err := loadLSPRegisterManifestFn(language)
	if err != nil {
		return nil, config.LanguageSpec{}, err
	}
	if err := AvailabilityAdmission(m); err != nil {
		return nil, config.LanguageSpec{}, err
	}
	if m.PortPool == nil {
		return nil, config.LanguageSpec{}, fmt.Errorf("manifest %s has no port_pool", m.Name)
	}
	return m, spec, nil
}

func loadLSPRegisterManifest(language string) (*config.ServerManifest, config.LanguageSpec, error) {
	data, err := loadManifestYAMLEmbedFirst("mcp-language-server")
	if err != nil {
		return nil, config.LanguageSpec{}, fmt.Errorf("load manifest mcp-language-server: %w", err)
	}
	m, err := parseManifestForName("mcp-language-server", data)
	if err != nil {
		return nil, config.LanguageSpec{}, err
	}
	if m.Kind != config.KindWorkspaceScoped {
		return nil, config.LanguageSpec{}, fmt.Errorf("manifest %s: not workspace-scoped", m.Name)
	}
	for _, spec := range m.Languages {
		if spec.Name == language {
			return m, spec, nil
		}
	}
	return nil, config.LanguageSpec{}, fmt.Errorf("unknown language %q (manifest %s supports: %v)", language, m.Name, sortedLanguageNames(m))
}
