package mcpcompat

import (
	"encoding/json"
	"errors"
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

// ClassifyRPCFrame inspects the routing envelope without converting an ID
// to float64. A method-bearing peer request is never a reply.
func ClassifyRPCFrame(raw []byte) (RPCFrameKind, RequestIDKey, error) {
	var frame struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  json.RawMessage `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Version != "2.0" {
		return RPCUnknown, "", ErrRPCResponseUnpaired
	}
	if len(frame.Method) != 0 {
		var method string
		if json.Unmarshal(frame.Method, &method) != nil || method == "" || len(frame.Result) != 0 || len(frame.Error) != 0 {
			return RPCUnknown, "", ErrRPCResponseUnpaired
		}
		if len(frame.ID) == 0 {
			return RPCNotification, "", nil
		}
		id, err := NewRequestIDKey(frame.ID)
		if err != nil {
			return RPCUnknown, "", ErrRPCResponseUnpaired
		}
		return RPCRequest, id, nil
	}
	id, err := NewRequestIDKey(frame.ID)
	if err != nil {
		return RPCUnknown, "", ErrRPCResponseUnpaired
	}
	if len(frame.Result) == 0 && len(frame.Error) == 0 {
		return RPCUnknown, id, errRPCMissingPayload
	}
	if len(frame.Result) != 0 && len(frame.Error) != 0 {
		return RPCUnknown, "", ErrRPCResponseUnpaired
	}
	return RPCReply, id, nil
}

// CheckRPCReply distinguishes a matched malformed envelope from a foreign reply.
func CheckRPCReply(raw []byte, expected RequestIDKey) error {
	if expected == "" {
		return ErrRPCResponseUnpaired
	}
	kind, id, err := ClassifyRPCFrame(raw)
	if id != expected {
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
func MatchesRPCReply(raw []byte, expected RequestIDKey) bool {
	return CheckRPCReply(raw, expected) == nil
}
