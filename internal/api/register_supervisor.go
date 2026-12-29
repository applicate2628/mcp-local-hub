package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/scheduler"
)

var registerSupervisorReconcileFn = DialSupervisorIPCReconcile

// LSPTaskNameForWorkspaceLanguage returns the bare task identity used by
// registry rows and legacy scheduler tasks for one workspace-scoped LSP proxy.
func LSPTaskNameForWorkspaceLanguage(wsKey, lang string) string {
	return fmt.Sprintf("mcp-local-hub-lsp-%s-%s", wsKey, lang)
}

// LSPIntentTaskNameForWorkspaceLanguage returns the canonical
// supervisor-intent task identity for one workspace-scoped LSP proxy.
func LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang string) string {
	return canonicalIntentTaskKey(LSPTaskNameForWorkspaceLanguage(wsKey, lang))
}

// supervisorPostWriteDeps is the transaction-local dependency bundle for the
// existing post-AddEntry supervised chain. It is deliberately private and
// concrete: this seam exists only to make every provisional-write failure
// deterministic without replacing production owners process-wide.
type supervisorPostWriteDeps struct {
	upsertIntent       func(WorkspaceEntry, string) (compensation, error)
	writeRunningIntent func(string, stopIntentCompensationSink) (string, error)
	reconcile          func(context.Context, bool) (ReconcileResponse, error)
	readiness          func(int, time.Duration) error
}

// normalizeSupervisorPostWriteDeps captures production owners at Register call
// entry and fills any omitted test dependency. The returned value is complete
// and immutable for that invocation even if an older package test seam changes
// later in the process.
func normalizeSupervisorPostWriteDeps(a *API, provided supervisorPostWriteDeps) supervisorPostWriteDeps {
	resolved := supervisorPostWriteDeps{
		upsertIntent:       a.upsertLSPSupervisorIntent,
		writeRunningIntent: a.writeRegisterRunningIntentForTask,
		reconcile:          registerSupervisorReconcileFn,
		readiness:          proxyReadinessFn,
	}
	if provided.upsertIntent != nil {
		resolved.upsertIntent = provided.upsertIntent
	}
	if provided.writeRunningIntent != nil {
		resolved.writeRunningIntent = provided.writeRunningIntent
	}
	if provided.reconcile != nil {
		resolved.reconcile = provided.reconcile
	}
	if provided.readiness != nil {
		resolved.readiness = provided.readiness
	}
	return resolved
}

// enrollSupervisorIntentUndo is the single participant-admission boundary for
// every registration caller that mutates supervisor-intent. A non-nil undo is
// transaction-owned even when the mutation also returned an error, because the
// writer may have failed after a partial durable change.
func enrollSupervisorIntentUndo(transaction *registrationTransaction, label string, undo compensation) {
	if undo != nil {
		transaction.AddCompensation(label, undo)
	}
}

// BuildSupervisorDaemonForLSP materializes a supervisor-owned descriptor for
// the workspace-proxy launcher. The supervisor owns the mcphub proxy process;
// the proxy then owns the real stdio LSP backend through StdioHost.
func BuildSupervisorDaemonForLSP(entry WorkspaceEntry, mcphubBinaryPath string) SupervisorDaemon {
	taskName := LSPIntentTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
	return SupervisorDaemon{
		TaskName: taskName,
		Server:   "mcp-language-server",
		Daemon:   fmt.Sprintf("lsp-%s-%s", entry.WorkspaceKey, entry.Language),
		Command:  mcphubBinaryPath,
		Args: []string{
			"daemon", "workspace-proxy",
			"--port", fmt.Sprintf("%d", entry.Port),
			"--workspace", entry.WorkspacePath,
			"--language", entry.Language,
		},
		Workspace: entry.WorkspacePath,
		Port:      entry.Port,
		// LSP workspace-proxy children bind their port promptly (before the
		// heavy stdio LSP backend materializes lazily on the first tools/call),
		// but the same slow-bind allowance the serena-proxy builder stamps
		// (#488, P1b) is applied here so a proxy that is momentarily slow to
		// bind post-spawn is not terminate-first-then-respawned by the liveness
		// sweep. The field exists on SupervisorDaemon since #488; 120s matches
		// the serena-proxy precedent (supervisor_intent_build.go).
		StartupBindDeadlineSeconds: 120,
	}
}

// LSPRegistryRowBacksDescriptor reports whether the supervisor-intent LSP
// workspace-proxy descriptor d still has a backing registry row in
// workspaces.yaml — i.e. whether `mcphub daemon workspace-proxy --workspace
// <path> --language <lang>` would find its (workspace_key, language) entry
// instead of exiting 1 "not registered". The supervisor reconciler calls this
// (via the Reconciler.LSPRegistryHasRow seam) to EXCLUDE orphaned LSP
// descriptors from the spawn-desired set rather than spawn-and-quarantine them.
//
// This single-descriptor form loads (locks + reads + parses
// workspaces.yaml) on every call — fine for a one-off lookup, but a
// reconcile pass calling it once per LSP daemon repeats that full
// lock+load for every descriptor. A caller iterating many descriptors in
// one pass (the supervisor reconciler) should instead load the registry
// once with OpenLSPRegistryForReconcile and call
// LSPRegistryRowBacksDescriptorIn for each descriptor against that single
// loaded registry. See LSPRegistryRowBacksDescriptorIn for the shared
// predicate and fail-open contract; this wrapper just adds the per-call
// load around it.
func LSPRegistryRowBacksDescriptor(d SupervisorDaemon) (bool, error) {
	reg, ok, err := OpenLSPRegistryForReconcile()
	if !ok {
		// Load/lock failure — fail OPEN (never suppress a legitimate spawn
		// on a transient registry hiccup).
		return true, err
	}
	return LSPRegistryRowBacksDescriptorIn(d, reg), err
}

// OpenLSPRegistryForReconcile loads workspaces.yaml ONCE (brief-retry lock,
// read, parse) and returns the loaded *Registry for repeated
// LSPRegistryRowBacksDescriptorIn lookups within one reconcile pass. The
// second return is false when the registry path can't be resolved, the
// lock can't be acquired, or the load fails — callers must treat a false
// ok the same way LSPRegistryRowBacksDescriptor's single-call form does:
// fail OPEN (do not exclude any descriptor) rather than guess.
//
// The returned Registry holds an in-memory snapshot; it does not need to
// stay locked for the lookups (Get is a pure in-memory map read), so this
// releases the flock immediately after Load succeeds — a long-held lock
// across an entire reconcile pass would otherwise contend with concurrent
// registry writers (workspace register/unregister) for no benefit.
func OpenLSPRegistryForReconcile() (*Registry, bool, error) {
	regPath, err := DefaultRegistryPath()
	if err != nil {
		return nil, false, err
	}
	reg := NewRegistry(regPath)
	unlock, ok, err := tryLockRegistryBrief(reg)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, nil
	}
	loadErr := reg.Load()
	releaseErr := unlock()
	return finishOpenLSPRegistryForReconcile(reg, loadErr, releaseErr)
}

