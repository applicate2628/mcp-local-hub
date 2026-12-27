package mcpcompat

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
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

// InspectRPCFrame reads the shape and raw ID, leaving numeric compatibility
// to the request's owner. It never identifies a method-bearing frame as a reply.
func InspectRPCFrame(raw []byte) (RPCFrameKind, json.RawMessage, error) {
	var frame struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  json.RawMessage `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Version != "2.0" {
		return RPCUnknown, nil, ErrRPCResponseUnpaired
	}
	if len(frame.Method) != 0 {
		var method string
		if json.Unmarshal(frame.Method, &method) != nil || method == "" || len(frame.Result) != 0 || len(frame.Error) != 0 {
			return RPCUnknown, nil, ErrRPCResponseUnpaired
		}
		if len(frame.ID) == 0 {
			return RPCNotification, nil, nil
		}
		if !HasRPCIDType(frame.ID) {
			return RPCUnknown, nil, ErrRPCResponseUnpaired
		}
		return RPCRequest, frame.ID, nil
	}
	if !HasRPCIDType(frame.ID) {
		return RPCUnknown, nil, ErrRPCResponseUnpaired
	}
	if len(frame.Result) == 0 && len(frame.Error) == 0 {
		return RPCUnknown, frame.ID, errRPCMissingPayload
	}
	if len(frame.Result) != 0 && len(frame.Error) != 0 {
		return RPCUnknown, nil, ErrRPCResponseUnpaired
	}
	return RPCReply, frame.ID, nil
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
