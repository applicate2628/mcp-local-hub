package api

import (
	"bytes"
	"context"
	"errors"

	"mcp-local-hub/internal/binaryadmission"
)

// integrationRuntimeProductPath borrows a command Product from its original
// admitted complete-set owner. The integration publisher never becomes that
// Product, and neither a path nor a detached build observation grants a borrow.
func integrationRuntimeProductPath(ctx context.Context, publisher *IntegrationPublisherImageObservation, product *binaryadmission.WindowsCanonicalEntrySetV1) (string, error) {
	if ctx == nil || publisher == nil || product == nil {
		return "", errors.New("SERENA_INTEGRATION_COMMAND_PRODUCT_UNAVAILABLE")
	}
	if err := publisher.Validate(ctx); err != nil {
		return "", err
	}
	if err := product.VerifyUnchanged(); err != nil {
		return "", err
	}
	held, err := product.Snapshot()
	if err != nil {
		return "", err
	}
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(held.BuildID, held.CanonicalEntry.SHA256, held.ReverseProjection)
	if err != nil {
		return "", err
	}
	observed, err := binaryadmission.CheckWindowsCanonicalEntryBuildV1(ctx, held.CanonicalEntry.Path, binding)
	if err != nil {
		return "", err
	}
	if !integrationCommandProductSetEqual(held, observed.EntrySet) {
		return "", errors.New("SERENA_INTEGRATION_COMMAND_PRODUCT_CHANGED")
	}
	image := publisher.Snapshot().Image
	artifact := observed.EntrySet.ProductArtifact
	if observed.SourceEpoch != publisher.SourceEpoch() || artifact.Version != image.Version || artifact.Commit != image.Commit || artifact.BuildDate != image.BuildDate || artifact.Machine != image.Machine || artifact.Role != binaryadmission.WindowsArtifactRoleProduct {
		return "", errors.New("SERENA_INTEGRATION_COMMAND_PRODUCT_SOURCE_DRIFT")
	}
	if err := product.VerifyUnchanged(); err != nil {
		return "", err
	}
	if err := publisher.Validate(ctx); err != nil {
		return "", err
	}
	return held.Product.Path, nil
}

func integrationCommandProductSetEqual(a, b binaryadmission.WindowsCanonicalEntrySetSnapshotV1) bool {
	return a.Schema == b.Schema && a.BuildID == b.BuildID && a.RegistryProjectionSHA256 == b.RegistryProjectionSHA256 &&
		a.CanonicalEntryRelativePath == b.CanonicalEntryRelativePath && a.ProductRelativePath == b.ProductRelativePath &&
		a.IdentityRelativePath == b.IdentityRelativePath && a.ReverseProjection == b.ReverseProjection &&
		a.CanonicalEntry == b.CanonicalEntry && a.Product == b.Product && a.Identity == b.Identity &&
		a.Machine == b.Machine && a.ProductArtifact == b.ProductArtifact && bytes.Equal(a.IdentityBytes, b.IdentityBytes)
}
