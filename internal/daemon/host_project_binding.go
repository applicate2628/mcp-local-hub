package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"mcp-local-hub/internal/api"
)

const projectMCPPath = "/mcp/project/"

type stdioProjectRequest struct {
	session  string
	sequence uint64
	id       string
}

func decodeProjectRequest(body []byte) (map[string]json.RawMessage, error) {
	var msg map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &msg) != nil || msg == nil {
		return nil, errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := checkUniqueProjectMembers(decoder); err != nil {
		return nil, err
	}
	if !hasCanonicalProjectKeys(msg, "jsonrpc", "method", "id", "params") {
		return nil, errors.New("ambiguous JSON-RPC field")
	}
	var version, method string
	if json.Unmarshal(msg["jsonrpc"], &version) != nil || version != "2.0" ||
		json.Unmarshal(msg["method"], &method) != nil || method == "" {
		return nil, errors.New("invalid JSON-RPC message")
	}
	if raw, ok := msg["id"]; ok && projectRequestID(raw) == "" {
		return nil, errors.New("invalid JSON-RPC id")
	}
	if (method == "initialize" || method == "tools/call") && len(msg["id"]) == 0 {
		return nil, errors.New("JSON-RPC request id required")
	}
	return msg, nil
}

// The caller has already validated JSON syntax and the standard decoder's
// nesting limit. Walk values to detect duplicates before map decoding can
// hide them, including keys with equivalent escaped spellings.
func checkUniqueProjectMembers(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key := keyToken.(string)
			if _, duplicate := seen[key]; duplicate {
				return errors.New("duplicate JSON member")
			}
			seen[key] = struct{}{}
			if err := checkUniqueProjectMembers(decoder); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if err := checkUniqueProjectMembers(decoder); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

// Go's downstream struct decoder accepts case-insensitive field matches.
// Require the owner's exact spelling for fields examined on both sides.
func hasCanonicalProjectKeys(object map[string]json.RawMessage, fields ...string) bool {
	for key := range object {
		for _, field := range fields {
			if key != field && strings.EqualFold(key, field) {
				return false
			}
		}
	}
	return true
}

func bindProjectToolCall(msg map[string]json.RawMessage, selector, root string) error {
	var params map[string]json.RawMessage
	if json.Unmarshal(msg["params"], &params) != nil || params == nil ||
		!hasCanonicalProjectKeys(params, "name", "arguments") {
		return errors.New("invalid tools/call params")
	}
	var name string
	if json.Unmarshal(params["name"], &name) != nil || name == "" {
		return errors.New("tools/call name required")
	}
	args := make(map[string]json.RawMessage)
	if raw, hasArgs := params["arguments"]; hasArgs {
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return errors.New("tools/call arguments must be an object")
		}
	}
	if !hasCanonicalProjectKeys(args, "working_dir") {
		return errors.New("ambiguous working_dir")
	}
	if raw, explicit := args["working_dir"]; explicit {
		var dir string
		if json.Unmarshal(raw, &dir) != nil || dir == "" {
			return errors.New("working_dir must be a project directory")
		}
		if supplied, err := api.ProjectBindingSelector(dir); err != nil || supplied != selector {
			return errors.New("working_dir does not match the project binding")
		}
	}

	if name == "cmake_test" {
		if !hasCanonicalProjectKeys(args, "output_junit") {
			return errors.New("ambiguous output_junit")
		}
		if raw, supplied := args["output_junit"]; supplied {
			output, err := projectJUnitPath(root, raw)
			if err != nil {
				return err
			}
			args["output_junit"], _ = json.Marshal(output)
		}
	}
	args["working_dir"], _ = json.Marshal(root)
	params["arguments"], _ = json.Marshal(args)
	msg["params"], _ = json.Marshal(params)
	return nil
}

// Verify the report path before CTest receives the call. CTest opens the
// forwarded path later, so this check does not sandbox what the project runs.
func projectJUnitPath(root string, raw json.RawMessage) (string, error) {
	const message = "output_junit must name a report inside the project"
	var output string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &output) != nil {
		return "", errors.New(message)
	}
	if output == "" {
		return "", nil
	}
	if os.IsPathSeparator(output[len(output)-1]) {
		return "", errors.New(message)
	}
	if !filepath.IsAbs(output) {
		if !filepath.IsLocal(output) {
			return "", errors.New(message)
		}
		output = filepath.Join(root, output)
	}
	relative, err := filepath.Rel(root, output)
	if err != nil || relative == "." || !filepath.IsLocal(relative) || strings.IndexByte(relative, 0) >= 0 {
		return "", errors.New(message)
	}
	if runtime.GOOS == "windows" {
		for _, component := range strings.Split(relative, string(filepath.Separator)) {
			if strings.TrimRight(component, ". ") != component {
				return "", errors.New(message)
			}
		}
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return "", errors.New(message)
	}
	defer directory.Close()

	// Lstat refuses an existing final link. For a new report, check its
	// deepest existing parent so a dangling link cannot hide an escape.
	for candidate := relative; ; candidate = filepath.Dir(candidate) {
		info, err := directory.Lstat(candidate)
		if err == nil {
			if candidate == relative && info.Mode().IsRegular() || candidate != relative && info.IsDir() {
				return filepath.Join(root, relative), nil
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) || candidate == "." {
			break
		}
	}
	return "", errors.New(message)
}

