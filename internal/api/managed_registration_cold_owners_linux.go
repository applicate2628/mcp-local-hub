//go:build linux

package api

import (
	"context"

	"mcp-local-hub/internal/clients"
)

// withOriginalManagedRegistrationJournal visits only the fixed journal and
// its ordinary sidecar relative to the root the original Install still holds.
// The visit lends no root descriptor, writer lease, or later Apply authority.
func (b *installManifestLeaseBorrow) withOriginalManagedRegistrationJournal(ctx context.Context, manifest string, visit func(managedRegistrationJournalFile) error) error {
	if ctx == nil || visit == nil {
		return newManagedRegistrationFailure(ManagedRegistrationFailurePreconditionConflict, nil)
	}
	if _, err := b.observeOriginalPosixManifestRoot(ctx, manifest); err != nil {
		return newManagedRegistrationFailure(ManagedRegistrationFailurePreconditionConflict, err)
	}
	owner := b.original.impl.(*posixAdoptLease) // checked by the original synchronous borrow
	store, err := newManagedRegistrationJournalStore(owner.stateRoot)
	if err != nil {
		return err
	}
	return store.withExistingReadUsing(ctx, visit, func(ctx context.Context, path string, maxBytes int64, visitBytes func([]byte) error) error {
		if path != store.path {
			return newManagedRegistrationFailure(ManagedRegistrationFailurePreconditionConflict, nil)
		}
		if err := validateExistingLockedConfigPOSIX(ctx, path, maxBytes, visitBytes); err != nil {
			return err
		}
		return withExistingLockedConfigAtPOSIX(ctx, owner.readRoot.fd, path, maxBytes, visitBytes)
	})
}

type managedCodexRepeatOwnersObservation struct {
	intentGeneration uint64
	intentSHA256     string
	intentOwnerMode  OwnerMode
	report           ManagedRegistrationReconcileReport
}

// observeManagedCodexRepeatOwners joins one point-in-time observation for the
// ordinary non-routed global path: existing manifest -> supervisor intent ->
// global Codex -> bounded project layers -> existing journal. The report and
// intent identity become observable only after all owning scopes settle.
// They are not apply admission, proof of live autostart, or a later writer lease.
func observeManagedCodexRepeatOwners(ctx context.Context, source managedCodexFirstSource, release managedRegistrationReleaseIdentity, logical, daemon string, client clients.Client, desired clients.MCPEntry, expected managedRegistrationCodexAliasOriginObservation) (managedCodexRepeatOwnersObservation, error) {
	var observed managedCodexRepeatOwnersObservation
	refused := func() error {
		return newManagedRegistrationFailure(ManagedRegistrationFailurePreconditionConflict, nil)
	}
	// Routed installs have another owner between manifest and intent.
	if IsSerenaServer(logical) || !managedRegistrationSafeIdentifier(daemon) || source.revision == "" {
		return observed, refused()
	}
	err := withExistingPosixManifestMutationLease(ctx, logical, func(stateRoot string) error {
		return withExistingSupervisorIntentObservation(ctx, stateRoot, func(intent *SupervisorIntentFile, digest string) error {
			task := canonicalIntentTaskKey(supervisorTaskNameForManifestDaemon(logical, daemon))
			matches := 0
			for _, row := range intent.Daemons {
				if canonicalIntentTaskKey(row.TaskName) != task && (row.Server != logical || row.Daemon != daemon) {
					continue
				}
				if row.TaskName != task || row.Server != logical || row.Daemon != daemon || row.ManifestHash != source.revision || row.RuntimeSpec != nil {
					return refused()
				}
				matches++
			}
			if matches != 1 || !stopIntentReenableAlreadySettled(intent, task) {
				return refused()
			}
			report, err := compareManagedRegistrationCodexRepeatOrigin(ctx, stateRoot, source, release, logical, daemon, client, desired, expected)
			if err != nil {
				return err
			}
			observed = managedCodexRepeatOwnersObservation{
				intentGeneration: intent.IntentGeneration,
				intentSHA256:     digest,
				intentOwnerMode:  intent.OwnerMode,
				report:           report,
			}
			return nil
		})
	})
	if err != nil {
		return managedCodexRepeatOwnersObservation{}, err
	}
	return observed, nil
}
