//go:build windows

package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"mcp-local-hub/internal/process"
)

const trailProjectProviderEntryID = "trail"

type projectProviderPackageComposition struct {
	catalogClient *http.Client
	releaseClient *http.Client
	// The composition owner admits lifecycle execution for this exact release.
	approveLifecycle      func(context.Context, projectProviderRelease) error
	prepareRun            func(context.Context, *globalProjectProviderRun) error
	executable            string
	resolveNodeInvocation func(context.Context) (*projectProviderNodeInvocation, error)
	workingDir            string
}

func readTrailProjectProviderPackage(ctx context.Context, client *http.Client, requested string) (MarketplaceEntry, string, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, marketplaceHTTPTimeout)
	defer cancel()
	var effective string
	res, err := marketplaceFetchWithClient(fetchCtx, client, requested, "", nil, &effective)
	if err != nil || res == nil || res.Status != http.StatusOK || effective == "" {
		return MarketplaceEntry{}, "", errors.Join(err, errors.New("PROJECT_PROVIDER_CATALOG_UNAVAILABLE"))
	}
	catalog, err := ParseMarketplaceCatalog(res.Body)
	if err != nil {
		return MarketplaceEntry{}, "", errors.Join(err, errors.New("PROJECT_PROVIDER_CATALOG_UNQUALIFIED"))
	}
	entry, err := selectProjectProviderPackage(catalog, trailProjectProviderEntryID)
	return entry, effective, err
}

func (a *API) selectTrailPackageForPreparation(ctx context.Context) (*projectProviderPackageSelection, error) {
	if a == nil || !sameProjectServiceContext(ctx, ctx) || ctx.Err() != nil {
		return nil, errors.New("PROJECT_PROVIDER_CONTEXT_UNAVAILABLE")
	}
	composition := a.projectProviderPackageComposition
	if composition == nil || composition.catalogClient == nil || composition.prepareRun == nil {
		return nil, errProjectProviderNativeHeld
	}
	const requested = ProjectProviderMarketplaceRegistryURL
	entry, effective, err := readTrailProjectProviderPackage(ctx, composition.catalogClient, requested)
	if err != nil {
		return nil, err
	}
	selection := &projectProviderPackageSelection{
		api: a, composition: composition, ctx: ctx, intent: projectProviderPrepareMissing,
		requested: requested, effective: effective, identity: projectProviderIdentity(entry),
	}
	selection.self = selection
	return selection, nil
}

func (a *API) prepareSelectedTrailPackage(ctx context.Context, selection *projectProviderPackageSelection) (ProjectProviderPackageResult, error) {
	result, _, err := a.prepareSelectedTrailPackageObserved(ctx, selection)
	return result, err
}

// Only the original settled operation can return an installed observation.
// Native preparation receives it privately without accepting a package path.
func (a *API) prepareSelectedTrailPackageObserved(ctx context.Context, selection *projectProviderPackageSelection) (ProjectProviderPackageResult, *projectProviderInstalledObservation, error) {
	return a.executeSelectedTrailPackage(ctx, selection, projectProviderPrepareMissing)
}

