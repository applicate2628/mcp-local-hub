// Package cbuild implements the mcp-cbuild tool set: CMake configure/build/test
// and vcpkg dependency management, plus the single multi-format build-output
// diagnostics parser. It is fully self-contained and imports no mcphub
// internal packages.
package cbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mcp-local-hub/internal/cbuild/mcp"
)

// Default per-call exec timeouts (each clamped to the hard cap in exec.go).
const (
	defaultConfigureTimeout = 5 * time.Minute
	defaultBuildTimeout     = 10 * time.Minute
	defaultTestTimeout      = 30 * time.Minute
	defaultWorkflowTimeout  = 40 * time.Minute
	defaultCleanTimeout     = 5 * time.Minute
	defaultVcpkgTimeout     = 30 * time.Minute
	defaultQueryTimeout     = 2 * time.Minute
)

// builder carries the launch-time default working directory shared by every
// tool.
type builder struct {
	defaultDir   string
	configuredMu sync.Mutex
	configured   map[configuredCacheKey]string
	operationsMu sync.Mutex
	operations   map[string]*projectOperation
}

type configuredCacheKey struct {
	sourceDir string
	preset    string
}

// Tools constructs the 10 mcp-cbuild tools bound to defaultDir (used when a
// tool call omits working_dir).
func Tools(defaultDir string) []mcp.Tool {
	b := &builder{defaultDir: defaultDir, configured: make(map[configuredCacheKey]string)}
	return []mcp.Tool{
		b.cmakeListPresets(),
		b.cmakeConfigure(),
		b.cmakeBuild(),
		b.cmakeTest(),
		b.cmakeWorkflow(),
		b.cmakeClean(),
		b.vcpkgInstall(),
		b.vcpkgList(),
		b.vcpkgManifest(),
		b.vcpkgSearch(),
	}
}

// funcTool is a small adapter from a handler function to the mcp.Tool
// interface.
type funcTool struct {
	name        string
	title       string
	description string
	schema      map[string]any
	handler     func(ctx context.Context, args json.RawMessage) (any, error)
}

func (t *funcTool) Name() string                { return t.name }
func (t *funcTool) Title() string               { return t.title }
func (t *funcTool) Description() string         { return t.description }
func (t *funcTool) InputSchema() map[string]any { return t.schema }
func (t *funcTool) Call(ctx context.Context, args json.RawMessage) (any, error) {
	return t.handler(ctx, args)
}

// workingDir resolves the effective working directory for a call. An empty
// arg falls back to the launch default; a provided value must be an absolute,
// existing directory.
func (b *builder) workingDir(raw string) (string, error) {
	dir := raw
	if dir == "" {
		dir = b.defaultDir
	}
	if dir == "" {
		if cwd, err := os.Getwd(); err == nil {
			dir = cwd
		}
	}
	if raw != "" && !filepath.IsAbs(raw) {
		return "", mcp.NewParamError("working_dir must be an absolute path: %q", raw)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", mcp.NewParamError("working_dir does not exist or is not a directory: %q", dir)
	}
	return dir, nil
}

// decodeArgs unmarshals the tools/call arguments into v, treating an
// absent/null arguments object as an empty struct. A decode failure is a
// caller (param) error.
func decodeArgs(raw json.RawMessage, v any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(trimmed, v); err != nil {
		return mcp.NewParamError("invalid arguments: %v", err)
	}
	return nil
}

// timeoutOrDefault resolves the same bounded execution budget for the
// command and its response wait. Compare seconds before converting to a
// duration so an oversized client value cannot overflow into a short wait.
func timeoutOrDefault(sec int, def time.Duration) time.Duration {
	if sec <= 0 {
		return def
	}
	if sec > int(hardCapTimeout/time.Second) {
		return hardCapTimeout
	}
	return time.Duration(sec) * time.Second
}

// ToolCallCompletionBudget reports the admitted execution and wait/cleanup
// budget for a CBuild tools/call. Untimed or invalid calls return zero so the
// transport keeps its default. The transport owns reply delivery time.
func ToolCallCompletionBudget(params json.RawMessage) time.Duration {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return 0
	}
	var fallback time.Duration
	switch call.Name {
	case "cmake_configure":
		fallback = defaultConfigureTimeout
	case "cmake_build":
		fallback = defaultBuildTimeout
	case "cmake_test":
		fallback = defaultTestTimeout
	case "cmake_workflow":
		fallback = defaultWorkflowTimeout
	case "cmake_clean":
		fallback = defaultCleanTimeout
	case "vcpkg_install":
		fallback = defaultVcpkgTimeout
	case "vcpkg_list", "vcpkg_search":
		fallback = defaultQueryTimeout
	default:
		return 0
	}
	var args struct {
		TimeoutSec int `json:"timeout_sec"`
	}
	if err := decodeArgs(call.Arguments, &args); err != nil {
		return 0
	}
	return timeoutOrDefault(args.TimeoutSec, fallback) + waitDelay
}

// --- JSON Schema builders ----------------------------------------------------

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func strArrayProp(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func strMapProp(desc string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{"type": "string"},
		"description":          desc,
	}
}

// workingDirProp is the shared working_dir property description.
func workingDirProp() map[string]any {
	return strProp("Absolute path to the project directory (holds CMakePresets.json / vcpkg.json). Defaults to the server launch directory.")
}
