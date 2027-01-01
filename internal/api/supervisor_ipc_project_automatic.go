package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"
)

const (
	projectDemandAutoOpenCommand      = "project-demand-auto-open"
	projectDemandAutoJoinCommand      = "project-demand-auto-join"
	projectDemandAutoJoinBoundCommand = "project-demand-auto-join-bound"
)

// AutomaticProjectRequest either obtains a consumer of the current project or
// joins an operation to the exact consumer target on a separate connection.
// An empty ExpectedRegistrationID permits the first consumer acquisition.
type AutomaticProjectRequest struct {
	Project                ProjectDemandEnrollment
	ExpectedRegistrationID string
	Join                   *AutomaticProjectTarget
	Binding                *ProjectOperationBinding
}

// AutomaticProjectTarget is the registration and live consumer reference
// issued by the supervisor. Route echoes it when joining an operation.
type AutomaticProjectTarget struct {
	RegistrationID string `json:"registration_id"`
	Port           int    `json:"port"`
	ConsumerRef    string `json:"consumer_ref"`
	OperationRef   string `json:"operation_ref,omitempty"`
}

// AcquireAutomaticRouteProject acquires one automatic hold on one verified
// supervisor connection. Only a bound join returns an operation reference.
// The caller must release the hold even if later work fails. A failed or
// uncertain exchange is never replayed.
func AcquireAutomaticRouteProject(ctx context.Context, launch RouteAggregateLaunch, in AutomaticProjectRequest) (AutomaticProjectTarget, func(context.Context) error, error) {
	request, err := automaticProjectDemandRequest(in)
	if err != nil {
		return AutomaticProjectTarget{}, nil, err
	}
	conn, err := dialRouteProjectDemand(ctx, launch)
	if err != nil {
		return AutomaticProjectTarget{}, nil, err
	}
	return openAutomaticRouteProjectHold(ctx, conn, request, in)
}

func openAutomaticRouteProjectHold(ctx context.Context, conn net.Conn, request IPCRequest, in AutomaticProjectRequest) (AutomaticProjectTarget, func(context.Context) error, error) {
	// Share the workspace proxy's response window. The supervisor independently
	// decides whether the project has a current ready generation.
	descriptor := BuildSupervisorDaemonForLSP(WorkspaceEntry{Language: in.Project.Language}, "")
	var expectedJoin *AutomaticProjectTarget
	if request.Cmd == projectDemandAutoJoinBoundCommand {
		target, ok := request.Args["target"].(AutomaticProjectTarget)
		if !ok {
			return AutomaticProjectTarget{}, nil, errors.Join(errInvalidProjectDemandAck, conn.Close())
		}
		expectedJoin = &target
	}
	return openRouteProjectDemand(ctx, conn, request, descriptor, in.ExpectedRegistrationID, expectedJoin)
}

func automaticProjectDemandRequest(in AutomaticProjectRequest) (IPCRequest, error) {
	args, err := projectDemandLocatorArgs(in.Project)
	if err != nil {
		return IPCRequest{}, err
	}
	command := projectDemandAutoOpenCommand
	if in.Join == nil {
		if in.Binding != nil || in.ExpectedRegistrationID != strings.TrimSpace(in.ExpectedRegistrationID) {
			return IPCRequest{}, errors.New("project demand: invalid automatic registration expectation")
		}
		args["expected_registration_id"] = in.ExpectedRegistrationID
	} else {
		target := *in.Join
		if in.ExpectedRegistrationID != "" || !target.Valid() || target.OperationRef != "" {
			return IPCRequest{}, errors.New("project demand: invalid automatic join target")
		}
		command = projectDemandAutoJoinCommand
		args["target"] = target
		if in.Binding != nil {
			binding := *in.Binding
			if !binding.Valid() {
				return IPCRequest{}, errors.New("project demand: invalid operation binding")
			}
			command = projectDemandAutoJoinBoundCommand
			args["binding"] = binding
		}
	}
	return IPCRequest{Version: 1, ID: time.Now().UnixNano(), Cmd: command, Args: args}, nil
}

func readAutomaticProjectDemand(request projectDemandWireRequest) (ProjectDemandOpen, error) {
	var expectedID *string
	var rawTarget json.RawMessage
	var rawBinding json.RawMessage
	fields := map[string]any{"expected_registration_id": &expectedID}
	if request.Command != projectDemandAutoOpenCommand {
		fields = map[string]any{"target": &rawTarget}
	}
	if request.Command == projectDemandAutoJoinBoundCommand {
		fields["binding"] = &rawBinding
	}
	project, err := readProjectDemandLocator(request.Args, fields)
	if err != nil {
		return ProjectDemandOpen{}, err
	}
	in := AutomaticProjectRequest{Project: project}
	if request.Command == projectDemandAutoOpenCommand {
		if expectedID == nil || *expectedID != strings.TrimSpace(*expectedID) {
			return ProjectDemandOpen{}, errors.New("project demand: invalid automatic registration expectation")
		}
		in.ExpectedRegistrationID = *expectedID
	} else {
		var ok bool
		in.Join, ok = decodeAutomaticProjectTarget(rawTarget, false)
		if !ok {
			return ProjectDemandOpen{}, errors.New("project demand: invalid automatic join target")
		}
	}
	if request.Command == projectDemandAutoJoinBoundCommand {
		binding, ok := decodeProjectOperationBinding(rawBinding)
		if !ok {
			return ProjectDemandOpen{}, errors.New("project demand: invalid operation binding")
		}
		in.Binding = &binding
	}
	return ProjectDemandOpen{ID: request.ID, Automatic: &in}, nil
}

func decodeAutomaticProjectTarget(raw json.RawMessage, needOperationRef bool) (*AutomaticProjectTarget, bool) {
	var target AutomaticProjectTarget
	fields := map[string]any{
		"registration_id": &target.RegistrationID, "port": &target.Port, "consumer_ref": &target.ConsumerRef,
	}
	if needOperationRef {
		fields["operation_ref"] = &target.OperationRef
	}
	if !decodeRouteProjectDemandObject(raw, fields) || !target.Valid() || (needOperationRef && target.OperationRef == "") {
		return nil, false
	}
	return &target, true
}

// Valid reports whether the target has the required registration, port, and
// consumer reference fields. The supervisor verifies the live binding.
func (target AutomaticProjectTarget) Valid() bool {
	return target.RegistrationID != "" && target.RegistrationID == strings.TrimSpace(target.RegistrationID) &&
		target.Port > 0 && target.Port <= 65535 &&
		target.ConsumerRef != "" && target.ConsumerRef == strings.TrimSpace(target.ConsumerRef) &&
		(target.OperationRef == "" || validProjectOperationReference(target.OperationRef))
}
