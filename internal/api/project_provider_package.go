package api

import (
	"context"
	"errors"
	"regexp"
)

// ProjectProviderPackageRequest records the selected package request.
// Update stays held until consumer exclusion is established.
type ProjectProviderPackageRequest struct {
	EntryID string `json:"entry_id"`
	Update  bool   `json:"update"`
}

// ProjectProviderPackageResult reports only public outcome data. Command
// streams and environment values belong to the private operation owner.
type ProjectProviderPackageResult struct {
	State              string `json:"state"`
	PackageName        string `json:"package_name"`
	ResolvedVersion    string `json:"resolved_version"`
	InstallationID     string `json:"installation_id"`
	BinName            string `json:"bin_name"`
	Published          bool   `json:"published"`
	ReadbackVerified   bool   `json:"readback_verified"`
	SettlementComplete bool   `json:"settlement_complete"`
	CleanupPending     bool   `json:"cleanup_pending"`
	FailureID          string `json:"failure_id"`
	VersionState       string `json:"version_state,omitempty"`
	DiagnosticID       string `json:"diagnostic_id,omitempty"`
}

var (
	projectProviderNPMPackageName      = regexp.MustCompile("^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$")
	projectProviderNPMBinName          = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]*$")
	errProjectProviderSelectionChanged = errors.New("PROJECT_PROVIDER_CATALOG_SELECTION_CHANGED")
	errProjectProviderNativeHeld       = errors.New("PROJECT_PROVIDER_NATIVE_QUALIFICATION_REQUIRED")
	errProjectProviderReleaseHeld      = errors.New("PROJECT_PROVIDER_IMMUTABLE_RELEASE_REQUIRED")
)

type projectProviderPackageIdentity struct {
	id, kind, service string
	pkg               MarketplaceProjectPackage
}

func projectProviderIdentity(entry MarketplaceEntry) projectProviderPackageIdentity {
	return projectProviderPackageIdentity{entry.ID, entry.Kind, entry.Service, *entry.Package}
}

// This selection belongs to its originating API and invocation. All provider
// identity fields and both URLs are captured by value.
type projectProviderPackageSelection struct {
	self        *projectProviderPackageSelection
	api         *API
	composition *projectProviderPackageComposition
	ctx         context.Context
	intent      projectProviderPackageIntent
	requested   string
	effective   string
	identity    projectProviderPackageIdentity
}

func selectProjectProviderPackage(catalog *MarketplaceCatalog, entryID string) (MarketplaceEntry, error) {
	if catalog == nil || catalog.SchemaVersion != MarketplaceCatalogSchemaVersionV3 || entryID == "" {
		return MarketplaceEntry{}, errors.New("PROJECT_PROVIDER_CATALOG_UNQUALIFIED")
	}
	var selected *MarketplaceEntry
	for i := range catalog.Entries {
		if catalog.Entries[i].ID != entryID {
			continue
		}
		if selected != nil {
			return MarketplaceEntry{}, errors.New("PROJECT_PROVIDER_CATALOG_AMBIGUOUS")
		}
		selected = &catalog.Entries[i]
	}
	if selected == nil || selected.Kind != MarketplaceProjectProviderKind || selected.Package == nil {
		return MarketplaceEntry{}, errors.New("PROJECT_PROVIDER_ENTRY_UNAVAILABLE")
	}
	name, bin, ok := projectProviderOfficialPackage(selected.Service)
	if !ok || selected.Package.Manager != "npm" || selected.Package.Name != name || selected.Package.Bin != bin || selected.Package.Channel != "latest" {
		return MarketplaceEntry{}, errors.New("PROJECT_PROVIDER_OFFICIAL_PACKAGE_MISMATCH")
	}
	copyEntry := *selected
	copyPackage := *selected.Package
	copyEntry.Package = &copyPackage
	return copyEntry, nil
}
