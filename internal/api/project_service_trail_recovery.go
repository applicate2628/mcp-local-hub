package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// The pending record reserves the exact slot. Any abandoned stage is evidence
// for this retry's directory preimage and stays under its original owner.
type projectServicePendingManifestAbsence struct {
	ctx       context.Context
	directory string
	identity  string
	stages    []manifestCreateSlotEntry
}

func (absence *projectServicePendingManifestAbsence) recheck() (retErr error) {
	if err := absence.ctx.Err(); err != nil {
		return err
	}
	if absence.identity == "" {
		_, err := os.Lstat(absence.directory)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errors.Join(errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED"), err)
	}
	slot, err := openManifestCreateSlot(absence.ctx, absence.directory)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, slot.Close()) }()
	return absence.verifySlot(slot)
}

func (absence *projectServicePendingManifestAbsence) verifySlot(slot manifestCreateSlot) error {
	if absence.identity != "" && slot.Identity() != absence.identity {
		return errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED")
	}
	return verifyManifestCreateSlotCensus(absence.ctx, slot, absence.stages)
}

func (absence *projectServicePendingManifestAbsence) captureExisting() (retErr error) {
	slot, err := openManifestCreateSlot(absence.ctx, absence.directory)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, slot.Close()) }()
	entries, err := manifestCreateSlotCensus(absence.ctx, slot)
	if err != nil {
		return err
	}
	identity := slot.Identity()
	if identity == "" {
		return errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_UNQUALIFIED")
	}
	for _, entry := range entries {
		if !isManifestCreateStageName(entry.Name) || entry.Identity == "" || entry.Size < 0 || entry.SHA256 != "" {
			return errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_NOT_VACANT")
		}
	}
	absence.identity, absence.stages = identity, entries
	return nil
}

func (absence *projectServicePendingManifestAbsence) createManifest(storage manifestCreateStorage, target string, raw []byte) (retErr error) {
	if filepath.Dir(target) != absence.directory {
		return errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED")
	}
	if err := absence.ctx.Err(); err != nil {
		return err
	}
	var created os.FileInfo
	if absence.identity == "" {
		var err error
		created, err = createAbsentPendingTrailSlot(absence.ctx, absence.directory)
		if err != nil {
			return err
		}
	}
	slot, err := openManifestCreateSlot(absence.ctx, absence.directory)
	if err != nil {
		return err
	}
	defer func() {
		if err := slot.Close(); err != nil {
			closure := fmt.Errorf("release pending manifest slot: %w", err)
			if retErr == nil {
				retErr = &ManifestCreatedError{Cause: closure}
			} else {
				retErr = errors.Join(retErr, closure)
			}
		}
	}()
	if created != nil {
		current, err := os.Lstat(absence.directory)
		if err != nil || !current.IsDir() || !os.SameFile(created, current) {
			return errors.Join(errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED"), err)
		}
	}
	if err := absence.verifySlot(slot); err != nil {
		return err
	}
	return storage.createInBoundSlot(absence.ctx, slot, absence.stages, target, raw)
}

func createAbsentPendingTrailSlot(ctx context.Context, dir string) (created os.FileInfo, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent := filepath.Dir(dir)
	if err := SecureCreateParentDirForConfigLock(parent); err != nil {
		return nil, err
	}
	before, err := os.Lstat(parent)
	if err != nil {
		return nil, err
	}
	boundParent, err := openManifestCreateSlot(ctx, parent)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, boundParent.Close()) }()
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	current, err := root.Lstat(".")
	if err != nil || !before.IsDir() || !os.SameFile(before, current) {
		return nil, errors.Join(errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED"), err)
	}
	if err := boundParent.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	name := filepath.Base(dir)
	// An existing leaf is a conflict, including a directory that appeared
	// after the missing-slot preimage. Mkdir works on the retained parent.
	if err := root.Mkdir(name, 0755); err != nil {
		return nil, fmt.Errorf("create pending manifest slot: %w", err)
	}
	created, err = root.Lstat(name)
	if err != nil || !created.IsDir() {
		return nil, errors.Join(errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED"), err)
	}
	return created, boundParent.VerifyBinding(ctx)
}

func (a *API) manifestCreatePendingTrailWithAdoptLeaseHeld(name, yaml string, absence *projectServicePendingManifestAbsence) error {
	dir, err := adoptCommittedManifestDir()
	if err != nil {
		return fmt.Errorf("manifest create: %w", err)
	}
	return manifestCreateUnderVaultLock(name, func() error {
		return a.manifestCreateIn(dir, name, yaml, absence)
	})
}

func (a *API) inspectPendingTrailManifest(ctx context.Context, name string) (*ManifestSourceObservation, *projectServicePendingManifestAbsence, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if embeddedManifestNamesContains(name) {
		return nil, nil, errors.New("PROJECT_SERVICE_SUBJECT_LOCATOR_CONFLICT")
	}
	root, err := adoptCommittedManifestDir()
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(root, name)
	exists, err := SecureVerifyExistingParentDirForConfigLock(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	absence := &projectServicePendingManifestAbsence{ctx: ctx, directory: dir}
	if !exists {
		return nil, absence, absence.recheck()
	}
	directoryInfo, err := os.Lstat(dir)
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "manifest.yaml")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, absence, absence.captureExisting()
	}
	if err != nil {
		return nil, nil, err
	}
	if !directoryInfo.IsDir() || !info.Mode().IsRegular() {
		return nil, nil, errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_UNQUALIFIED")
	}
	observation, err := a.ManifestGetObserved(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if observation.selectedPath != path || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return nil, nil, errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED")
	}
	return observation, nil, nil
}

func (a *API) readPendingTrailManifestPreimage(plan *projectServicePlan) (*ManifestSourceObservation, *projectServicePendingManifestAbsence, error) {
	observed, absence, err := a.inspectPendingTrailManifest(plan.ctx, plan.record.ManifestName)
	if err != nil {
		return nil, nil, err
	}
	if expected := plan.pendingAbsence; expected != nil && absence != nil &&
		expected.directory == absence.directory && expected.identity == absence.identity && slices.Equal(expected.stages, absence.stages) {
		return nil, expected, nil
	}
	if plan.manifestRead != nil && plan.manifestRead.SameSelection(observed) {
		return observed, nil, nil
	}
	return nil, nil, errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED")
}

func (a *API) verifyPendingTrailManifest(plan *projectServicePlan) error {
	observed, absence, err := a.readPendingTrailManifestPreimage(plan)
	if err != nil {
		return err
	}
	inventory, err := collectUsedAdoptPortsObservedWithPendingManifest(absence, observed)
	if err != nil {
		return err
	}
	_, err = chooseProjectServiceDefinitionPort(plan.record.Port, inventory, plan.record)
	return err
}

func (plan *projectServicePlan) receiveInstalledTrailRecord(expected *AdoptProvenanceRecord) error {
	stored, _, err := readProjectServiceAssociation(plan.subject)
	if err != nil {
		return err
	}
	same, err := sameProjectServiceRecord(stored, expected)
	if err != nil {
		return err
	}
	if !same {
		return errors.New("PROJECT_SERVICE_PROVENANCE_READBACK_CHANGED")
	}
	plan.receivedState = stored.OperationState
	return nil
}

func renderInstalledTrailStoppedManifest(name, node, bin, workspace string, port int, protocol string) []byte {
	return []byte(renderProviderStdioBridgeManifestYAML(name, node, []string{bin, "mcp", workspace}, nil, nil, workspace, port, nil, protocol))
}
