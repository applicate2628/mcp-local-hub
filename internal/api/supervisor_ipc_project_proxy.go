package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const ProjectProxyLaunchEnv = "MCPHUB_PROJECT_PROXY_LAUNCH"

// ProjectProxyBootstrapMarker selects the private proxy bootstrap after Hello.
const ProjectProxyBootstrapMarker byte = 0x1c

const (
	projectProxyBootstrapCommand = "project-proxy-bootstrap"
	projectProxyBoundCommand     = "project-proxy-bound"
	projectProxyServeGranted     = "serve-granted"
)

type projectProxyServeGrant struct {
	State     string `json:"state"`
	CreatorID uint64 `json:"creator_id"`
	AttemptID string `json:"attempt_id"`
}

// ProjectProxyLaunchV1 is inherited from the original creator. Its fields
// select a candidate ticket. Supervisor authenticates the process separately.
type ProjectProxyLaunchV1 struct {
	Supervisor RouteAggregateLaunch `json:"supervisor"`
	TaskName   string               `json:"task_name"`
	CreatorID  uint64               `json:"creator_id"`
}

// Valid checks the selector's shape and its internal identity consistency.
func (l ProjectProxyLaunchV1) Valid() bool {
	supervisor := l.Supervisor
	peer := supervisor.Peer
	return l.CreatorID != 0 && validProjectProxyTask(l.TaskName) &&
		filepath.IsAbs(supervisor.StateDir) && filepath.Clean(supervisor.StateDir) == supervisor.StateDir &&
		filepath.IsAbs(peer.ImagePath) && filepath.Clean(peer.ImagePath) == peer.ImagePath &&
		ValidateSupervisorStatusServerIdentityV1(supervisor.Owner, peer, peer.UserSID, peer.SessionID, peer.ImagePath) == nil
}

func validProjectProxyTask(task string) bool {
	return len(task) > 1 && canonicalIntentTaskKey(task) == task && task == strings.TrimSpace(task) &&
		utf8.ValidString(task) && !strings.ContainsAny(task, "\x00\r\n")
}

// EncodeProjectProxyLaunch emits the selector consumed by the spawned proxy.
func EncodeProjectProxyLaunch(l ProjectProxyLaunchV1) (string, error) {
	if !l.Valid() {
		return "", errors.New("project proxy: invalid launch selector")
	}
	data, err := json.Marshal(l)
	return string(data), err
}

// DecodeProjectProxyLaunch accepts the creator's canonical JSON. It refuses
// unknown, duplicate and ambiguous fields in nested objects too.
func DecodeProjectProxyLaunch(raw string) (ProjectProxyLaunchV1, error) {
	var launch ProjectProxyLaunchV1
	if json.Unmarshal([]byte(raw), &launch) == nil {
		if canonical, err := EncodeProjectProxyLaunch(launch); err == nil && canonical == raw {
			return launch, nil
		}
	}
	return ProjectProxyLaunchV1{}, errors.New("project proxy: invalid launch selector")
}

// BootstrapProjectProxy performs one handoff through the verified Supervisor.
// bind must return after releasing its registry guards. The caller may serve
// only after this exchange returns nil and must close any listener on error.
func BootstrapProjectProxy(ctx context.Context, l ProjectProxyLaunchV1, bind func(ProjectProxyBootstrapV1) error) error {
	if ctx == nil || bind == nil || !l.Valid() {
		return errors.New("project proxy: launch selector, context and bind required")
	}
	conn, err := dialRouteProjectDemand(ctx, l.Supervisor)
	if err != nil {
		return fmt.Errorf("project proxy: verify supervisor: %w", err)
	}
	return exchangeProjectProxyBootstrap(ctx, conn, l, bind)
}

