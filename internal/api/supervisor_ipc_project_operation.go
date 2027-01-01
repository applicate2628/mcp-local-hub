package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"strings"
)

// ProjectOperationHeader carries the reference on the internal proxy request.
const ProjectOperationHeader = "X-Mcphub-Project-Operation"

const (
	projectProxyRedeemOperationCommand = "project-proxy-redeem-operation"
	projectProxyCheckCreateCommand     = "project-proxy-check-operation-create"
	projectProxyAdmitSendCommand       = "project-proxy-admit-operation-send"
	projectProxyOperationRedeemed      = "operation-redeemed"
	projectProxyOperationCreateAllowed = "operation-create-allowed"
	projectProxyOperationSendAdmitted  = "operation-send-admitted"
)

// ProjectOperationBinding identifies the exact request sent by Route.
type ProjectOperationBinding struct {
	Method     string `json:"method"`
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
}

// NewProjectOperationBinding binds the original method, path and body bytes.
func NewProjectOperationBinding(method, requestPath string, body []byte) (ProjectOperationBinding, error) {
	sum := sha256.Sum256(body)
	binding := ProjectOperationBinding{Method: method, Path: requestPath, BodySHA256: hex.EncodeToString(sum[:])}
	if !binding.Valid() {
		return ProjectOperationBinding{}, errors.New("project demand: invalid operation binding")
	}
	return binding, nil
}

func (b ProjectOperationBinding) Valid() bool {
	// The scoped handler owns method admission. Preserve the legal method
	// token and canonical origin path exactly as sent.
	return validProjectOperationMethod(b.Method) && strings.HasPrefix(b.Path, "/") && path.Clean(b.Path) == b.Path &&
		(&url.URL{Path: b.Path}).EscapedPath() == b.Path && validProjectBindingSelector(b.BodySHA256)
}

func validProjectOperationMethod(method string) bool {
	if method == "" {
		return false
	}
	for i := 0; i < len(method); i++ {
		c := method[i]
		if !projectOperationASCIIAlphaNumeric(c) && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

// ProjectOperationGrant is a one-use Route-to-proxy authorization for Binding.
type ProjectOperationGrant struct {
	Binding   ProjectOperationBinding `json:"binding"`
	Reference string                  `json:"reference"`
}

func (g ProjectOperationGrant) Valid() bool {
	return g.Binding.Valid() && validProjectOperationReference(g.Reference)
}

func projectOperationASCIIAlphaNumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validProjectOperationReference(reference string) bool {
	if reference == "" {
		return false
	}
	for i := 0; i < len(reference); i++ {
		c := reference[i]
		if !projectOperationASCIIAlphaNumeric(c) && !strings.ContainsRune("-_.~", rune(c)) {
			return false
		}
	}
	return true
}

func decodeProjectOperationBinding(raw json.RawMessage) (ProjectOperationBinding, bool) {
	var binding ProjectOperationBinding
	ok := decodeRouteProjectDemandObject(raw, map[string]any{
		"method": &binding.Method, "path": &binding.Path, "body_sha256": &binding.BodySHA256,
	}) && binding.Valid()
	return binding, ok
}

func decodeProjectOperationGrant(raw json.RawMessage) (ProjectOperationGrant, bool) {
	var grant ProjectOperationGrant
	var binding json.RawMessage
	if !decodeRouteProjectDemandObject(raw, map[string]any{"binding": &binding, "reference": &grant.Reference}) {
		return ProjectOperationGrant{}, false
	}
	var ok bool
	grant.Binding, ok = decodeProjectOperationBinding(binding)
	return grant, ok && validProjectOperationReference(grant.Reference)
}

// RedeemProjectOperation redeems a grant on the verified original proxy pipe.
func RedeemProjectOperation(ctx context.Context, launch ProjectProxyLaunchV1, grant ProjectOperationGrant) error {
	return performProjectOperation(ctx, launch, projectProxyRedeemOperationCommand, &grant)
}

// CheckProjectOperationCreate checks for a live redeemed operation before
// the original proxy creates a cold backend.
func CheckProjectOperationCreate(ctx context.Context, launch ProjectProxyLaunchV1) error {
	return performProjectOperation(ctx, launch, projectProxyCheckCreateCommand, nil)
}

// AdmitProjectOperationSend consumes the exact redeemed grant before delivery.
func AdmitProjectOperationSend(ctx context.Context, launch ProjectProxyLaunchV1, grant ProjectOperationGrant) error {
	return performProjectOperation(ctx, launch, projectProxyAdmitSendCommand, &grant)
}

func projectOperationExchangeShape(command string) (grantRequired bool, state string) {
	switch command {
	case projectProxyRedeemOperationCommand:
		return true, projectProxyOperationRedeemed
	case projectProxyCheckCreateCommand:
		return false, projectProxyOperationCreateAllowed
	case projectProxyAdmitSendCommand:
		return true, projectProxyOperationSendAdmitted
	default:
		return false, ""
	}
}

func performProjectOperation(ctx context.Context, launch ProjectProxyLaunchV1, command string, grant *ProjectOperationGrant) error {
	if ctx == nil || !launch.Valid() || (grant != nil && !grant.Valid()) {
		return errors.New("project proxy: invalid operation request")
	}
	conn, err := dialRouteProjectDemand(ctx, launch.Supervisor)
	if err != nil {
		return fmt.Errorf("project proxy: verify supervisor: %w", err)
	}
	return exchangeProjectOperation(ctx, conn, launch, command, grant)
}

type projectOperationReceipt struct {
	State     string `json:"state"`
	CreatorID uint64 `json:"creator_id"`
}

func exchangeProjectOperation(ctx context.Context, conn net.Conn, launch ProjectProxyLaunchV1, command string, grant *ProjectOperationGrant) error {
	_, state := projectOperationExchangeShape(command)
	return exchangeProjectProxyStart(ctx, conn, launch, command, grant, func(exchange context.Context, _ int64, result json.RawMessage) error {
		var receipt projectOperationReceipt
		if !decodeRouteProjectDemandObject(result, map[string]any{"state": &receipt.State, "creator_id": &receipt.CreatorID}) ||
			state == "" || receipt.State != state || receipt.CreatorID != launch.CreatorID {
			return errors.New("project proxy: invalid operation receipt")
		}
		return exchange.Err()
	})
}

// ProjectProxyOperationHandlers verify the original ready proxy before
// admitting each action through the live operation owner.
type ProjectProxyOperationHandlers struct {
	Redeem      func(task string, creatorID uint64, grant ProjectOperationGrant) error
	CheckCreate func(task string, creatorID uint64) error
	AdmitSend   func(task string, creatorID uint64, grant ProjectOperationGrant) error
}

func (h ProjectProxyOperationHandlers) handle(command, task string, creatorID uint64, grant ProjectOperationGrant) error {
	switch command {
	case projectProxyRedeemOperationCommand:
		if h.Redeem != nil {
			return h.Redeem(task, creatorID, grant)
		}
	case projectProxyCheckCreateCommand:
		if h.CheckCreate != nil {
			return h.CheckCreate(task, creatorID)
		}
	case projectProxyAdmitSendCommand:
		if h.AdmitSend != nil {
			return h.AdmitSend(task, creatorID, grant)
		}
	}
	return errors.New("project proxy: operation unavailable")
}
