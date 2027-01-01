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
	projectProxyBootstrapCommand       = "project-proxy-bootstrap"
	projectProxyBoundCommand           = "project-proxy-bound"
	projectProxyOrdinaryConfirmCommand = "project-proxy-confirm-ordinary"
	projectProxyServeGranted           = "serve-granted"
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

// OrdinaryLSPProxyProofV1 is the read-only association returned for an
// ordinary proxy whose original retained creator the Supervisor verified.
// Startup still rechecks the current registration and physical project.
type OrdinaryLSPProxyProofV1 struct {
	RegistryPath   string              `json:"registry_path"`
	Owner          SupervisorLockOwner `json:"owner"`
	CreatorID      uint64              `json:"creator_id"`
	TaskName       string              `json:"task_name"`
	Workspace      string              `json:"workspace"`
	WorkspaceKey   string              `json:"workspace_key"`
	Language       string              `json:"language"`
	Selector       string              `json:"selector"`
	RegistrationID string              `json:"registration_id"`
	Port           int                 `json:"port"`
	ProxyPID       int                 `json:"proxy_pid"`
	ProxyStartedAt string              `json:"proxy_started_at"`
}

// Valid checks the proof's shape. The authenticated exchange supplies origin.
func (p OrdinaryLSPProxyProofV1) Valid() bool {
	launch := projectDemandLaunch{Owner: p.Owner, CreatorGeneration: p.CreatorID}
	proxy := LSPRuntimeProxyOwner{PID: p.ProxyPID, StartedAt: p.ProxyStartedAt, Selector: p.Selector}
	return launch.valid() && proxy.valid() &&
		filepath.IsAbs(p.RegistryPath) && filepath.Clean(p.RegistryPath) == p.RegistryPath &&
		filepath.IsAbs(p.Workspace) && filepath.Clean(p.Workspace) == p.Workspace &&
		p.WorkspaceKey != "" && p.WorkspaceKey == strings.TrimSpace(p.WorkspaceKey) &&
		validProjectDemandLanguage(p.Language) && !strings.HasPrefix(p.Language, "@") &&
		validProjectProxyTask(p.TaskName) && p.TaskName == LSPIntentTaskNameForWorkspaceLanguage(p.WorkspaceKey, p.Language) &&
		p.RegistrationID != "" && p.RegistrationID == strings.TrimSpace(p.RegistrationID) &&
		p.Port > 0 && p.Port <= 65535
}