func finishOpenLSPRegistryForReconcile(reg *Registry, loadErr, releaseErr error) (*Registry, bool, error) {
	if loadErr != nil {
		return nil, false, errors.Join(loadErr, releaseErr)
	}
	return reg, true, releaseErr
}

// LSPRegistryRowBacksDescriptorIn is the registry-injected form of
// LSPRegistryRowBacksDescriptor: same predicate, same fail-open contract,
// but against an already-loaded *Registry (e.g. from
// OpenLSPRegistryForReconcile) instead of locking + loading
// workspaces.yaml on every call. Use this when checking many descriptors
// against the same registry snapshot in one pass.
//
// The (workspace_path, language) pair is read from the descriptor's flat
// argv (--workspace / --language), falling back to the Workspace field for
// the path. The lookup mirrors the unregister path's canonical/legacy-key
// tolerance: the canonical EvalSymlinks key is tried first, then the
// pre-symlink legacy key, so a row written under either canonicalization
// scheme is found. A non-LSP descriptor or a descriptor missing its
// language returns true (fail OPEN — never suppress a legitimate spawn;
// the worst case is the pre-fix behavior of spawning a row that then fails
// loud, which is strictly safer than silently dropping a backed daemon).
func LSPRegistryRowBacksDescriptorIn(d SupervisorDaemon, reg *Registry) bool {
	lang := lspDescriptorArgValue(d.Args, "--language")
	if lang == "" {
		return true
	}
	wsPath := lspDescriptorArgValue(d.Args, "--workspace")
	if wsPath == "" {
		wsPath = d.Workspace
	}
	if wsPath == "" {
		return true
	}
	if reg == nil {
		return true
	}
	// Canonical (EvalSymlinks) key first, then the legacy pre-symlink key —
	// matching unregisterWithManifest's two-key tolerance so a row written
	// under either scheme is recognized.
	if canonical, cerr := CanonicalWorkspacePathForCleanup(wsPath); cerr == nil {
		if _, found := reg.Get(WorkspaceKey(canonical), lang); found {
			return true
		}
	}
	if legacy, lerr := CanonicalWorkspacePathLegacyCompat(wsPath); lerr == nil {
		if _, found := reg.Get(WorkspaceKey(legacy), lang); found {
			return true
		}
	}
	return false
}

