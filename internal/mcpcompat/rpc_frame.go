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
		if !rpcIDShape(frame.ID) {
			return RPCUnknown, nil, ErrRPCResponseUnpaired
		}
		return RPCRequest, frame.ID, nil
	}
	if !rpcIDShape(frame.ID) {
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

func rpcIDShape(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	c := raw[0]
	return c == '"' || c == '-' || (c >= '0' && c <= '9')
}

// ClassifyRPCFrame applies the current canonical key policy to the parsed shape.
func ClassifyRPCFrame(raw []byte) (RPCFrameKind, RequestIDKey, error) {
	kind, id, err := InspectRPCFrame(raw)
	if len(id) == 0 {
		return kind, "", err
	}
	key, keyErr := NewRequestIDKey(id)
	if keyErr != nil {
		return RPCUnknown, "", ErrRPCResponseUnpaired
	}
	return kind, key, err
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
