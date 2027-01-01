package clients

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

var ErrCodexConfiguredNativeProofUnavailable = errors.New("PROJECT_CLIENT_NATIVE_PROOF_UNAVAILABLE")

type codexConfiguredContributorLayers struct {
	User, Project map[string]json.RawMessage
}

// The full response is transient. Only the selected entry and a fingerprint
// of its source proof leave this decoder.
func decodeCodexConfiguredMergedContributors(raw []byte, logical, projectPath string, before, after codexConfiguredContext) (map[string]json.RawMessage, string, error) {
	response, err := codexConfiguredObject(raw)
	if err != nil || !codexConfiguredKeys(response, "id", "result") || !bytes.Equal(response["id"], []byte("1")) {
		return nil, "", errors.Join(ErrCodexConfiguredNativeProofUnavailable, err)
	}
	result, err := codexConfiguredObject(response["result"])
	if err != nil || !codexConfiguredKeys(result, "config", "origins", "layers") {
		return nil, "", errors.Join(ErrCodexConfiguredNativeProofUnavailable, err)
	}
	if len(before.files) < 2 || before.files[0].globalBinding == nil || before.globalEntry == nil ||
		!filepath.IsAbs(projectPath) || before.files[1].layer.PathSHA256 != codexAttachmentSHA([]byte(CanonicalProjectKey(projectPath))) {
		return nil, "", ErrCodexConfiguredNativeProofUnavailable
	}
	if !before.equal(after) {
		return nil, "", ErrProjectClientPlanStale
	}
	entry, err := codexConfiguredMergedEntry(result["config"], logical)
	if err != nil {
		return nil, "", err
	}
	expected := maps.Clone(before.globalEntry)
	maps.Copy(expected, before.projectEntry)
	declared := maps.Clone(entry)
	// These known native defaults carry no source origin. Keep them in the
	// received observation but exclude them from the contributor comparison.
	if value, present := declared["environment_id"]; present && codexConfiguredWireEqual(value, "local") {
		delete(declared, "environment_id")
	}
	if _, explicitlySet := expected["tool_timeout_sec"]; !explicitlySet && bytes.Equal(declared["tool_timeout_sec"], []byte("null")) {
		delete(declared, "tool_timeout_sec")
	}
	if _, explicitlySet := expected["enabled"]; !explicitlySet && bytes.Equal(declared["enabled"], []byte("true")) {
		delete(declared, "enabled")
	}
	if _, explicitlySet := expected["args"]; !explicitlySet && codexConfiguredWireEqual(declared["args"], []any{}) {
		delete(declared, "args")
	}
	if !codexConfiguredWireFieldsMatch(declared, expected) {
		return nil, "", ErrProjectClientPlanStale
	}
	layers, err := decodeCodexConfiguredContributorLayers(result["layers"], logical, projectPath, before, after)
	if err != nil {
		return nil, "", err
	}
	if err := validateCodexConfiguredContributorOrigins(result["origins"], logical, declared, before.projectEntry, layers); err != nil {
		return nil, "", err
	}
	layerSHA, err := providerFingerprint(struct {
		Captured string
		Layers   codexConfiguredContributorLayers
	}{before.layerSHA, layers})
	return entry, layerSHA, err
}

