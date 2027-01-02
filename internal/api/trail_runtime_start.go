package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/config"
)

const managedTrailManifestPrefix = "project-service-trail-"

// IsManagedTrailManifestName recognizes the durable slot reserved for Trail.
// An ordinary bridge called "trail" follows the ordinary daemon route.
func IsManagedTrailManifestName(name string) bool {
	key, ok := strings.CutPrefix(name, managedTrailManifestPrefix)
	if !ok || len(key) != 8 {
		return false
	}
	for _, c := range key {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

var ErrTrailRuntimeStartUnavailable = errors.New("TRAIL_RUNTIME_START_UNAVAILABLE")

type trailRuntimeStartError struct {
	stage string
	cause error
}

func (e *trailRuntimeStartError) Error() string {
	return ErrTrailRuntimeStartUnavailable.Error() + ": " + e.stage
}

func (e *trailRuntimeStartError) Is(target error) bool {
	return target == ErrTrailRuntimeStartUnavailable
}

func (e *trailRuntimeStartError) Unwrap() error { return e.cause }

func unavailableTrailRuntime(stage string, cause error) error {
	return &trailRuntimeStartError{stage: stage, cause: cause}
}

// GuardProjectServiceRuntimeStart receives the selected source and the
// preparation owned by the component about to start it. The component lifetime
// stays with the host. The finite guard lifetime covers fresh qualification.
// The caller supplies only its original StartPrepared operation.
func (a *API) GuardProjectServiceRuntimeStart(guard, component context.Context, server, daemonName string, source *ManifestSourceObservation, actual ProjectServicePreparedLaunch, start func() error) (resultErr error) {
	if !IsManagedTrailManifestName(server) {
		return unavailableTrailRuntime("MANAGED_SLOT_REQUIRED", nil)
	}
	if a == nil || guard == nil || component == nil || actual == nil || start == nil || daemonName != adoptDefaultDaemonName {
		return unavailableTrailRuntime("ORIGINAL_START_FRAME_REQUIRED", nil)
	}
	if _, finite := guard.Deadline(); !finite {
		return unavailableTrailRuntime("START_BUDGET_REQUIRED", nil)
	}
	if err := errors.Join(guard.Err(), component.Err()); err != nil {
		return unavailableTrailRuntime("START_LIFETIME_ENDED", err)
	}

	record, err := readTrailRuntimeRecord(server)
	if err != nil {
		return err
	}
	// Use the manifest writer's slot directly. A start may not migrate, repair
	// or replace the adoption namespace to obtain its lease.
	lease, acquired, err := NewAdoptLeaseOwner().AcquireAdoptLease(server)
	if err != nil || !acquired || lease == nil {
		return unavailableTrailRuntime("MANIFEST_SLOT_UNAVAILABLE", err)
	}
	defer func() {
		if err := lease.Unlock(); err != nil {
			resultErr = errors.Join(resultErr, unavailableTrailRuntime("MANIFEST_SLOT_RELEASE_FAILED", err))
		}
	}()

	root := observeProjectBindingRoot(record.ProjectService.WorkspacePath)
	if root.err != nil || root.path != record.ProjectService.WorkspacePath ||
		projectServiceSlot(projectServiceSubject{workspace: root.path, service: ProjectServiceTrail}) != server {
		return unavailableTrailRuntime("WORKSPACE_ROOT_CHANGED", root.err)
	}
	node, err := validateTrailRuntimeManifest(guard, source, record, root.path)
	if err != nil {
		return err
	}
	profile, err := actual.ProjectServiceExecutionProfile(component)
	if err != nil {
		return unavailableTrailRuntime("PREPARED_LAUNCH_REQUIRED", err)
	}
	if profile.CommandPath != node {
		return unavailableTrailRuntime("PREPARED_NODE_CHANGED", nil)
	}
	evidence, err := observeTrailRuntimePackage(guard, profile, record.ProjectService.CreatedOrigin.ProviderPackageJSONPath)
	if err != nil {
		return err
	}
	if err := qualifyTrailInstalledProjectServiceExecution(profile, actual, evidence.files, root.path, evidence.metadataPath, evidence.binPath); err != nil {
		return unavailableTrailRuntime("PREPARED_LAUNCH_INCOMPATIBLE", err)
	}
	recipe, err := projectServiceRecipeForPreparedExecution(ProjectServiceTrail, profile, root.path, record.MCPProtocolCompatibilityProfile, root.selector, evidence.files)
	if err != nil || recipe == nil || recipe.profileSHA256 != record.ProjectService.ProfileSHA256 {
		return unavailableTrailRuntime("PREPARED_PROFILE_CHANGED", err)
	}

	current, err := observeTrailRuntimePackage(guard, profile, evidence.metadataPath)
	if err != nil {
		return err
	}
	if !sameInstalledProjectProviderMetadata(evidence.metadata, current.metadata) {
		return unavailableTrailRuntime("INSTALLED_PACKAGE_CHANGED", nil)
	}
	for role, original := range evidence.files {
		if !sameProjectServiceFileRead(guard, original, current.files[role]) {
			return unavailableTrailRuntime("PROVIDER_INPUT_CHANGED", nil)
		}
	}
	readinessErr := qualifyTrailColdRuntimeReadiness(guard, root.path, actual, current.metadata)

	if err := recheckMarketplaceTrailProject(root.path, root); err != nil {
		return unavailableTrailRuntime("WORKSPACE_ROOT_CHANGED", err)
	}
	currentProfile, err := actual.ProjectServiceExecutionProfile(component)
	if err != nil || !projectServiceExecutionEqual(profile, currentProfile) {
		return unavailableTrailRuntime("PREPARED_PROFILE_CHANGED", err)
	}
	currentRecord, err := readTrailRuntimeRecord(server)
	if err != nil {
		return err
	}
	if same, err := sameProjectServiceRecord(record, currentRecord); err != nil || !same {
		return unavailableTrailRuntime("PROVISIONED_RECORD_CHANGED", err)
	}
	selected, err := a.ManifestGetObserved(guard, server)
	if err != nil || !source.SameSelection(selected) {
		return unavailableTrailRuntime("MANIFEST_SELECTION_CHANGED", err)
	}
	if err := errors.Join(guard.Err(), component.Err()); err != nil {
		return unavailableTrailRuntime("START_LIFETIME_ENDED", err)
	}
	if readinessErr != nil {
		return readinessErr
	}
	return start()
}

func readTrailRuntimeRecord(server string) (*AdoptProvenanceRecord, error) {
	// The owner reads one atomic, canonical state snapshot. The start guard
	// also compares the selected record again while holding its writer slot.
	store, err := readCanonicalGraphifyAdoptedEntries()
	if err != nil {
		return nil, unavailableTrailRuntime("PROVISIONED_RECORD_UNAVAILABLE", err)
	}
	for _, record := range store.Records {
		if record.ManifestName != server {
			continue
		}
		p := record.ProjectService
		if record.OperationState != AdoptOperationStateDefined || p == nil || p.Service != ProjectServiceTrail ||
			p.Schema != projectServiceCreatedSchemaV1 || p.CreatedOrigin == nil ||
			p.CreatedOrigin.Schema != projectServiceInstalledNPMOriginSchemaV1 {
			return nil, unavailableTrailRuntime("PROVISIONED_RECORD_REQUIRED", nil)
		}
		if err := validateProjectServiceRecord(record); err != nil {
			return nil, unavailableTrailRuntime("PROVISIONED_RECORD_INVALID", err)
		}
		return &record, nil
	}
	return nil, unavailableTrailRuntime("PROVISIONED_RECORD_REQUIRED", nil)
}

func validateTrailRuntimeManifest(ctx context.Context, source *ManifestSourceObservation, record *AdoptProvenanceRecord, root string) (string, error) {
	if err := source.ValidateProjectServiceLaunchRead(ctx); err != nil {
		return "", unavailableTrailRuntime("SELECTED_MANIFEST_REQUIRED", err)
	}
	raw := source.Bytes()
	if source.name != record.ManifestName || ManifestHashContent(raw) != record.ExpectedManifestHash {
		return "", unavailableTrailRuntime("MANIFEST_GENERATION_CHANGED", nil)
	}
	origin := record.ProjectService.CreatedOrigin
	definition, err := projectServiceDefinitionSHA256(raw, root, origin.LogicalEntryName, origin.ProviderPackageJSONPath)
	if err != nil || definition != origin.DefinitionSHA256 {
		return "", unavailableTrailRuntime("MANIFEST_DEFINITION_CHANGED", err)
	}
	manifest, err := config.ParseManifest(bytes.NewReader(raw))
	if err != nil {
		return "", unavailableTrailRuntime("MANIFEST_DEFINITION_INVALID", err)
	}
	if manifest.Name != record.ManifestName || manifest.Kind != config.KindGlobal ||
		manifest.Transport != config.TransportStdioBridge || len(manifest.Daemons) != 1 ||
		len(manifest.ClientBindings) != 0 || len(manifest.Env) != 0 || len(manifest.EnvForwardLocal) != 0 {
		return "", unavailableTrailRuntime("MANIFEST_DEFINITION_INVALID", nil)
	}
	daemon := manifest.Daemons[0]
	if daemon.Name != adoptDefaultDaemonName || daemon.Port != record.Port ||
		daemon.MCPProtocolCompatibilityProfile != record.MCPProtocolCompatibilityProfile ||
		daemon.MCPStdioState == config.MCPStdioStateSessionLocal {
		return "", unavailableTrailRuntime("MANIFEST_DAEMON_CHANGED", nil)
	}
	if !isPinnedProjectServiceTrailNode(manifest.Command) {
		return "", unavailableTrailRuntime("MANIFEST_NODE_UNQUALIFIED", nil)
	}
	return manifest.Command, nil
}

type trailRuntimePackageEvidence struct {
	metadataPath string
	binPath      string
	metadata     globalProjectProviderMetadata
	files        map[string]ProjectServiceProviderFileRead
}

// ReadTrailInstalledProjectServiceMetadata reads the selected package.json
// with the established project-service manifest/reference budget. It retains
// the reader's original outcome even when the metadata cannot be qualified.
func ReadTrailInstalledProjectServiceMetadata(ctx context.Context, path string) (ProjectServiceProviderFileRead, error) {
	raw, observation, err := ReadStateFileInodeAnchoredObserved(ctx, path, 64<<20)
	read := ProjectServiceProviderFileRead{Observation: observation, Raw: raw}
	if err != nil {
		return read, err
	}
	return read, read.validate(ctx)
}

func observeTrailRuntimePackage(ctx context.Context, profile ProjectServiceExecutionProfile, metadataPath string) (trailRuntimePackageEvidence, error) {
	var result trailRuntimePackageEvidence
	name, bin, _ := projectProviderOfficialPackage(string(ProjectServiceTrail))
	pkgDir := filepath.Dir(metadataPath)
	npmRoot := filepath.Dir(filepath.Dir(pkgDir))
	if !filepath.IsAbs(npmRoot) || filepath.Join(npmRoot, filepath.FromSlash(name), "package.json") != metadataPath {
		return result, unavailableTrailRuntime("INSTALLED_PACKAGE_PATH_INVALID", nil)
	}
	installed, present, err := inspectGlobalProjectProvider(ctx, npmRoot, name, bin)
	if err != nil || !present || installed.inspection == nil {
		return result, unavailableTrailRuntime("INSTALLED_PACKAGE_REQUIRED", err)
	}
	binPath := filepath.Join(pkgDir, filepath.FromSlash(installed.binPath))
	metadata, err := ReadTrailInstalledProjectServiceMetadata(ctx, metadataPath)
	if err != nil || !bytes.Equal(metadata.Raw, installed.inspection.manifestBytes) {
		return result, unavailableTrailRuntime("INSTALLED_PACKAGE_METADATA_CHANGED", err)
	}
	entry, err := ReadProjectServiceProviderDigest(ctx, binPath)
	if err = errors.Join(err, entry.validate(ctx)); err != nil || entry.contentSHA256() != installed.inspection.binSHA {
		return result, unavailableTrailRuntime("INSTALLED_PACKAGE_BIN_CHANGED", err)
	}
	node, err := ReadProjectServiceProviderDigest(ctx, profile.CommandPath)
	if err = errors.Join(err, node.validate(ctx)); err != nil {
		return result, unavailableTrailRuntime("NODE_EXECUTABLE_UNQUALIFIED", err)
	}
	return trailRuntimePackageEvidence{metadataPath, binPath, installed, map[string]ProjectServiceProviderFileRead{
		ProjectServiceProviderMetadata:    metadata,
		ProjectServiceProviderEntry:       entry,
		ProjectServiceProviderInterpreter: node,
	}}, nil
}

func qualifyTrailColdRuntimeReadiness(ctx context.Context, root string, actual ProjectServicePreparedLaunch, installed globalProjectProviderMetadata) error {
	// The provisioned recipe has no overlay for GRAFT_DIR. Match the inherited
	// value against the actual prepared environment before using it as input.
	override, inherited := os.LookupEnv("GRAFT_DIR")
	present, matches := actual.EnvironmentValueMatches("GRAFT_DIR", override)
	if present != inherited || present && !matches {
		return unavailableTrailRuntime("EFFECTIVE_WIRING_CONTEXT_UNQUALIFIED", nil)
	}
	if err := qualifyProjectServiceTrailNativeWiring(ctx, root, override, installed); err != nil {
		return unavailableTrailRuntime("NATIVE_WIRING_UNQUALIFIED", err)
	}
	// A current native wiring stamp qualifies the project files. A supported
	// release startup still needs evidence for the selected source's effects.
	return unavailableTrailRuntime("STARTUP_SOURCE_REQUALIFICATION_REQUIRED", nil)
}
