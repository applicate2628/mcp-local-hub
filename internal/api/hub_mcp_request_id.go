package api

import (
	"encoding/json"
	"mcp-local-hub/internal/mcpcompat"
)

type requestIDKey = mcpcompat.RequestIDKey

func newRequestIDKey(raw json.RawMessage) (requestIDKey, error) {
	return mcpcompat.NewRequestIDKey(raw)
}