func decodeCodexConfiguredContributorLayers(raw []byte, logical, projectPath string, before, after codexConfiguredContext) (codexConfiguredContributorLayers, error) {
	var layers codexConfiguredContributorLayers
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || len(rows) == 0 {
		return layers, ErrCodexConfiguredNativeProofUnavailable
	}
	var systemSeen bool
	for _, row := range rows {
		layer, err := codexConfiguredObject(row)
		if err != nil || !codexConfiguredNonemptyString(layer["version"]) {
			return layers, errors.Join(ErrCodexConfiguredNativeProofUnavailable, err)
		}
		if disabled, present := layer["disabledReason"]; present {
			if !bytes.Equal(disabled, []byte("null")) {
				return layers, ErrCodexConfiguredNativeProofUnavailable
			}
			delete(layer, "disabledReason")
		}
		if !codexConfiguredKeys(layer, "name", "version", "config") {
			return layers, ErrCodexConfiguredNativeProofUnavailable
		}
		name, err := codexConfiguredObject(layer["name"])
		if err != nil {
			return layers, err
		}
		var kind, path string
		if json.Unmarshal(name["type"], &kind) != nil {
			return layers, ErrCodexConfiguredNativeProofUnavailable
		}
		var expected map[string]any
		var slot *map[string]json.RawMessage
		switch kind {
		case "system":
			config, err := codexConfiguredObject(layer["config"])
			if systemSeen || err != nil || len(config) != 0 || !codexConfiguredKeys(name, "type", "file") ||
				json.Unmarshal(name["file"], &path) != nil ||
				!codexConfiguredObservedAbsent(before, path) || !codexConfiguredObservedAbsent(after, path) {
				return layers, ErrCodexConfiguredNativeProofUnavailable
			}
			systemSeen = true
			continue
		case "user":
			if profile, present := name["profile"]; present {
				if !bytes.Equal(profile, []byte("null")) {
					return layers, ErrCodexConfiguredNativeProofUnavailable
				}
				delete(name, "profile")
			}
			global := before.files[0].globalBinding
			if !codexConfiguredKeys(name, "type", "file") || json.Unmarshal(name["file"], &path) != nil ||
				(!codexConfiguredSamePath(path, global.logicalPath) && !codexConfiguredSamePath(path, global.referentPath)) {
				return layers, ErrCodexConfiguredNativeProofUnavailable
			}
			expected, slot = before.globalEntry, &layers.User
		case "project":
			if !codexConfiguredKeys(name, "type", "dotCodexFolder") ||
				json.Unmarshal(name["dotCodexFolder"], &path) != nil || !codexConfiguredSamePath(path, filepath.Dir(projectPath)) {
				return layers, ErrCodexConfiguredNativeProofUnavailable
			}
			expected, slot = before.projectEntry, &layers.Project
		default:
			return layers, ErrCodexConfiguredNativeProofUnavailable
		}
		if *slot != nil {
			return layers, ErrCodexConfiguredNativeProofUnavailable
		}
		entry, err := codexConfiguredMergedEntry(layer["config"], logical)
		if err != nil {
			return layers, err
		}
		if !codexConfiguredWireFieldsMatch(entry, expected) {
			return layers, ErrProjectClientPlanStale
		}
		*slot = map[string]json.RawMessage{"name": layer["name"], "version": layer["version"]}
	}
	if layers.User == nil || layers.Project == nil {
		return layers, ErrCodexConfiguredNativeProofUnavailable
	}
	return layers, nil
}

func codexConfiguredSamePath(observed, expected string) bool {
	return filepath.IsAbs(observed) && filepath.IsAbs(expected) && CanonicalProjectKey(observed) == CanonicalProjectKey(expected)
}

func codexConfiguredObservedAbsent(captured codexConfiguredContext, path string) bool {
	if !codexConfiguredSamePath(path, captured.systemConfigPath) {
		return false
	}
	digest := codexAttachmentSHA([]byte(CanonicalProjectKey(path)))
	for _, file := range captured.files {
		if file.layer.PathSHA256 == digest {
			return !file.layer.Present && file.ownerError == nil
		}
	}
	return false
}

func codexConfiguredMergedEntry(raw json.RawMessage, logical string) (map[string]json.RawMessage, error) {
	config, err := codexConfiguredObject(raw)
	if err != nil {
		return nil, err
	}
	raw, present := config["mcp_servers"]
	if !present {
		return nil, nil
	}
	servers, err := codexConfiguredObject(raw)
	if err != nil {
		return nil, err
	}
	if entry, present := servers[logical]; present {
		return codexConfiguredObject(entry)
	}
	return nil, nil
}

func codexConfiguredWireFieldsMatch(actual map[string]json.RawMessage, expected map[string]any) bool {
	if (actual == nil) != (expected == nil) || len(actual) != len(expected) {
		return false
	}
	for key, value := range expected {
		if !codexConfiguredWireEqual(actual[key], value) {
			return false
		}
	}
	return true
}

