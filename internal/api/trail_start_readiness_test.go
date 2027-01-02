package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyTrailProjectWiring(t *testing.T) {
	const (
		version = "0.35.3"
		stamp   = `{"version":"0.35.3","at":"2027-01-02T01:00:00Z","hosts":["agents"],"opts":{"global":false,"mcp":false,"hooks":true,"statusline":true}}`
		trail   = "\ufeff\t<!-- trail:start --> \r\nProject Trail instructions\r\n <!-- trail:end -->\r\n"
		graft   = "<!-- graft:start -->\nProject Graft instructions\n<!-- graft:end -->\n"
	)
	oldStamp := strings.Replace(stamp, version, "0.32.0", 1)
	multipleHosts := strings.Replace(stamp, `["agents"]`, `["agents","antigravity"]`, 1)
	directMCP := strings.Replace(stamp, `"mcp":false`, `"mcp":true`, 1)
	for _, tc := range []struct {
		name, stamp, agents string
		legacy, current     bool
		wantError           string
	}{
		{name: "unwired project", agents: "# Project only\n"},
		{name: "unstamped legacy", agents: graft},
		{name: "legacy stamped", stamp: oldStamp, agents: graft, legacy: true},
		{name: "current", stamp: stamp, agents: trail, current: true},
		{name: "retains current additional hosts", stamp: multipleHosts, agents: trail, current: true},
		{name: "retains current statusline preference", stamp: strings.Replace(stamp, `"statusline":true`, `"statusline":false`, 1), agents: trail, current: true},
		{name: "older stamp", stamp: oldStamp, agents: trail},
		{name: "missing AGENTS", stamp: stamp},
		{name: "legacy instructions under current stamp", stamp: stamp, agents: graft},
		{name: "current instructions without stamp", agents: trail, wantError: "CURRENT_SECTION_WITHOUT_STAMP"},
		{name: "mismatched marker pair", stamp: stamp, agents: strings.Replace(trail, "trail:end", "graft:end", 1), wantError: "AGENTS_SECTION_CONFLICT"},
		{name: "multiple managed sections", stamp: stamp, agents: trail + graft, wantError: "AGENTS_SECTION_CONFLICT"},
		{name: "disabled hooks", stamp: strings.Replace(stamp, `"hooks":true`, `"hooks":false`, 1), agents: trail, wantError: "SETTINGS_CONFLICT"},
		{name: "direct transport", stamp: directMCP, agents: trail, wantError: "SETTINGS_CONFLICT"},
		{name: "legacy direct transport", stamp: directMCP, agents: graft, legacy: true, wantError: "SETTINGS_CONFLICT"},
		{name: "different explicit host selection", stamp: strings.Replace(stamp, `["agents"]`, `["claude"]`, 1), agents: trail, wantError: "SETTINGS_CONFLICT"},
		{name: "stale additional host selection", stamp: multipleHosts, agents: graft, wantError: "REINIT_SETTINGS_CONFLICT"},
		{name: "stale global setting", stamp: strings.Replace(oldStamp, `"global":false`, `"global":true`, 1), agents: trail, wantError: "REINIT_SETTINGS_CONFLICT"},
		{name: "unsupported explicit host", stamp: strings.Replace(stamp, `["agents"]`, `["agents","unknown"]`, 1), agents: trail, wantError: "HOST_UNVERIFIED"},
		{name: "malformed stamp", stamp: "{", agents: graft, wantError: "CURRENT_STAMP_REQUIRED"},
		{name: "missing direct transport option", stamp: strings.Replace(stamp, `"mcp":false,`, "", 1), agents: graft, wantError: "CURRENT_STAMP_REQUIRED"},
		{name: "duplicate options", stamp: strings.Replace(stamp, `"mcp":false`, `"mcp":true,"mcp":false`, 1), agents: trail, wantError: "CURRENT_STAMP_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := hardenedTempDir(t)
			if tc.stamp != "" {
				contextDir := filepath.Join(".trail", "cache")
				if tc.legacy {
					contextDir = "graft"
				}
				writeTrailColdFixtureFile(t, filepath.Join(project, contextDir, ".cache", "wiring-stamp.json"), tc.stamp)
			}
			if tc.agents != "" {
				writeTrailColdFixtureFile(t, filepath.Join(project, "AGENTS.md"), tc.agents)
			}
			got, err := VerifyTrailProjectWiring(t.Context(), project, version)
			if tc.wantError != "" {
				if got || err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("VerifyTrailProjectWiring = %v, %v, want false with %s", got, err, tc.wantError)
				}
				return
			}
			if got != tc.current || err != nil {
				t.Fatalf("VerifyTrailProjectWiring = %v, %v, want %v without error", got, err, tc.current)
			}
		})
	}
}

func TestVerifyTrailProjectWiringRefusesUnverifiedFileState(t *testing.T) {
	const version = "0.35.3"
	project := hardenedTempDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if current, err := VerifyTrailProjectWiring(ctx, project, version); current || err != context.Canceled {
		t.Fatalf("canceled verification = %v, %v", current, err)
	}
	if current, err := VerifyTrailProjectWiring(t.Context(), filepath.Join(project, "missing"), version); current || err == nil {
		t.Fatalf("missing root = %v, %v", current, err)
	}
	if err := os.Mkdir(filepath.Join(project, "AGENTS.md"), 0700); err != nil {
		t.Fatal(err)
	}
	if current, err := VerifyTrailProjectWiring(t.Context(), project, version); current || err == nil {
		t.Fatalf("unsafe AGENTS path with no stamp = %v, %v", current, err)
	}
}
