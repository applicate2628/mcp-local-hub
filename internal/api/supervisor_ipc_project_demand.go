package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcp-local-hub/internal/projectcontext"
)

// RouteProjectDemandMarker selects the private Route-only mode after Hello.
const RouteProjectDemandMarker byte = 0x1d

const (
	projectDemandOpenCommand    = "project-demand-open"
	projectDemandEnrollCommand  = "project-demand-enroll"
	projectDemandReleaseCommand = "project-demand-release"
)

// ProjectDemandEnrollment identifies a candidate for first-use registration.
// The supervisor owns filesystem identity, trust, registration and launch.
type ProjectDemandEnrollment struct {
	Directory string
	Selector  string
	Language  string
}

// ProjectDemandOpen carries one of an explicit binding, a first-use enrollment,
// or an automatic request. The supervisor owns the resolved registration.
type ProjectDemandOpen struct {
	ID             int64
	Selector       string
	Language       string
	RegistrationID string
	Consumer       bool
	ExpectedPort   int
	Enrollment     *ProjectDemandEnrollment
	Automatic      *AutomaticProjectRequest
}

// ProjectDemandAck is the result of a final ready or released response.
type ProjectDemandAck struct {
	State  string                  `json:"state"`
	Target *AutomaticProjectTarget `json:"target,omitempty"`
}

type projectDemandWireRequest struct {
	Version int
	ID      int64
	Command string
	Args    json.RawMessage
}

// ReadRouteProjectDemandOpen reads one frame after native Route admission.
func ReadRouteProjectDemandOpen(r io.Reader) (ProjectDemandOpen, error) {
	request, err := readRouteProjectDemandRequest(r, SupervisorIPCResponseMaxBytes)
	if err != nil {
		return ProjectDemandOpen{}, err
	}
	switch request.Command {
	case projectDemandOpenCommand:
		return readBoundProjectDemand(request)
	case projectDemandEnrollCommand:
		return readProjectDemandEnrollment(request)
	case projectDemandAutoOpenCommand, projectDemandAutoJoinCommand, projectDemandAutoJoinBoundCommand:
		return readAutomaticProjectDemand(request)
	default:
		return ProjectDemandOpen{}, errors.New("project demand: invalid open command")
	}
}

func readBoundProjectDemand(request projectDemandWireRequest) (ProjectDemandOpen, error) {
	open := ProjectDemandOpen{ID: request.ID}
	var consumer *bool
	if !decodeRouteProjectDemandObject(request.Args, map[string]any{
		"selector": &open.Selector, "language": &open.Language, "registration_id": &open.RegistrationID,
		"consumer": &consumer, "expected_port": &open.ExpectedPort,
	}) || consumer == nil || !validProjectBindingSelector(open.Selector) || !validProjectDemandLanguage(open.Language) ||
		open.RegistrationID == "" || open.RegistrationID != strings.TrimSpace(open.RegistrationID) ||
		open.ExpectedPort < 1 || open.ExpectedPort > 65535 {
		return ProjectDemandOpen{}, errors.New("project demand: incomplete or invalid registration binding")
	}
	open.Consumer = *consumer
	return open, nil
}

func readProjectDemandEnrollment(request projectDemandWireRequest) (ProjectDemandOpen, error) {
	in, err := readProjectDemandLocator(request.Args, make(map[string]any, 3))
	if err != nil {
		return ProjectDemandOpen{}, err
	}
	return ProjectDemandOpen{ID: request.ID, Enrollment: &in}, nil
}

func readProjectDemandLocator(raw json.RawMessage, fields map[string]any) (ProjectDemandEnrollment, error) {
	var in ProjectDemandEnrollment
	var directory string
	fields["directory"] = &directory
	fields["selector"] = &in.Selector
	fields["language"] = &in.Language
	if !decodeRouteProjectDemandObject(raw, fields) || !validProjectBindingSelector(in.Selector) || !validProjectDemandLanguage(in.Language) {
		return ProjectDemandEnrollment{}, errors.New("project demand: invalid enrollment selection")
	}
	var err error
	in.Directory, err = projectcontext.Decode(directory)
	if err != nil {
		return ProjectDemandEnrollment{}, errors.New("project demand: invalid enrollment directory")
	}
	return in, nil
}