func codexConfiguredWireEqual(left json.RawMessage, right any) bool {
	raw, err := json.Marshal(right)
	if err != nil {
		return false
	}
	actual, actualErr := decodeCodexConfiguredWireValue(left)
	expected, expectedErr := decodeCodexConfiguredWireValue(raw)
	return actualErr == nil && expectedErr == nil && reflect.DeepEqual(actual, expected)
}

func validateCodexConfiguredContributorOrigins(raw []byte, logical string, entry map[string]json.RawMessage, projectEntry map[string]any, layers codexConfiguredContributorLayers) error {
	origins, err := codexConfiguredObject(raw)
	if err != nil {
		return err
	}
	selected := "mcp_servers." + logical
	prefix := selected + "."
	fieldSeen := make(map[string]bool)
	var args []json.RawMessage
	if value, present := entry["args"]; present && (!codexConfiguredStringArray(value, false) || json.Unmarshal(value, &args) != nil) {
		return ErrCodexConfiguredNativeProofUnavailable
	}
	argSeen := make([]bool, len(args))
	for key, origin := range origins {
		fromUser := codexConfiguredWireEqual(origin, layers.User)
		fromProject := codexConfiguredWireEqual(origin, layers.Project)
		if fromUser == fromProject || key == selected {
			return ErrCodexConfiguredNativeProofUnavailable
		}
		path, selected := strings.CutPrefix(key, prefix)
		if !selected {
			continue
		}
		fieldEnd := strings.IndexAny(path, ".[")
		if fieldEnd < 0 {
			fieldEnd = len(path)
		}
		field, suffix := path[:fieldEnd], path[fieldEnd:]
		actual, present := entry[field]
		_, fromProjectExpected := projectEntry[field]
		if !present || fromProject != fromProjectExpected {
			return ErrCodexConfiguredNativeProofUnavailable
		}
		if field == "args" && suffix != "" {
			index, ok := codexConfiguredArgumentIndex(suffix, len(args))
			if !ok || argSeen[index] {
				return ErrCodexConfiguredNativeProofUnavailable
			}
			argSeen[index] = true
		} else if suffix != "" && !codexConfiguredWireOriginPath(actual, suffix) {
			return ErrCodexConfiguredNativeProofUnavailable
		}
		fieldSeen[field] = true
	}
	for _, seen := range argSeen {
		if !seen {
			return ErrCodexConfiguredNativeProofUnavailable
		}
	}
	for field, value := range entry {
		// An empty collection can have no leaf origin. Its whole value above
		// was still checked against the winning contributor's layer.
		if !fieldSeen[field] && !codexConfiguredWireEqual(value, []any{}) && !codexConfiguredWireEqual(value, map[string]any{}) {
			return ErrCodexConfiguredNativeProofUnavailable
		}
	}
	return nil
}

func codexConfiguredArgumentIndex(suffix string, size int) (int, bool) {
	text, dot := strings.CutPrefix(suffix, ".")
	if !dot {
		index, open := strings.CutPrefix(suffix, "[")
		var closed bool
		text, closed = strings.CutSuffix(index, "]")
		if !open || !closed {
			return 0, false
		}
	}
	index, err := strconv.Atoi(text)
	return index, err == nil && index >= 0 && index < size && text == strconv.Itoa(index)
}

func codexConfiguredWireOriginPath(raw json.RawMessage, suffix string) bool {
	if suffix == "" {
		return true
	}
	if fields, err := codexConfiguredObject(raw); err == nil {
		for field, member := range fields {
			if tail, found := strings.CutPrefix(suffix, "."+field); found && codexConfiguredWireOriginPath(member, tail) {
				return true
			}
		}
		return false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		for i, item := range items {
			index := strconv.Itoa(i)
			for _, segment := range []string{"." + index, "[" + index + "]"} {
				if tail, found := strings.CutPrefix(suffix, segment); found && codexConfiguredWireOriginPath(item, tail) {
					return true
				}
			}
		}
	}
	return false
}

