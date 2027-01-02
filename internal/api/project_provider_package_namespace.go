package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
)

// The selection is issued from the catalog by the package operation; callers
// cannot construct a namespace authority from a path or a package name.
type projectProviderPackageOperation struct {
	self    *projectProviderPackageOperation
	api     *API
	ctx     context.Context
	request ProjectProviderPackageRequest
	intent  projectProviderPackageIntent
	entry   MarketplaceEntry
	key     string
	cancel  context.CancelFunc
	settler projectProviderPackageSettlement
}

type projectProviderPackageIntent uint8

const (
	projectProviderObserveInstalled projectProviderPackageIntent = iota
	projectProviderPrepareMissing
)

type projectProviderPackageSettlement interface {
	settleOriginal(context.Context) (bool, error)
}

func (op *projectProviderPackageOperation) settleOriginal(ctx context.Context) (bool, error) {
	if op == nil || op.self != op || op.settler == nil {
		return false, errors.New("PROJECT_PROVIDER_SETTLEMENT_OWNER_UNAVAILABLE")
	}
	return op.settler.settleOriginal(ctx)
}

func projectProviderPackageKey(name string) string {
	sum := sha256.Sum256([]byte("npm\x00" + name))
	return hex.EncodeToString(sum[:])
}

func (op *projectProviderPackageOperation) validateFrame(ctx context.Context) error {
	if op == nil || op.self != op || op.api == nil || !sameProjectServiceContext(ctx, op.ctx) || op.intent > projectProviderPrepareMissing || op.request.EntryID == "" || op.entry.ID != op.request.EntryID || op.entry.Kind != MarketplaceProjectProviderKind || op.entry.Package == nil || op.entry.Package.Manager != "npm" || !projectProviderNPMPackageName.MatchString(op.entry.Package.Name) || !projectProviderNPMBinName.MatchString(op.entry.Package.Bin) || op.entry.Package.Channel != "latest" || op.key != projectProviderPackageKey(op.entry.Package.Name) {
		return errors.New("PROJECT_PROVIDER_OPERATION_UNQUALIFIED")
	}
	name, bin, ok := projectProviderOfficialPackage(op.entry.Service)
	if !ok || op.entry.Package.Name != name || op.entry.Package.Bin != bin {
		return errors.New("PROJECT_PROVIDER_OFFICIAL_PACKAGE_MISMATCH")
	}
	return ctx.Err()
}

// Original port observations have stable object identity. Reject incomparable
// and typed-nil implementations before any interface identity comparison/call.
func projectProviderOriginalObject(original any) bool {
	if original == nil {
		return false
	}
	value := reflect.ValueOf(original)
	if !value.Type().Comparable() {
		return false
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		return !value.IsNil()
	}
	return true
}
