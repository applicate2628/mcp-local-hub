//go:build windows

package api_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/cli"
	"mcp-local-hub/internal/daemon"
)

func TestFixedDaemonTrailColdRuntimeDispatch(t *testing.T) {
	cases := []struct {
		name, stage string
		state       api.AdoptOperationState
		change      func(*testing.T, *api.TrailColdRuntimeFixtureForTest)
	}{
		{
			name: "pending provenance", stage: "PROVISIONED_RECORD_REQUIRED",
			state: api.AdoptOperationStateAdopting,
		},
		{
			name: "ambiguous provenance", stage: "PROVISIONED_RECORD_UNAVAILABLE",
			state: api.AdoptOperationStateDefined,
			change: func(t *testing.T, f *api.TrailColdRuntimeFixtureForTest) {
				f.DuplicateProvenanceForTest(t)
			},
		},
		{
			name: "stale wiring receipt", stage: "NATIVE_WIRING_UNQUALIFIED",
			state: api.AdoptOperationStateDefined,
			change: func(t *testing.T, f *api.TrailColdRuntimeFixtureForTest) {
				rewriteTrailRuntimeCommandFixture(t, f.StampPath, func(raw []byte) []byte {
					return bytes.Replace(raw, []byte("19.0.0"), []byte("18.0.0"), 1)
				})
			},
		},
		{
			name: "stale prepared profile receipt", stage: "PREPARED_PROFILE_CHANGED",
			state: api.AdoptOperationStateDefined,
			change: func(t *testing.T, f *api.TrailColdRuntimeFixtureForTest) {
				rewriteTrailRuntimeCommandFixture(t, f.NodePath, func(raw []byte) []byte {
					return append(bytes.Clone(raw), []byte("\nreplaced inert provider image\n")...)
				})
			},
		},
		{
			name: "replaced workspace identity", stage: "PREPARED_PROFILE_CHANGED",
			state: api.AdoptOperationStateDefined,
			change: func(t *testing.T, f *api.TrailColdRuntimeFixtureForTest) {
				previous := filepath.Join(filepath.Dir(f.Workspace), "previous-workspace")
				if err := os.Rename(f.Workspace, previous); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.Workspace, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"AGENTS.md", "graph"} {
					if err := os.Rename(filepath.Join(previous, name), filepath.Join(f.Workspace, name)); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
		{
			name: "changed selected manifest", stage: "MANIFEST_GENERATION_CHANGED",
			state: api.AdoptOperationStateDefined,
			change: func(t *testing.T, f *api.TrailColdRuntimeFixtureForTest) {
				rewriteTrailRuntimeCommandFixture(t, f.ManifestPath, func(raw []byte) []byte {
					return append(bytes.Clone(raw), []byte("\n# changed manifest generation\n")...)
				})
			},
		},
		{
			name: "valid defined record without authority", stage: "STARTUP_SOURCE_REQUALIFICATION_REQUIRED",
			state: api.AdoptOperationStateDefined,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := api.NewTrailColdRuntimeFixtureForTest(t)
			t.Setenv("LOCALAPPDATA", fixture.StateDir)
			t.Setenv("MCPHUB_DAEMON_ENV_OVERLAY_APPLIED", "")
			t.Setenv("MCPHUB_DAEMON_ENV_OVERLAY_KEYS", "")
			t.Setenv("MCPHUB_DAEMON_ENV_OVERLAY_PATH", filepath.Join(fixture.StateDir, "missing-overlay.yaml"))
			// Restrict the real resolver to the fixture's inert node.exe.
			t.Setenv("PATH", filepath.Dir(fixture.NodePath))
			t.Setenv("PATHEXT", ".EXE")
			t.Setenv("NoDefaultCurrentDirectoryInExePath", "1")

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			profile := preparedTrailRuntimeCommandProfile(t, ctx, fixture)
			fixture.PublishForTest(t, ctx, profile, tc.state)
			if tc.change != nil {
				tc.change(t, fixture)
			}

			command := cli.NewRootCmd()
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"daemon", "--server", fixture.Name, "--daemon", "default"})
			err := command.ExecuteContext(ctx)
			want := "host.Start: " + api.ErrTrailRuntimeStartUnavailable.Error() + ": " + tc.stage
			if !errors.Is(err, api.ErrTrailRuntimeStartUnavailable) || !strings.Contains(err.Error(), want) {
				t.Fatalf("fixed daemon: %v, want %s", err, want)
			}
		})
	}
}

func preparedTrailRuntimeCommandProfile(t *testing.T, ctx context.Context, fixture *api.TrailColdRuntimeFixtureForTest) api.ProjectServiceExecutionProfile {
	t.Helper()
	raw, err := os.ReadFile(fixture.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	launch, err := daemon.CaptureStdioLaunchContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	manifest, spec, err := launch.ParseFixedDaemonLaunchManifest(bytes.NewReader(raw), fixture.Name, "default")
	if err != nil {
		t.Fatal(err)
	}
	host, err := daemon.NewPreparedStdioHost(ctx, daemon.StdioLaunchInputs{
		Context: launch,
		Config: daemon.HostConfig{
			Command: manifest.Command, Args: daemon.StdioArguments(manifest.BaseArgs, spec.ExtraArgs), WorkingDir: spec.Cwd,
			MCPProtocolCompatibilityProfile: spec.MCPProtocolCompatibilityProfile,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := host.PreparedLaunch()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := prepared.ProjectServiceExecutionProfile(ctx)
	if err != nil || profile.CommandPath != fixture.NodePath {
		t.Fatalf("expected inert fixture image, command = %q, error = %v", profile.CommandPath, err)
	}
	return profile
}

func rewriteTrailRuntimeCommandFixture(t *testing.T, path string, change func([]byte) []byte) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	after := change(before)
	if bytes.Equal(before, after) {
		t.Fatalf("fixture change had no effect on %s", filepath.Base(path))
	}
	if err := os.WriteFile(path, after, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledTrailManifestUsesSelectedNodeDespitePath(t *testing.T) {
	fixture := api.NewTrailColdRuntimeFixtureForTest(t)
	other := filepath.Join(t.TempDir(), "node.exe")
	if err := os.WriteFile(other, []byte("unapproved inert Node marker"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(other)+string(os.PathListSeparator)+filepath.Dir(fixture.NodePath))
	t.Setenv("PATHEXT", ".EXE")
	t.Setenv("NoDefaultCurrentDirectoryInExePath", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	profile := preparedTrailRuntimeCommandProfile(t, ctx, fixture)
	contents, err := os.ReadFile(profile.CommandPath)
	if err != nil || !bytes.Contains(contents, []byte("interpreter identity fixture")) {
		t.Fatalf("prepared command did not select the approved inert Node marker: %v", err)
	}
}
