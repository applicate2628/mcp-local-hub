package lsp_routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

func lspPathArgumentNames() [4]string {
	return [4]string{"file", "files", "filePath", "dir"}
}

func projectRequestFields(body []byte) (map[string]json.RawMessage, error) {
	return projectJSONObject(body, "request", "jsonrpc", "method", "id", "params")
}

// ValidateProjectRequestEnvelope rejects ambiguous JSON-RPC fields before
// dispatch on a project endpoint, including locally answered lifecycle calls.
func ValidateProjectRequestEnvelope(body []byte) error {
	_, err := projectRequestFields(body)
	return err
}

// ToolCallParams parses a tools/call envelope's params into the tool name and
// argument object needed for path-aware routing. Non-object params yield empty
// values so callers can fall back to their normal malformed-call handling.
func ToolCallParams(params json.RawMessage) (name string, arguments json.RawMessage) {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", nil
	}
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return "", nil
	}
	return p.Name, p.Arguments
}

// ExtractPathArg scans an LSP tool-call argument object for the first
// path-bearing field used by gopls MCP and mcp-language-server tools.
//
// Priority:
//   - file
//   - files (first non-empty string in the array)
//   - filePath
//   - dir
func ExtractPathArg(arguments json.RawMessage) (string, bool) {
	paths, ok := ExtractPathArgs(arguments)
	if !ok {
		return "", false
	}
	return paths[0], true
}

// ExtractPathArgs scans an LSP tool-call argument object for path-bearing
// fields. For files arrays, it returns every non-empty path so callers can
// verify that a batch belongs to one workspace before forwarding it.
//
// Priority matches ExtractPathArg:
//   - file
//   - files (all non-empty strings in the array)
//   - filePath
//   - dir
func ExtractPathArgs(arguments json.RawMessage) ([]string, bool) {
	if len(arguments) == 0 {
		return nil, false
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &args); err != nil {
		return nil, false
	}
	for _, key := range lspPathArgumentNames() {
		raw, ok := args[key]
		if !ok {
			continue
		}
		if key == "files" {
			if v, ok := nonEmptyStrings(raw); ok {
				return v, true
			}
			continue
		}
		if v, ok := stringArg(raw); ok {
			return []string{v}, true
		}
	}
	return nil, false
}

// rewriteProjectToolArguments visits every supported path field and writes
// the validated paths into the actual forwarded payload. The legacy extractor
// above retains its priority semantics for unscoped routes.
func rewriteProjectToolArguments(body []byte, normalize func(string) (string, error)) ([]byte, error) {
	request, err := projectRequestFields(body)
	if err != nil {
		return nil, err
	}
	params, err := projectJSONObject(request["params"], "params", "name", "arguments")
	if err != nil {
		return nil, err
	}
	rawArguments, present := params["arguments"]
	if !present {
		return body, nil
	}
	pathFields := lspPathArgumentNames()
	args, err := projectJSONObject(rawArguments, "arguments", pathFields[:]...)
	if err != nil {
		return nil, err
	}
	changed := false
	for _, key := range pathFields {
		raw, ok := args[key]
		if !ok {
			continue
		}
		if key == "files" {
			var paths []string
			if err := json.Unmarshal(raw, &paths); err != nil || paths == nil {
				return nil, fmt.Errorf("arguments.files must be an array of paths")
			}
			for i, path := range paths {
				paths[i], err = normalize(path)
				if err != nil {
					return nil, err
				}
			}
			args[key], err = json.Marshal(paths)
		} else {
			path, ok := stringArg(raw)
			if !ok {
				return nil, fmt.Errorf("arguments.%s must be a non-empty path", key)
			}
			path, err = normalize(path)
			if err != nil {
				return nil, err
			}
			args[key], err = json.Marshal(path)
		}
		if err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return body, nil
	}
	params["arguments"], err = json.Marshal(args)
	if err != nil {
		return nil, err
	}
	request["params"], err = json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(request)
}

// Decode only top-level keys here and leave arbitrary extension values intact.
// Duplicate keys and case aliases of routing fields can create different
// interpretations between the router and the upstream decoder.
func projectJSONObject(raw []byte, label string, routingKeys ...string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, fmt.Errorf("%s must be an object", label)
	}
	obj := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, fmt.Errorf("invalid key in %s", label)
		}
		if _, duplicate := obj[key]; duplicate {
			return nil, fmt.Errorf("duplicate field in %s", label)
		}
		for _, canonical := range routingKeys {
			if key != canonical && strings.EqualFold(key, canonical) {
				return nil, fmt.Errorf("invalid spelling for %s.%s", label, canonical)
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		obj[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return obj, nil
}

func stringArg(raw json.RawMessage) (string, bool) {
	var v string
	if err := json.Unmarshal(raw, &v); err != nil || v == "" {
		return "", false
	}
	return v, true
}

func firstNonEmptyString(raw json.RawMessage) (string, bool) {
	vals, ok := nonEmptyStrings(raw)
	if !ok {
		return "", false
	}
	return vals[0], true
}

func nonEmptyStrings(raw json.RawMessage) ([]string, bool) {
	var vals []string
	if err := json.Unmarshal(raw, &vals); err != nil {
		return nil, false
	}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v != "" {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}