func (a *API) executeSelectedTrailPackage(ctx context.Context, selection *projectProviderPackageSelection, intent projectProviderPackageIntent) (result ProjectProviderPackageResult, observation *projectProviderInstalledObservation, retErr error) {
	result.State = "preparation-failed"
	if a == nil || selection == nil || selection.self != selection || selection.api != a ||
		!sameProjectServiceContext(ctx, selection.ctx) || ctx.Err() != nil ||
		intent != projectProviderPrepareMissing || selection.intent != intent {
		return result, nil, errProjectProviderSelectionChanged
	}
	composition := a.projectProviderPackageComposition
	if composition == nil || composition != selection.composition || composition.catalogClient == nil || composition.prepareRun == nil {
		return result, nil, errProjectProviderNativeHeld
	}
	var invocation *projectProviderNodeInvocation
	if composition.resolveNodeInvocation != nil {
		if composition.executable != "" || !filepath.IsAbs(composition.workingDir) {
			return result, nil, errProjectProviderNodeInput
		}
		var err error
		invocation, err = composition.resolveNodeInvocation(ctx)
		if err != nil {
			return result, nil, err
		}
		if err := invocation.validate(ctx); err != nil {
			return result, nil, err
		}
	} else if (composition.executable != "" || composition.workingDir != "") &&
		(!filepath.IsAbs(composition.executable) || !filepath.IsAbs(composition.workingDir)) {
		return result, nil, errors.New("PROJECT_PROVIDER_PROCESS_INPUT_INVALID")
	}
	const requested = ProjectProviderMarketplaceRegistryURL
	if requested != selection.requested {
		return result, nil, errProjectProviderSelectionChanged
	}
	entry, effective, err := readTrailProjectProviderPackage(ctx, composition.catalogClient, requested)
	if err != nil || effective != selection.effective || projectProviderIdentity(entry) != selection.identity {
		return result, nil, errors.Join(errProjectProviderSelectionChanged, err)
	}
	req := ProjectProviderPackageRequest{EntryID: entry.ID}
	workCtx, cancel := context.WithCancel(ctx)
	runtime := &windowsGlobalProjectProviderRuntime{
		prepareRun:       composition.prepareRun,
		releaseClient:    composition.releaseClient,
		approveLifecycle: composition.approveLifecycle,
		executable:       composition.executable,
		nodeInvocation:   invocation,
		workingDir:       composition.workingDir,
		environment:      os.Environ(),
	}
	op := &projectProviderPackageOperation{api: a, ctx: workCtx, cancel: cancel, request: req, intent: intent, entry: entry, key: projectProviderPackageKey(entry.Package.Name), settler: runtime}
	op.self = op
	runtime.operation = op
	reservation, err := a.reserveProjectProviderPackage(workCtx, op)
	if err != nil {
		cancel()
		return result, nil, err
	}
	defer func() {
		cancel()
		runtime.failed = retErr != nil && !errors.Is(retErr, errProjectProviderReleaseHeld)
		finishErr := a.finishProjectProviderPackage(reservation, retErr)
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), process.RetainedTerminationAllowance())
		retained, settleErr := a.receiveProjectProviderPackageSettlement(cleanupCtx, reservation, runtime)
		cleanupCancel()
		result.SettlementComplete, result.CleanupPending = !retained, retained
		retErr = errors.Join(retErr, finishErr, settleErr)
		if retErr != nil || retained {
			if result.VersionState == "current" {
				result.VersionState = "unknown"
			}
			if result.State == "already-prepared" {
				result.State = "preparation-failed"
			}
		}
		if retained {
			result.State = "settlement-pending"
			result.FailureID = "PROJECT_PROVIDER_CUSTODY_PENDING"
		} else if runtime.diagnosticID != "" {
			if result.FailureID == "" {
				result.FailureID = runtime.diagnosticID
			} else {
				result.DiagnosticID = runtime.diagnosticID
			}
		}
		if retErr != nil && result.State == "prepared" {
			result.State = "committed-unverified"
		}
		if retErr == nil && !retained && result.ReadbackVerified && len(runtime.reads) > 0 {
			issued := &projectProviderInstalledObservation{api: a, operation: op, ctx: ctx, read: runtime.reads[len(runtime.reads)-1], source: runtime, composition: composition}
			issued.self = issued
			_, err := issued.recheckFiles(ctx)
			if err == nil {
				// Serialize publication with the terminal admission transition.
				// The local file recheck above does not hold the custody lock.
				c := &a.stdioBridgeAdmissions
				c.mu.Lock()
				if c.closed {
					err = errProjectProviderPackageAdmissionClosed
				} else {
					observation = issued
				}
				c.mu.Unlock()
			}
			if err != nil {
				retErr = err
				result.ReadbackVerified = false
				result.VersionState = "unknown"
				if result.Published {
					result.State = "committed-unverified"
				} else {
					result.State = "preparation-failed"
				}
			}
		}
	}()
	result, retErr = prepareGlobalProjectProvider(workCtx, req, entry, runtime)
	if retErr != nil {
		if errors.Is(retErr, errProjectProviderReleaseHeld) {
			result.FailureID = errProjectProviderReleaseHeld.Error()
		}
		return result, nil, retErr
	}
	if result.State == "prepared" {
		result.VersionState = "current"
		return result, nil, nil
	}
	if len(runtime.reads) == 0 {
		result.VersionState = "unknown"
		return result, nil, errors.New("PROJECT_PROVIDER_LATEST_INPUT_UNQUALIFIED")
	}
	result.VersionState, retErr = runtime.verifyPrepared(workCtx, runtime.reads[len(runtime.reads)-1])
	if retErr != nil {
		result.State = "preparation-failed"
		switch {
		case result.VersionState == "update-pending":
			result.FailureID = "PROJECT_PROVIDER_UPDATE_PENDING"
		case errors.Is(retErr, errProjectProviderInstalledReleaseMismatch):
			result.FailureID = errProjectProviderInstalledReleaseMismatch.Error()
		default:
			result.FailureID = "PROJECT_PROVIDER_LATEST_UNAVAILABLE"
		}
		return result, nil, retErr
	}
	result.ReadbackVerified = true
	return result, nil, nil
}

func (a *API) receiveProjectProviderPackageSettlement(ctx context.Context, reservation *stdioBridgeAdmissionOwner, runtime *windowsGlobalProjectProviderRuntime) (retained bool, err error) {
	settleErr := a.settleOwnedOperations(ctx, map[string]bool{reservation.task: true}, true)
	c := &a.stdioBridgeAdmissions
	c.mu.Lock()
	retained = c.entries[reservation.task] == reservation
	c.mu.Unlock()
	if retained {
		return true, settleErr
	}
	// Custody removal publishes the original settler's completed writes.
	return false, errors.Join(settleErr, runtime.outputErrors())
}
