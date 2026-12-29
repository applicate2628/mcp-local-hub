package mcpcompat

import (
	"encoding/json"
	"fmt"
)

// The byte budget and transport deadline are primary. This backstop also
// bounds daemons issuing endless distinct cursors on tiny empty pages.
const maxToolsListPages = 10000

// ToolsList holds a complete catalog or the daemon's raw JSON-RPC rejection.
// Result preserves first-page extensions for transparent proxy callers.
type ToolsList struct {
	Tools  []json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
}

// DrainToolsList follows session-scoped cursors. The caller owns the session,
// transport and deadline. Fetch reports bytes consumed before SSE decoding.
func DrainToolsList(first []byte, budget int, fetch func(body []byte, remaining int64) ([]byte, int, error)) (ToolsList, error) {
	list := ToolsList{Tools: []json.RawMessage{}}
	seen := map[string]bool{}
	var request, params map[string]json.RawMessage
	var firstID string
	body := first
	remaining := int64(budget)
	for page := 0; page < maxToolsListPages; page++ {
		raw, n, err := fetch(body, remaining)
		if err != nil {
			return ToolsList{}, err
		}
		remaining -= int64(n)
		if remaining < 0 {
			return ToolsList{}, fmt.Errorf("daemon tools/list exceeded %d cumulative response bytes across pages (runaway payload)", budget)
		}
		// The first exchange keeps each adapter's established compatibility.
		// Only accept a continuation result or error for the ID we minted.
		if page > 0 {
			if err := CheckRPCReply(raw, request["id"]); err != nil {
				return ToolsList{}, fmt.Errorf("daemon tools/list page %d: %w", page+1, err)
			}
		}
		var env struct {
			Error  json.RawMessage
			Result json.RawMessage
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return ToolsList{}, fmt.Errorf("parse: %w", err)
		}
		if len(env.Error) > 0 && string(env.Error) != "null" {
			return ToolsList{Error: env.Error}, nil
		}
		if len(env.Result) == 0 || string(env.Result) == "null" {
			return ToolsList{}, fmt.Errorf("daemon tools/list response missing `result` field")
		}
		var result struct {
			Tools      []json.RawMessage
			NextCursor json.RawMessage
		}
		if err := json.Unmarshal(env.Result, &result); err != nil {
			return ToolsList{}, fmt.Errorf("parse: %w", err)
		}
		if result.Tools == nil {
			return ToolsList{}, fmt.Errorf("daemon tools/list response missing `result.tools` field")
		}
		list.Tools = append(list.Tools, result.Tools...)
		if page == 0 {
			list.Result = env.Result
		}
		if result.NextCursor == nil {
			if page > 0 {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(list.Result, &fields); err != nil {
					return ToolsList{}, err
				}
				delete(fields, "nextCursor")
				fields["tools"], err = json.Marshal(list.Tools)
				if err != nil {
					return ToolsList{}, err
				}
				list.Result, err = json.Marshal(fields)
				if err != nil {
					return ToolsList{}, err
				}
			}
			return list, nil
		}
		var cursor *string
		if err := json.Unmarshal(result.NextCursor, &cursor); err != nil || cursor == nil {
			return ToolsList{}, fmt.Errorf("daemon tools/list returned invalid nextCursor")
		}
		if page == 0 {
			if err := json.Unmarshal(first, &request); err != nil || request == nil {
				return ToolsList{}, fmt.Errorf("invalid tools/list request")
			}
			if value := request["id"]; len(value) > 0 && value[0] == '"' {
				if err := json.Unmarshal(value, &firstID); err != nil {
					return ToolsList{}, err
				}
			}
			if value := request["params"]; value != nil {
				if err := json.Unmarshal(value, &params); err != nil {
					return ToolsList{}, fmt.Errorf("invalid tools/list params: %w", err)
				}
			}
			if params == nil {
				params = map[string]json.RawMessage{}
			}
			if previous := params["cursor"]; len(previous) > 0 && previous[0] == '"' {
				var start string
				if err := json.Unmarshal(previous, &start); err != nil {
					return ToolsList{}, err
				}
				seen[start] = true
			}
		}
		if seen[*cursor] {
			return ToolsList{}, fmt.Errorf("daemon tools/list returned a repeated cursor (pagination loop)")
		}
		seen[*cursor] = true
		params["cursor"] = result.NextCursor
		request["params"], err = json.Marshal(params)
		if err != nil {
			return ToolsList{}, err
		}
		// Continuations use a distinct string ID, including when the original
		// client itself supplied one of our generated IDs.
		id := fmt.Sprintf("tools/list:%d", page+2)
		if firstID == id {
			id += ":next"
		}
		request["id"], err = json.Marshal(id)
		if err != nil {
			return ToolsList{}, err
		}
		body, err = json.Marshal(request)
		if err != nil {
			return ToolsList{}, err
		}
	}
	return ToolsList{}, fmt.Errorf("daemon tools/list exceeded %d pages (runaway pagination)", maxToolsListPages)
}