// lspDescriptorArgValue returns the value following the first occurrence of
// flag in a flat `--flag value` argv, or "" if absent.
func lspDescriptorArgValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func (a *API) registerOneLanguageSupervised(
	m *config.ServerManifest,
	spec config.LanguageSpec,
	canonical, wsKey, lang string,
	opts RegisterOpts,
	reg *Registry,
	sch testScheduler,
	allClients map[string]registerClient,
	bindings []config.ClientBinding,
	w io.Writer,
	transaction *registrationTransaction,
) (result registeredLanguageResult, err error) {
	unlock, err := reg.Lock()
	if err != nil {
		return registeredLanguageResult{}, fmt.Errorf("acquire registry lock: %w", err)
	}
	lockToken := transaction.AddFinalizer("release supervised registry lock for "+wsKey+"/"+lang, unlock)
	if err := reg.Load(); err != nil {
		return registeredLanguageResult{}, fmt.Errorf("load registry: %w", err)
	}

	prior, had := reg.Get(wsKey, lang)
	var port int
	if had {
		port = prior.Port
	} else {
		p, err := AllocatePort(reg, *m.PortPool)
		if err != nil {
			return registeredLanguageResult{}, err
		}
		port = p
	}
	taskName := LSPTaskNameForWorkspaceLanguage(wsKey, lang)
	canonicalExe, err := canonicalMcphubPath()
	if err != nil {
		return registeredLanguageResult{}, err
	}
	if _, err := os.Stat(canonicalExe); err != nil {
		return registeredLanguageResult{}, fmt.Errorf("%s not present — run `mcphub setup` once: %w", canonicalExe, err)
	}

	var priorXML []byte
	if xml, err := sch.ExportXML(taskName); err == nil {
		priorXML = xml
	} else if !errors.Is(err, scheduler.ErrTaskNotFound) {
		return registeredLanguageResult{}, fmt.Errorf("export prior task %s: %w", taskName, err)
	}
	var unverifiedRollbackStop error
	capturedTaskName := taskName
	capturedPriorXML := priorXML
	legacyTaskTouched := false
	transaction.AddCompensation("restore supervised legacy task "+capturedTaskName, func() error {
		if !legacyTaskTouched || unverifiedRollbackStop != nil {
			return nil
		}
		var joined error
		if len(capturedPriorXML) > 0 {
			if importErr := sch.ImportXML(capturedTaskName, capturedPriorXML); importErr != nil {
				joined = errors.Join(joined, fmt.Errorf("restore prior task %s: %w", capturedTaskName, importErr))
			}
			if runErr := sch.Run(capturedTaskName); runErr != nil {
				joined = errors.Join(joined, fmt.Errorf("restart prior task %s: %w", capturedTaskName, runErr))
			}
			if joined == nil {
				fmt.Fprintf(w, "  rollback: restored + restarted scheduler task %s\n", capturedTaskName)
			}
		}
		return joined
	})
	if had || len(priorXML) > 0 {
		existing, found, err := supervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang))
		if err != nil {
			return registeredLanguageResult{}, err
		}
		if !found {
			if err := settleLegacyRegistrationProxy(sch, taskName, canonical, lang, port); err != nil {
				return registeredLanguageResult{}, err
			}
		} else if err := validateRegistrationDescriptor(existing, canonical, lang, port); err != nil {
			return registeredLanguageResult{}, err
		}
	}
	if len(priorXML) > 0 {
		legacyTaskTouched = true
	}
	if err := sch.Delete(taskName); err != nil && !errors.Is(err, scheduler.ErrTaskNotFound) {
		return registeredLanguageResult{}, fmt.Errorf("delete legacy task %s before supervised promote: %w", taskName, err)
	}

	entryNameByClient := map[string]string{}
	if had {
		for k, v := range prior.ClientEntries {
			entryNameByClient[k] = v
		}
	}
	for _, b := range bindings {
		client, ok := allClients[b.Client]
		if !ok || !client.Exists() {
			continue
		}
		if _, already := entryNameByClient[b.Client]; !already {
			entryNameByClient[b.Client] = resolveWorkspaceScopedLSPEntryName(reg, m.Name, lang, wsKey)
		}
	}

	weeklyRefresh := resolveWeeklyRefresh(a, opts)
	if had {
		weeklyRefresh = prior.WeeklyRefresh
	}
	composedEntry := WorkspaceEntry{
		WorkspaceKey:  wsKey,
		WorkspacePath: canonical,
		Language:      lang,
		Backend:       spec.Backend,
		Port:          port,
		TaskName:      taskName,
		ClientEntries: entryNameByClient,
		WeeklyRefresh: weeklyRefresh,
		Lifecycle:     LifecycleConfigured,
	}
	capturedRegKey := wsKey
	capturedRegLang := lang
	capturedHad := had
	capturedPrior := prior
	transaction.AddCompensation("restore supervised registry row "+capturedRegKey+"/"+capturedRegLang, func() error {
		if unverifiedRollbackStop != nil {
			return nil
		}
		// The client-update phase can hold a second registry lock when it fails.
		// This rollback re-enters the registry through TryLock, so release that
		// owned lock first while leaving the transaction's unrelated finalizers
		// and compensations in their existing order.
		releaseErr := transaction.Release(lockToken)
		restoreErr := restoreRegistryRowForRollback(reg.path, capturedRegKey, capturedRegLang, capturedPrior, capturedHad)
		return errors.Join(releaseErr, restoreErr)
	})
	if err := reg.PutLSP(composedEntry); err != nil {
		return registeredLanguageResult{}, fmt.Errorf("register: composed LSP-row write rejected: %w", err)
	}
	if err := reg.Save(); err != nil {
		return registeredLanguageResult{}, fmt.Errorf("persist registry: %w", err)
	}
	if err := transaction.Release(lockToken); err != nil {
		return newRegisterForwardReleaseError(
			"workspace-registry", "registry-phase1-release",
			registeredLanguageResult{Entry: composedEntry},
			[]string{"registry-row"},
			[]string{"client-writes", "supervisor-intent", "running-intent-clear", "reconcile", "readiness", "direct-cleanup"},
			nil, fmt.Errorf("release supervised registry lock before client updates: %w", err),
		)
	}

	unlock, err = reg.Lock()
	if err != nil {
		if errors.Is(err, ErrLockReleaseUnconfirmed) {
			return newRegisterForwardReleaseError(
				"workspace-registry", "registry-phase3-release",
				registeredLanguageResult{Entry: composedEntry},
				[]string{"registry-row"},
				[]string{"client-writes", "supervisor-intent", "running-intent-clear", "reconcile", "readiness", "direct-cleanup"},
				nil, fmt.Errorf("re-acquire registry lock: %w", err),
			)
		}
		return registeredLanguageResult{}, fmt.Errorf("re-acquire registry lock: %w", err)
	}
	lockToken = transaction.AddFinalizer("release supervised registry lock before client updates for "+wsKey+"/"+lang, unlock)
	lastPersistedEntry := composedEntry
	type supervisedPhase3Disposition struct {
		registryReleaseConfirmed   bool
		registryReleaseUnconfirmed bool
	}
	finishSupervisedPhase3 := func(
		primary error,
		receipts []clientWriteReceipt,
		committedStages []string,
		pendingStages []string,
	) (registeredLanguageResult, error, supervisedPhase3Disposition) {
		rawReleaseErr := transaction.Release(lockToken)
		result, classifiedErr := newRegisterForwardReleaseError(
			"workspace-registry", "registry-phase3-release",
			registeredLanguageResult{Entry: lastPersistedEntry, Receipts: receipts},
			committedStages,
			pendingStages,
			primary,
			labeledRegistrationReleaseError("release supervised registry lock after client updates", rawReleaseErr),
		)
		disposition := supervisedPhase3Disposition{
			registryReleaseConfirmed:   rawReleaseErr == nil,
			registryReleaseUnconfirmed: errors.Is(rawReleaseErr, ErrLockReleaseUnconfirmed),
		}
		var forwardErr *RegisterForwardCommittedError
		if classifiedErr != nil && !errors.As(classifiedErr, &forwardErr) {
			result = registeredLanguageResult{}
		}
		return result, classifiedErr, disposition
	}
	registryOnlyCommitted := []string{"registry-row"}
	registryOnlyPending := []string{"client-writes", "supervisor-intent", "running-intent-clear", "reconcile", "readiness", "direct-cleanup"}
	clientPrefixCommitted := []string{"registry-row", "client-write-prefix"}
	clientPrefixPending := []string{"later-client-writes", "supervisor-intent", "running-intent-clear", "reconcile", "readiness", "direct-cleanup"}
	postWritePending := []string{"supervisor-intent", "running-intent-clear", "reconcile", "readiness", "direct-cleanup"}
	if err := reg.Load(); err != nil {
		result, finishErr, _ := finishSupervisedPhase3(
			fmt.Errorf("reload registry: %w", err), nil,
			registryOnlyCommitted, registryOnlyPending,
		)
		return result, finishErr
	}
	if _, ok := reg.Get(wsKey, lang); !ok {
		result, finishErr, _ := finishSupervisedPhase3(
			fmt.Errorf("registry entry disappeared before client updates for %s/%s", wsKey, lang), nil,
			registryOnlyCommitted, registryOnlyPending,
		)
		return result, finishErr
	}
	provisionalReceipts, err := writeRegisteredClientEntries(bindings, allClients, entryNameByClient, port, lang, w, transaction)
	var forwardErr *RegisterForwardCommittedError
	if err != nil {
		isForward := errors.As(err, &forwardErr)
		persistedCandidate, persistErr := persistRegistrationForwardReceipts(reg, composedEntry, prior, had, provisionalReceipts)
		if persistErr == nil {
			lastPersistedEntry = persistedCandidate
		}
		persistCause := labeledRegistrationForwardContinuationError("persist committed client receipts", persistErr)
		if isForward {
			forwardErr.cause = errors.Join(forwardErr.cause, persistCause)
			err = forwardErr
		} else {
			err = errors.Join(err, persistCause)
		}
		result, finishErr, disposition := finishSupervisedPhase3(
			err, provisionalReceipts, clientPrefixCommitted, clientPrefixPending,
		)
		if !disposition.registryReleaseConfirmed || !isForward {
			return result, finishErr
		}
		composedEntry = lastPersistedEntry
	}
	forwardResult := func(label string, continuationErr error) (registeredLanguageResult, error) {
		if forwardErr == nil {
			return registeredLanguageResult{}, continuationErr
		}
		forwardErr.cause = errors.Join(
			forwardErr.cause,
			labeledRegistrationForwardContinuationError(label, continuationErr),
		)
		return registeredLanguageResult{Entry: composedEntry, Receipts: provisionalReceipts}, forwardErr
	}
	forwardPrimary := func() error {
		if forwardErr == nil {
			return nil
		}
		return forwardErr
	}
	if err == nil {
		result, finishErr, disposition := finishSupervisedPhase3(
			nil, provisionalReceipts, clientPrefixCommitted, postWritePending,
		)
		if !disposition.registryReleaseConfirmed || finishErr != nil {
			return result, finishErr
		}
		composedEntry = result.Entry
	}
	postWrite := opts.supervisorPostWriteDeps
	if postWrite.upsertIntent == nil || postWrite.writeRunningIntent == nil || postWrite.reconcile == nil || postWrite.readiness == nil {
		return forwardResult("normalize supervised post-write dependencies", errors.New("supervised register post-write dependencies were not normalized"))
	}

	restoreIntent, err := postWrite.upsertIntent(composedEntry, canonicalExe)
	enrollSupervisorIntentUndo(
		transaction,
		"restore supervised intent "+LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang),
		retainRegistrationOnUnverifiedStop(restoreIntent, &unverifiedRollbackStop),
	)
	if err != nil {
		if isAppliedLockReleaseUnconfirmed(err) {
			return newRegisterForwardReleaseError(
				"supervisor-intent", "descriptor-release",
				registeredLanguageResult{Entry: composedEntry, Receipts: provisionalReceipts},
				[]string{"registry-row", "client-write-prefix", "supervisor-intent"},
				[]string{"running-intent-clear", "reconcile", "readiness", "direct-cleanup"}, forwardPrimary(), err,
			)
		}
		return forwardResult("upsert supervisor intent", err)
	}
	if canonicalTaskName, err := postWrite.writeRunningIntent(
		taskName,
		func(label string, undo compensation) {
			transaction.AddCompensation(label, retainRegistrationOnUnverifiedStop(undo, &unverifiedRollbackStop))
		},
	); err != nil {
		intentErr := fmt.Errorf("clear register stop for %s before supervisor reconcile: %w", canonicalTaskName, err)
		if isAppliedLockReleaseUnconfirmed(intentErr) {
			return newRegisterForwardReleaseError(
				"supervisor-intent", "running-intent-release",
				registeredLanguageResult{Entry: composedEntry, Receipts: provisionalReceipts},
				[]string{"registry-row", "client-write-prefix", "supervisor-intent", "running-intent-clear"},
				[]string{"reconcile", "readiness", "direct-cleanup"}, forwardPrimary(), intentErr,
			)
		}
		return forwardResult("write running intent", intentErr)
	}
	// The reconcile may have launched the descriptor even when returning an
	// error. Rollback may settle only that exact descriptor through its owner.
	launched := BuildSupervisorDaemonForLSP(composedEntry, canonicalExe)
	transaction.AddCompensation("settle possible supervised proxy "+taskName, func() error {
		unverifiedRollbackStop = settleOptionalRegistrationDescriptor(launched)
		return unverifiedRollbackStop
	})
	ctx, cancel := context.WithTimeout(context.Background(), DefaultReconcileTimeout)
	defer cancel()
	if _, err := postWrite.reconcile(ctx, true); err != nil {
		return forwardResult("reconcile supervisor", fmt.Errorf("supervisor reconcile after LSP intent write: %w", err))
	}
	if err := postWrite.readiness(port, 10*time.Second); err != nil {
		return forwardResult("verify proxy readiness", fmt.Errorf("proxy readiness on port %d: %w", port, err))
	}
	transaction.AddSuccessOutput(
		"supervised proxy started "+LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang),
		w,
		"✓ Supervisor-managed LSP proxy started: %s\n",
		LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang),
	)
	if forwardErr != nil {
		return registeredLanguageResult{Entry: composedEntry, Receipts: provisionalReceipts}, forwardErr
	}
	return registeredLanguageResult{Entry: composedEntry, Receipts: provisionalReceipts}, nil
}

