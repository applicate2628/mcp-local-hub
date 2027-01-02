package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
)

const projectDemandRegistrySuffix = ".project-demand.yaml"
const projectDemandRegistryVersion = 1

var (
	errProjectDemandRegistryInvalid  = errors.New("invalid project demand registry")
	errProjectDemandRegistryChanged  = errors.New("project demand reservation changed")
	errProjectDemandWriteUnconfirmed = errors.New("project demand registry write unconfirmed")
)

type projectDemandDefinition struct {
	WorkspaceKey   string `yaml:"workspace_key"`
	WorkspacePath  string `yaml:"workspace_path"`
	Selector       string `yaml:"selector"`
	Language       string `yaml:"language"`
	Backend        string `yaml:"backend"`
	TaskName       string `yaml:"task_name"`
	RegistrationID string `yaml:"registration_id"`
}

type projectDemandPhase string

const (
	projectDemandReserved   projectDemandPhase = "reserved"
	projectDemandDispatched projectDemandPhase = "dispatched"
	projectDemandConfirmed  projectDemandPhase = "confirmed"
)

type projectDemandLaunch struct {
	Owner             SupervisorLockOwner `yaml:"supervisor"`
	CreatorGeneration uint64              `yaml:"creator_generation"`
}

func (launch projectDemandLaunch) valid() bool {
	started, err := time.Parse(time.RFC3339Nano, launch.Owner.StartedAt)
	return launch.Owner.PID > 0 && launch.CreatorGeneration > 0 && err == nil && !started.IsZero()
}

type projectDemandAttempt struct {
	AttemptID string              `yaml:"attempt_id"`
	Port      int                 `yaml:"port"`
	Phase     projectDemandPhase  `yaml:"phase"`
	Launch    projectDemandLaunch `yaml:"launch,omitempty"`
}

// Retain this value across the handoff. Every transition compares it to the
// exact persisted preimage before acting on the generation or its port.
type projectDemandReservation struct {
	Definition projectDemandDefinition
	projectDemandAttempt
}

func (r projectDemandReservation) workspaceEntry() WorkspaceEntry {
	d := r.Definition
	return WorkspaceEntry{
		WorkspaceKey: d.WorkspaceKey, WorkspacePath: d.WorkspacePath, ProjectSelector: d.Selector,
		Language: d.Language, Backend: d.Backend, Port: r.Port, TaskName: d.TaskName, LSPRegistrationID: d.RegistrationID,
	}
}

// ProjectDemandReservation is the immutable identity presented to the local
// controller. It cannot itself authorize the launch of an existing attempt.
type ProjectDemandReservation struct {
	value  projectDemandReservation
	permit *projectDemandReservationPermit
}

type projectDemandReservationPermit struct {
	registryPath string
	state        atomic.Uint32
}

// Zero means unarmed until the original tuple lease has been released.
const (
	projectDemandRejectedUnused = iota + 1
	projectDemandAttachedUnused
	projectDemandStartEntered
	projectDemandDispatchClaimed
	projectDemandConfirmationClaimed
	projectDemandPermitConsumed
)

// SameAttempt compares the launch identity while ignoring later phase changes.
func (r ProjectDemandReservation) SameAttempt(other ProjectDemandReservation) bool {
	a, b := r.value, other.value
	return a.AttemptID != "" && a.Port > 0 && a.AttemptID == b.AttemptID && a.Port == b.Port && a.Definition == b.Definition
}

// Confirmed reports whether this snapshot contains a verified confirmation.
func (r ProjectDemandReservation) Confirmed() bool {
	return r.value.Phase == projectDemandConfirmed && r.value.projectDemandAttempt.valid(true) && r.value.Definition.valid()
}

// Descriptor projects this exact reservation through the existing launch
// descriptor owner. This projection is never written into ordinary intent.
func (r ProjectDemandReservation) Descriptor(command string) (SupervisorDaemon, error) {
	if r.value.AttemptID == "" || !filepath.IsAbs(command) || filepath.Clean(command) != command {
		return SupervisorDaemon{}, errProjectDemandRegistration
	}
	row := r.value.workspaceEntry()
	descriptor, ok := projectDemandDescriptorForRow(row, command)
	if !ok {
		return SupervisorDaemon{}, errProjectDemandRegistration
	}
	descriptor.ProjectDemandSelector = row.ProjectSelector
	if !MatchProjectDemandBinding(row, descriptor) {
		return SupervisorDaemon{}, errProjectDemandRegistration
	}
	return descriptor, nil
}

