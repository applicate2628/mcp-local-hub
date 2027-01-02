package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
)

// This receives the state from Trail's public init, for Marketplace's existing
// ProjectService continuation. It does not run init, qualify native hook trust,
// or grant permission to start a backend. The public bin and stamp layout are
// from Trail's package.json, dist/upkeep.js and dist/util/state.js.
func qualifyProjectServiceTrailNativeWiring(ctx context.Context, workspace, contextOverride string, installed globalProjectProviderMetadata) (retErr error) {
	if installed.inspection == nil || installed.binPath != "dist/bin/trail.js" {
		return errors.New("TRAIL_READINESS_LAYOUT_REQUALIFICATION_REQUIRED")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	contextDir, err := trailNativeWiringContext(ctx, root, contextOverride)
	if err != nil {
		return err
	}
	stampPath := filepath.Join(contextDir, ".cache", "wiring-stamp.json")
	raw, err := readTrailNativeWiringFile(ctx, workspace, stampPath)
	if err != nil {
		return errors.Join(errors.New("TRAIL_READINESS_REAL_STAMP_REQUIRED"), err)
	}
	hosts, err := decodeTrailWiringStamp(raw, installed.version)
	if err != nil {
		return err
	}
	for _, host := range hosts {
		wired, err := trailNativeHostWired(ctx, workspace, host)
		if err != nil || !wired {
			return errors.Join(errors.New("TRAIL_READINESS_STAMP_HOST_NOT_CURRENT"), err)
		}
	}
	currentDir, err := trailNativeWiringContext(ctx, root, contextOverride)
	if err != nil || currentDir != contextDir {
		return errors.Join(errors.New("TRAIL_READINESS_CONTEXT_CHANGED"), err)
	}
	current, err := readTrailNativeWiringFile(ctx, workspace, stampPath)
	if err != nil || !bytes.Equal(current, raw) {
		return errors.Join(errors.New("TRAIL_READINESS_STAMP_CHANGED"), err)
	}
	return ctx.Err()
}

// Distinguish the saved project configuration from the process-wide defaults.
// Upkeep would otherwise default a missing opts.mcp to true. The other booleans
// are independent user choices. A generated stamp may also record laptop hosts.
func decodeTrailWiringStamp(raw []byte, installedVersion string) ([]string, error) {
	invalid := errors.New("TRAIL_READINESS_CURRENT_STAMP_REQUIRED")
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil || len(fields) != 4 {
		return nil, invalid
	}
	var version, at string
	var hosts []string
	if json.Unmarshal(fields["version"], &version) != nil || version == "" || version != installedVersion ||
		json.Unmarshal(fields["at"], &at) != nil ||
		json.Unmarshal(fields["hosts"], &hosts) != nil || len(hosts) == 0 || !slices.IsSorted(hosts) {
		return nil, invalid
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		return nil, invalid
	}
	options, err := projectProviderNPMObjectFields(fields["opts"])
	if err != nil || len(options) < 4 || len(options) > 5 {
		return nil, invalid
	}
	if string(bytes.TrimSpace(options["mcp"])) != "false" {
		return nil, errors.New("TRAIL_READINESS_MCP_OPT_OUT_REQUIRED")
	}
	for _, key := range []string{"global", "hooks", "statusline"} {
		switch string(bytes.TrimSpace(options[key])) {
		case "true", "false":
		default:
			return nil, invalid
		}
	}
	if len(options) == 5 {
		var laptop []string
		if json.Unmarshal(options["laptop"], &laptop) != nil || laptop == nil {
			return nil, invalid
		}
		for _, host := range laptop {
			if host == "" || !slices.Contains(hosts, host) {
				return nil, invalid
			}
		}
	}
	for i, host := range hosts {
		if host == "" || (i > 0 && hosts[i-1] == host) {
			return nil, invalid
		}
	}
	return hosts, nil
}

func readTrailNativeWiringFile(ctx context.Context, workspace, relative string) ([]byte, error) {
	return readStateFileBeneathRootNoFollowWithPolicy(ctx, workspace, strings.Split(filepath.Clean(relative), string(filepath.Separator)), stateReadBeneathRootPolicy{
		maxBytes: maxStateFileBytes, allowEmptyExpectedSHA256: true,
	}, nil)
}

func trailNativeWiringContext(ctx context.Context, root *os.Root, override string) (string, error) {
	if override != "" {
		path := trailReadinessResolvePath(root.Name(), override)
		relative, err := filepath.Rel(root.Name(), path)
		if err != nil || !filepath.IsLocal(relative) {
			return "", errors.New("TRAIL_READINESS_CONTEXT_OUTSIDE_PROJECT")
		}
		return relative, nil
	}
	// Project-only counterpart of mapDirFor and repoWiredForTrail. There is no
	// map migration here. If the selected map is missing, the stamp read fails.
	trailMap := filepath.Join(".trail", "cache")
	for _, marker := range []string{trailMap, ".trail/learnings", ".trail/hook.cjs", ".claude/helpers/trail-hooks.cjs", ".claude/skills/trail/SKILL.md"} {
		_, err := root.Stat(filepath.FromSlash(marker))
		if err == nil {
			return trailMap, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	settings, err := readTrailNativeWiringFile(ctx, root.Name(), filepath.Join(".claude", "settings.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if bytes.Contains(settings, []byte("trail-hooks.cjs")) || bytes.Contains(settings, []byte("/.trail/hook.cjs")) {
		return trailMap, nil
	}
	return "graft", nil
}

// Read the local artifacts for the hosts in the saved selection. Shared files
// are evidence only if they still have the section from dist/hosts/sections.js.
// Owned paths follow dist/hosts/registry.js and the Claude setup layout.
func trailNativeHostWired(ctx context.Context, workspace, host string) (bool, error) {
	var path string
	switch host {
	case "agents", "antigravity", "hermes", "pi":
		path = "AGENTS.md"
	case "gemini":
		path = "GEMINI.md"
	case "copilot":
		path = ".github/copilot-instructions.md"
	}
	if path != "" {
		raw, err := readTrailNativeWiringFile(ctx, workspace, filepath.FromSlash(path))
		return err == nil && hasTrailInstructionSection(raw), err
	}
	var ownedPaths []string
	switch host {
	case "claude":
		ownedPaths = []string{".trail/hook.cjs", ".claude/helpers/trail-hooks.cjs", ".claude/skills/trail/SKILL.md", ".claude/helpers/graft-hooks.cjs", ".claude/skills/graft/SKILL.md"}
	case "adal":
		path = ".adal/skills/trail/SKILL.md"
	case "cursor":
		path = ".cursor/rules/trail.mdc"
	case "grok":
		path = ".grok/skills/trail/SKILL.md"
	case "kiro":
		path = ".kiro/steering/trail.md"
	case "windsurf":
		path = ".windsurf/rules/trail.md"
	}
	if path != "" {
		ownedPaths = []string{path, strings.ReplaceAll(path, "trail", "graft")}
	}
	for _, owned := range ownedPaths {
		_, err := readTrailNativeWiringFile(ctx, workspace, filepath.FromSlash(owned))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// A shared file qualifies through a complete, nonempty instruction section.
// Upstream sections.js reads LF and CRLF and recognizes trimmed marker lines.
func hasTrailInstructionSection(raw []byte) bool {
	const trailEnd = "<!-- trail:end -->"
	const graftEnd = "<!-- graft:end -->"
	var expectedEnd string
	var hasBody bool
	for rawLine := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line := bytes.TrimFunc(rawLine, func(r rune) bool {
			// Match JavaScript String.trim(), including a leading UTF-8 BOM.
			return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\v\f\r\n\u2028\u2029\ufeff", r)
		})
		switch string(line) {
		case "<!-- trail:start -->":
			expectedEnd, hasBody = trailEnd, false
		case "<!-- graft:start -->":
			expectedEnd, hasBody = graftEnd, false
		case trailEnd, graftEnd:
			if string(line) == expectedEnd && hasBody {
				return true
			}
			expectedEnd, hasBody = "", false
		case "":
		default:
			hasBody = expectedEnd != ""
		}
	}
	return false
}

// Node's win32 isAbsolute includes a current-drive-rooted operand (\path).
// Resolve its drive from the selected project rather than the process cwd.
func trailReadinessResolvePath(cwd, operand string) string {
	if runtime.GOOS == "windows" && filepath.VolumeName(operand) == "" && len(operand) > 0 && os.IsPathSeparator(operand[0]) {
		return filepath.Clean(filepath.VolumeName(cwd) + operand)
	}
	if !filepath.IsAbs(operand) {
		return filepath.Join(cwd, operand)
	}
	return filepath.Clean(operand)
}
