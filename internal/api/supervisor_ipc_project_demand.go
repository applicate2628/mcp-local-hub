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
)

// RouteProjectDemandMarker selects the private Route-only mode after Hello.
const RouteProjectDemandMarker byte = 0x1d

const (
	projectDemandOpenCommand    = "project-demand-open"
	projectDemandReleaseCommand = "project-demand-release"
)

// ProjectDemandOpen carries the exact registration expected by Route.
// The supervisor compares ExpectedPort to its own resolved registration.
type ProjectDemandOpen struct {
	ID             int64
	Selector       string
	Language       string
	RegistrationID string
	Consumer       bool
	ExpectedPort   int
}

// ProjectDemandAck is the result of a final ready or released response.
type ProjectDemandAck struct {
	State string `json:"state"`
}

type projectDemandOpenArgs struct {
	Selector       string `json:"selector"`
	Language       string `json:"language"`
	RegistrationID string `json:"registration_id"`
	Consumer       *bool  `json:"consumer"`
	ExpectedPort   int    `json:"expected_port"`
}

type projectDemandWireRequest struct {
	Version int                    `json:"version"`
	ID      int64                  `json:"id"`
	Command string                 `json:"cmd"`
	Args    *projectDemandOpenArgs `json:"args"`
}

// ReadRouteProjectDemandOpen reads one frame after native Route admission.
func ReadRouteProjectDemandOpen(r io.Reader) (ProjectDemandOpen, error) {
	request, err := readRouteProjectDemandRequest(r, projectDemandOpenCommand)
	if err != nil {
		return ProjectDemandOpen{}, err
	}
	args := request.Args
	if args == nil || args.Consumer == nil || !validProjectBindingSelector(args.Selector) ||
		!validProjectDemandLanguage(args.Language) || args.RegistrationID == "" ||
		args.RegistrationID != strings.TrimSpace(args.RegistrationID) || args.ExpectedPort < 1 || args.ExpectedPort > 65535 {
		return ProjectDemandOpen{}, errors.New("project demand: incomplete or invalid registration binding")
	}
	return ProjectDemandOpen{
		ID: request.ID, Selector: args.Selector, Language: args.Language,
		RegistrationID: args.RegistrationID, Consumer: *args.Consumer, ExpectedPort: args.ExpectedPort,
	}, nil
}

// ReadRouteProjectDemandRelease reads a release for the hold on this connection.
func ReadRouteProjectDemandRelease(r io.Reader, id int64) error {
	request, err := readRouteProjectDemandRequest(r, projectDemandReleaseCommand)
	if err != nil {
		return err
	}
	if request.ID != id || request.Args != nil {
		return errors.New("project demand: invalid release for this hold")
	}
	return nil
}

func readRouteProjectDemandRequest(r io.Reader, command string) (projectDemandWireRequest, error) {
	// Use the established supervisor frame budget. The registration and language
	// owners do not impose separate wire lengths on their identifiers.
	limit := SupervisorIPCResponseMaxBytes
	if command == projectDemandReleaseCommand {
		// Release is a canonical v1 command with no arguments. Size for the
		// full int64 ID and LF; do not keep a full status buffer per session.
		limit = len(`{"version":1,"id":9223372036854775807,"cmd":""}`) + len(command) + 1
	}
	line, err := readSupervisorIPCLine(r, limit)
	if err != nil {
		return projectDemandWireRequest{}, err
	}
	var request projectDemandWireRequest
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return projectDemandWireRequest{}, fmt.Errorf("project demand: decode request: %w", err)
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF || request.Version != 1 || request.ID <= 0 || request.Command != command {
		return projectDemandWireRequest{}, errors.New("project demand: invalid v1 request")
	}
	return request, nil
}