type projectDemandSettlementKind uint8

const (
	projectDemandAbandonReserved projectDemandSettlementKind = iota + 1
	projectDemandNeverCreated
	projectDemandCreatorClosed
)

// ProjectDemandCreatorOutcome is the original creator's affirmative terminal
// outcome for a dispatched attempt.
type ProjectDemandCreatorOutcome projectDemandSettlementKind

const (
	ProjectDemandNeverCreated  = ProjectDemandCreatorOutcome(projectDemandNeverCreated)
	ProjectDemandCreatorClosed = ProjectDemandCreatorOutcome(projectDemandCreatorClosed)
)

// The original creator supplies the affirmative launch or closure outcome.
// The receiving registry checks that it belongs to the exact attempt.
type projectDemandSettlement struct {
	AttemptID string
	Launch    projectDemandLaunch
	Kind      projectDemandSettlementKind
}

type projectDemandRecord struct {
	Definition projectDemandDefinition `yaml:"definition"`
	Published  bool                    `yaml:"published"`
	Attempt    *projectDemandAttempt   `yaml:"attempt,omitempty"`
	Runtime    *lspRuntimeState        `yaml:"runtime,omitempty"`
}

type projectDemandRegistryFile struct {
	Version  int                   `yaml:"version"`
	Projects []projectDemandRecord `yaml:"projects"`
}

func (r *Registry) projectDemandRegistryPath() string {
	return r.path + projectDemandRegistrySuffix
}

func (r *Registry) readProjectDemandBytes() ([]byte, error) {
	if r == nil || !filepath.IsAbs(r.path) {
		return nil, errProjectDemandRegistryInvalid
	}
	raw, err := ReadStateFileInodeAnchoredWithAuditSink(r.projectDemandRegistryPath(), r.auditSink)
	if isHubMcpStateMissingErr(err) {
		return nil, nil
	}
	return raw, err
}