func (h *StdioHost) markProjectSessionStale(sid string, sequence uint64) {
	h.sessionMu.Lock()
	defer h.sessionMu.Unlock()
	if session, ok := h.sessions[sid]; ok && session.sequence == sequence {
		session.projectStale = true
		h.sessions[sid] = session
	}
}

// Preserve the difference between a string and a number. The parsed request
// guarantees valid JSON; normalizing string escapes is enough for use as a key.
func projectRequestID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var id string
		if json.Unmarshal(raw, &id) == nil {
			return "s" + id
		}
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return "n" + string(raw)
	}
	return ""
}

func (h *StdioHost) writeProjectRequest(w http.ResponseWriter, r *http.Request, body []byte, request stdioProjectRequest, childID int64) bool {
	h.stdinMu.Lock()
	defer h.stdinMu.Unlock()

	if r.Context().Err() != nil {
		http.Error(w, "client canceled", http.StatusRequestTimeout)
		return false
	}
	switch h.admitProjectRequest(request, childID) {
	case http.StatusNotFound:
		http.Error(w, "project session unavailable", http.StatusNotFound)
		return false
	case http.StatusConflict:
		http.Error(w, "request id already in use", http.StatusConflict)
		return false
	}
	if h.writeProjectLine(w, body) {
		return true
	}
	h.pendingMu.Lock()
	delete(h.projectRequests, childID)
	h.pendingMu.Unlock()
	return false
}

func (h *StdioHost) admitProjectRequest(request stdioProjectRequest, childID int64) int {
	h.sessionMu.Lock()
	defer h.sessionMu.Unlock()
	session, ok := h.sessions[request.session]
	if !ok || session.sequence != request.sequence || session.projectStale {
		return http.StatusNotFound
	}
	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	if h.findProjectRequestLocked(request) != 0 {
		return http.StatusConflict
	}
	if h.projectRequests == nil {
		h.projectRequests = make(map[int64]stdioProjectRequest)
	}
	h.projectRequests[childID] = request
	return http.StatusOK
}

func (h *StdioHost) findProjectRequestLocked(request stdioProjectRequest) int64 {
	for id, owner := range h.projectRequests {
		if owner == request {
			return id
		}
	}
	return 0
}

func (h *StdioHost) cancelProjectRequest(w http.ResponseWriter, r *http.Request, post stdioPOST, sid string, session stdioHTTPSession) {
	var params map[string]json.RawMessage
	if _, hasID := post.msg["id"]; hasID ||
		json.Unmarshal(post.msg["params"], &params) != nil ||
		!hasCanonicalProjectKeys(params, "requestId") {
		http.Error(w, "invalid cancellation notification", http.StatusBadRequest)
		return
	}
	id := projectRequestID(params["requestId"])
	if id == "" {
		http.Error(w, "invalid cancellation request id", http.StatusBadRequest)
		return
	}

	// Use the actual child writer lock so a cancellation cannot overtake
	// the request whose ID was published by writeProjectRequest.
	h.stdinMu.Lock()
	defer h.stdinMu.Unlock()

	h.pendingMu.Lock()
	childID := h.findProjectRequestLocked(stdioProjectRequest{session: sid, sequence: session.sequence, id: id})
	h.pendingMu.Unlock()
	if childID == 0 {
		http.Error(w, "unknown pending request", http.StatusNotFound)
		return
	}
	if r.Context().Err() != nil {
		http.Error(w, "client canceled", http.StatusRequestTimeout)
		return
	}

	params["requestId"] = json.RawMessage(strconv.FormatInt(childID, 10))
	post.msg["params"], _ = json.Marshal(params)
	body, _ := json.Marshal(post.msg)
	if h.writeProjectLine(w, body) {
		w.WriteHeader(http.StatusAccepted)
	}
}

// Must be called with stdinMu held.
func (h *StdioHost) writeProjectLine(w http.ResponseWriter, body []byte) bool {
	if err := h.writeStdinLocked(body); err != nil {
		http.Error(w, "write stdin: "+err.Error(), http.StatusInternalServerError)
		return false
	}
	return true
}

func guardLegacyCBuildNotification(w http.ResponseWriter, body []byte) []byte {
	var envelope struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &envelope) == nil && envelope.Method == "notifications/cancelled" {
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(envelope.Params, &params) == nil {
			if id, err := strconv.ParseInt(string(params.RequestID), 10, 64); err == nil && id < 0 {
				// Preserve the legacy acknowledgement for an unknown ID.
				w.WriteHeader(http.StatusAccepted)
				return nil
			}
		}
	}

	// The child reads one JSON value per line. Compact the legacy envelope so
	// nested values in pretty-printed input cannot appear as separate messages.
	var line bytes.Buffer
	_ = json.Compact(&line, body) // parseStdioPOST has already validated syntax.
	return line.Bytes()
}
