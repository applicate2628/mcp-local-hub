//go:build windows

package api

import (
	"context"
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/process"
)

type windowsIntegrationStateNamespace struct {
	parent, root                 *serenaTreeHandle
	parentIdentity, rootIdentity SerenaTreeObject
	principal                    string
	principalProof               *process.SIDFormatObservation
	bootstrap                    *StateFileReadObservation
}

func acquireIntegrationStateNamespacePlatform(ctx context.Context, source *IntegrationStateNamespaceObservation) (result integrationStateNamespacePlatform, retErr error) {
	w := &windowsIntegrationStateNamespace{}
	result = w
	b := newStateFileReadBuilder(ctx, source.request.ParentDirectory, 0)
	defer func() {
		_, w.bootstrap, retErr = b.finish(nil, retErr)
	}()
	principal, proof, err := stateDirResolverNativeOperations().principal()
	w.principal, w.principalProof = principal, proof
	if err != nil {
		return result, err
	}
	if principal == "" || proof == nil || proof.Validate(principal) != nil || preparedSerenaHash([]byte(principal)) != source.publisher.Snapshot().Native.PrincipalSIDSHA256 {
		return result, errors.New("INTEGRATION_STATE_PRINCIPAL_UNQUALIFIED")
	}
	canonical, resolution, err := ResolveDaemonStateDirObserved(ctx)
	if err != nil {
		return result, err
	}
	if err = resolution.Validate(ctx, canonical); err != nil {
		return result, err
	}
	if integrationStatePathOverlaps(source.root, canonical) {
		return result, errors.New("INTEGRATION_STATE_CANONICAL_ROOT_OVERLAP")
	}
	// Existing neutral descent: no persisted policy resolver, no fallback and
	// no creation. It refuses reparses at every component and gates the deepest
	// existing directory; system ancestors do not gain new DACL requirements.
	outcome := &configParentDescentOutcome{}
	exists, err := secureParentDirAnywhereModeObserved(ctx, source.request.ParentDirectory, false, false, b, outcome)
	if err != nil || !exists || outcome.identity == nil {
		return result, errors.Join(err, errors.New("INTEGRATION_STATE_PARENT_UNQUALIFIED"))
	}
	parent, err := ntOpenStateReadRootMode(source.request.ParentDirectory, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return result, err
	}
	w.parent = &serenaTreeHandle{handle: parent}
	w.parentIdentity, err = serenaTreeHandleIdentity(parent, nil)
	if err != nil {
		return result, err
	}
	if !w.parentIdentity.Directory || !namespaceIdentityMatches(w.parentIdentity, outcome.identity) {
		return result, errors.New("INTEGRATION_STATE_PARENT_IDENTITY_DRIFT")
	}
	sd, release, err := buildAllowlistSDObserved(b, "integration-state-create-descriptor")
	if release != nil {
		defer func() { retErr = errors.Join(retErr, release()) }()
	}
	if err != nil {
		return result, err
	}
	directory := true
	root, err := ntOpenStateReadRelativeMode(parent, source.request.LeafName, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, &directory, windows.FILE_CREATE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sd)
	if err != nil {
		return result, err
	}
	w.root = &serenaTreeHandle{handle: root}
	w.rootIdentity, err = serenaTreeHandleIdentity(root, nil)
	if err != nil {
		return result, err
	}
	if !w.rootIdentity.Directory || w.rootIdentity.FileID == "" || w.rootIdentity.Device == "" || source.root != filepath.Join(source.request.ParentDirectory, source.request.LeafName) {
		return result, errors.New("INTEGRATION_STATE_ROOT_IDENTITY_UNDEFINED")
	}
	violations, err := windowsDACLAllowlistViolationsObserved(root, windowsDACLSignificantBits, b, "integration-state-root")
	if err != nil || len(violations) != 0 {
		return result, errors.Join(err, errors.New("INTEGRATION_STATE_ROOT_POLICY_REFUSED"))
	}
	return result, nil
}

func (w *windowsIntegrationStateNamespace) validate(ctx context.Context) error {
	if w == nil || ctx == nil || w.parent == nil || w.root == nil || w.parent.close.Attempted || w.root.close.Attempted || w.bootstrap == nil || !w.bootstrap.finalized || !w.bootstrap.view.OwnedResourcesComplete || !w.bootstrap.view.BorrowedResourcesComplete || w.principalProof == nil {
		return errors.New("INTEGRATION_STATE_NATIVE_SOURCE_UNAVAILABLE")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.principalProof.Validate(w.principal); err != nil {
		return err
	}
	parent, err := serenaTreeHandleIdentity(w.parent.handle, nil)
	if err != nil {
		return err
	}
	root, err := serenaTreeHandleIdentity(w.root.handle, nil)
	if err != nil {
		return err
	}
	if !sameSerenaNamespaceID(parent, w.parentIdentity) || !sameSerenaNamespaceID(root, w.rootIdentity) {
		return errors.New("INTEGRATION_STATE_NATIVE_IDENTITY_DRIFT")
	}
	return nil
}

func (w *windowsIntegrationStateNamespace) identities() (SerenaTreeObject, SerenaTreeObject) {
	return w.parentIdentity, w.rootIdentity
}

func (w *windowsIntegrationStateNamespace) principalSHA256() string {
	return preparedSerenaHash([]byte(w.principal))
}

func (w *windowsIntegrationStateNamespace) close() (err error) {
	if w == nil {
		return errors.New("INTEGRATION_STATE_NATIVE_SOURCE_UNAVAILABLE")
	}
	for _, handle := range []*serenaTreeHandle{w.root, w.parent} {
		if handle != nil {
			closed, closeErr := handle.closeOnce()
			err = errors.Join(err, closeErr)
			if !closed.Attempted || !closed.Closed || closed.Error != nil {
				err = errors.Join(err, errors.New("INTEGRATION_STATE_NATIVE_CLOSE_PENDING"))
			}
		}
	}
	if w.bootstrap == nil || !w.bootstrap.finalized || !w.bootstrap.view.OwnedResourcesComplete || !w.bootstrap.view.BorrowedResourcesComplete {
		err = errors.Join(err, errors.New("INTEGRATION_STATE_BOOTSTRAP_CLOSE_PENDING"))
	}
	return err
}
