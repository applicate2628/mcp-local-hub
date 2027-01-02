package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/config"
)

func TestFixedDaemonManagedTrailRefusesBeforeLaunch(t *testing.T) {
	const managed = "project-service-trail-1234abcd"
	const defaultDaemon = "  - name: default\n    port: 9134\n"
	const alternateDaemon = "  - name: alternate\n    port: 9135\n"
	barrier := errors.New("ordinary daemon launch boundary")
	cases := []struct {
		name, server, transport, rows, selected string
		stopAtBarrier, wantGuard                bool
	}{
		{name: "missing manifest", server: managed, selected: "default", stopAtBarrier: true},
		{name: "native HTTP replacement", server: managed, transport: "native-http", rows: defaultDaemon, selected: "default", stopAtBarrier: true},
		{name: "additional daemon", server: managed, transport: "stdio-bridge", rows: defaultDaemon + alternateDaemon, selected: "default", stopAtBarrier: true},
		{name: "alternate daemon", server: managed, transport: "stdio-bridge", rows: alternateDaemon, selected: "alternate", stopAtBarrier: true},
		{name: "no provenance row", server: managed, transport: "stdio-bridge", rows: defaultDaemon, selected: "default", wantGuard: true},
		{name: "ordinary Trail project", server: "trail-project-671a9214", transport: "stdio-bridge", rows: defaultDaemon, selected: "default", stopAtBarrier: true},
		{name: "ordinary non-Trail service", server: "fixture-non-trail", transport: "stdio-bridge", rows: defaultDaemon, selected: "default", stopAtBarrier: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, state := t.TempDir(), apitest.HardenedTempDir(t)
			t.Cleanup(api.SetDaemonStateRootForTest(state))
			t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", root)
			t.Setenv("LOCALAPPDATA", state)
			t.Setenv("XDG_STATE_HOME", state)
			t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
			t.Setenv(daemonOverlayAppliedEnvVar, "")
			t.Setenv(daemonOverlayKeysEnvVar, "")
			t.Setenv(daemonOverlayPathEnvVar, filepath.Join(state, overlayBaseName))

			// Preparing this file can resolve and fingerprint the candidate. Its
			// contents cannot execute even if a regression attempts to spawn it.
			image := filepath.Join(root, "inert.exe")
			if err := os.WriteFile(image, []byte("inert prepared launch fixture\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.transport != "" {
				dir := filepath.Join(root, tc.server)
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				raw := fmt.Sprintf("name: %s\nkind: global\ntransport: %s\ncommand: %q\ndaemons:\n%s",
					tc.server, tc.transport, filepath.ToSlash(image), tc.rows)
				if _, err := config.ParseManifest(strings.NewReader(raw)); err != nil {
					t.Fatalf("invalid fixture manifest: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			calls := 0
			cmd := newDaemonCmdWithLaunchBarrier(func() error {
				calls++
				if tc.stopAtBarrier {
					return barrier
				}
				return nil
			})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--server", tc.server, "--daemon", tc.selected})
			err := cmd.Execute()

			if tc.server != managed {
				if !errors.Is(err, barrier) || calls != 1 {
					t.Fatalf("ordinary selection error = %v, boundary calls = %d", err, calls)
				}
				return
			}
			if !errors.Is(err, api.ErrTrailRuntimeStartUnavailable) {
				t.Fatalf("managed selection did not refuse: %v", err)
			}
			logPath := filepath.Join(state, "mcp-local-hub", "logs", tc.server+"-"+tc.selected+".log")
			if tc.wantGuard {
				raw, logErr := os.ReadFile(logPath)
				if calls != 1 || logErr != nil || !strings.Contains(string(raw), "host.Start: "+api.ErrTrailRuntimeStartUnavailable.Error()+": PROVISIONED_RECORD_REQUIRED") {
					t.Fatalf("expected prepared launch to reach the guard, boundary calls = %d, diagnostic error = %v", calls, logErr)
				}
				return
			}
			if calls != 0 {
				t.Fatalf("unsafe managed selection reached launch preparation %d times", calls)
			}
			if _, logErr := os.Stat(logPath); !os.IsNotExist(logErr) {
				t.Fatalf("unsafe managed selection reached launch diagnostics: %v", logErr)
			}
		})
	}
}