func resolveWorkspaceScopedLSPEntryName(reg *Registry, serverName, language, workspaceKey string) string {
	name := ResolveEntryName(reg, serverName, language, workspaceKey)
	if name != LSPRouterEntryName(language) {
		return name
	}
	short := workspaceKey
	if len(short) > 4 {
		short = short[:4]
	}
	candidate := name + "-" + short
	if entryNameTakenByOtherWorkspace(reg, candidate, workspaceKey) {
		return name + "-" + workspaceKey
	}
	return candidate
}

func (a *API) upsertLSPSupervisorIntent(entry WorkspaceEntry, mcphubBinaryPath string) (undo compensation, err error) {
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		return nil, fmt.Errorf("resolve supervisor-intent path: %w", err)
	}
	release, lockErr := lockSupervisorIntent(intentPath)
	if lockErr != nil {
		return nil, fmt.Errorf("supervisor-intent flock %s: %w", supervisorIntentLockPath(intentPath), lockErr)
	}
	applied := false
	defer func() {
		releaseSupervisorIntentAndJoinApplied(&err, release, "release supervisor-intent flock", applied)
	}()

	prior, existed, err := readSupervisorIntentForMerge(intentPath)
	if err != nil {
		return nil, err
	}
	desired := cloneSupervisorIntentFile(prior)
	descriptor := BuildSupervisorDaemonForLSP(entry, mcphubBinaryPath)
	kept := desired.Daemons[:0]
	replaced := false
	var priorDescriptor SupervisorDaemon
	for _, daemon := range desired.Daemons {
		if daemon.TaskName != descriptor.TaskName {
			kept = append(kept, daemon)
			continue
		}
		replaced = true
		priorDescriptor = daemon
	}
	desired.Daemons = append(kept, descriptor)
	if err := normalizePreparedSupervisorIntentMerge(prior, desired); err != nil {
		return nil, err
	}
	desired.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	// Capture any prior stop artifact for this task through both the canonical
	// and bare key forms. A stop or absent-only watermark keyed under the bare
	// legacy/external/migrated form would be missed by a raw canonical-only
	// index, so the rollback closure below would restore the descriptor without
	// the artifact and revive a deliberately-stopped daemon.
	priorArtifacts := supervisorStopArtifactsForTask(desired, descriptor.TaskName)
	if replaced {
		undo = func() error {
			return upsertSupervisorIntentDescriptorAndStop(intentPath, priorDescriptor, priorArtifacts, requireRegistrationDescriptorMatch(descriptor))
		}
	} else {
		undo = func() error {
			return removeSupervisorIntentDescriptorAndStop(intentPath, descriptor.TaskName, !existed, priorArtifacts, requireRegistrationDescriptorMatch(descriptor))
		}
	}
	if err := writeSupervisorIntentLockHeld(intentPath, desired); err != nil {
		return undo, fmt.Errorf("write supervisor-intent LSP row %s: %w", descriptor.TaskName, err)
	}
	applied = true
	return undo, nil
}

// lspSupervisorIntentDescriptorExists reports whether supervisor-intent.json
// currently carries a descriptor for the given (workspaceKey, language) LSP
// proxy. Used by the auto-register fast path to distinguish "port responds AND
// the supervisor owns the proxy" (true fast-return) from "port responds but no
// supervisor ownership" (legacy/orphan proxy that needs promotion).
func lspSupervisorIntentDescriptorExists(wsKey, lang string) (exists bool, err error) {
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		return false, fmt.Errorf("resolve supervisor-intent path: %w", err)
	}
	release, lockErr := lockSupervisorIntent(intentPath)
	if lockErr != nil {
		return false, fmt.Errorf("supervisor-intent flock %s: %w", supervisorIntentLockPath(intentPath), lockErr)
	}
	defer func() { ReleaseAndJoin(&err, release, "release supervisor-intent flock") }()
	current, existed, err := readSupervisorIntentForMerge(intentPath)
	if err != nil {
		return false, err
	}
	if !existed || current == nil {
		return false, nil
	}
	taskName := LSPIntentTaskNameForWorkspaceLanguage(wsKey, lang)
	for _, d := range current.Daemons {
		if d.TaskName == taskName {
			return true, nil
		}
	}
	return false, nil
}