// AcquireRouteProjectDemand acquires one hold on one verified supervisor
// connection. ctx governs opening. On success the caller owns the hold and
// must call its release function with a cleanup context, including on error.
// A failed or uncertain exchange closes the connection and is never replayed.
func AcquireRouteProjectDemand(ctx context.Context, launch RouteAggregateLaunch, row WorkspaceEntry, consumer bool) (release func(context.Context) error, retErr error) {
	if ctx == nil || !filepath.IsAbs(launch.StateDir) || filepath.Clean(launch.StateDir) != launch.StateDir {
		return nil, errors.New("project demand: original supervisor launch and context required")
	}
	if err := validateSupervisorControlPeerExpectation(launch.Owner, launch.Peer); err != nil {
		return nil, err
	}
	descriptor, ok := projectDemandDescriptorForRow(row, "")
	if !ok {
		return nil, errProjectDemandRegistration
	}
	controlCtx, cancelControl := context.WithTimeout(ctx, SupervisorAggregateStatusTimeout)
	defer cancelControl()
	conn, err := dialSupervisorIPC(controlCtx, SupervisorIPCAddress(launch.StateDir))
	if err != nil {
		return nil, fmt.Errorf("project demand: dial supervisor: %w", errors.Join(controlCtx.Err(), err))
	}
	defer func() {
		if release == nil {
			retErr = errors.Join(retErr, conn.Close())
		}
	}()
	if err := withRouteProjectDemandDeadline(controlCtx, conn, func() error {
		if err := ValidateSupervisorControlPeerConnectionV1(conn, launch.Owner, launch.Peer); err != nil {
			return err
		}
		return validateSupervisorIPCHello(conn, launch.Owner)
	}); err != nil {
		return nil, fmt.Errorf("project demand: verify supervisor: %w", err)
	}
	cancelControl()

	request := IPCRequest{
		Version: 1, ID: time.Now().UnixNano(), Cmd: projectDemandOpenCommand,
		Args: map[string]any{
			"selector": row.ProjectSelector, "language": row.Language,
			"registration_id": row.LSPRegistrationID, "consumer": consumer, "expected_port": row.Port,
		},
	}
	startup := time.Duration(EffectiveStartupBindDeadlineSeconds(descriptor)) * time.Second
	openCtx, cancelOpen := context.WithTimeout(ctx, startup+SupervisorAggregateStatusTimeout)
	defer cancelOpen()
	if err := withRouteProjectDemandDeadline(openCtx, conn, func() error {
		return exchangeRouteProjectDemand(conn, request, "ready", RouteProjectDemandMarker)
	}); err != nil {
		return nil, fmt.Errorf("project demand: open: %w", err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("project demand: clear open deadline: %w", err)
	}
	if err := openCtx.Err(); err != nil {
		return nil, err
	}
	return routeProjectDemandRelease(conn, request.ID), nil
}

func routeProjectDemandRelease(conn net.Conn, id int64) func(context.Context) error {
	var once sync.Once
	var releaseErr error
	return func(ctx context.Context) error {
		once.Do(func() {
			defer func() { releaseErr = errors.Join(releaseErr, conn.Close()) }()
			if ctx == nil {
				releaseErr = errors.New("project demand: release context required")
				return
			}
			releaseCtx, cancel := context.WithTimeout(ctx, DefaultReconcileTimeout+SupervisorAggregateStatusTimeout)
			defer cancel()
			request := IPCRequest{Version: 1, ID: id, Cmd: projectDemandReleaseCommand}
			if err := withRouteProjectDemandDeadline(releaseCtx, conn, func() error {
				return exchangeRouteProjectDemand(conn, request, "released")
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

func exchangeRouteProjectDemand(conn net.Conn, request IPCRequest, state string, prefix ...byte) error {
	if err := writeSupervisorIPCRequest(conn, request, prefix...); err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	response, err := readSupervisorIPCResponse(conn)
	if err != nil {
		return fmt.Errorf("read acknowledgement: %w", err)
	}
	if !response.OK && response.Final && response.Error != nil &&
		(response.ID == request.ID || (response.ID == 0 && request.Cmd == projectDemandOpenCommand)) {
		return response.Error
	}
	var ack ProjectDemandAck
	if response.ID != request.ID || !response.OK || !response.Final || response.Error != nil ||
		json.Unmarshal(response.Result, &ack) != nil || ack.State != state {
		return errors.New("invalid project demand acknowledgement")
	}
	return nil
}
