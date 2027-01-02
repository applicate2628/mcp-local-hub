package api

import (
	"context"
	"path/filepath"
)

// ProjectProxyBootstrapV1 is the registry projection delivered to the original
// proxy on its authenticated Supervisor connection. It carries no launch or
// settlement permit.
type ProjectProxyBootstrapV1 struct {
	RegistryPath   string              `json:"registry_path"`
	Owner          SupervisorLockOwner `json:"owner"`
	CreatorID      uint64              `json:"creator_id"`
	TaskName       string              `json:"task_name"`
	Workspace      string              `json:"workspace"`
	Language       string              `json:"language"`
	Backend        string              `json:"backend"`
	Selector       string              `json:"selector"`
	RegistrationID string              `json:"registration_id"`
	AttemptID      string              `json:"attempt_id"`
	Port           int                 `json:"port"`
}

func (b ProjectProxyBootstrapV1) reservation(phase projectDemandPhase) projectDemandReservation {
	key := WorkspaceKey(b.Workspace)
	return projectDemandReservation{
		Definition: projectDemandDefinition{
			WorkspaceKey: key, WorkspacePath: b.Workspace, Selector: b.Selector, Language: b.Language,
			Backend: b.Backend, TaskName: LSPTaskNameForWorkspaceLanguage(key, b.Language), RegistrationID: b.RegistrationID,
		},
		projectDemandAttempt: projectDemandAttempt{
			AttemptID: b.AttemptID, Port: b.Port, Phase: phase,
			Launch: projectDemandLaunch{Owner: b.Owner, CreatorGeneration: b.CreatorID},
		},
	}
}

// Valid checks the immutable bootstrap shape. It does not establish peer or
// current registration authority.
func (b ProjectProxyBootstrapV1) Valid() bool {
	if !filepath.IsAbs(b.RegistryPath) || filepath.Clean(b.RegistryPath) != b.RegistryPath {
		return false
	}
	reservation := b.reservation(projectDemandDispatched)
	return b.TaskName == canonicalIntentTaskKey(reservation.Definition.TaskName) &&
		reservation.Definition.valid() && reservation.projectDemandAttempt.valid(false)
}

// ProjectProxyBootstrap projects the creator's exact original dispatch. The
// receiving proxy independently rechecks persisted ownership before binding.
func (r *Registry) ProjectProxyBootstrap(dispatched ProjectDemandReservation, owner SupervisorLockOwner, creatorID uint64) (ProjectProxyBootstrapV1, error) {
	permit := r.projectDemandDispatchPermit(dispatched, owner, creatorID)
	if permit == nil || permit.state.Load() != projectDemandDispatchClaimed {
		return ProjectProxyBootstrapV1{}, errProjectDemandRegistryChanged
	}
	d := dispatched.value.Definition
	bootstrap := ProjectProxyBootstrapV1{
		RegistryPath: r.path, Owner: owner, CreatorID: creatorID, TaskName: canonicalIntentTaskKey(d.TaskName),
		Workspace: d.WorkspacePath, Language: d.Language, Backend: d.Backend, Selector: d.Selector,
		RegistrationID: d.RegistrationID, AttemptID: dispatched.value.AttemptID, Port: dispatched.value.Port,
	}
	if !bootstrap.Valid() {
		return ProjectProxyBootstrapV1{}, errProjectDemandRegistration
	}
	return bootstrap, nil
}

// WithProjectProxyBind permits one Bind callback on the exact dispatched
// reservation under the tuple, trust, registry and Supervisor intent locks.
// The caller owns the socket and closes it on any error, including release
// errors. Bind must not reenter these owners or begin serving requests.
func (r *Registry) WithProjectProxyBind(ctx context.Context, b ProjectProxyBootstrapV1, bind func(WorkspaceEntry) error) error {
	if bind == nil {
		return errProjectDemandRegistration
	}
	return r.withProjectProxyReservation(ctx, b, projectDemandDispatched, bind)
}

// CheckProjectProxyReady validates the same published and confirmed attempt
// before the bound proxy serves a scoped request.
func (r *Registry) CheckProjectProxyReady(ctx context.Context, b ProjectProxyBootstrapV1) error {
	return r.withProjectProxyReservation(ctx, b, projectDemandConfirmed, nil)
}

func (r *Registry) withProjectProxyReservation(ctx context.Context, b ProjectProxyBootstrapV1, phase projectDemandPhase, bind func(WorkspaceEntry) error) error {
	access := projectDemandRegistryAccess{requireTrust: true, fenceStop: true}
	if bind != nil {
		access.bind = func() error { return bind(b.reservation(phase).workspaceEntry()) }
	}
	_, err := r.accessProjectProxyReservation(ctx, b, phase, access, nil)
	return err
}

func (r *Registry) accessProjectProxyReservation(ctx context.Context, b ProjectProxyBootstrapV1, phase projectDemandPhase, access projectDemandRegistryAccess, update func(*Registry, *projectDemandRegistryFile, int) (bool, error)) (bool, error) {
	if ctx == nil || r == nil || b.RegistryPath != r.path || !b.Valid() {
		return false, errProjectDemandRegistration
	}
	expected := b.reservation(phase)
	_, applied, err := r.withProjectDemandRegistry(ctx, expected.Definition, access, func(reg *Registry, file *projectDemandRegistryFile, alias string) (bool, error) {
		index, err := file.matches(expected)
		if err != nil {
			return false, err
		}
		if phase == projectDemandConfirmed && !file.Projects[index].Published {
			return false, errProjectDemandRegistryChanged
		}
		if access.requireTrust {
			if err := checkProjectDemandOrdinaryConflicts(reg, expected.Definition, alias, expected.Port); err != nil {
				return false, err
			}
		}
		if update == nil {
			return false, nil
		}
		return update(reg, file, index)
	})
	if err != nil {
		return applied, err
	}
	return applied, ctx.Err()
}