var errRegistrationProxyUnsettled = errors.New("registration proxy stop is unverified")

func requireRegistrationPortVacant(task string, port int) error {
	if err := requireVacantStopPort(port); err != nil {
		return fmt.Errorf("%w for %s: %w", errRegistrationProxyUnsettled, task, err)
	}
	return nil
}

func registrationStoredWorkspaceMatches(task, stored, requested string) error {
	path, err := CanonicalWorkspacePathForCleanup(stored)
	if err != nil || path != requested {
		return fmt.Errorf("%w for %s: stored registration workspace differs from the requested workspace", errRegistrationProxyUnsettled, task)
	}
	return nil
}

func settleLegacyRegistrationProxy(sch any, task, workspace, lang string, port int) error {
	if port == 0 {
		return nil
	}
	pid, occupied, err := stopPortPIDProbe(port)
	if err != nil {
		return fmt.Errorf("%w for %s: observe port %d: %w", errRegistrationProxyUnsettled, task, port, err)
	}
	if !occupied {
		return nil
	}
	owner, available := sch.(scheduler.OwnedWorkspaceTaskStopper)
	if !available {
		return fmt.Errorf("%w for %s: port %d has listener PID %d and the scheduler owner is unavailable", errRegistrationProxyUnsettled, task, port, pid)
	}
	executable, err := canonicalMcphubPath()
	if err != nil {
		return fmt.Errorf("%w for %s: resolve registered executable: %w", errRegistrationProxyUnsettled, task, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultReconcileTimeout)
	defer cancel()
	expected := scheduler.TaskSpec{
		Name:       task,
		Command:    executable,
		WorkingDir: workspace,
		Args:       []string{"daemon", "workspace-proxy", "--port", fmt.Sprint(port), "--workspace", workspace, "--language", lang},
	}
	if err := owner.StopOwnedWorkspaceTask(ctx, expected); err != nil {
		return fmt.Errorf("%w for %s: scheduler owner: %w", errRegistrationProxyUnsettled, task, err)
	}
	return requireRegistrationPortVacant(task, port)
}

// RemoveSerenaSupervisorIntentForWorkspace settles and removes only the
// descriptor bound to the workspace. The caller owns the registry deletion.
func (a *API) RemoveSerenaSupervisorIntentForWorkspace(workspacePath string) (bool, error) {
	taskName := SerenaTaskNameForWorkspace(workspacePath)
	restore, removed, err := a.removeSupervisorIntentDescriptorForTask(taskName, workspacePath, SerenaLanguageSentinel, 0)
	if err != nil || !removed {
		return removed, err
	}
	return removed, reconcileRegistrationDescriptorRemoval(taskName, restore)
}

func reconcileRegistrationDescriptorRemoval(task string, restore compensation) error {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultReconcileTimeout)
	defer cancel()
	_, err := registerSupervisorReconcileFn(ctx, true)
	if errors.Is(err, ErrSupervisorIPCUnavailable) {
		alive, pid, probeErr := registrationSupervisorOwner()
		if !alive && probeErr == nil {
			return nil
		}
		if probeErr != nil {
			err = fmt.Errorf("IPC unavailable and the lock-owner probe failed (%v): %w", probeErr, err)
		} else {
			err = fmt.Errorf("IPC unavailable but supervisor lock owner pid=%d is alive (IPC wedged): %w", pid, err)
		}
	}
	if err != nil {
		return errors.Join(
			fmt.Errorf("supervisor reconcile after removing %s failed; retry unregister: %w", task, err),
			labeledTransactionError("compensation", "restore supervisor intent "+task, restore()),
		)
	}
	return nil
}

func registrationSupervisorOwner() (alive bool, pid int, err error) {
	stateDir, err := DaemonStateDir()
	if err != nil {
		return false, 0, fmt.Errorf("resolve state dir before registration teardown: %w", err)
	}
	return installSupervisorRunningProbeFn(stateDir)
}

// Every explicit workspace argument must agree with the selected registration.
func registrationArgumentValues(args []string, flag string) []string {
	var values []string
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == flag {
			value := ""
			if i+1 < len(args) {
				value = args[i+1]
			}
			values = append(values, value)
		} else if value, ok := strings.CutPrefix(arg, flag+"="); ok {
			values = append(values, value)
		}
	}
	return values
}

func validateRegistrationDescriptor(d SupervisorDaemon, workspace, lang string, expectedPort int) error {
	workspace, err := CanonicalWorkspacePathForCleanup(workspace)
	if err != nil {
		return fmt.Errorf("%w for %s: resolve workspace: %w", errRegistrationProxyUnsettled, d.TaskName, err)
	}
	paths := registrationArgumentValues(d.Args, "--workspace")
	if d.Workspace != "" {
		paths = append(paths, d.Workspace)
	}
	if len(paths) == 0 {
		return fmt.Errorf("%w for %s: descriptor workspace is missing", errRegistrationProxyUnsettled, d.TaskName)
	}
	for _, path := range paths {
		descriptorPath, err := CanonicalWorkspacePathForCleanup(path)
		if err != nil || descriptorPath != workspace {
			return fmt.Errorf("%w for %s: descriptor is for a different or unverified workspace", errRegistrationProxyUnsettled, d.TaskName)
		}
	}
	server := "mcp-language-server"
	if lang == SerenaLanguageSentinel {
		server = "serena"
	} else {
		for _, lspLang := range registrationArgumentValues(d.Args, "--language") {
			if lspLang != lang {
				return fmt.Errorf("%w for %s: descriptor language changed", errRegistrationProxyUnsettled, d.TaskName)
			}
		}
	}
	if d.Server != "" && d.Server != server {
		return fmt.Errorf("%w for %s: descriptor server changed", errRegistrationProxyUnsettled, d.TaskName)
	}
	if port, ok := EffectiveDaemonPort(d); expectedPort > 0 && (!ok || port != expectedPort) {
		return fmt.Errorf("%w for %s: descriptor port changed", errRegistrationProxyUnsettled, d.TaskName)
	}
	return nil
}