// ReadRouteProjectDemandRelease reads a release for the hold on this connection.
func ReadRouteProjectDemandRelease(r io.Reader, id int64) error {
	// Release is a canonical v1 command with no arguments. Size for the
	// full int64 ID and LF; do not keep a full status buffer per session.
	const limit = len(`{"version":1,"id":9223372036854775807,"cmd":""}`) + len(projectDemandReleaseCommand) + 1
	request, err := readRouteProjectDemandRequest(r, limit)
	if err != nil {
		return err
	}
	if request.Command != projectDemandReleaseCommand || request.ID != id ||
		(len(request.Args) != 0 && string(request.Args) != "null") {
		return errors.New("project demand: invalid release for this hold")
	}
	return nil
}

func readRouteProjectDemandRequest(r io.Reader, limit int) (projectDemandWireRequest, error) {
	line, err := readSupervisorIPCLine(r, limit)
	if err != nil {
		return projectDemandWireRequest{}, err
	}
	var request projectDemandWireRequest
	if !decodeRouteProjectDemandObject(line, map[string]any{
		"version": &request.Version, "id": &request.ID, "cmd": &request.Command, "args": &request.Args,
	}) || request.Version != 1 || request.ID <= 0 {
		return projectDemandWireRequest{}, errors.New("project demand: invalid v1 request")
	}
	return request, nil
}

// Read exact field names once each. Callers validate the required values.
// JSON decoder diagnostics may contain caller data, so expose a verdict only.
func decodeRouteProjectDemandObject(raw []byte, fields map[string]any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return false
		}
		dest, allowed := fields[name]
		if !allowed || decoder.Decode(dest) != nil {
			return false
		}
		delete(fields, name)
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return false
	}
	_, err = decoder.Token()
	return err == io.EOF
}

// AcquireRouteProjectDemand acquires one hold on one verified supervisor
// connection. ctx governs opening. On success the caller owns the hold and
// must call its release function with a cleanup context, including on error.
// A failed or uncertain exchange closes the connection and is never replayed.
func AcquireRouteProjectDemand(ctx context.Context, launch RouteAggregateLaunch, row WorkspaceEntry, consumer bool) (func(context.Context) error, error) {
	descriptor, ok := projectDemandDescriptorForRow(row, "")
	if !ok {
		return nil, errProjectDemandRegistration
	}
	request := IPCRequest{
		Version: 1, ID: time.Now().UnixNano(), Cmd: projectDemandOpenCommand,
		Args: map[string]any{
			"selector": row.ProjectSelector, "language": row.Language,
			"registration_id": row.LSPRegistrationID, "consumer": consumer, "expected_port": row.Port,
		},
	}
	return acquireRouteProjectDemand(ctx, launch, request, descriptor)
}

// AcquireRouteProjectEnrollment acquires one transient hold for a first-use
// operation. Its release function owns the same verified connection as open.
func AcquireRouteProjectEnrollment(ctx context.Context, launch RouteAggregateLaunch, in ProjectDemandEnrollment) (func(context.Context) error, error) {
	request, err := routeProjectDemandEnrollmentRequest(in)
	if err != nil {
		return nil, err
	}
	// Reuse the workspace proxy's startup policy. Only the supervisor decides
	// the actual registration and descriptor for the selected directory.
	descriptor := BuildSupervisorDaemonForLSP(WorkspaceEntry{Language: in.Language}, "")
	return acquireRouteProjectDemand(ctx, launch, request, descriptor)
}

func routeProjectDemandEnrollmentRequest(in ProjectDemandEnrollment) (IPCRequest, error) {
	args, err := projectDemandLocatorArgs(in)
	if err != nil {
		return IPCRequest{}, err
	}
	return IPCRequest{Version: 1, ID: time.Now().UnixNano(), Cmd: projectDemandEnrollCommand, Args: args}, nil
}

func projectDemandLocatorArgs(in ProjectDemandEnrollment) (map[string]any, error) {
	if !validProjectBindingSelector(in.Selector) || !validProjectDemandLanguage(in.Language) {
		return nil, errors.New("project demand: invalid enrollment selection")
	}
	directory, err := projectcontext.Encode(in.Directory)
	if err != nil {
		return nil, errors.New("project demand: invalid enrollment directory")
	}
	return map[string]any{"directory": directory, "selector": in.Selector, "language": in.Language}, nil
}

