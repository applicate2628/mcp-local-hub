package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mcp-local-hub/internal/mcpcompat/readinesswire"
)

const (
	MCPReadinessNotChecked    = "not_checked"
	MCPReadinessReady         = "ready"
	MCPReadinessUnready       = "unready"
	MCPReadinessNotApplicable = "not_applicable"

	MCPReadinessStageNone           = "none"
	MCPReadinessStageProfile        = "profile"
	MCPReadinessStageIdentity       = "identity"
	MCPReadinessStageHost           = readinesswire.StageHost
	MCPReadinessStageInitialize     = "initialize"
	MCPReadinessStageInitialized    = "initialized"
	MCPReadinessStageToolsList      = "tools_list"
	MCPReadinessStageSessionCleanup = "session_cleanup"

	MCPReadinessFailureSessionCleanup = "MCP_HEALTH_SESSION_CLEANUP_FAILED"

	MCPReadinessProbeBudget = 3 * time.Second
)

// MCPReadinessResult is the one additive API projection shared by install,
// status, health, capability, command-line, and GUI consumers.
type MCPReadinessResult struct {
	SchemaVersion      string `json:"schema_version"`
	State              string `json:"state"`
	Stage              string `json:"stage"`
	FailureID          string `json:"failure_id"`
	SecondaryStage     string `json:"secondary_stage,omitempty"`
	SecondaryFailureID string `json:"secondary_failure_id,omitempty"`
	HTTPStatus         int    `json:"http_status"`
	RequestedProtocol  string `json:"requested_protocol"`
	NegotiatedProtocol string `json:"negotiated_protocol"`
	SupportedFloor     string `json:"supported_floor"`
	ProfileID          string `json:"profile_id"`
	ToolCount          int    `json:"tool_count"`
	Detail             string `json:"detail"`
	Retryable          bool   `json:"-"`
}

// MCPReadinessError keeps the typed projection intact through call paths that
// retain an error return for compatibility.
type MCPReadinessError struct {
	Result MCPReadinessResult
}

func (e *MCPReadinessError) Error() string {
	if e == nil {
		return ""
	}
	return e.Result.Detail
}

func NewMCPReadinessNotChecked() MCPReadinessResult {
	return MCPReadinessResult{SchemaVersion: "mcp-readiness-v1", State: MCPReadinessNotChecked, Stage: MCPReadinessStageNone}
}

func NewMCPReadinessNotApplicable() MCPReadinessResult {
	return MCPReadinessResult{SchemaVersion: "mcp-readiness-v1", State: MCPReadinessNotApplicable, Stage: MCPReadinessStageNone}
}

func readinessStageFromWire(stage string) string {
	switch stage {
	case readinesswire.StageProfile:
		return MCPReadinessStageProfile
	case readinesswire.StageIdentity:
		return MCPReadinessStageIdentity
	case readinesswire.StageHost:
		return MCPReadinessStageHost
	case readinesswire.StageInitialize:
		return MCPReadinessStageInitialize
	case readinesswire.StageInitialized:
		return MCPReadinessStageInitialized
	case readinesswire.StageToolsList:
		return MCPReadinessStageToolsList
	case readinesswire.StageToolCall, readinesswire.StageResponse:
		return MCPReadinessStageInitialized
	default:
		return MCPReadinessStageNone
	}
}

func closedReadinessDetail(result MCPReadinessResult) string {
	if result.FailureID == "" {
		return ""
	}
	detail := fmt.Sprintf("%s at %s", result.FailureID, result.Stage)
	if result.HTTPStatus != 0 {
		detail += fmt.Sprintf(" (HTTP %d", result.HTTPStatus)
		if result.RequestedProtocol != "" {
			detail += "; requested " + result.RequestedProtocol
		}
		if result.NegotiatedProtocol != "" {
			detail += "; negotiated " + result.NegotiatedProtocol
		}
		detail += ")"
	}
	return detail
}

func readinessFromFailure(f readinesswire.Failure) MCPReadinessResult {
	result := MCPReadinessResult{
		SchemaVersion: "mcp-readiness-v1", State: MCPReadinessUnready,
		Stage: readinessStageFromWire(f.Stage), FailureID: f.FailureID,
		HTTPStatus: f.HTTPStatus, RequestedProtocol: f.RequestedProtocol,
		NegotiatedProtocol: f.NegotiatedProtocol, SupportedFloor: f.SupportedFloor,
		ProfileID: f.ProfileID, Retryable: readinesswire.IsRetryableFailureID(f.FailureID),
	}
	result.Detail = closedReadinessDetail(result)
	return result
}

func healthProbeFromReadiness(result MCPReadinessResult) *HealthProbe {
	return &HealthProbe{
		OK: result.State == MCPReadinessReady, ToolCount: result.ToolCount,
		Err: result.Detail, Readiness: result,
	}
}

