package perftools

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"mcp-local-hub/internal/process"
)

const (
	versionProbeTimeout     = 5 * time.Second
	versionProbeWaitDelay   = time.Second
	versionProbeOutputLimit = 64 << 10
)

// ToolInfo describes whether a perf tool is available on this host,
// plus the version string scraped from its `--version` output.
// Clients use the JSON rendering of this struct (via resource://tools)
// to decide whether to call a given tool handler or skip it cleanly.
type ToolInfo struct {
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ToolCatalog is the typed record of all four perf-tools the server
// advertises. Constructed once at startup by DetectTools() so per-call
// handler dispatch is a cheap pointer read.
type ToolCatalog struct {
	ClangTidy   *ToolInfo `json:"clang-tidy"`
	Hyperfine   *ToolInfo `json:"hyperfine"`
	LLVMObjdump *ToolInfo `json:"llvm-objdump"`
	IWYU        *ToolInfo `json:"include-what-you-use"`
}

// AsMap exposes the catalog for iteration in tests and JSON rendering.
// The keys match the upstream CLI names (include-what-you-use, not
// iwyu) so users reading the JSON aren't surprised.
func (c *ToolCatalog) AsMap() map[string]*ToolInfo {
	return map[string]*ToolInfo{
		"clang-tidy":           c.ClangTidy,
		"hyperfine":            c.Hyperfine,
		"llvm-objdump":         c.LLVMObjdump,
		"include-what-you-use": c.IWYU,
	}
}

// DetectTools probes PATH for each supported tool and records its
// version. Missing tools are reported as Installed=false with an Error
// string — the server still starts and advertises all four slots so
// clients see a stable catalog.
func DetectTools() *ToolCatalog {
	return &ToolCatalog{
		ClangTidy:   probe("clang-tidy", firstLine),
		Hyperfine:   probe("hyperfine", firstLine),
		LLVMObjdump: probe("llvm-objdump", firstLine),
		IWYU:        probe("include-what-you-use", firstLine),
	}
}

// probe runs `<bin> --version` and extracts the version via versionExtract.
// Returns Installed=false with Error on any failure.
func probe(bin string, versionExtract func(string) string) *ToolInfo {
	path, err := exec.LookPath(bin)
	if err != nil {
		return &ToolInfo{Installed: false, Error: fmt.Sprintf("not on PATH: %v", err)}
	}
	ctx, cancel, cmd := newVersionProbeCommand(path)
	defer cancel()
	out, err := runVersionProbe(ctx, cmd, cmd.Run)
	if err != nil {
		return &ToolInfo{
			Installed: false,
			Path:      path,
			Error:     fmt.Sprintf("--version failed: %v", err),
		}
	}
	return &ToolInfo{
		Installed: true,
		Path:      path,
		Version:   versionExtract(string(out)),
	}
}

// newVersionProbeCommand configures the existing version invocation for the
// resolved executable. The caller owns cancellation.
func newVersionProbeCommand(path string) (context.Context, context.CancelFunc, *exec.Cmd) {
	ctx, cancel := context.WithTimeout(context.Background(), versionProbeTimeout)
	cmd := exec.CommandContext(ctx, path, "--version")
	process.NoConsole(cmd) // suppress console flash on windowsgui parent
	cmd.WaitDelay = versionProbeWaitDelay
	return ctx, cancel, cmd
}

// runVersionProbe uses the stock command's cancellation and wait, and shares
// a bounded buffer as CombinedOutput does. The caller supplies a single-use
// CommandContext and its Run method; tests can supply an in-process Run.
func runVersionProbe(ctx context.Context, cmd *exec.Cmd, run func() error) ([]byte, error) {
	out := cappedBuffer{limit: versionProbeOutputLimit}
	// os/exec serializes writes to the same comparable writer.
	cmd.Stdout, cmd.Stderr = &out, &out

	cancel := cmd.Cancel
	var acknowledged atomic.Bool
	cmd.Cancel = func() error {
		err := cancel()
		if err == nil {
			acknowledged.Store(true)
		}
		return err
	}

	err := run()
	if out.exceeded {
		return nil, errOutputLimitExceeded
	}
	if err != nil {
		// A late context error alone does not explain a settled wait.
		if acknowledged.Load() {
			if cause := ctx.Err(); cause != nil && !errors.Is(err, cause) {
				return nil, errors.Join(err, cause)
			}
		}
		return nil, err
	}
	return out.Bytes(), nil
}

// firstLine trims the tool's --version output to a single user-friendly
// line. Most tools emit "<bin> x.y.z\n<more noise>" — we keep the first
// non-empty line.
func firstLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}