func acquireRouteProjectDemand(ctx context.Context, launch RouteAggregateLaunch, request IPCRequest, descriptor SupervisorDaemon) (func(context.Context) error, error) {
	conn, err := dialRouteProjectDemand(ctx, launch)
	if err != nil {
		return nil, err
	}
	return openRouteProjectDemandHold(ctx, conn, request, descriptor)
}

func dialRouteProjectDemand(ctx context.Context, launch RouteAggregateLaunch) (net.Conn, error) {
	if ctx == nil || !filepath.IsAbs(launch.StateDir) || filepath.Clean(launch.StateDir) != launch.StateDir {
		return nil, errors.New("project demand: original supervisor launch and context required")
	}
	if err := validateSupervisorControlPeerExpectation(launch.Owner, launch.Peer); err != nil {
		return nil, err
	}
	controlCtx, cancelControl := context.WithTimeout(ctx, SupervisorAggregateStatusTimeout)
	defer cancelControl()
	conn, err := dialSupervisorIPC(controlCtx, SupervisorIPCAddress(launch.StateDir))
	if err != nil {
		return nil, fmt.Errorf("project demand: dial supervisor: %w", errors.Join(controlCtx.Err(), err))
	}
	if err := withRouteProjectDemandDeadline(controlCtx, conn, func() error {
		if err := ValidateSupervisorControlPeerConnectionV1(conn, launch.Owner, launch.Peer); err != nil {
			return err
		}
		return validateSupervisorIPCHello(conn, launch.Owner)
	}); err != nil {
		return nil, errors.Join(fmt.Errorf("project demand: verify supervisor: %w", err), conn.Close())
	}
	return conn, nil
}

func openRouteProjectDemandHold(ctx context.Context, conn net.Conn, request IPCRequest, descriptor SupervisorDaemon) (func(context.Context) error, error) {
	_, release, err := openRouteProjectDemand(ctx, conn, request, descriptor, "", nil)
	return release, err
}

// Takes ownership of the verified connection and hands it to release on success.
func openRouteProjectDemand(ctx context.Context, conn net.Conn, request IPCRequest, descriptor SupervisorDaemon, expectedRegistrationID string, expectedJoin *AutomaticProjectTarget) (target AutomaticProjectTarget, release func(context.Context) error, retErr error) {
	defer func() {
		if release == nil {
			retErr = errors.Join(retErr, conn.Close())
		}
	}()
	startup := time.Duration(EffectiveStartupBindDeadlineSeconds(descriptor)) * time.Second
	openCtx, cancelOpen := context.WithTimeout(ctx, startup+SupervisorAggregateStatusTimeout)
	defer cancelOpen()
	var ack ProjectDemandAck
	if err := withRouteProjectDemandDeadline(openCtx, conn, func() error {
		var exchangeErr error
		ack, exchangeErr = exchangeRouteProjectDemand(conn, request, "ready", RouteProjectDemandMarker)
		return exchangeErr
	}); err != nil {
		return AutomaticProjectTarget{}, nil, fmt.Errorf("project demand: open: %w", err)
	}
	if ack.Target != nil {
		if expectedRegistrationID != "" && ack.Target.RegistrationID != expectedRegistrationID {
			return AutomaticProjectTarget{}, nil, errors.New("project demand: automatic registration changed")
		}
		target = *ack.Target
	}
	if expectedJoin != nil {
		echo := target
		echo.OperationRef = ""
		if echo != *expectedJoin {
			return AutomaticProjectTarget{}, nil, errInvalidProjectDemandAck
		}
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return AutomaticProjectTarget{}, nil, fmt.Errorf("project demand: clear open deadline: %w", err)
	}
	if err := openCtx.Err(); err != nil {
		return AutomaticProjectTarget{}, nil, err
	}
	var lifetime context.Context
	if expectedJoin != nil {
		lifetime = ctx
	}
	return target, routeProjectDemandReleaseWithLifetime(conn, request.ID, lifetime), nil
}