// withSecondaryReadinessFailure keeps the first failed readiness stage as the
// primary result. Cleanup happens after the forward probe, so its failure is
// still observable but must not erase the cause that stopped forward progress.
func withSecondaryReadinessFailure(primary, secondary MCPReadinessResult) MCPReadinessResult {
	if primary.State != MCPReadinessUnready || primary.FailureID == "" {
		return secondary
	}
	primary.SecondaryStage = secondary.Stage
	primary.SecondaryFailureID = secondary.FailureID
	return primary
}

func normalizeDaemonReadiness(rows []DaemonStatus) {
	for i := range rows {
		if rows[i].Health != nil && rows[i].Health.Readiness.SchemaVersion == "mcp-readiness-v1" {
			rows[i].MCPReadiness = rows[i].Health.Readiness
			continue
		}
		if rows[i].MCPReadiness.SchemaVersion == "mcp-readiness-v1" {
			continue
		}
		if rows[i].IsMaintenance {
			rows[i].MCPReadiness = NewMCPReadinessNotApplicable()
			continue
		}
		rows[i].MCPReadiness = NewMCPReadinessNotChecked()
	}
}

// ProbeMCPReadiness returns the canonical typed projection while the retained
// HealthProbe compatibility fields are derived by singleHealthProbe.
func ProbeMCPReadiness(port int) MCPReadinessResult {
	return ProbeMCPReadinessContext(context.Background(), port)
}

// ProbeMCPReadinessContext runs the canonical probe under the caller's
// lifecycle cancellation boundary.
func ProbeMCPReadinessContext(ctx context.Context, port int) MCPReadinessResult {
	if ctx == nil {
		ctx = context.Background()
	}
	return mcpReadinessResultFromProbe(singleHealthProbeContext(ctx, port, nil))
}

// MCPReportedVersion is the server's own initialize response. It does not
// identify an installed package or prove which process owns the target port.
type MCPReportedVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ProbeMCPReportedVersionContext reads the server's version in one readiness
// exchange. For a sessionful server it requires confirmed session cleanup.
func ProbeMCPReportedVersionContext(ctx context.Context, port int) (MCPReportedVersion, error) {
	if port < 1 || port > 65535 {
		return MCPReportedVersion{}, &MCPReadinessError{Result: mcpReadinessResultFromProbe(nil)}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var version MCPReportedVersion
	result := mcpReadinessResultFromProbe(singleHealthProbeContext(ctx, port, &version))
	if result.State != MCPReadinessReady {
		return MCPReportedVersion{}, &MCPReadinessError{Result: result}
	}
	return version, nil
}

func mcpProbeReplyMatches(version, id json.RawMessage, expected int) bool {
	var jsonrpc string
	var replyID int
	return json.Unmarshal(version, &jsonrpc) == nil && jsonrpc == "2.0" &&
		json.Unmarshal(id, &replyID) == nil && replyID == expected
}

func mcpReportedInitialize(raw []byte) (MCPReportedVersion, string) {
	payload := extractSSEPayload(raw)
	var reply struct {
		Version json.RawMessage `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  *struct {
			Protocol   string          `json:"protocolVersion"`
			ServerInfo json.RawMessage `json:"serverInfo"`
		} `json:"result"`
	}
	if !utf8.Valid(payload) || json.Unmarshal(payload, &reply) != nil || !mcpProbeReplyMatches(reply.Version, reply.ID, 1) ||
		reply.Result == nil || (len(reply.Error) != 0 && !bytes.Equal(reply.Error, []byte("null"))) {
		return MCPReportedVersion{}, ""
	}
	protocol := reply.Result.Protocol
	if protocol == "" || strings.IndexFunc(protocol, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return MCPReportedVersion{}, ""
	}
	var info MCPReportedVersion
	if json.Unmarshal(reply.Result.ServerInfo, &info) != nil || strings.TrimSpace(info.Name) == "" ||
		strings.TrimSpace(info.Version) == "" || strings.ContainsFunc(info.Name, unicode.IsControl) ||
		strings.ContainsFunc(info.Version, unicode.IsControl) {
		return MCPReportedVersion{}, protocol
	}
	return info, protocol
}

// ProbeMCPStartupReadinessContext runs the same probe for a newly started
// daemon. It requires the caller's absolute startup deadline.
func ProbeMCPStartupReadinessContext(ctx context.Context, port int) MCPReadinessResult {
	if ctx != nil {
		if _, bounded := ctx.Deadline(); bounded && ctx.Err() == nil {
			cleanupClient := healthProbeHTTPClient()
			// Keep the shared client's short timeout for detached cleanup.
			// The startup exchange is bounded by ctx alone.
			client := *cleanupClient
			client.Timeout = 0
			return mcpReadinessResultFromProbe(exchangeMCPHealthProbe(ctx, port, &client, cleanupClient, nil))
		}
	}
	return mcpReadinessResultFromProbe(nil)
}

func mcpReadinessResultFromProbe(probe *HealthProbe) MCPReadinessResult {
	if probe == nil || probe.Readiness.SchemaVersion != "mcp-readiness-v1" {
		return readinessFromFailure(readinesswire.Failure{
			FailureID: readinesswire.FailureReadinessHostUnavailable,
			Stage:     readinesswire.StageHost,
		})
	}
	return probe.Readiness
}