// settleRegistrationDescriptorLocked keeps other intent writers serialized
// until an exact existing stop_batch reaches terminal settlement. The
// controller binds the stop to its tracked attempt and retains the held
// process identity across verification and termination.
func settleRegistrationDescriptorLocked(path string, prior *SupervisorIntentFile, d SupervisorDaemon) (_ *SupervisorIntentFile, err error) {
	port, ok := EffectiveDaemonPort(d)
	alive, _, err := registrationSupervisorOwner()
	if err != nil {
		return nil, fmt.Errorf("%w for %s: observe supervisor owner: %w", errRegistrationProxyUnsettled, d.TaskName, err)
	}
	if !alive {
		if !ok && d.Port != 0 {
			return nil, fmt.Errorf("%w for %s: invalid descriptor port", errRegistrationProxyUnsettled, d.TaskName)
		}
		return prior, requireRegistrationPortVacant(d.TaskName, port)
	}
	if !ok || port <= 0 {
		return nil, fmt.Errorf("%w for %s: effective descriptor port unavailable", errRegistrationProxyUnsettled, d.TaskName)
	}
	if _, _, err := stopPortPIDProbe(port); err != nil && !errors.Is(err, errPortOwnerUnsupported) {
		return nil, fmt.Errorf("%w for %s: observe port %d: %w", errRegistrationProxyUnsettled, d.TaskName, port, err)
	}

	stopping := cloneSupervisorIntentFile(prior)
	task := canonicalIntentTaskKey(d.TaskName)
	now := time.Now().UTC()
	stop, active := stopping.Stops[task]
	isStopped, _ := stop.IsActiveStop(now)
	if !active || !isStopped {
		if stopping.Stops == nil {
			stopping.Stops = make(map[string]DaemonIntent)
		}
		stopping.Stops[task] = DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: now}
		delete(stopping.LegacyStopWatermarks, task)
		stopping.UpdatedAt = now.Format(time.RFC3339Nano)
		if err := writeSupervisorIntentLockHeld(path, stopping); err != nil {
			return nil, fmt.Errorf("%w for %s: publish stopped intent: %w", errRegistrationProxyUnsettled, task, err)
		}
		// A refused or unverified settlement leaves the descriptor retryable and
		// restores the original desired intent with an advancing generation.
		defer func() {
			if err != nil {
				restore := cloneSupervisorIntentFile(prior)
				restore.IntentGeneration = stopping.IntentGeneration
				err = errors.Join(err, labeledTransactionError("compensation", "restore stopped intent "+task, writeSupervisorIntentLockHeld(path, restore)))
			}
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultReconcileTimeout)
	defer cancel()
	cmd := StopBatchCommandV1{
		ProtocolVersion:  1,
		BatchID:          fmt.Sprintf("unregister-stop-%d", now.UnixNano()),
		Targets:          []StopBatchTargetV1{{TaskName: task, ExpectedPort: port}},
		IntentGeneration: stopping.IntentGeneration,
		SupervisorIntent: stopping,
		UnifiedStops:     stopping.StopsAsDaemonIntentFile(),
	}
	batch, err := supervisorStopBatchFn(ctx, cmd)
	if err == nil {
		err = validateStopBatchEcho(cmd, &batch)
	}
	if err == nil {
		if row := stoppedSettlementResult(task, batch, 0); row.Err != "" {
			err = errors.New(row.Err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w for %s: %w", errRegistrationProxyUnsettled, task, err)
	}
	return stopping, requireRegistrationPortVacant(task, port)
}

// A failed stop compensation reports its cause. Dependent compensations
// preserve the descriptor and registry entry that identify the unsettled proxy.
func retainRegistrationOnUnverifiedStop(undo compensation, stopErr *error) compensation {
	if undo == nil {
		return nil
	}
	return func() error {
		if *stopErr != nil {
			return nil
		}
		return undo()
	}
}

func settleOptionalRegistrationDescriptor(expected SupervisorDaemon) (err error) {
	path, err := DefaultSupervisorIntentPath()
	if err != nil {
		return err
	}
	release, err := lockSupervisorIntent(path)
	if err != nil {
		return err
	}
	defer ReleaseAndJoin(&err, release, "release supervisor-intent after registration stop")
	current, _, err := readSupervisorIntentForMerge(path)
	if err != nil {
		return err
	}
	d := current.FindSupervisorDaemonByTaskName(expected.TaskName)
	if d == nil {
		port, _ := EffectiveDaemonPort(expected)
		return requireRegistrationPortVacant(expected.TaskName, port)
	}
	if supervisorIntentTargetFingerprint(d) != supervisorIntentTargetFingerprint(&expected) {
		return fmt.Errorf("%w for %s: descriptor replaced during registration", errRegistrationProxyUnsettled, expected.TaskName)
	}
	stopping, err := settleRegistrationDescriptorLocked(path, current, *d)
	if err != nil || stopping == current || stopping.IntentGeneration == current.IntentGeneration {
		return err
	}
	current.IntentGeneration = stopping.IntentGeneration
	return writeSupervisorIntentLockHeld(path, current)
}

func supervisorIntentDescriptorForTask(taskName string) (descriptor SupervisorDaemon, found bool, err error) {
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		return SupervisorDaemon{}, false, fmt.Errorf("resolve supervisor-intent path: %w", err)
	}
	release, lockErr := lockSupervisorIntent(intentPath)
	if lockErr != nil {
		return SupervisorDaemon{}, false, fmt.Errorf("supervisor-intent flock %s: %w", supervisorIntentLockPath(intentPath), lockErr)
	}
	defer func() { ReleaseAndJoin(&err, release, "release supervisor-intent flock") }()
	current, existed, err := readSupervisorIntentForMerge(intentPath)
	if err != nil {
		return SupervisorDaemon{}, false, err
	}
	if !existed || current == nil {
		return SupervisorDaemon{}, false, nil
	}
	for _, daemon := range current.Daemons {
		if daemon.TaskName == taskName {
			return daemon, true, nil
		}
	}
	return SupervisorDaemon{}, false, nil
}

func (a *API) removeSupervisorIntentDescriptorForTask(taskName, workspace, lang string, expectedPort int) (undo compensation, removed bool, err error) {
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		return nil, false, fmt.Errorf("resolve supervisor-intent path: %w", err)
	}
	release, lockErr := lockSupervisorIntent(intentPath)
	if lockErr != nil {
		return nil, false, fmt.Errorf("supervisor-intent flock %s: %w", supervisorIntentLockPath(intentPath), lockErr)
	}
	applied := false
	defer func() {
		releaseSupervisorIntentAndJoinApplied(&err, release, "release supervisor-intent flock", applied)
	}()

	prior, _, err := readSupervisorIntentForMerge(intentPath)
	if err != nil {
		return nil, false, err
	}
	desired := cloneSupervisorIntentFile(prior)
	kept := desired.Daemons[:0]
	removed = false
	var removedDescriptor SupervisorDaemon
	for _, daemon := range desired.Daemons {
		if canonicalIntentTaskKey(daemon.TaskName) == taskName {
			if removed {
				return nil, false, fmt.Errorf("%w for %s: ambiguous supervisor descriptor", errRegistrationProxyUnsettled, taskName)
			}
			removed = true
			removedDescriptor = daemon
			continue
		}
		kept = append(kept, daemon)
	}
	if !removed {
		return func() error { return nil }, false, nil
	}
	if err := validateRegistrationDescriptor(removedDescriptor, workspace, lang, expectedPort); err != nil {
		return nil, false, err
	}
	priorArtifacts := supervisorStopArtifactsForTask(desired, taskName)
	desired.Daemons = kept
	// Descriptor removal owns the matching stop tombstone too: this mirrors the
	// install prune invariant that row removed => its stop entry goes with it.
	// Keeping both changes in one intent write avoids a re-register window where
	// reconcile observes the re-added descriptor but an old stop still suppresses
	// readiness before the reversible running-intent writer can clear it.
	removedDescriptors := []SupervisorDaemon{removedDescriptor}
	desired.Stops = pruneStopsForRemovedSupervisorTargets(desired.Stops, removedDescriptors)
	desired.LegacyStopWatermarks = pruneLegacyStopWatermarksForRemovedSupervisorTargets(desired.LegacyStopWatermarks, removedDescriptors)
	undo = func() error {
		return upsertSupervisorIntentDescriptorAndStop(intentPath, removedDescriptor, priorArtifacts, requireRegistrationDescriptorAbsent)
	}
	if err := normalizePreparedSupervisorIntentMerge(prior, desired); err != nil {
		return undo, false, err
	}
	stopping, err := settleRegistrationDescriptorLocked(intentPath, prior, removedDescriptor)
	if err != nil {
		return undo, false, err
	}
	desired.IntentGeneration = stopping.IntentGeneration
	desired.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := writeSupervisorIntentLockHeld(intentPath, desired); err != nil {
		return undo, false, fmt.Errorf("write supervisor-intent without LSP row %s: %w", taskName, err)
	}
	applied = true
	return undo, true, nil
}

