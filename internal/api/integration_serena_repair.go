package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// The public canonical repair entry remains truthful. This separate entry
// receives the SAME typed integration API, native namespace and command Product
// used by preparation; it still requires the actual self-owned supervisor lock.
func (a *API) ReconcileIntegrationSerenaIntentForSupervisor(ctx context.Context, stateDir string, supervisor *SupervisorLock, target ReconcileTarget, apply bool) (result SerenaIntentRepairResult, invocation *PreparedSerenaConsumerInvocation, retErr error) {
	if a == nil || a.integrationStateNamespace == nil {
		result, retErr = failedSerenaIntentRepairResult(errors.New("INTEGRATION_STATE_API_INPUT_INVALID"))
		return
	}
	work, release, err := a.integrationStateOperation(ctx)
	if err != nil {
		result, retErr = failedSerenaIntentRepairResult(err)
		return
	}
	defer func() {
		retErr = errors.Join(retErr, release())
		if retErr != nil {
			result.Outcome = SerenaIntentRepairOutcomeError
		}
	}()
	return a.reconcileSerenaIntentForSupervisorWithCapture(work, stateDir, supervisor, target, apply, serenaRepairCaptureOperations{
		resolveRoot: func(ctx context.Context) (string, error) {
			if err := a.integrationStateNamespace.validateOperationContext(ctx); err != nil {
				return "", err
			}
			return a.integrationStateNamespace.StateDir(ctx)
		},
		readIntent:   readOriginalSerenaRepairIntent,
		readManifest: readOriginalSerenaRepairManifest,
	})
}

// The registry has its own existing resolver. A private repair refuses a
// resolution outside this original namespace before acquiring its file lock;
// it does not manufacture a registry observation from the state-root path.
func validateIntegrationRepairRegistry(ctx context.Context, path string) error {
	namespace, err := integrationStateNamespaceFromContext(ctx)
	if err != nil || namespace == nil {
		return err
	}
	root, err := namespace.StateDir(ctx)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.Join(err, errors.New("INTEGRATION_STATE_REGISTRY_NAMESPACE_DRIFT"))
	}
	return nil
}