// Read each value once, rejecting duplicate keys while preserving exact decimal
// value equality across exponent or fractional spellings.
func decodeCodexConfiguredWireValue(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := readCodexConfiguredWireValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrCodexConfiguredNativeProofUnavailable
	}
	return value, nil
}

func readCodexConfiguredWireValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token := token.(type) {
	case json.Number:
		return normalizeCodexConfiguredNumber(token.String())
	case json.Delim:
		switch token {
		case '{':
			fields := make(map[string]any)
			for decoder.More() {
				keyToken, err := decoder.Token()
				key, ok := keyToken.(string)
				_, duplicate := fields[key]
				if err != nil || !ok || duplicate {
					return nil, ErrCodexConfiguredNativeProofUnavailable
				}
				value, err := readCodexConfiguredWireValue(decoder)
				if err != nil {
					return nil, err
				}
				fields[key] = value
			}
			_, err := decoder.Token()
			return fields, err
		case '[':
			values := make([]any, 0)
			for decoder.More() {
				value, err := readCodexConfiguredWireValue(decoder)
				if err != nil {
					return nil, err
				}
				values = append(values, value)
			}
			_, err := decoder.Token()
			return values, err
		default:
			return nil, ErrCodexConfiguredNativeProofUnavailable
		}
	default:
		return token, nil
	}
}

type codexConfiguredNumber struct {
	digits   string
	exponent int64
	negative bool
}

// The decoder has already validated the JSON grammar. Remove zeros and
// adjust the exponent without rounding to binary64 or expanding powers of ten.
func normalizeCodexConfiguredNumber(text string) (codexConfiguredNumber, error) {
	text, negative := strings.CutPrefix(text, "-")
	var exponentText string
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		text, exponentText = text[:index], text[index+1:]
	}
	whole, fraction, _ := strings.Cut(text, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return codexConfiguredNumber{}, nil
	}
	trimmed := strings.TrimRight(digits, "0")
	adjustment := int64(len(digits) - len(trimmed) - len(fraction))
	var exponent int64
	if exponentText != "" {
		var err error
		exponent, err = strconv.ParseInt(exponentText, 10, 64)
		// An exponent outside int64 cannot match any represented, nonzero
		// source number, even after adjusting for all digits in the frame.
		if err != nil || adjustment > 0 && exponent > math.MaxInt64-adjustment ||
			adjustment < 0 && exponent < math.MinInt64-adjustment {
			return codexConfiguredNumber{}, ErrCodexConfiguredNativeProofUnavailable
		}
	}
	return codexConfiguredNumber{digits: trimmed, exponent: exponent + adjustment, negative: negative}, nil
}
func decodeCodexConfiguredMergedStdio(fields map[string]json.RawMessage, logical string) (codexConfiguredMCP, error) {
	var enabled bool
	if logical == "" || !codexConfiguredNonemptyString(fields["command"]) ||
		bytes.Equal(fields["enabled"], []byte("null")) || json.Unmarshal(fields["enabled"], &enabled) != nil {
		return codexConfiguredMCP{}, ErrCodexConfiguredNativeProofUnavailable
	}
	for field, value := range fields {
		valid := true
		switch field {
		case "command", "enabled", "environment_id":
		case "args":
			valid = codexConfiguredStringArray(value, false)
		case "env_vars":
			valid = codexConfiguredEnvVars(value)
		case "env":
			valid = codexConfiguredStringMap(value)
		case "cwd":
			valid = codexConfiguredNullableString(value)
		case "enabled_tools", "disabled_tools":
			valid = codexConfiguredStringArray(value, true)
		case "startup_timeout_sec", "tool_timeout_sec":
			valid = codexConfiguredTimeout(value)
		default:
			valid = false
		}
		if !valid {
			return codexConfiguredMCP{}, ErrCodexConfiguredNativeProofUnavailable
		}
	}
	return codexConfiguredMCP{name: logical, enabled: enabled, fields: fields}, nil
}
