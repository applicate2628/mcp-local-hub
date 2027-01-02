package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	stamp, err := decodeTrailWiringStamp(raw, installed.version, true)
	if err != nil {
		return err
	}
	for _, host := range stamp.hosts {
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

// VerifyTrailProjectWiring observes the default project-local Trail wiring
// for the selected package version. A false result without an error identifies
// a project that can receive the installer's default wiring. Native hook trust
// and dispatch require their own host verification.
func VerifyTrailProjectWiring(ctx context.Context, projectRoot, version string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !filepath.IsAbs(projectRoot) || strings.TrimSpace(version) == "" {
		return false, errors.New("TRAIL_PROJECT_WIRING_ROOT_AND_VERSION_REQUIRED")
	}
	rootIdentity, err := projectBindingDirectoryIdentity(projectRoot)
	if err != nil {
		return false, err
	}
	stampPath := filepath.Join(".trail", "cache", ".cache", "wiring-stamp.json")
	rawStamp, err := readTrailProjectWiringFile(ctx, projectRoot, stampPath)
	if err != nil {
		return false, err
	}
	var legacyPath string
	var legacyStamp []byte
	if rawStamp == nil {
		legacyPath = filepath.Join("graft", ".cache", "wiring-stamp.json")
		legacyStamp, err = readTrailProjectWiringFile(ctx, projectRoot, legacyPath)
		if err != nil {
			return false, err
		}
	}
	const agentsPath = "AGENTS.md"
	rawAgents, err := readTrailProjectWiringFile(ctx, projectRoot, agentsPath)
	if err != nil {
		return false, err
	}
	sections := scanTrailInstructionSections(rawAgents)
	if sections.conflict {
		return false, errors.New("TRAIL_PROJECT_WIRING_AGENTS_SECTION_CONFLICT")
	}
	if rawStamp == nil && sections.trail {
		return false, errors.New("TRAIL_PROJECT_WIRING_CURRENT_SECTION_WITHOUT_STAMP")
	}
	savedStamp := rawStamp
	if savedStamp == nil {
		savedStamp = legacyStamp
	}
	current := false
	if savedStamp != nil {
		stamp, err := decodeTrailWiringStamp(savedStamp, "", false)
		if err != nil {
			return false, err
		}
		if !slices.Contains(stamp.hosts, "agents") || stamp.mcp || !stamp.hooks {
			return false, errors.New("TRAIL_PROJECT_WIRING_SETTINGS_CONFLICT")
		}
		current = rawStamp != nil && stamp.version == version && sections.trail
		if !current && (len(stamp.hosts) != 1 || stamp.global || !stamp.statusline || len(stamp.laptop) != 0) {
			return false, errors.New("TRAIL_PROJECT_WIRING_REINIT_SETTINGS_CONFLICT")
		}
		if current {
			for _, host := range stamp.hosts {
				if host == "agents" {
					continue // AGENTS.md was checked above.
				}
				wired, err := trailNativeHostWired(ctx, projectRoot, host)
				if err != nil || !wired {
					return false, errors.Join(errors.New("TRAIL_PROJECT_WIRING_HOST_UNVERIFIED"), err)
				}
			}
		}
	}
	for _, input := range []struct {
		path string
		raw  []byte
	}{{stampPath, rawStamp}, {agentsPath, rawAgents}, {legacyPath, legacyStamp}} {
		if input.path == "" {
			continue
		}
		reread, err := readTrailProjectWiringFile(ctx, projectRoot, input.path)
		if err != nil {
			return false, err
		}
		if (input.raw == nil) != (reread == nil) || !bytes.Equal(reread, input.raw) {
			return false, fmt.Errorf("TRAIL_PROJECT_WIRING_CHANGED: %s", input.path)
		}
	}
	currentIdentity, err := projectBindingDirectoryIdentity(projectRoot)
	if err != nil || currentIdentity != rootIdentity {
		return false, errors.Join(errors.New("TRAIL_PROJECT_WIRING_ROOT_CHANGED"), err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return current, nil
}

// Only the native reader's lone open-missing outcome qualifies as absent.
func readTrailProjectWiringFile(ctx context.Context, projectRoot, path string) ([]byte, error) {
	raw, err := readTrailNativeWiringFile(ctx, projectRoot, path)
	if err != nil {
		readErr, direct := err.(*StateFileReadError)
		if direct && readErr.Operation != "open-root" && stateReadBeneathRootAbsent(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read Trail project wiring %s: %w", path, err)
	}
	return raw, nil
}

type trailWiringStamp struct {
	version                        string
	hosts, laptop                  []string
	global, mcp, hooks, statusline bool
}

// Distinguish the saved project configuration from the process-wide defaults.
// Upkeep would otherwise default a missing opts.mcp to true. The other booleans
// are independent user choices. A generated stamp may also record laptop hosts.
func decodeTrailWiringStamp(raw []byte, installedVersion string, requireMCPOptOut bool) (trailWiringStamp, error) {
	var stamp trailWiringStamp
	invalid := errors.New("TRAIL_READINESS_CURRENT_STAMP_REQUIRED")
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil || len(fields) != 4 {
		return trailWiringStamp{}, invalid
	}
	var at string
	if json.Unmarshal(fields["version"], &stamp.version) != nil || stamp.version == "" ||
		(requireMCPOptOut && stamp.version != installedVersion) ||
		json.Unmarshal(fields["at"], &at) != nil ||
		json.Unmarshal(fields["hosts"], &stamp.hosts) != nil || len(stamp.hosts) == 0 || !slices.IsSorted(stamp.hosts) {
		return trailWiringStamp{}, invalid
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		return trailWiringStamp{}, invalid
	}
	options, err := projectProviderNPMObjectFields(fields["opts"])
	if err != nil || len(options) < 4 || len(options) > 5 {
		return trailWiringStamp{}, invalid
	}
	if requireMCPOptOut && string(bytes.TrimSpace(options["mcp"])) != "false" {
		return trailWiringStamp{}, errors.New("TRAIL_READINESS_MCP_OPT_OUT_REQUIRED")
	}
	for _, option := range []struct {
		key   string
		value *bool
	}{{"mcp", &stamp.mcp}, {"global", &stamp.global}, {"hooks", &stamp.hooks}, {"statusline", &stamp.statusline}} {
		switch string(bytes.TrimSpace(options[option.key])) {
		case "true":
			*option.value = true
		case "false":
		default:
			return trailWiringStamp{}, invalid
		}
	}
	if len(options) == 5 {
		if json.Unmarshal(options["laptop"], &stamp.laptop) != nil || stamp.laptop == nil {
			return trailWiringStamp{}, invalid
		}
		for _, host := range stamp.laptop {
			if host == "" || !slices.Contains(stamp.hosts, host) {
				return trailWiringStamp{}, invalid
			}
		}
	}
	for i, host := range stamp.hosts {
		if host == "" || (i > 0 && stamp.hosts[i-1] == host) {
			return trailWiringStamp{}, invalid
		}
	}
	return stamp, nil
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
	sections := scanTrailInstructionSections(raw)
	return sections.trail || sections.graft
}

type trailInstructionSections struct {
	trail, graft, conflict bool
}

func scanTrailInstructionSections(raw []byte) trailInstructionSections {
	const trailEnd = "<!-- trail:end -->"
	const graftEnd = "<!-- graft:end -->"
	var sections trailInstructionSections
	var expectedEnd string
	var hasBody, seenStart bool
	for rawLine := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line := bytes.TrimFunc(rawLine, func(r rune) bool {
			// Match JavaScript String.trim(), including a leading UTF-8 BOM.
			return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\v\f\r\n\u2028\u2029\ufeff", r)
		})
		switch string(line) {
		case "<!-- trail:start -->":
			sections.conflict = sections.conflict || seenStart
			seenStart = true
			expectedEnd, hasBody = trailEnd, false
		case "<!-- graft:start -->":
			sections.conflict = sections.conflict || seenStart
			seenStart = true
			expectedEnd, hasBody = graftEnd, false
		case trailEnd, graftEnd:
			if string(line) != expectedEnd {
				sections.conflict = true
			} else if hasBody {
				sections.trail = sections.trail || expectedEnd == trailEnd
				sections.graft = sections.graft || expectedEnd == graftEnd
			}
			expectedEnd, hasBody = "", false
		case "":
		default:
			hasBody = expectedEnd != ""
		}
	}
	sections.conflict = sections.conflict || expectedEnd != ""
	return sections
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
