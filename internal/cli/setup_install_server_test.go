package cli

// Tests for the `mcphub setup --server <name>` headless single-server
// install flag (ROADMAP "setup --server headless flag").
//
// Stub setup side effects before invoking the command. Option tests intercept
// Install; the admission failure test instead stops inside the real Install
// at the frozen probe, before mutation. Keep both fixtures hermetic.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/daemon_env_overlay"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/gui"
)

// seedSetupInstallManifests seeds a hermetic installed-server catalog via
// MCPHUB_MANIFEST_DIR_OVERRIDE so ManifestList() (consulted by
// validateSetupServerArg) sees EXACTLY the named servers — no leakage from the
// binary's embedded shipped set. Mirrors seedSetupHyphenInstalledManifests.
func seedSetupInstallManifests(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", dir)
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatalf("mkdir manifest %q: %v", name, err)
		}
		body := "name: " + name + "\nkind: global\ntransport: stdio-bridge\ncommand: go\n"
		if err := os.WriteFile(filepath.Join(dir, name, "manifest.yaml"), []byte(body), 0o600); err != nil {
			t.Fatalf("write manifest %q: %v", name, err)
		}
	}
}

// stubSetupSideEffects replaces the bootstrap / LSP-router / watchdog seams
// with no-ops so `setup` neither copies a binary nor touches Task Scheduler /
// client configs, and intercepts the install step. It returns the observed
// server name and the fully constructed InstallOpts passed to the seam.
func stubSetupSideEffects(t *testing.T) (*string, *api.InstallOpts) {
	t.Helper()
	stubUnelevatedSetup(t)
	origBootstrap := setupBootstrapFn
	origRouter := setupLSPClientRouterFn
	origWatchdog := setupWatchdogFn
	origInstall := setupInstallServerFn
	t.Cleanup(func() {
		setupBootstrapFn = origBootstrap
		setupLSPClientRouterFn = origRouter
		setupWatchdogFn = origWatchdog
		setupInstallServerFn = origInstall
	})
	setupBootstrapFn = func(io.Writer) error { return nil }
	setupWatchdogFn = func(io.Writer, bool) error { return nil }
	setupLSPClientRouterFn = func(bool) (*api.LSPClientRouterReport, error) {
		return &api.LSPClientRouterReport{}, nil
	}

	installed := new(string)
	*installed = "<not-called>"
	observed := new(api.InstallOpts)
	setupInstallServerFn = func(opts api.InstallOpts) error {
		*installed = opts.Server
		*observed = opts
		_, _ = io.WriteString(opts.Writer, "installed "+opts.Server+"\n")
		return nil
	}
	return installed, observed
}

// TestSetupCommand_ServerInstallsKnownManifest verifies that
// `mcphub setup --server <known>` validates and routes the name to the
// install seam (the same code path the install command uses).
func TestSetupCommand_ServerInstallsKnownManifest(t *testing.T) {
	seedSetupInstallManifests(t, "serena", "memory")
	installed, opts := stubSetupSideEffects(t)

	stdout, _, err := runSetupCmd(t, "--server", "serena")
	if err != nil {
		t.Fatalf("setup --server serena: %v", err)
	}
	if opts.SeedOverlay == nil {
		t.Fatal("setup --server did not request overlay seeding")
	}
	if *installed != "serena" {
		t.Fatalf("install seam got %q, want serena", *installed)
	}
	if !strings.Contains(stdout, "installed serena") {
		t.Fatalf("stdout missing install confirmation; got %q", stdout)
	}
}

// TestSetupCommand_ServerUnknownFailsLoudBeforeMutation verifies that an
// unknown --server value fails the whole command up front, BEFORE bootstrap /
// watchdog / install side effects run, and that the error names the unknown
// server.
func TestSetupCommand_ServerUnknownFailsLoudBeforeMutation(t *testing.T) {
	seedSetupInstallManifests(t, "serena", "memory")

	origBootstrap := setupBootstrapFn
	origRouter := setupLSPClientRouterFn
	origWatchdog := setupWatchdogFn
	origInstall := setupInstallServerFn
	t.Cleanup(func() {
		setupBootstrapFn = origBootstrap
		setupLSPClientRouterFn = origRouter
		setupWatchdogFn = origWatchdog
		setupInstallServerFn = origInstall
	})
	var bootstrapCalls, installCalls int
	setupBootstrapFn = func(io.Writer) error { bootstrapCalls++; return nil }
	setupWatchdogFn = func(io.Writer, bool) error { return nil }
	setupLSPClientRouterFn = func(bool) (*api.LSPClientRouterReport, error) {
		return &api.LSPClientRouterReport{}, nil
	}
	setupInstallServerFn = func(api.InstallOpts) error { installCalls++; return nil }

	_, _, err := runSetupCmd(t, "--server", "does-not-exist")
	if err == nil {
		t.Fatal("setup --server with an unknown name must error")
	}
	if !strings.Contains(err.Error(), "does-not-exist") || !strings.Contains(err.Error(), "unknown server") {
		t.Fatalf("error should name the unknown server; got %v", err)
	}
	if bootstrapCalls != 0 {
		t.Fatalf("bootstrap ran %d time(s) before validation rejected the name; want 0 (fail-loud-before-mutation)", bootstrapCalls)
	}
	if installCalls != 0 {
		t.Fatalf("install ran %d time(s) for an unknown server; want 0", installCalls)
	}
}

// TestSetupCommand_NoServerFlagSkipsInstall verifies that omitting --server
// leaves the default flow unchanged: the install seam is never called.
func TestSetupCommand_NoServerFlagSkipsInstall(t *testing.T) {
	seedSetupInstallManifests(t, "serena")
	installed, _ := stubSetupSideEffects(t)

	if _, _, err := runSetupCmd(t); err != nil {
		t.Fatalf("setup (no --server): %v", err)
	}
	if *installed != "<not-called>" {
		t.Fatalf("install seam ran for %q with no --server flag; want no call", *installed)
	}
}