func (l ProjectProxyLaunchV1) matches(owner SupervisorLockOwner, task string, creatorID uint64) bool {
	return owner == l.Supervisor.Owner && task == l.TaskName && creatorID == l.CreatorID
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

func exchangeProjectProxyStart(ctx context.Context, conn net.Conn, l ProjectProxyLaunchV1, command string, grant *ProjectOperationGrant, receive func(context.Context, int64, json.RawMessage) error) (retErr error) {
	defer func() { retErr = errors.Join(retErr, conn.Close()) }()
	exchange, cancel := context.WithTimeout(ctx, SupervisorAggregateStatusTimeout)
	defer cancel()
	return withRouteProjectDemandDeadline(exchange, conn, func() error {
		args := map[string]any{"task_name": l.TaskName, "creator_id": l.CreatorID}
		if grant != nil {
			args["grant"] = *grant
		}
		request := IPCRequest{
			Version: 1, ID: time.Now().UnixNano(), Cmd: command,
			Args: args,
		}
		if err := writeSupervisorIPCRequest(conn, request, ProjectProxyBootstrapMarker); err != nil {
			return fmt.Errorf("project proxy: send bootstrap request: %w", err)
		}
		result, err := readCorrelatedProjectIPCResult(conn, request.ID, false)
		if err != nil {
			return fmt.Errorf("project proxy: bootstrap response: %w", err)
		}
		return receive(exchange, request.ID, result)
	})
}

func exchangeProjectProxyBootstrap(ctx context.Context, conn net.Conn, l ProjectProxyLaunchV1, bind func(ProjectProxyBootstrapV1) error) error {
	return exchangeProjectProxyStart(ctx, conn, l, projectProxyBootstrapCommand, nil, func(exchange context.Context, id int64, result json.RawMessage) error {
		bootstrap, err := decodeProjectProxyBootstrap(result)
		if err != nil {
			return err
		}
		if !l.matches(bootstrap.Owner, bootstrap.TaskName, bootstrap.CreatorID) {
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
		bound := IPCRequest{Version: 1, ID: id, Cmd: projectProxyBoundCommand}
		if err := writeSupervisorIPCRequest(conn, bound); err != nil {
			return fmt.Errorf("project proxy: send bound notification: %w", err)
		}
		result, err = readCorrelatedProjectIPCResult(conn, id, false)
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
	}) || !decodeProjectProxySupervisorOwner(owner, &b.Owner) || !b.Valid() {
		return ProjectProxyBootstrapV1{}, errors.New("project proxy: invalid bootstrap payload")
	}
	return b, nil
}

// ConfirmOrdinaryLSPProxyLaunch obtains one correlated read-only proof before
// the caller takes its registry lock. It sends no bound notification.
func ConfirmOrdinaryLSPProxyLaunch(ctx context.Context, l ProjectProxyLaunchV1) (OrdinaryLSPProxyProofV1, error) {
	if ctx == nil || !l.Valid() {
		return OrdinaryLSPProxyProofV1{}, errors.New("project proxy: ordinary launch selector and context required")
	}
	conn, err := dialRouteProjectDemand(ctx, l.Supervisor)
	if err != nil {
		return OrdinaryLSPProxyProofV1{}, fmt.Errorf("project proxy: verify supervisor: %w", err)
	}
	return exchangeOrdinaryLSPProxyLaunch(ctx, conn, l)
}

func exchangeOrdinaryLSPProxyLaunch(ctx context.Context, conn net.Conn, l ProjectProxyLaunchV1) (OrdinaryLSPProxyProofV1, error) {
	var proof OrdinaryLSPProxyProofV1
	err := exchangeProjectProxyStart(ctx, conn, l, projectProxyOrdinaryConfirmCommand, nil, func(exchange context.Context, _ int64, result json.RawMessage) error {
		var err error
		proof, err = decodeOrdinaryLSPProxyProof(result)
		if err != nil {
			return err
		}
		if !l.matches(proof.Owner, proof.TaskName, proof.CreatorID) {
			return errors.New("project proxy: ordinary proof does not match launch selector")
		}
		return exchange.Err()
	})
	if err != nil {
		return OrdinaryLSPProxyProofV1{}, err
	}
	return proof, nil
}

func decodeOrdinaryLSPProxyProof(result json.RawMessage) (OrdinaryLSPProxyProofV1, error) {
	var proof OrdinaryLSPProxyProofV1
	var owner json.RawMessage
	if !decodeRouteProjectDemandObject(result, map[string]any{
		"registry_path": &proof.RegistryPath, "owner": &owner, "creator_id": &proof.CreatorID,
		"task_name": &proof.TaskName, "workspace": &proof.Workspace, "workspace_key": &proof.WorkspaceKey,
		"language": &proof.Language, "selector": &proof.Selector, "registration_id": &proof.RegistrationID,
		"port": &proof.Port, "proxy_pid": &proof.ProxyPID, "proxy_started_at": &proof.ProxyStartedAt,
	}) || !decodeProjectProxySupervisorOwner(owner, &proof.Owner) || !proof.Valid() {
		return OrdinaryLSPProxyProofV1{}, errors.New("project proxy: invalid ordinary proof payload")
	}
	return proof, nil
}

func decodeProjectProxySupervisorOwner(raw json.RawMessage, owner *SupervisorLockOwner) bool {
	return decodeRouteProjectDemandObject(raw, map[string]any{
		"pid": &owner.PID, "started_at": &owner.StartedAt,
	})
}

// ServeProjectProxyBootstrap consumes the mode's request after its marker.
// The automatic mode verifies native ownership before bootstrap and after the
// bound notification. The ordinary mode verifies ownership for one read-only
// response. The caller owns the socket.
func ServeProjectProxyBootstrap(ctx context.Context, conn net.Conn, authorize func(task string, creatorID uint64) (ProjectProxyBootstrapV1, error), verifyBound func() error, ordinary ...func(task string, creatorID uint64) (OrdinaryLSPProxyProofV1, error)) error {
	var authorizeOrdinary func(task string, creatorID uint64) (OrdinaryLSPProxyProofV1, error)
	if len(ordinary) > 1 {
		return errors.New("project proxy: multiple ordinary authorization checks")
	}
	if len(ordinary) == 1 {
		authorizeOrdinary = ordinary[0]
	}
	return ServeProjectProxyBootstrapWithOperation(ctx, conn, authorize, verifyBound, authorizeOrdinary, ProjectProxyOperationHandlers{})
}

// ServeProjectProxyBootstrapWithOperation adds operation checks to the same
// authenticated bootstrap connection. Operation requests get one final reply.
func ServeProjectProxyBootstrapWithOperation(ctx context.Context, conn net.Conn, authorize func(task string, creatorID uint64) (ProjectProxyBootstrapV1, error), verifyBound func() error, authorizeOrdinary func(task string, creatorID uint64) (OrdinaryLSPProxyProofV1, error), operations ProjectProxyOperationHandlers) error {
	hasOperations := operations.Redeem != nil || operations.CheckCreate != nil || operations.AdmitSend != nil
	if ctx == nil || conn == nil || (authorizeOrdinary == nil && (authorize == nil || verifyBound == nil) && !hasOperations) {
		return errors.New("project proxy: connection, context and authorization checks required")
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
		var rawGrant json.RawMessage
		fields := map[string]any{"task_name": &task, "creator_id": &creatorID}
		grantRequired, operationState := projectOperationExchangeShape(request.Command)
		if grantRequired {
			fields["grant"] = &rawGrant
		}
		if !decodeRouteProjectDemandObject(request.Args, fields) || !validProjectProxyTask(task) || creatorID == 0 {
			return errors.New("project proxy: invalid bootstrap request")
		}
		if err := exchange.Err(); err != nil {
			return err
		}
		if operationState != "" {
			var grant ProjectOperationGrant
			if grantRequired {
				var ok bool
				grant, ok = decodeProjectOperationGrant(rawGrant)
				if !ok {
					return errors.New("project proxy: invalid operation grant")
				}
			}
			if err := operations.handle(request.Command, task, creatorID, grant); err != nil {
				return err
			}
			if err := exchange.Err(); err != nil {
				return err
			}
			receipt := projectOperationReceipt{State: operationState, CreatorID: creatorID}
			return writeProjectProxyResult(conn, request.ID, receipt)
		}
		if request.Command == projectProxyOrdinaryConfirmCommand {
			if authorizeOrdinary == nil {
				return errors.New("project proxy: ordinary launch confirmation unavailable")
			}
			proof, err := authorizeOrdinary(task, creatorID)
			if err != nil {
				return fmt.Errorf("project proxy: ordinary launch authorization: %w", err)
			}
			if !proof.Valid() || proof.TaskName != task || proof.CreatorID != creatorID {
				return errors.New("project proxy: authorization returned a different ordinary launch proof")
			}
			if err := exchange.Err(); err != nil {
				return err
			}
			if err := writeProjectProxyResult(conn, request.ID, proof); err != nil {
				return fmt.Errorf("project proxy: send ordinary launch proof: %w", err)
			}
			return nil
		}
		if request.Command != projectProxyBootstrapCommand || authorize == nil || verifyBound == nil {
			return errors.New("project proxy: invalid bootstrap request")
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
		if err := writeProjectProxyResult(conn, request.ID, bootstrap); err != nil {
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
		if err := writeProjectProxyResult(conn, request.ID, grant); err != nil {
			return fmt.Errorf("project proxy: send serve grant: %w", err)
		}
		return nil
	})
}

func writeProjectProxyResult(conn net.Conn, id int64, result any) error {
	return json.NewEncoder(conn).Encode(IPCResponse{ID: id, OK: true, Final: true, Result: result})
}