func (r *Registry) readProjectDemandRegistry() (file projectDemandRegistryFile, raw []byte, err error) {
	raw, err = r.readProjectDemandBytes()
	if err != nil {
		return file, nil, err
	}
	if raw == nil {
		return projectDemandRegistryFile{Version: projectDemandRegistryVersion, Projects: []projectDemandRecord{}}, nil, nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil {
		return file, nil, errors.Join(errProjectDemandRegistryInvalid, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return file, nil, errProjectDemandRegistryInvalid
	}
	return file, raw, file.validate()
}

type projectDemandKey struct{ workspace, language string }

func (file projectDemandRegistryFile) validate() error {
	if file.Version != projectDemandRegistryVersion || file.Projects == nil {
		return errProjectDemandRegistryInvalid
	}
	keys := make(map[projectDemandKey]bool)
	workspaceSelectors := make(map[string]string)
	selectorWorkspaces := make(map[string]string)
	registrations := make(map[string]bool)
	attempts := make(map[string]bool)
	ports := make(map[int]bool)
	for _, row := range file.Projects {
		d := row.Definition
		if !d.valid() || (!row.Published && row.Attempt == nil) {
			return errProjectDemandRegistryInvalid
		}
		key := projectDemandKey{d.WorkspaceKey, d.Language}
		otherSelector := workspaceSelectors[d.WorkspaceKey]
		otherKey := selectorWorkspaces[d.Selector]
		if keys[key] || registrations[d.RegistrationID] || (otherSelector != "" && otherSelector != d.Selector) || (otherKey != "" && otherKey != d.WorkspaceKey) {
			return errProjectDemandRegistryInvalid
		}
		keys[key], registrations[d.RegistrationID] = true, true
		workspaceSelectors[d.WorkspaceKey], selectorWorkspaces[d.Selector] = d.Selector, d.WorkspaceKey
		if a := row.Attempt; a != nil {
			if !a.valid(row.Published) || attempts[a.AttemptID] || ports[a.Port] {
				return errProjectDemandRegistryInvalid
			}
			attempts[a.AttemptID], ports[a.Port] = true, true
		}
		if row.Runtime != nil && (row.Attempt == nil || row.Attempt.Phase != projectDemandConfirmed || !row.Runtime.valid(false)) {
			return errProjectDemandRegistryInvalid
		}
	}
	return nil
}

func (d projectDemandDefinition) valid() bool {
	if !filepath.IsAbs(d.WorkspacePath) || filepath.Clean(d.WorkspacePath) != d.WorkspacePath ||
		d.WorkspaceKey != WorkspaceKey(d.WorkspacePath) || !validProjectBindingSelector(d.Selector) ||
		!strings.HasPrefix(projectBindingPathIdentity(d.WorkspacePath), d.Selector[:projectBindingPathHintSize]) ||
		!validProjectDemandLanguage(d.Language) || strings.HasPrefix(d.Language, "@") {
		return false
	}
	return d.TaskName == LSPTaskNameForWorkspaceLanguage(d.WorkspaceKey, d.Language) &&
		d.Backend != "" && d.RegistrationID != "" && strings.TrimSpace(d.RegistrationID) == d.RegistrationID
}

func (a projectDemandAttempt) valid(published bool) bool {
	if a.AttemptID == "" || strings.TrimSpace(a.AttemptID) != a.AttemptID || a.Port < 1 || a.Port > 65535 {
		return false
	}
	switch a.Phase {
	case projectDemandReserved:
		return a.Launch == (projectDemandLaunch{})
	case projectDemandDispatched:
		return a.Launch.valid()
	case projectDemandConfirmed:
		return published && a.Launch.valid()
	default:
		return false
	}
}

// projectDemandPorts is the shared observer used by the modern port allocator.
// The caller holds the normal registry lock when claiming a port. Every live
// attempt counts, including a dispatch whose final outcome remains unknown.
func (r *Registry) projectDemandPorts() (map[int]bool, error) {
	file, _, err := r.readProjectDemandRegistry()
	if err != nil {
		return nil, err
	}
	ports := make(map[int]bool)
	for _, row := range file.Projects {
		if row.Attempt != nil {
			ports[row.Attempt.Port] = true
		}
	}
	return ports, nil
}

func (r *Registry) projectDemandDefinition(selector, language string) (projectDemandDefinition, bool, error) {
	if !validProjectBindingSelector(selector) || !validProjectDemandLanguage(language) {
		return projectDemandDefinition{}, false, errProjectDemandRegistration
	}
	file, _, err := r.readProjectDemandRegistry()
	if err != nil {
		return projectDemandDefinition{}, false, err
	}
	for _, row := range file.Projects {
		d := row.Definition
		if row.Published && d.Selector == selector && d.Language == language {
			if err := CheckProjectDemandTrust(d.WorkspacePath); err != nil {
				return projectDemandDefinition{}, false, err
			}
			if err := verifyProjectBindingRoot(d.WorkspacePath, selector); err != nil {
				return projectDemandDefinition{}, false, err
			}
			return d, true, nil
		}
	}
	return projectDemandDefinition{}, false, nil
}

// WithProjectDemandReservation verifies or creates the exact reservation, then
// calls attach after releasing the trust and registry locks. The tuple lease
// remains held during attach. An attach error must prove that it attached and
// started nothing. An existing attempt can only join its existing generation.
func (r *Registry) WithProjectDemandReservation(ctx context.Context, root, selector, language, expectedRegistrationID string, attach func(ProjectDemandReservation, bool) error) error {
	if attach == nil {
		return errProjectDemandRegistryInvalid
	}
	_, err := r.prepareProjectDemandReservation(ctx, root, selector, language, expectedRegistrationID, attach)
	return err
}

// StartProjectDemandReservation consumes the fresh attached reservation
// immediately before entering start. Start may create a process even if it
// returns an error, so the reservation then requires ordinary settlement.
func (r *Registry) StartProjectDemandReservation(ctx context.Context, reservation ProjectDemandReservation, start func() error) error {
	permit := reservation.permit
	if ctx == nil || start == nil || r == nil || permit == nil || permit.registryPath != r.path {
		return errProjectDemandRegistryChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !permit.state.CompareAndSwap(projectDemandAttachedUnused, projectDemandStartEntered) {
		return errProjectDemandRegistryChanged
	}
	defer permit.state.CompareAndSwap(projectDemandStartEntered, projectDemandPermitConsumed)
	return start()
}

// DispatchProjectDemandReservation binds the exact attempt to the creator
// before any native start. Only the active fresh start callback may claim the
// transition. A failed or unconfirmed write never returns settlement authority.
func (r *Registry) DispatchProjectDemandReservation(ctx context.Context, reserved ProjectDemandReservation, owner SupervisorLockOwner, creatorID uint64) (ProjectDemandReservation, error) {
	permit := reserved.permit
	launch := projectDemandLaunch{Owner: owner, CreatorGeneration: creatorID}
	if ctx == nil || r == nil || permit == nil || permit.registryPath != r.path ||
		reserved.value.Phase != projectDemandReserved || !launch.valid() {
		return ProjectDemandReservation{}, errProjectDemandRegistryChanged
	}
	if err := ctx.Err(); err != nil {
		return ProjectDemandReservation{}, err
	}
	if !permit.state.CompareAndSwap(projectDemandStartEntered, projectDemandDispatchClaimed) {
		return ProjectDemandReservation{}, errProjectDemandRegistryChanged
	}
	dispatched, err := r.dispatchProjectDemand(ctx, reserved.value, launch)
	if err != nil {
		return ProjectDemandReservation{}, err
	}
	return ProjectDemandReservation{value: dispatched, permit: permit}, nil
}

func (r *Registry) projectDemandDispatchPermit(dispatched ProjectDemandReservation, owner SupervisorLockOwner, creatorID uint64) *projectDemandReservationPermit {
	permit := dispatched.permit
	launch := projectDemandLaunch{Owner: owner, CreatorGeneration: creatorID}
	if r == nil || permit == nil || permit.registryPath != r.path ||
		dispatched.value.Phase != projectDemandDispatched || dispatched.value.Launch != launch {
		return nil
	}
	return permit
}

// ConfirmProjectDemandReservation publishes a verified original dispatch once.
// The verify callback runs under the tuple, trust and registry locks. The final
// stop read and publication also hold the Supervisor intent lock. The original
// dispatched token remains the creator's terminal settlement authority.
func (r *Registry) ConfirmProjectDemandReservation(ctx context.Context, dispatched ProjectDemandReservation, owner SupervisorLockOwner, creatorID uint64, verify func() error) (ProjectDemandReservation, error) {
	permit := r.projectDemandDispatchPermit(dispatched, owner, creatorID)
	if ctx == nil || verify == nil || permit == nil {
		return ProjectDemandReservation{}, errProjectDemandRegistryChanged
	}
	if err := ctx.Err(); err != nil {
		return ProjectDemandReservation{}, err
	}
	if !permit.state.CompareAndSwap(projectDemandDispatchClaimed, projectDemandConfirmationClaimed) {
		return ProjectDemandReservation{}, errProjectDemandRegistryChanged
	}
	confirmed, err := r.confirmProjectDemand(ctx, dispatched.value, verify)
	if err != nil {
		return ProjectDemandReservation{}, err
	}
	if err := ctx.Err(); err != nil {
		return ProjectDemandReservation{}, err
	}
	return ProjectDemandReservation{value: confirmed}, nil
}

// SettleDispatchedProjectDemandReservation receives an exact terminal proof
// from the original creator. A confirmed attempt is still that creator's
// responsibility and closure preserves the published project definition.
func (r *Registry) SettleDispatchedProjectDemandReservation(ctx context.Context, dispatched ProjectDemandReservation, owner SupervisorLockOwner, creatorID uint64, outcome ProjectDemandCreatorOutcome) error {
	permit := r.projectDemandDispatchPermit(dispatched, owner, creatorID)
	if ctx == nil || permit == nil ||
		(outcome != ProjectDemandNeverCreated && outcome != ProjectDemandCreatorClosed) {
		return errProjectDemandRegistryChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := permit.state.Load()
	if state != projectDemandDispatchClaimed && state != projectDemandConfirmationClaimed {
		return errProjectDemandRegistryChanged
	}
	return r.settleProjectDemandAttempt(ctx, dispatched.value, projectDemandSettlement{
		AttemptID: dispatched.value.AttemptID, Launch: dispatched.value.Launch, Kind: projectDemandSettlementKind(outcome),
	}, permit)
}

// AbandonProjectDemandReservation consumes the unused authority for a fresh
// reservation. It rechecks the exact reserved state under the same registry
// and tuple owners before settling it.
func (r *Registry) AbandonProjectDemandReservation(ctx context.Context, reservation ProjectDemandReservation) error {
	permit := reservation.permit
	if ctx == nil || r == nil || permit == nil || permit.registryPath != r.path {
		return errProjectDemandRegistryChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := permit.state.Load()
	if state != projectDemandRejectedUnused && state != projectDemandAttachedUnused {
		return errProjectDemandRegistryChanged
	}
	if !permit.state.CompareAndSwap(state, projectDemandPermitConsumed) {
		return errProjectDemandRegistryChanged
	}
	return r.settleProjectDemand(ctx, reservation.value, projectDemandSettlement{
		AttemptID: reservation.value.AttemptID, Kind: projectDemandAbandonReserved,
	})
}

func (r *Registry) reserveProjectDemand(ctx context.Context, root, selector, language string) (projectDemandReservation, error) {
	return r.prepareProjectDemandReservation(ctx, root, selector, language, "", nil)
}

func (r *Registry) prepareProjectDemandReservation(ctx context.Context, root, selector, language, expectedID string, attach func(ProjectDemandReservation, bool) error) (result projectDemandReservation, err error) {
	if !validProjectBindingSelector(selector) || !validProjectDemandLanguage(language) {
		return result, errProjectDemandRegistration
	}
	binding := observeProjectBindingRoot(root)
	if binding.err != nil {
		return result, binding.err
	}
	if binding.path != root || binding.selector != selector {
		return result, errProjectBindingRoot
	}
	manifest, spec, err := loadAdmittedLSPRegisterManifest(language)
	if err != nil {
		return result, err
	}
	key := WorkspaceKey(root)
	definition := projectDemandDefinition{
		WorkspaceKey: key, WorkspacePath: root, Selector: selector, Language: language,
		Backend: spec.Backend, TaskName: LSPTaskNameForWorkspaceLanguage(key, language),
	}
	var newlyReserved bool
	var permit *projectDemandReservationPermit
	var attachErr error
	var canceledBeforeHandoff bool
	var handoff func(context.Context) error
	if attach != nil {
		handoff = func(handoffCtx context.Context) error {
			if err := handoffCtx.Err(); err != nil {
				canceledBeforeHandoff = true
				return err
			}
			if newlyReserved {
				permit = &projectDemandReservationPermit{registryPath: r.path}
			}
			attachErr = attach(ProjectDemandReservation{value: result, permit: permit}, newlyReserved)
			return attachErr
		}
	}
	released, _, err := r.withProjectDemandRegistry(ctx, definition, projectDemandRegistryAccess{requireTrust: true, handoff: handoff}, func(reg *Registry, file *projectDemandRegistryFile, alias string) (bool, error) {
		index := file.index(definition)
		var active *projectDemandAttempt
		if index >= 0 {
			row := file.Projects[index]
			if row.Definition.Selector != selector || row.Definition.WorkspacePath != root ||
				(expectedID != "" && row.Definition.RegistrationID != expectedID) || (attach == nil && row.Attempt != nil) {
				return false, errProjectDemandRegistryChanged
			}
			definition, active = row.Definition, row.Attempt
		} else if expectedID != "" {
			return false, errProjectDemandRegistryChanged
		}
		var port int
		if active != nil {
			port = active.Port
		}
		if err := checkProjectDemandOrdinaryConflicts(reg, definition, alias, port); err != nil {
			return false, err
		}
		if active != nil {
			result = projectDemandReservation{definition, *active}
			return false, nil
		}
		if index < 0 {
			entry := newEnsuredLSPRegistration(key, root, language, spec.Backend, 0)
			beginRegistrationRegistryRowChange(&entry, WorkspaceEntry{}, false)
			definition.RegistrationID = entry.LSPRegistrationID
			index = len(file.Projects)
			file.Projects = append(file.Projects, projectDemandRecord{Definition: definition})
		}
		port, err := AllocatePort(reg, *manifest.PortPool)
		if err != nil {
			return false, err
		}
		attempt := projectDemandAttempt{AttemptID: rand.Text(), Port: port, Phase: projectDemandReserved}
		file.Projects[index].Attempt = &attempt
		result = projectDemandReservation{definition, attempt}
		newlyReserved = true
		return true, nil
	})
	if permit != nil && released {
		if attachErr == nil {
			permit.state.Store(projectDemandAttachedUnused)
		} else {
			permit.state.Store(projectDemandRejectedUnused)
		}
	}
	// The handoff check runs only after verified publication and release of
	// both state locks. Settle an unused fresh attempt once the tuple is free.
	if newlyReserved && canceledBeforeHandoff && released {
		if cleanupErr := r.settleProjectDemand(context.WithoutCancel(ctx), result, projectDemandSettlement{
			AttemptID: result.AttemptID, Kind: projectDemandAbandonReserved,
		}); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}
	return result, err
}

func (r *Registry) dispatchProjectDemand(ctx context.Context, expected projectDemandReservation, launch projectDemandLaunch) (projectDemandReservation, error) {
	if expected.Phase != projectDemandReserved || !launch.valid() {
		return projectDemandReservation{}, errProjectDemandRegistryChanged
	}
	return r.advanceProjectDemand(ctx, expected, projectDemandDispatched, launch, nil)
}

// verify supplies the stopped-policy, original owner and exact listener proof
// for expected. It runs under the registry and trust locks and must not reenter
// either. A rejected or interrupted confirmation keeps the dispatched hold.
func (r *Registry) confirmProjectDemand(ctx context.Context, expected projectDemandReservation, verify func() error) (projectDemandReservation, error) {
	if expected.Phase != projectDemandDispatched || verify == nil {
		return projectDemandReservation{}, errProjectDemandRegistryChanged
	}
	return r.advanceProjectDemand(ctx, expected, projectDemandConfirmed, expected.Launch, verify)
}

func (r *Registry) advanceProjectDemand(ctx context.Context, expected projectDemandReservation, phase projectDemandPhase, launch projectDemandLaunch, verify func() error) (result projectDemandReservation, err error) {
	err = r.updateProjectDemandRegistry(ctx, expected.Definition, true, func(reg *Registry, file *projectDemandRegistryFile, alias string) error {
		index, err := file.matches(expected)
		if err != nil {
			return err
		}
		if err := checkProjectDemandOrdinaryConflicts(reg, expected.Definition, alias, expected.Port); err != nil {
			return err
		}
		if verify != nil {
			if err := verify(); err != nil {
				return err
			}
		}
		attempt := expected.projectDemandAttempt
		attempt.Phase, attempt.Launch = phase, launch
		file.Projects[index].Attempt = &attempt
		file.Projects[index].Published = file.Projects[index].Published || phase == projectDemandConfirmed
		result = projectDemandReservation{expected.Definition, attempt}
		return nil
	}, phase == projectDemandConfirmed)
	return result, err
}

func (r *Registry) settleProjectDemand(ctx context.Context, expected projectDemandReservation, proof projectDemandSettlement) error {
	return r.settleProjectDemandAttempt(ctx, expected, proof, nil)
}

func (r *Registry) settleProjectDemandAttempt(ctx context.Context, expected projectDemandReservation, proof projectDemandSettlement, permit *projectDemandReservationPermit) error {
	if proof.AttemptID != expected.AttemptID || proof.Launch != expected.Launch {
		return errProjectDemandRegistryChanged
	}
	switch proof.Kind {
	case projectDemandAbandonReserved:
		if expected.Phase != projectDemandReserved {
			return errProjectDemandRegistryChanged
		}
	case projectDemandNeverCreated:
		if expected.Phase != projectDemandDispatched {
			return errProjectDemandRegistryChanged
		}
	case projectDemandCreatorClosed:
		if expected.Phase != projectDemandDispatched && expected.Phase != projectDemandConfirmed {
			return errProjectDemandRegistryChanged
		}
	default:
		return errProjectDemandRegistryChanged
	}
	return r.updateProjectDemandRegistry(ctx, expected.Definition, false, func(_ *Registry, file *projectDemandRegistryFile, _ string) error {
		index, err := file.matches(expected)
		if err != nil && permit != nil && proof.Kind == projectDemandCreatorClosed && expected.Phase == projectDemandDispatched {
			// A verified confirmation changes only the attempt phase and
			// publication. Every other field must still match the dispatch.
			confirmed := expected
			confirmed.Phase = projectDemandConfirmed
			index, err = file.matches(confirmed)
		}
		if err != nil {
			return err
		}
		if permit != nil && !permit.state.CompareAndSwap(projectDemandDispatchClaimed, projectDemandPermitConsumed) &&
			!permit.state.CompareAndSwap(projectDemandConfirmationClaimed, projectDemandPermitConsumed) {
			return errProjectDemandRegistryChanged
		}
		if file.Projects[index].Published {
			file.Projects[index].Attempt = nil
			file.Projects[index].Runtime = nil
		} else {
			file.Projects = slices.Delete(file.Projects, index, index+1)
		}
		return nil
	}, false)
}

func (file *projectDemandRegistryFile) index(d projectDemandDefinition) int {
	return slices.IndexFunc(file.Projects, func(row projectDemandRecord) bool {
		return row.Definition.WorkspaceKey == d.WorkspaceKey && row.Definition.Language == d.Language
	})
}

func (file *projectDemandRegistryFile) matches(expected projectDemandReservation) (int, error) {
	i := file.index(expected.Definition)
	if i < 0 {
		return -1, errProjectDemandRegistryChanged
	}
	row := file.Projects[i]
	if row.Definition != expected.Definition || row.Attempt == nil || *row.Attempt != expected.projectDemandAttempt {
		return -1, errProjectDemandRegistryChanged
	}
	return i, nil
}

func checkProjectDemandOrdinaryConflicts(reg *Registry, d projectDemandDefinition, alias string, port int) error {
	project := projectDemandEnrollment{root: d.WorkspacePath, key: d.WorkspaceKey, alias: alias, selector: d.Selector, language: d.Language}
	if err := project.checkRegistry(reg); err != nil {
		return err
	}
	for _, row := range reg.Workspaces {
		if (row.WorkspaceKey == d.WorkspaceKey && row.Language == d.Language) ||
			strings.EqualFold(canonicalIntentTaskKey(row.TaskName), canonicalIntentTaskKey(d.TaskName)) ||
			(port != 0 && row.Port == port) {
			return errProjectDemandRegistryChanged
		}
	}
	return nil
}

func (r *Registry) updateProjectDemandRegistry(ctx context.Context, d projectDemandDefinition, requireTrust bool, update func(*Registry, *projectDemandRegistryFile, string) error, confirm bool) error {
	access := projectDemandRegistryAccess{requireTrust: requireTrust, fenceStop: confirm}
	_, _, err := r.withProjectDemandRegistry(ctx, d, access, func(reg *Registry, file *projectDemandRegistryFile, alias string) (bool, error) {
		err := update(reg, file, alias)
		return err == nil, err
	})
	return err
}

type projectDemandRegistryAccess struct {
	requireTrust bool
	fenceStop    bool
	bind         func() error
	handoff      func(context.Context) error
}

func (r *Registry) withProjectDemandRegistry(ctx context.Context, d projectDemandDefinition, access projectDemandRegistryAccess, update func(*Registry, *projectDemandRegistryFile, string) (bool, error)) (released, applied bool, err error) {
	if ctx == nil || r == nil || !filepath.IsAbs(r.path) || filepath.Clean(r.path) != r.path ||
		!filepath.IsAbs(d.WorkspacePath) || d.WorkspaceKey != WorkspaceKey(d.WorkspacePath) || !validProjectDemandLanguage(d.Language) {
		return false, false, errProjectDemandRegistryInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultReconcileTimeout)
	defer cancel()
	if access.requireTrust {
		if err := CheckProjectDemandTrust(d.WorkspacePath); err != nil {
			return false, false, err
		}
	}
	alias, err := lspRegistrationLeaseAlias(d.WorkspacePath)
	if err != nil {
		return false, false, err
	}
	lease, err := r.claimLSPRegistration(ctx, d.WorkspaceKey, alias, []string{d.Language})
	if err != nil {
		return false, false, err
	}
	defer func() {
		releaseAndJoinApplied(&err, func() error {
			releaseErr := lease.Release()
			released = releaseErr == nil
			return releaseErr
		}, "release project demand tuple lease", applied)
	}()
	mutate := func() (err error) {
		reg := NewRegistry(r.path)
		reg.SetAuditSink(r.auditSink)
		unlock, err := lockLSPRegistrationRegistry(ctx, reg)
		if err != nil {
			return err
		}
		defer func() { releaseAndJoinApplied(&err, unlock, "release project demand registry lock", applied) }()
		if access.requireTrust {
			if err := reg.Load(); err != nil {
				return err
			}
		}
		file, before, err := reg.readProjectDemandRegistry()
		if err != nil {
			return err
		}
		changed, err := update(reg, &file, alias)
		if err != nil {
			return err
		}
		if access.requireTrust {
			if err := verifyProjectBindingRoot(d.WorkspacePath, d.Selector); err != nil {
				return err
			}
		}
		if access.fenceStop {
			intentPath, pathErr := DefaultSupervisorIntentPathReadOnly()
			if pathErr != nil {
				return errors.Join(errProjectDemandIntent, pathErr)
			}
			// All other proof is complete. A busy writer must be allowed to
			// finish without waiting for intent while holding the registry.
			releaseIntent, lockErr := tryProjectDemandIntentLock(intentPath)
			if lockErr != nil {
				return lockErr
			}
			defer func() {
				releaseSupervisorIntentAndJoinApplied(&err, releaseIntent, "release project demand intent lock", applied)
			}()
			if err := ctx.Err(); err != nil {
				return err
			}
			intent, readErr := ReadSupervisorIntent(intentPath)
			if readErr != nil || intent == nil {
				return errors.Join(errProjectDemandIntent, readErr)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := CheckProjectDemandStop(intent.Stops, d.TaskName); err != nil {
				return err
			}
		}
		if access.bind != nil {
			return errors.Join(access.bind(), ctx.Err())
		}
		if !changed {
			return ctx.Err()
		}
		applied, err = reg.saveProjectDemandRegistry(ctx, file, before)
		return err
	}
	if access.requireTrust {
		err = WithTrustedProjectLaunch(ctx, d.WorkspacePath, mutate)
	} else {
		err = mutate()
	}
	if err != nil || access.handoff == nil {
		return false, applied, err
	}
	return false, applied, access.handoff(ctx)
}

// The sidecar is written by the registry owner while workspaces.yaml.lock
// is held. No independent sidecar lock participates in this transaction.
func (r *Registry) saveProjectDemandRegistry(ctx context.Context, file projectDemandRegistryFile, before []byte) (bool, error) {
	if err := file.validate(); err != nil {
		return false, err
	}
	raw, err := yaml.Marshal(file)
	if err != nil {
		return false, err
	}
	if int64(len(raw)) > maxWorkspaceRegistryFileBytes {
		return false, fmt.Errorf("%w: project demand registry exceeds the workspace registry read limit", errProjectDemandRegistryInvalid)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	writeErr := secureWriteStateFileWithOperatorOpt(r.projectDemandRegistryPath(), raw)
	after, readErr := r.readProjectDemandBytes()
	if readErr == nil && bytes.Equal(after, raw) {
		return true, writeErr
	}
	if writeErr != nil && readErr == nil && bytes.Equal(after, before) {
		return false, writeErr
	}
	return false, errors.Join(errProjectDemandWriteUnconfirmed, writeErr, readErr)
}