type supervisorStopArtifacts struct {
	stop         DaemonIntent
	hasStop      bool
	watermark    DaemonIntent
	hasWatermark bool
}

func supervisorStopArtifactsForTask(intent *SupervisorIntentFile, taskName string) supervisorStopArtifacts {
	if intent == nil {
		return supervisorStopArtifacts{}
	}
	stop, hasStop := supervisorStopForTask(intent.Stops, taskName)
	watermark, hasWatermark := supervisorStopForTask(intent.LegacyStopWatermarks, taskName)
	return supervisorStopArtifacts{
		stop:         stop,
		hasStop:      hasStop,
		watermark:    watermark,
		hasWatermark: hasWatermark,
	}
}

func (a supervisorStopArtifacts) hasAny() bool {
	return a.hasStop || a.hasWatermark
}

func supervisorStopForTask(stops map[string]DaemonIntent, taskName string) (DaemonIntent, bool) {
	if len(stops) == 0 {
		return DaemonIntent{}, false
	}
	canonicalTaskName := canonicalIntentTaskKey(taskName)
	if stop, ok := stops[canonicalTaskName]; ok {
		return stop, true
	}
	return DaemonIntent{}, false
}

func restoreSupervisorStopArtifacts(desired *SupervisorIntentFile, taskName string, artifacts supervisorStopArtifacts) {
	key := canonicalIntentTaskKey(taskName)
	if artifacts.hasStop {
		if desired.Stops == nil {
			desired.Stops = map[string]DaemonIntent{}
		}
		desired.Stops[key] = artifacts.stop
		return
	}
	if artifacts.hasWatermark {
		if desired.LegacyStopWatermarks == nil {
			desired.LegacyStopWatermarks = map[string]DaemonIntent{}
		}
		desired.LegacyStopWatermarks[key] = artifacts.watermark
	}
}

func requireRegistrationDescriptorAbsent(current *SupervisorIntentFile, task string) error {
	if current.FindSupervisorDaemonByTaskName(task) != nil || supervisorStopArtifactsForTask(current, task).hasAny() {
		return fmt.Errorf("%w for %s: newer supervisor state exists", errRegistrationProxyUnsettled, task)
	}
	return nil
}

func requireRegistrationDescriptorMatch(expected SupervisorDaemon) func(*SupervisorIntentFile, string) error {
	return func(current *SupervisorIntentFile, task string) error {
		row := current.FindSupervisorDaemonByTaskName(task)
		if row != nil && supervisorIntentTargetFingerprint(row) != supervisorIntentTargetFingerprint(&expected) {
			return fmt.Errorf("%w for %s: descriptor replaced during registration", errRegistrationProxyUnsettled, task)
		}
		return nil
	}
}

func upsertSupervisorIntentDescriptorAndStop(path string, descriptor SupervisorDaemon, artifacts supervisorStopArtifacts, guard func(*SupervisorIntentFile, string) error) (err error) {
	release, lockErr := lockSupervisorIntent(path)
	if lockErr != nil {
		return fmt.Errorf("supervisor-intent rollback flock %s: %w", supervisorIntentLockPath(path), lockErr)
	}
	applied := false
	defer func() {
		releaseSupervisorIntentAndJoinApplied(&err, release, "release supervisor-intent rollback flock", applied)
	}()
	current, _, err := readSupervisorIntentForMerge(path)
	if err != nil {
		return err
	}
	if err := guard(current, descriptor.TaskName); err != nil {
		return err
	}
	desired := cloneSupervisorIntentFile(current)
	kept := desired.Daemons[:0]
	for _, daemon := range desired.Daemons {
		if daemon.TaskName != descriptor.TaskName {
			kept = append(kept, daemon)
		}
	}
	desired.Daemons = append(kept, descriptor)
	restoreSupervisorStopArtifacts(desired, descriptor.TaskName, artifacts)
	if err := normalizePreparedSupervisorIntentMerge(current, desired); err != nil {
		return err
	}
	desired.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := writeSupervisorIntentLockHeld(path, desired); err != nil {
		return err
	}
	applied = true
	return nil
}

func removeSupervisorIntentDescriptorAndStop(path, taskName string, removeFileIfEmpty bool, artifacts supervisorStopArtifacts, guards ...func(*SupervisorIntentFile, string) error) (err error) {
	release, lockErr := lockSupervisorIntent(path)
	if lockErr != nil {
		return fmt.Errorf("supervisor-intent rollback flock %s: %w", supervisorIntentLockPath(path), lockErr)
	}
	applied := false
	defer func() {
		releaseSupervisorIntentAndJoinApplied(&err, release, "release supervisor-intent rollback flock", applied)
	}()
	current, existed, err := readSupervisorIntentForMerge(path)
	if err != nil || !existed {
		return err
	}
	for _, guard := range guards {
		if err := guard(current, taskName); err != nil {
			return err
		}
	}
	desired := cloneSupervisorIntentFile(current)
	kept := desired.Daemons[:0]
	removed := false
	for _, daemon := range desired.Daemons {
		if daemon.TaskName == taskName {
			removed = true
			continue
		}
		kept = append(kept, daemon)
	}
	if !removed && !artifacts.hasAny() {
		return nil
	}
	desired.Daemons = kept
	removedDescriptor := SupervisorDaemon{TaskName: taskName}
	desired.LegacyStopWatermarks = pruneLegacyStopWatermarksForRemovedSupervisorTargets(desired.LegacyStopWatermarks, []SupervisorDaemon{removedDescriptor})
	restoreSupervisorStopArtifacts(desired, taskName, artifacts)
	err = publishScopedSupervisorIntentRemovalLockHeld(path, desired, removeFileIfEmpty)
	applied = err == nil
	return err
}

