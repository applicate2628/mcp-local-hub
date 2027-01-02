package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Private original observation; a public package result, path, or digest
// cannot construct it.
type projectProviderInstalledObservation struct {
	self        *projectProviderInstalledObservation
	api         *API
	operation   *projectProviderPackageOperation
	ctx         context.Context
	read        *globalProjectProviderRead
	source      projectProviderInstalledSource
	composition *projectProviderPackageComposition
}

type projectProviderInstalledSource interface {
	validateInstalledOriginal(context.Context, *projectProviderInstalledObservation) error
}

func (*projectProviderInstalledObservation) String() string {
	return "<private installed package observation>"
}
func (o *projectProviderInstalledObservation) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, o.String())
}

func (o *projectProviderInstalledObservation) validateOriginal(ctx context.Context, owner *API) error {
	if o == nil || o.self != o || owner == nil || o.api != owner || o.composition != owner.projectProviderPackageComposition || o.operation == nil || o.operation.self != o.operation || o.operation.api != owner || o.operation.intent > projectProviderPrepareMissing || o.operation.request.Update || o.read == nil || !projectProviderOriginalObject(o.source) || !projectProviderOriginalObject(o.operation.settler) || any(o.source) != any(o.operation.settler) || !sameProjectServiceContext(ctx, o.ctx) || ctx.Err() != nil {
		return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_UNISSUED")
	}
	return o.source.validateInstalledOriginal(ctx, o)
}

// installedPaths reports paths at the verified read. A later opener must
// bind its own file reads to the original observation.
func (o *projectProviderInstalledObservation) installedPaths(ctx context.Context, owner *API) (packageJSON, bin string, err error) {
	if err := o.validateOriginal(ctx, owner); err != nil {
		return "", "", err
	}
	metadata, err := o.inspectOriginalFiles(ctx)
	if err != nil {
		return "", "", err
	}
	base := filepath.Join(o.read.root, filepath.FromSlash(o.operation.entry.Package.Name))
	return filepath.Join(base, "package.json"), filepath.Join(base, filepath.FromSlash(metadata.binPath)), nil
}

func sameInstalledProjectProviderMetadata(before, after globalProjectProviderMetadata) bool {
	a, b := before.inspection, after.inspection
	return a != nil && b != nil && before.version == after.version && before.binPath == after.binPath && bytes.Equal(a.manifestBytes, b.manifestBytes) && a.binSHA == b.binSHA && os.SameFile(a.rootInfo, b.rootInfo) && os.SameFile(a.packageInfo, b.packageInfo) && os.SameFile(a.manifestInfo, b.manifestInfo) && os.SameFile(a.binInfo, b.binInfo)
}

// recheckFiles returns the matching inspection, including the manifest bytes
// and bin digest obtained from the files opened during this read.
func (o *projectProviderInstalledObservation) recheckFiles(ctx context.Context) (globalProjectProviderMetadata, error) {
	if o == nil || o.validateOriginal(ctx, o.api) != nil {
		return globalProjectProviderMetadata{}, errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_UNISSUED")
	}
	return o.inspectOriginalFiles(ctx)
}

// inspectOriginalFiles compares a fresh inspection with the validated original.
func (o *projectProviderInstalledObservation) inspectOriginalFiles(ctx context.Context) (globalProjectProviderMetadata, error) {
	metadata, present, err := inspectGlobalProjectProvider(ctx, o.read.root, o.operation.entry.Package.Name, o.operation.entry.Package.Bin)
	if err != nil {
		return globalProjectProviderMetadata{}, err
	}
	if !present || !sameInstalledProjectProviderMetadata(o.read.metadata, metadata) {
		return globalProjectProviderMetadata{}, errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_CHANGED")
	}
	return metadata, nil
}