func TestSetupCommand_ServerSuppliesVerifiedLiveGUIPort(t *testing.T) {
	for _, tc := range []struct {
		name             string
		explicitListener bool
	}{
		{name: "explicit_nondefault", explicitListener: true},
		{name: "auto_assigned", explicitListener: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedSetupInstallManifests(t, "serena")
			installed, observed := stubSetupSideEffects(t)
			root := t.TempDir()
			t.Setenv("LOCALAPPDATA", root)
			t.Setenv("XDG_STATE_HOME", root)
			t.Setenv("HOME", root)

			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/ping" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": os.Getpid()})
			})
			srv := httptest.NewUnstartedServer(handler)
			if tc.explicitListener {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatalf("bind explicit GUI test listener: %v", err)
				}
				srv.Listener = listener
			}
			srv.Start()
			t.Cleanup(srv.Close)
			livePort := installTestPortFromURL(t, srv.URL)
			if livePort == config.ReservedGUIPort {
				t.Fatalf("test listener unexpectedly used default GUI port %d", livePort)
			}
			appDir := filepath.Join(root, "mcp-local-hub")
			if err := os.MkdirAll(appDir, 0o700); err != nil {
				t.Fatalf("mkdir GUI state dir: %v", err)
			}
			if err := gui.WritePidport(filepath.Join(appDir, "gui.pidport"), os.Getpid(), livePort); err != nil {
				t.Fatalf("write GUI pidport: %v", err)
			}

			if _, _, err := runSetupCmd(t, "--server", "serena"); err != nil {
				t.Fatalf("setup --server serena: %v", err)
			}
			if *installed != "serena" {
				t.Fatalf("install seam got %q, want serena", *installed)
			}
			if observed.GUIPort != livePort {
				t.Fatalf("constructed InstallOpts.GUIPort = %d, want verified live port %d", observed.GUIPort, livePort)
			}
		})
	}
}

// TestValidateSetupServerArg covers the pure validation helper directly.
func TestValidateSetupServerArg(t *testing.T) {
	seedSetupInstallManifests(t, "serena", "memory")

	if err := validateSetupServerArg(""); err != nil {
		t.Fatalf("empty server name should be a no-op success; got %v", err)
	}
	if err := validateSetupServerArg("  "); err != nil {
		t.Fatalf("whitespace-only server name should be a no-op success; got %v", err)
	}
	if err := validateSetupServerArg("serena"); err != nil {
		t.Fatalf("known server should validate; got %v", err)
	}
	err := validateSetupServerArg("nope")
	if err == nil {
		t.Fatal("unknown server must error")
	}
	if !strings.Contains(err.Error(), "available:") {
		t.Fatalf("error should list available servers; got %v", err)
	}
}

func TestSetupInstallSeedsSelectedDaemon(t *testing.T) {
	state := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	path := filepath.Join(state, overlayBaseName)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bin := filepath.Join(home, ".cargo", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "fixture-tool"), []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	_, opts := stubSetupSideEffects(t)
	if err := runSetupInstallServer(io.Discard, "fixture"); err != nil {
		t.Fatal(err)
	}
	m := &config.ServerManifest{Name: "fixture", RequiredBinaries: []string{"fixture-tool"}, Daemons: []config.DaemonSpec{{Name: "one"}, {Name: "two"}}}
	if opts.SeedOverlay == nil {
		t.Fatal("missing install hook")
	}
	if err := opts.SeedOverlay(context.Background(), m, "one"); err != nil {
		t.Fatal(err)
	}
	ov, err := daemon_env_overlay.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Daemons) != 1 || ov.Daemons[`\mcp-local-hub-fixture-one`].Env["PATH"] != bin+string(os.PathListSeparator)+"${parent_path}" {
		t.Fatalf("seeded rows = %+v", ov.Daemons)
	}
}

// TestSetupCommand_ServerAdmissionFailure exercises the real one-shot Install.
// Keep the bootstrap, scheduler, and router isolated, and refuse the frozen
// descriptor before a process, client write, or supervisor mutation is possible.
func TestSetupCommand_ServerAdmissionFailure(t *testing.T) {
	_, manifests := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	fixture := installAdoptTestFixture(t)
	const name = "setup-admission"
	manifest := fmt.Sprintf(`name: %s
kind: global
transport: stdio-bridge
command: go
base_args: [version]
daemons:
  - name: default
    port: %d
client_bindings: []
`, name, pickFreePort(t))
	writeFile(t, filepath.Join(manifests, name, "manifest.yaml"), manifest)
	stubSetupSideEffects(t)
	setupInstallServerFn = nil
	refusal := errors.New("synthetic setup admission refusal")
	calls := 0
	t.Cleanup(api.SetFrozenStdioBridgeAdmissionForTest(func(_ context.Context, reqs []api.FrozenStdioBridgeAdmissionRequest) error {
		calls++
		if len(reqs) != 1 || reqs[0].ManifestName != name || reqs[0].DaemonName != "default" {
			t.Errorf("unexpected admission requests: %+v", reqs)
		}
		return refusal
	}))
	_, _, err := runSetupCmd(t, "--server", name)
	if calls != 1 || !errors.Is(err, refusal) {
		t.Fatalf("setup admission calls=%d error=%v", calls, err)
	}
	if fixture.scheduler.mutationCalls != 0 || fixture.startOwnerCalls != 0 || len(fixture.backend.enableCalls) > 0 {
		t.Fatal("failed setup admission reached a scheduler or owner mutation")
	}
}