// The original scoped publisher remains the sole compensation boundary.
// Observed inputs are original invocation-local owner objects, never capsule
// fields or a serialized fence that constructs mutation/retirement authority.
type scopedSupervisorIntentPublication struct {
	ctx            context.Context
	prior          *SupervisorIntentFile
	invocation     *PreparedSerenaConsumerInvocation
	lease          *StateFileObservedLease
	beforeSHA      string
	freshCommit    *SupervisorFileMutationObservation
	freshCommitSHA string
}

func prepareScopedSupervisorIntentRemoval(prior, desired *SupervisorIntentFile, removeFileIfEmpty bool) (*SupervisorIntentFile, bool, bool, error) {
	if prior == nil || desired == nil {
		return nil, false, false, errors.New("SERENA_PREPARED_INTENT_MISSING")
	}
	proposal := cloneSupervisorIntentFile(desired)
	if err := preserveSupervisorBackendRunHold(prior.BackendRunHold, proposal); err != nil {
		return nil, false, false, err
	}
	// This publisher never owns consumer retirement. Keep every current,
	// pending and rollback row byte-equivalent; their ticket owner settles them.
	if !reflect.DeepEqual(prior.SerenaPreparedConsumers, proposal.SerenaPreparedConsumers) {
		return nil, false, false, errors.New("SERENA_PREPARED_INTENT_BINDING_DRIFT")
	}
	if err := normalizePreparedSupervisorIntentMerge(prior, proposal); err != nil {
		return nil, false, false, err
	}
	empty := len(proposal.Daemons) == 0 && len(proposal.MaintenanceTimers) == 0 && !proposal.StrictMode && len(proposal.Stops) == 0 && len(proposal.LegacyStopWatermarks) == 0
	remove := removeFileIfEmpty && empty
	if remove && proposal.SerenaPreparedConsumers != nil && len(proposal.SerenaPreparedConsumers.Bindings) != 0 {
		return nil, false, false, errors.New("SERENA_PREPARED_PRIOR_CONSUMER_PENDING")
	}
	remove = remove && proposal.BackendRunHold.IsZero()
	observed := remove && (prior.Version == 2 || proposal.Version == 2)
	before := make(map[string]SupervisorDaemon, len(prior.Daemons))
	after := make(map[string]SupervisorDaemon, len(proposal.Daemons))
	for _, row := range prior.Daemons {
		before[row.TaskName] = row
	}
	for _, row := range proposal.Daemons {
		after[row.TaskName] = row
	}
	for _, rows := range []map[string]SupervisorDaemon{before, after} {
		for task, row := range rows {
			binding, err := preparedSerenaDescriptorBinding(row)
			if err != nil {
				return nil, false, false, err
			}
			if binding != nil && !reflect.DeepEqual(before[task], after[task]) {
				observed = true
			}
		}
	}
	return proposal, remove, observed, nil
}

func publishScopedSupervisorIntentRemovalLockHeld(path string, desired *SupervisorIntentFile, removeFileIfEmpty bool, received ...scopedSupervisorIntentPublication) error {
	if len(received) > 1 {
		return errors.New("SERENA_PARSED_REPLACEMENT_INPUT_MISSING")
	}
	var input scopedSupervisorIntentPublication
	if len(received) == 1 {
		input = received[0]
	}
	prior := input.prior
	if prior == nil {
		var err error
		prior, _, err = readSupervisorIntentForMerge(path)
		if err != nil {
			return err
		}
	}
	proposal, remove, needsObserved, err := prepareScopedSupervisorIntentRemoval(prior, desired, removeFileIfEmpty)
	if err != nil {
		return err
	}
	if needsObserved || input.invocation != nil {
		if input.ctx == nil || input.invocation == nil || input.lease == nil || input.invocation.io.IntentPath != path || !preparedSerenaDigest(input.beforeSHA) {
			return errors.New("SERENA_PARSED_REPLACEMENT_INPUT_MISSING")
		}
		if remove {
			if input.freshCommit == nil || input.freshCommitSHA != input.beforeSHA {
				return errors.New("SERENA_PARSED_RESTORATION_OWNER_MISSING")
			}
			return input.invocation.restoreParsedIntentAbsenceObserved(input.ctx, input.lease, input.freshCommit, input.freshCommitSHA)
		}
		_, _, err = input.invocation.replaceParsedIntentObserved(input.ctx, input.lease, input.beforeSHA, proposal)
		return err
	}
	if remove {
		// Only unchanged legacy v1 absence has this original lock-held path.
		if prior.Version != 1 || proposal.Version != 1 || proposal.SerenaPreparedConsumers != nil {
			return errors.New("SERENA_PARSED_RESTORATION_OWNER_MISSING")
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	proposal.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeSupervisorIntentLockHeld(path, proposal)
}

func cloneSupervisorIntentFile(in *SupervisorIntentFile) *SupervisorIntentFile {
	if in == nil {
		return &SupervisorIntentFile{Version: 1}
	}
	out := *in
	out.BackendRunHold = in.BackendRunHold.clone()
	out.SerenaPreparedConsumers = clonePreparedSerenaConsumers(in.SerenaPreparedConsumers)
	out.Daemons = slices.Clone(in.Daemons)
	for i := range out.Daemons {
		out.Daemons[i].Args = slices.Clone(in.Daemons[i].Args)
		out.Daemons[i].Env = cloneStringMap(in.Daemons[i].Env)
		if in.Daemons[i].PreparedRuntime != nil {
			binding := *in.Daemons[i].PreparedRuntime
			out.Daemons[i].PreparedRuntime = &binding
		}
		if in.Daemons[i].RuntimeSpec != nil {
			spec := *in.Daemons[i].RuntimeSpec
			spec.ChildArgs = slices.Clone(in.Daemons[i].RuntimeSpec.ChildArgs)
			spec.EnvRefs = cloneStringMap(in.Daemons[i].RuntimeSpec.EnvRefs)
			if in.Daemons[i].RuntimeSpec.PreparedRuntime != nil {
				binding := *in.Daemons[i].RuntimeSpec.PreparedRuntime
				spec.PreparedRuntime = &binding
			}
			out.Daemons[i].RuntimeSpec = &spec
		}
	}
	out.MaintenanceTimers = slices.Clone(in.MaintenanceTimers)
	for i := range out.MaintenanceTimers {
		out.MaintenanceTimers[i].Args = slices.Clone(in.MaintenanceTimers[i].Args)
		if in.MaintenanceTimers[i].Enabled != nil {
			enabled := *in.MaintenanceTimers[i].Enabled
			out.MaintenanceTimers[i].Enabled = &enabled
		}
	}
	// E2 stops sub-block: `out := *in` copies only the map HEADER — a
	// mutation through the clone would alias the caller's map. Deep-clone.
	if in.Stops != nil {
		out.Stops = make(map[string]DaemonIntent, len(in.Stops))
		for k, v := range in.Stops {
			out.Stops[k] = v
		}
	}
	if in.LegacyStopWatermarks != nil {
		out.LegacyStopWatermarks = make(map[string]DaemonIntent, len(in.LegacyStopWatermarks))
		for k, v := range in.LegacyStopWatermarks {
			out.LegacyStopWatermarks[k] = v
		}
	}
	return &out
}
