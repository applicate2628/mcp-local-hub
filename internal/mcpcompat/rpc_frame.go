package mcpcompat

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

type RPCFrameKind uint8

const (
	RPCUnknown RPCFrameKind = iota
	RPCRequest
	RPCNotification
	RPCReply
)

var ErrRPCResponseUnpaired = errors.New("JSON-RPC response does not match the request")
var errRPCMissingPayload = errors.New("JSON-RPC response missing `result` or `error`")

type rpcFrameFields struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  json.RawMessage `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// RPCAdmissionFrame describes the exact members that can own a stdin POST.
// Method and ID can be present on an unknown frame that carries a response
// member alongside a request. That frame cannot receive an overload refusal.
type RPCAdmissionFrame struct {
	Kind   RPCFrameKind
	ID     json.RawMessage
	Method string
}

// InspectRPCFrame preserves the historical reply and SSE compatibility rules.
// Stdin request ownership uses InspectRPCAdmissionFrame instead.
func InspectRPCFrame(raw []byte) (RPCFrameKind, json.RawMessage, error) {
	var fields rpcFrameFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return RPCUnknown, nil, ErrRPCResponseUnpaired
	}
	frame, err := fields.classify()
	if err != nil && err != errRPCMissingPayload {
		return RPCUnknown, nil, err
	}
	return frame.Kind, frame.ID, err
}

// InspectRPCAdmissionFrame uses decoded, case-sensitive protocol member names.
// Duplicate selected members have no unique owner. Other members have no
// bearing on admission, and the transport owns bounds and numeric ID policy.
func InspectRPCAdmissionFrame(raw []byte) (RPCAdmissionFrame, error) {
	if !utf8.Valid(raw) {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	var fields rpcFrameFields
	var version json.RawMessage
	selected := map[string]*json.RawMessage{
		"jsonrpc": &version,
		"id":      &fields.ID,
		"method":  &fields.Method,
		"result":  &fields.Result,
		"error":   &fields.Error,
	}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
		}
		field := selected[name]
		if field == nil {
			if err := decoder.Decode(&discardedRPCMember{}); err != nil {
				return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
			}
			continue
		}
		if len(*field) != 0 || decoder.Decode(field) != nil {
			return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
		}
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	if _, err := decoder.Token(); err != io.EOF {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	if json.Unmarshal(version, &fields.Version) != nil {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	return fields.classify()
}

// The decoder validates ignored values without keeping a second copy of them.
type discardedRPCMember struct{}

func (*discardedRPCMember) UnmarshalJSON([]byte) error { return nil }

func (fields rpcFrameFields) classify() (RPCAdmissionFrame, error) {
	if fields.Version != "2.0" {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	var frame RPCAdmissionFrame
	if HasRPCIDType(fields.ID) {
		frame.ID = fields.ID
	}
	if len(fields.Method) != 0 {
		if json.Unmarshal(fields.Method, &frame.Method) != nil || frame.Method == "" {
			return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
		}
		if len(fields.Result) != 0 || len(fields.Error) != 0 {
			return frame, ErrRPCResponseUnpaired
		}
		if len(fields.ID) == 0 {
			frame.Kind = RPCNotification
			return frame, nil
		}
		if frame.ID == nil {
			return frame, ErrRPCResponseUnpaired
		}
		frame.Kind = RPCRequest
		return frame, nil
	}
	if frame.ID == nil {
		return frame, ErrRPCResponseUnpaired
	}
	if len(fields.Result) == 0 && len(fields.Error) == 0 {
		return frame, errRPCMissingPayload
	}
	if len(fields.Result) != 0 && len(fields.Error) != 0 {
		return RPCAdmissionFrame{}, ErrRPCResponseUnpaired
	}
	frame.Kind = RPCReply
	return frame, nil
}

// HasRPCIDType reports whether an ID from a decoded JSON envelope is a
// string or number. It does not apply the numeric canonicalization policy.
func HasRPCIDType(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	c := raw[0]
	return c == '"' || c == '-' || (c >= '0' && c <= '9')
}

// CheckRPCReply distinguishes a matched malformed envelope from a foreign reply.
func CheckRPCReply(raw []byte, expected json.RawMessage) error {
	kind, id, err := InspectRPCFrame(raw)
	if !SameRPCID(id, expected) {
		return ErrRPCResponseUnpaired
	}
	if err != nil {
		return err
	}
	if kind != RPCReply {
		return ErrRPCResponseUnpaired
	}
	return nil
}

// SameRPCID compares IDs from decoded envelopes without rounding or expanding
// decimal exponents. It preserves API-compatible values and also pairs legacy
// relay IDs whose exponents exceed the hub's canonical key policy.
func SameRPCID(a, b json.RawMessage) bool {
	if !HasRPCIDType(a) || !HasRPCIDType(b) {
		return false
	}
	leftKey, leftErr := NewRequestIDKey(a)
	rightKey, rightErr := NewRequestIDKey(b)
	if leftErr == nil && rightErr == nil {
		return leftKey == rightKey
	}
	if a[0] == '"' || b[0] == '"' {
		return false
	}
	// The adjustment only removes a decimal point or trailing coefficient
	// zeros, so its magnitude is bounded by the admitted message byte limit.
	// For an exponent longer than 18 significant digits that adjustment cannot
	// change its sign. Decimal carry/borrow therefore needs just one scan.
	adjustExponent := func(value string, adjustment int) string {
		negative := strings.HasPrefix(value, "-")
		value = strings.TrimPrefix(strings.TrimPrefix(value, "-"), "+")
		value = strings.TrimLeft(value, "0")
		if value == "" {
			value, negative = "0", false
		}
		if len(value) <= 18 {
			exponent, _ := strconv.ParseInt(value, 10, 64)
			if negative {
				exponent = -exponent
			}
			return strconv.FormatInt(exponent+int64(adjustment), 10)
		}
		if negative {
			adjustment = -adjustment
		}
		digits := []byte(value)
		for i := len(digits) - 1; i >= 0 && adjustment != 0; i-- {
			digit := int(digits[i]-'0') + adjustment
			if digit < 0 {
				borrow := (9 - digit) / 10
				digits[i], adjustment = byte(digit+10*borrow)+'0', -borrow
			} else {
				digits[i], adjustment = byte(digit%10)+'0', digit/10
			}
		}
		value = string(digits)
		if adjustment > 0 {
			value = strconv.Itoa(adjustment) + value
		}
		value = strings.TrimLeft(value, "0")
		if negative {
			value = "-" + value
		}
		return value
	}
	coefficient := func(raw []byte) (string, string) {
		value := string(raw)
		sign := ""
		if strings.HasPrefix(value, "-") {
			sign, value = "-", value[1:]
		}
		exponent := "0"
		if i := strings.IndexAny(value, "eE"); i >= 0 {
			exponent = value[i+1:]
			value = value[:i]
		}
		adjustment := 0
		if i := strings.IndexByte(value, '.'); i >= 0 {
			adjustment = -(len(value) - i - 1)
			value = value[:i] + value[i+1:]
		}
		value = strings.TrimLeft(value, "0")
		if value == "" {
			return "0", "0"
		}
		normalized := strings.TrimRight(value, "0")
		adjustment += len(value) - len(normalized)
		return sign + normalized, adjustExponent(exponent, adjustment)
	}
	left, leftExponent := coefficient(a)
	right, rightExponent := coefficient(b)
	return left == right && leftExponent == rightExponent
}