func exchangeProjectProxyBootstrap(ctx context.Context, conn net.Conn, l ProjectProxyLaunchV1, bind func(ProjectProxyBootstrapV1) error) (retErr error) {
	defer func() { retErr = errors.Join(retErr, conn.Close()) }()
	exchange, cancel := context.WithTimeout(ctx, SupervisorAggregateStatusTimeout)
	defer cancel()
	return withRouteProjectDemandDeadline(exchange, conn, func() error {
		request := IPCRequest{
			Version: 1, ID: time.Now().UnixNano(), Cmd: projectProxyBootstrapCommand,
			Args: map[string]any{"task_name": l.TaskName, "creator_id": l.CreatorID},
		}
		if err := writeSupervisorIPCRequest(conn, request, ProjectProxyBootstrapMarker); err != nil {
			return fmt.Errorf("project proxy: send bootstrap request: %w", err)
		}
		result, err := readCorrelatedProjectIPCResult(conn, request.ID, false)
		if err != nil {
			return fmt.Errorf("project proxy: bootstrap response: %w", err)
		}
		bootstrap, err := decodeProjectProxyBootstrap(result)
		if err != nil {
			return err
		}
		if bootstrap.Owner != l.Supervisor.Owner || bootstrap.TaskName != l.TaskName || bootstrap.CreatorID != l.CreatorID {
			return errors.New("project proxy: bootstrap does not match launch selector")
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		if err := bind(bootstrap); err != nil {
			return fmt.Errorf("project proxy: bind: %w", err)
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		bound := IPCRequest{Version: 1, ID: request.ID, Cmd: projectProxyBoundCommand}
		if err := writeSupervisorIPCRequest(conn, bound); err != nil {
			return fmt.Errorf("project proxy: send bound notification: %w", err)
		}
		result, err = readCorrelatedProjectIPCResult(conn, request.ID, false)
		if err != nil {
			return fmt.Errorf("project proxy: serve grant: %w", err)
		}
		var grant projectProxyServeGrant
		if !decodeRouteProjectDemandObject(result, map[string]any{
			"state": &grant.State, "creator_id": &grant.CreatorID, "attempt_id": &grant.AttemptID,
		}) || grant.State != projectProxyServeGranted || grant.CreatorID != bootstrap.CreatorID || grant.AttemptID != bootstrap.AttemptID {
			return errors.New("project proxy: invalid serve grant")
		}
		return nil
	})
}

func decodeProjectProxyBootstrap(result json.RawMessage) (ProjectProxyBootstrapV1, error) {
	var b ProjectProxyBootstrapV1
	var owner json.RawMessage
	if !decodeRouteProjectDemandObject(result, map[string]any{
		"registry_path": &b.RegistryPath, "owner": &owner, "creator_id": &b.CreatorID,
		"task_name": &b.TaskName, "workspace": &b.Workspace, "language": &b.Language,
		"backend": &b.Backend, "selector": &b.Selector, "registration_id": &b.RegistrationID,
		"attempt_id": &b.AttemptID, "port": &b.Port,
	}) || !decodeRouteProjectDemandObject(owner, map[string]any{
		"pid": &b.Owner.PID, "started_at": &b.Owner.StartedAt,
	}) || !b.Valid() {
		return ProjectProxyBootstrapV1{}, errors.New("project proxy: invalid bootstrap payload")
	}
	return b, nil
}

// ServeProjectProxyBootstrap consumes the mode's request after its marker.
// authorize must prove the native peer owns the exact ticket before returning
// bootstrap data. verifyBound rechecks that ownership after the correlated
// bound notification and before the serve grant. The caller owns the socket.
func ServeProjectProxyBootstrap(ctx context.Context, conn net.Conn, authorize func(task string, creatorID uint64) (ProjectProxyBootstrapV1, error), verifyBound func() error) error {
	if ctx == nil || conn == nil || authorize == nil || verifyBound == nil {
		return errors.New("project proxy: connection, context and both authorization checks required")
	}
	exchange, cancel := context.WithTimeout(ctx, SupervisorAggregateStatusTimeout)
	defer cancel()
	return withRouteProjectDemandDeadline(exchange, conn, func() error {
		request, err := readRouteProjectDemandRequest(conn, SupervisorIPCResponseMaxBytes)
		if err != nil {
			return fmt.Errorf("project proxy: bootstrap request: %w", err)
		}
		var task string
		var creatorID uint64
		if request.Command != projectProxyBootstrapCommand || !decodeRouteProjectDemandObject(request.Args, map[string]any{
			"task_name": &task, "creator_id": &creatorID,
		}) || !validProjectProxyTask(task) || creatorID == 0 {
			return errors.New("project proxy: invalid bootstrap request")
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		bootstrap, err := authorize(task, creatorID)
		if err != nil {
			return fmt.Errorf("project proxy: bootstrap authorization: %w", err)
		}
		if !bootstrap.Valid() || bootstrap.TaskName != task || bootstrap.CreatorID != creatorID {
			return errors.New("project proxy: authorization returned a different bootstrap")
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		if err := json.NewEncoder(conn).Encode(IPCResponse{ID: request.ID, OK: true, Final: true, Result: bootstrap}); err != nil {
			return fmt.Errorf("project proxy: send bootstrap response: %w", err)
		}
		const boundLimit = len(`{"version":1,"id":9223372036854775807,"cmd":""}`) + len(projectProxyBoundCommand) + 1
		bound, err := readRouteProjectDemandRequest(conn, boundLimit)
		if err != nil {
			return fmt.Errorf("project proxy: bound notification: %w", err)
		}
		if bound.ID != request.ID || bound.Command != projectProxyBoundCommand || len(bound.Args) != 0 {
			return errors.New("project proxy: invalid bound notification")
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		if err := verifyBound(); err != nil {
			return fmt.Errorf("project proxy: verify bound peer: %w", err)
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		grant := projectProxyServeGrant{State: projectProxyServeGranted, CreatorID: bootstrap.CreatorID, AttemptID: bootstrap.AttemptID}
		if err := json.NewEncoder(conn).Encode(IPCResponse{ID: request.ID, OK: true, Final: true, Result: grant}); err != nil {
			return fmt.Errorf("project proxy: send serve grant: %w", err)
		}
		return nil
	})
}
