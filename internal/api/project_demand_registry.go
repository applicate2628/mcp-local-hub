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

type projectDemandSettlementKind uint8

const (
	projectDemandAbandonReserved projectDemandSettlementKind = iota + 1
	projectDemandNeverCreated
	projectDemandCreatorClosed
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

func (r *Registry) reserveProjectDemand(ctx context.Context, root, selector, language string) (result projectDemandReservation, err error) {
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
	err = r.updateProjectDemandRegistry(ctx, definition, true, func(reg *Registry, file *projectDemandRegistryFile, alias string) error {
		if err := checkProjectDemandOrdinaryConflicts(reg, definition, alias, 0); err != nil {
			return err
		}
		index := file.index(definition)
		if index >= 0 {
			row := file.Projects[index]
			if row.Definition.Selector != selector || row.Definition.WorkspacePath != root || row.Attempt != nil {
				return errProjectDemandRegistryChanged
			}
			definition = row.Definition
		} else {
			entry := newEnsuredLSPRegistration(key, root, language, spec.Backend, 0)
			beginRegistrationRegistryRowChange(&entry, WorkspaceEntry{}, false)
			definition.RegistrationID = entry.LSPRegistrationID
			index = len(file.Projects)
			file.Projects = append(file.Projects, projectDemandRecord{Definition: definition})
		}
		port, err := AllocatePort(reg, *manifest.PortPool)
		if err != nil {
			return err
		}
		attempt := projectDemandAttempt{AttemptID: rand.Text(), Port: port, Phase: projectDemandReserved}
		file.Projects[index].Attempt = &attempt
		result = projectDemandReservation{definition, attempt}
		return nil
	})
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
	})
	return result, err
}

func (r *Registry) settleProjectDemand(ctx context.Context, expected projectDemandReservation, proof projectDemandSettlement) error {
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
		if err != nil {
			return err
		}
		if file.Projects[index].Published {
			file.Projects[index].Attempt = nil
		} else {
			file.Projects = slices.Delete(file.Projects, index, index+1)
		}
		return nil
	})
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

func (r *Registry) updateProjectDemandRegistry(ctx context.Context, d projectDemandDefinition, requireTrust bool, update func(*Registry, *projectDemandRegistryFile, string) error) (err error) {
	if ctx == nil || r == nil || !filepath.IsAbs(r.path) || filepath.Clean(r.path) != r.path ||
		!filepath.IsAbs(d.WorkspacePath) || d.WorkspaceKey != WorkspaceKey(d.WorkspacePath) || !validProjectDemandLanguage(d.Language) {
		return errProjectDemandRegistryInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultReconcileTimeout)
	defer cancel()
	if requireTrust {
		if err := CheckProjectDemandTrust(d.WorkspacePath); err != nil {
			return err
		}
	}
	alias, err := lspRegistrationLeaseAlias(d.WorkspacePath)
	if err != nil {
		return err
	}
	lease, err := r.claimLSPRegistration(ctx, d.WorkspaceKey, alias, []string{d.Language})
	if err != nil {
		return err
	}
	var applied bool
	defer func() { releaseAndJoinApplied(&err, lease.Release, "release project demand tuple lease", applied) }()
	mutate := func() (err error) {
		reg := NewRegistry(r.path)
		reg.SetAuditSink(r.auditSink)
		unlock, err := lockLSPRegistrationRegistry(ctx, reg)
		if err != nil {
			return err
		}
		defer func() { releaseAndJoinApplied(&err, unlock, "release project demand registry lock", applied) }()
		if requireTrust {
			if err := reg.Load(); err != nil {
				return err
			}
		}
		file, before, err := reg.readProjectDemandRegistry()
		if err != nil {
			return err
		}
		if err := update(reg, &file, alias); err != nil {
			return err
		}
		if requireTrust {
			if err := verifyProjectBindingRoot(d.WorkspacePath, d.Selector); err != nil {
				return err
			}
		}
		applied, err = reg.saveProjectDemandRegistry(ctx, file, before)
		return err
	}
	if requireTrust {
		return WithTrustedProjectLaunch(ctx, d.WorkspacePath, mutate)
	}
	return mutate()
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