func routeProjectDemandRelease(conn net.Conn, id int64) func(context.Context) error {
	return routeProjectDemandReleaseWithLifetime(conn, id, nil)
}

func routeProjectDemandReleaseWithLifetime(conn net.Conn, id int64, lifetime context.Context) func(context.Context) error {
	closeConn := sync.OnceValue(conn.Close)
	var stop func() bool
	if lifetime != nil {
		stop = context.AfterFunc(lifetime, func() { _ = closeConn() })
	}
	var once sync.Once
	var releaseErr error
	return func(ctx context.Context) error {
		once.Do(func() {
			if stop != nil && !stop() {
				releaseErr = closeConn()
				return
			}
			defer func() { releaseErr = errors.Join(releaseErr, closeConn()) }()
			if ctx == nil {
				releaseErr = errors.New("project demand: release context required")
				return
			}
			releaseCtx, cancel := context.WithTimeout(ctx, DefaultReconcileTimeout+SupervisorAggregateStatusTimeout)
			defer cancel()
			request := IPCRequest{Version: 1, ID: id, Cmd: projectDemandReleaseCommand}
			if err := withRouteProjectDemandDeadline(releaseCtx, conn, func() error {
				_, err := exchangeRouteProjectDemand(conn, request, "released")
				return err
			}); err != nil {
				releaseErr = fmt.Errorf("project demand: release: %w", err)
			}
		})
		return releaseErr
	}
}

func withRouteProjectDemandDeadline(ctx context.Context, conn net.Conn, exchange func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = conn.SetDeadline(time.Now())
	})
	err := exchange()
	if !stop() {
		<-done
	}
	return errors.Join(ctx.Err(), err)
}

func exchangeRouteProjectDemand(conn net.Conn, request IPCRequest, state string, prefix ...byte) (ProjectDemandAck, error) {
	if err := writeSupervisorIPCRequest(conn, request, prefix...); err != nil {
		return ProjectDemandAck{}, fmt.Errorf("send request: %w", err)
	}
	result, err := readCorrelatedProjectIPCResult(conn, request.ID, request.Cmd != projectDemandReleaseCommand)
	if err != nil {
		return ProjectDemandAck{}, err
	}
	return decodeProjectDemandAck(result, request.Cmd, state)
}

func readCorrelatedProjectIPCResult(conn net.Conn, id int64, allowPreAdmissionError bool) (json.RawMessage, error) {
	line, err := readSupervisorIPCLine(conn, SupervisorIPCResponseMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("read acknowledgement: %w", err)
	}
	var response supervisorIPCRawResponse
	var responseID *int64
	if !decodeRouteProjectDemandObject(line, map[string]any{
		"id": &responseID, "ok": &response.OK, "final": &response.Final,
		"result": &response.Result, "error": &response.Error,
	}) || responseID == nil {
		return nil, errInvalidProjectDemandAck
	}
	if !response.OK && response.Final && response.Error != nil && len(response.Result) == 0 &&
		(*responseID == id || (*responseID == 0 && allowPreAdmissionError)) {
		return nil, response.Error
	}
	if *responseID != id || !response.OK || !response.Final || response.Error != nil {
		return nil, errInvalidProjectDemandAck
	}
	return response.Result, nil
}

var errInvalidProjectDemandAck = errors.New("invalid project demand acknowledgement")

func decodeProjectDemandAck(result json.RawMessage, command, state string) (ProjectDemandAck, error) {
	var ack ProjectDemandAck
	var rawTarget json.RawMessage
	if !decodeRouteProjectDemandObject(result, map[string]any{"state": &ack.State, "target": &rawTarget}) || ack.State != state {
		return ProjectDemandAck{}, errInvalidProjectDemandAck
	}
	if (command == projectDemandAutoOpenCommand || command == projectDemandAutoJoinBoundCommand) && state == "ready" {
		var ok bool
		ack.Target, ok = decodeAutomaticProjectTarget(rawTarget, command == projectDemandAutoJoinBoundCommand)
		if !ok {
			return ProjectDemandAck{}, errInvalidProjectDemandAck
		}
	} else if len(rawTarget) != 0 {
		return ProjectDemandAck{}, errInvalidProjectDemandAck
	}
	return ack, nil
}
