package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

func TestLoadSerenaManifestForMigrateCarriesExactRawHash(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "serena")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "name: serena\nkind: global\ntransport: stdio-bridge\ncommand: go\nbase_args: [version]\nenv: {}\ndaemons:\n  - name: default\n    port: 9484\nclient_bindings: []\n# exact-byte marker\n"
	if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", root)
	_, got, err := loadSerenaManifestForMigrateFn()
	if err != nil {
		t.Fatal(err)
	}
	if want := api.ManifestHashContent([]byte(raw)); got != want {
		t.Fatalf("hash=%q, want exact raw hash %q", got, want)
	}
}

func seedMigrateRoutingSettings(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	neutralizeClientConfigPathEnv(t, home)
	stateRoot := apitest.HardenedTempDir(t)
	t.Setenv("LOCALAPPDATA", stateRoot)
	t.Setenv("XDG_DATA_HOME", stateRoot)
	path := api.SettingsPath()
	apitest.HardenedDir(t, filepath.Dir(path))
	if err := api.WriteStateFileBytesAtomic(path, []byte(body)); err != nil {
		t.Fatalf("write routing settings: %v", err)
	}
	return home
}

func interceptMigrateSerenaReconcile(t *testing.T, fn func(context.Context, api.SerenaReconcileOpts) (*api.MigrateReport, error)) {
	t.Helper()
	original := reconcileSerenaClientsToRouterFn
	reconcileSerenaClientsToRouterFn = fn
	t.Cleanup(func() { reconcileSerenaClientsToRouterFn = original })
}

func TestMigrateSerenaReconcileUsesVerifiedLiveGUIAuthority(t *testing.T) {
	const livePort = 19425
	seedMigrateRoutingSettings(t, "mcp_front.routing_target: gui\ngui_server.port: \"9125\"\n")
	allClients := clients.AllClients()
	claude := allClients["claude-code"]
	if claude == nil {
		t.Fatal("claude-code client adapter unavailable")
	}

	var observed api.SerenaReconcileOpts
	interceptMigrateSerenaReconcile(t, func(ctx context.Context, opts api.SerenaReconcileOpts) (*api.MigrateReport, error) {
		observed = opts
		opts.PidportPath = "synthetic-gui.pidport"
		opts.ReadPidport = func(string) (int, int, error) { return 4242, livePort, nil }
		opts.VerifyIdentity = func(context.Context, int, int) error { return nil }
		opts.Ping = func(_ context.Context, port int) error {
			if port != livePort {
				return fmt.Errorf("readiness probed port %d, want live GUI port %d", port, livePort)
			}
			return nil
		}
		opts.Clients = map[string]clients.Client{"claude-code": claude}
		opts.ClientsInclude = []string{"claude-code"}
		opts.DryRun = true
		return api.ReconcileSerenaClientsToRouter(ctx, opts)
	})

	report, err := reconcileSerenaClientsFn(context.Background(), io.Discard)
	if err != nil {
		t.Fatalf("GUI migration must accept verified live port drift: %v", err)
	}
	if observed.RoutingTarget != nil {
		t.Fatalf("GUI migration passed frozen persisted target %+v; want nil so the API owns live discovery", *observed.RoutingTarget)
	}
	if len(report.Applied) != 1 || report.Applied[0].URL != "http://127.0.0.1:19425/serena/mcp" {
		t.Fatalf("GUI migration report = %+v, want verified live router URL", report)
	}
}

func TestMigrateSerenaReconcileRetainsExactFrontAuthority(t *testing.T) {
	const frontPort = 19426
	seedMigrateRoutingSettings(t, "mcp_front.routing_target: front\nmcp_front.routing_generation: \"7\"\nmcp_front.routing_admitted_port: \"19426\"\n")
	allClients := clients.AllClients()
	claude := allClients["claude-code"]
	if claude == nil {
		t.Fatal("claude-code client adapter unavailable")
	}

	var observed api.SerenaReconcileOpts
	interceptMigrateSerenaReconcile(t, func(ctx context.Context, opts api.SerenaReconcileOpts) (*api.MigrateReport, error) {
		observed = opts
		opts.PidportPath = "synthetic-gui.pidport"
		opts.ReadPidport = func(string) (int, int, error) {
			t.Fatal("FRONT authority consumed GUI pidport metadata")
			return 0, 0, nil
		}
		opts.VerifyIdentity = func(context.Context, int, int) error {
			t.Fatal("FRONT authority invoked GUI identity verification")
			return nil
		}
		opts.Ping = func(_ context.Context, port int) error {
			if port != frontPort {
				return fmt.Errorf("readiness probed port %d, want admitted FRONT port %d", port, frontPort)
			}
			return nil
		}
		opts.Clients = map[string]clients.Client{"claude-code": claude}
		opts.ClientsInclude = []string{"claude-code"}
		opts.DryRun = true
		return api.ReconcileSerenaClientsToRouter(ctx, opts)
	})

	report, err := reconcileSerenaClientsFn(context.Background(), io.Discard)
	if err != nil {
		t.Fatalf("FRONT migration reconcile: %v", err)
	}
	want := api.ClientRoutingTarget{Mode: api.MCPFrontRoutingTargetFront, Port: frontPort, Generation: 7}
	if observed.RoutingTarget == nil || *observed.RoutingTarget != want {
		t.Fatalf("FRONT migration target = %+v, want exact %+v", observed.RoutingTarget, want)
	}
	if len(report.Applied) != 1 || report.Applied[0].URL != "http://127.0.0.1:19426/serena/mcp" {
		t.Fatalf("FRONT migration report = %+v, want admitted FRONT router URL", report)
	}
}

func TestMigrateSerenaReconcileGUIObservationFailuresWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name           string
		readPidport    func(string) (int, int, error)
		verifyIdentity func(context.Context, int, int) error
		ping           func(context.Context, int) error
	}{
		{
			name:        "missing",
			readPidport: func(string) (int, int, error) { return 0, 0, os.ErrNotExist },
		},
		{
			name:           "stale",
			readPidport:    func(string) (int, int, error) { return 4242, 19425, nil },
			verifyIdentity: func(context.Context, int, int) error { return errors.New("recorded process is not alive") },
		},
		{
			name:        "zero",
			readPidport: func(string) (int, int, error) { return 4242, 0, nil },
		},
		{
			name:           "refused_identity",
			readPidport:    func(string) (int, int, error) { return 4242, 19425, nil },
			verifyIdentity: func(context.Context, int, int) error { return errors.New("listener owner image refused") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedMigrateRoutingSettings(t, "mcp_front.routing_target: gui\ngui_server.port: \"9125\"\n")
			allClients := clients.AllClients()
			claude := allClients["claude-code"]
			if claude == nil {
				t.Fatal("claude-code client adapter unavailable")
			}
			configPath := claude.ConfigPath()
			if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
				t.Fatalf("mkdir client config dir: %v", err)
			}
			before := []byte("{}\n")
			if err := os.WriteFile(configPath, before, 0o600); err != nil {
				t.Fatalf("seed client config: %v", err)
			}

			interceptMigrateSerenaReconcile(t, func(ctx context.Context, opts api.SerenaReconcileOpts) (*api.MigrateReport, error) {
				opts.PidportPath = "synthetic-gui.pidport"
				opts.ReadPidport = tc.readPidport
				opts.VerifyIdentity = tc.verifyIdentity
				opts.Ping = tc.ping
				opts.Clients = map[string]clients.Client{"claude-code": claude}
				opts.ClientsInclude = []string{"claude-code"}
				return api.ReconcileSerenaClientsToRouter(ctx, opts)
			})

			_, err := reconcileSerenaClientsFn(context.Background(), io.Discard)
			if !errors.Is(err, api.ErrSerenaReconcileGUINotLive) {
				t.Fatalf("error = %v, want ErrSerenaReconcileGUINotLive", err)
			}
			after, readErr := os.ReadFile(configPath)
			if readErr != nil {
				t.Fatalf("read client config: %v", readErr)
			}
			if !bytes.Equal(after, before) {
				t.Fatalf("client config changed after refused GUI observation: before=%q after=%q", before, after)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Test harness.
//
// All tests run under -tags=test_state_path_env so api.DaemonStateDir() and
// api.DefaultRegistryPath() resolve from env vars (LOCALAPPDATA / USERPROFILE on
// Windows; XDG_STATE_HOME / HOME on POSIX) into a per-test temp dir instead of
// the real per-user state dir. The state dir is where the driver writes
// supervisor-intent.json.
// ---------------------------------------------------------------------------

type migrateSerenaTestEnvOptions struct {
	canonicalRuntimeFixture bool
}

// migrateSerenaTestEnv redirects state, registry and home resolution into a
// fresh per-test tree and creates an inert canonical file. Omitted options
// preserve default runtime-product selection; canonicalRuntimeFixture selects
// this constructor's file through the restore-bound API test seam. Returns the
// resolved state directory and manifest override directory.
func migrateSerenaTestEnv(t *testing.T, opts ...migrateSerenaTestEnvOptions) (stateDir, manifestDir string) {
	t.Helper()
	if len(opts) > 1 {
		t.Fatal("migrateSerenaTestEnv accepts at most one options value")
	}
	root := t.TempDir()
	// Hardened (single-user-safe) supervisor state dir, mirroring production's
	// owner-only %LOCALAPPDATA%, so the migrate's gated WriteStateFileAtomic
	// stays on the relax path. This was added in pr301 r5 when an absent intent
	// on a delete-capable dir resolved strict=TRUE (so a plain t.TempDir() on a
	// broadened RAM-disk / 0755-$TMPDIR host made the gated write refuse). pr301
	// r9 reverted that absent-strict over-reach (an absent intent now relaxes
	// regardless of broadening), so the hardened root is REDUNDANT for the
	// strict verdict — retained as the correct production-mirroring posture.
	// HOME must satisfy the client-parent gate before any descendants are
	// created. Only manifestDir stays plain, outside the state-file pipeline.
	stateDir = apitest.HardenedTempDir(t)
	bindMigrateSerenaTestState(t, stateDir)
	return stateDir, migrateSerenaTestEnvWithRoots(t, root, stateDir, true, opts...)
}

// Bind both test state resolvers before preparing the fixture. The qualified
// caller retains this binding until after its native namespace is closed.
func bindMigrateSerenaTestState(t *testing.T, stateDir string) {
	t.Helper()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", stateDir)
}

func migrateSerenaTestEnvWithRoots(t *testing.T, root, stateDir string, createInertCanonical bool, opts ...migrateSerenaTestEnvOptions) string {
	t.Helper()
	manifestDir := filepath.Join(root, "manifests")
	home := apitest.HardenedDir(t, filepath.Join(root, "home"))
	for _, d := range []string{manifestDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Reset the process-global strict-mode-intent cache so each test resolves
	// fresh against its OWN (hardened) state dir rather than inheriting a value
	// pinned by whichever test ran first. This matters because
	// OperatorRequiresSingleUserHome lazily caches the supervisor-intent
	// strict_mode bit once per process: without this reset, the first test that
	// resolves it against a PRESENT supervisor-intent.json carrying
	// strict_mode=true (the operator's real one on a strict host, or a sibling
	// test's) would — via the pr301 r10 GATE-FREE read — cache strict=TRUE for
	// the whole binary, and the migrate's broadened-parent WriteStateFileAtomic
	// would then wrongly refuse. These tests exercise the interlock/cutover, NOT
	// strict-mode posture. (pr301 r9 reverted the absent-on-delete-capable-dir →
	// strict over-reach and r10 removed the present-unreadable → strict gated
	// read; this cache reset now guards only the present-strict_mode=true
	// gate-free pollution path.)
	api.ResetStrictModeIntentCacheForTest()
	t.Cleanup(api.ResetStrictModeIntentCacheForTest)

	// The registry (api.DefaultRegistryPath) resolves from LOCALAPPDATA
	// (Windows) / XDG_STATE_HOME (POSIX); ensureCanonicalMcphubPresent +
	// os.UserHomeDir resolve from USERPROFILE (Windows) / HOME (POSIX). Point
	// all of them at the per-test tree so nothing touches real state.
	t.Setenv("LOCALAPPDATA", stateDir)
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestDir)
	// HOME/USERPROFILE/LOCALAPPDATA cover only 4 of the 47 adapters in
	// clients.AllClients(). This fixture drives a REAL InstallParsedManifest,
	// whose executeInstallToWithSymlinkConsents enumerates the whole registry
	// (internal/api/install.go:2887) and WRITES an entry into every selected
	// client's config. Without the line below the vscode / cursor / mimocode /
	// opencode adapters resolved to the operator's live files and the install
	// wrote into them. neutralizeClientConfigPathEnv
	// (client_config_env_isolation_test.go) is the single owner of that env set;
	// the escape was caught by the client-config sandbox audit
	// (internal/clients/config_path_sandbox_audit.go).
	neutralizeClientConfigPathEnv(t, home)

	if createInertCanonical {
		// Create the inert canonical fixture at <home>/.local/bin/mcphub[.exe].
		// Opted-in downstream install tests select it through the existing test seam.
		canonicalDir := filepath.Join(home, ".local", "bin")
		if err := api.SecureCreateParentDirForConfigLock(canonicalDir); err != nil {
			t.Fatalf("mkdir canonical dir: %v", err)
		}
		canonicalName := "mcphub"
		if runtime.GOOS == "windows" {
			canonicalName = "mcphub.exe"
		}
		if err := os.WriteFile(filepath.Join(canonicalDir, canonicalName), []byte(""), 0o755); err != nil {
			t.Fatalf("write fake canonical mcphub: %v", err)
		}
		if len(opts) == 1 && opts[0].canonicalRuntimeFixture {
			restoreCanonical := api.SetTestCanonicalMcphubPath(filepath.Join(canonicalDir, canonicalName))
			t.Cleanup(restoreCanonical)
		}
	}
	// Create the resolved registry parent before callers seed its payload.
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("resolve registry path: %v", err)
	}
	if err := api.SecureCreateParentDirForConfigLock(filepath.Dir(regPath)); err != nil {
		t.Fatalf("create registry parent: %v", err)
	}
	return manifestDir
}

func TestMigrateSerenaTestEnv_CanonicalFixtureSelectionRestoresBaseline(t *testing.T) {
	baseline := filepath.Join(t.TempDir(), "canonical-baseline")
	if err := os.WriteFile(baseline, []byte(""), 0o755); err != nil {
		t.Fatal(err)
	}
	restoreBaseline := api.SetTestCanonicalMcphubPath(baseline)
	t.Cleanup(restoreBaseline)

	t.Run("omitted", func(t *testing.T) {
		migrateSerenaTestEnv(t)
		got, err := api.RuntimeMcphubExecutable()
		if err != nil || got != baseline {
			t.Fatalf("omitted canonical fixture selection = %q, %v; want baseline %q", got, err, baseline)
		}
	})
	if got, err := api.RuntimeMcphubExecutable(); err != nil || got != baseline {
		t.Fatalf("after omitted child canonical selection = %q, %v; want baseline %q", got, err, baseline)
	}

	t.Run("opt-in", func(t *testing.T) {
		migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
		want := filepath.Join(os.Getenv("HOME"), ".local", "bin", api.MCPHubBinaryName())
		got, err := api.RuntimeMcphubExecutable()
		if err != nil || got != want || got == baseline {
			t.Fatalf("opt-in canonical fixture selection = %q, %v; want owned fixture %q distinct from baseline %q", got, err, want, baseline)
		}
		if info, err := os.Stat(got); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("selected owned canonical fixture is not present as a regular file: %v", err)
		}
	})
	if got, err := api.RuntimeMcphubExecutable(); err != nil || got != baseline {
		t.Fatalf("after opt-in child canonical selection = %q, %v; want restored baseline %q", got, err, baseline)
	}
}

// seedSerenaManifest writes a serena/manifest.yaml into the override dir with
// the given body. The driver reads it via api.ManifestGet("serena").
func seedSerenaManifest(t *testing.T, manifestDir, body string) string {
	t.Helper()
	dir := filepath.Join(manifestDir, "serena")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir serena manifest dir: %v", err)
	}
	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write serena manifest: %v", err)
	}
	return path
}

// legacy2DaemonManifestYAML is the legacy claude+codex shape (command: go so the
// real Preflight LookPath passes; the in-memory builder reuses this command).
const legacy2DaemonManifestYAML = `name: serena
kind: global
transport: native-http
command: go
base_args:
  - --from
  - git+https://example/serena
  - serena
  - start-mcp-server
  - --transport
  - streamable-http
env:
  PYTHONUNBUFFERED: "1"
daemons:
  - name: claude
    context: claude-code
    port: 9121
    extra_args: [--context, claude-code]
  - name: codex
    context: codex
    port: 9122
    extra_args: [--context, codex]
weekly_refresh: false
`

// alreadyMigratedManifestYAML is the dynamic-pool target shape (daemon_template
// present, no daemons[]).
const alreadyMigratedManifestYAML = `name: serena
kind: workspace-scoped
transport: native-http
command: go
base_args:
  - --from
  - git+https://example/serena
  - serena
daemon_template:
  context: codex
  port_pool:
    start: 9150
    end: 9199
  extra_args_template:
    - --project
    - ${workspace.path}
weekly_refresh: false
`

// malformedManifestYAML is a partial/malformed shape: 3 daemons, no template.
const malformedManifestYAML = `name: serena
kind: global
transport: native-http
command: go
daemons:
  - name: claude
    context: claude-code
    port: 9121
  - name: codex
    context: codex
    port: 9122
  - name: extra
    context: other
    port: 9123
weekly_refresh: false
`

// stubInstall overrides installParsedManifestFn for the test scope and returns
// a restore func.
func stubInstall(t *testing.T, fn func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error)) func() {
	t.Helper()
	orig := installParsedManifestFn
	installParsedManifestFn = fn
	return func() { installParsedManifestFn = orig }
}

// Caller tests supply DATA outcomes without issuing prepared API authority.
func callerMigrateSerenaInstallOperationForTest(installer *api.API) (migrateSerenaInstallOperation, error) {
	return migrateSerenaInstallOperation{
		prepare: func(context.Context, *config.ServerManifest, api.InstallParsedManifestOpts) error { return nil },
		install: func(ctx context.Context, manifest *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error, error) {
			path, err := installParsedManifestFn(ctx, installer, manifest, opts)
			return path, err, nil
		},
	}, nil
}

func TestMigrateSerenaInstallOperationBindingsFailBeforeEffects(t *testing.T) {
	factoryCause := errors.New("controlled operation factory refusal")
	for _, tc := range []struct {
		name   string
		change func(*migrateSerenaRunDeps)
		want   string
	}{
		{"zero dependencies", func(d *migrateSerenaRunDeps) { *d = migrateSerenaRunDeps{} }, "applied-install error binding"},
		{"missing registry acquire", func(d *migrateSerenaRunDeps) { d.acquireInitialRegistry = nil }, "registry acquire binding"},
		{"missing API factory", func(d *migrateSerenaRunDeps) { d.newInstallAPI = nil }, "install API factory binding"},
		{"missing operation factory", func(d *migrateSerenaRunDeps) { d.newInstallOperation = nil }, "install operation factory binding"},
		{"nil API", func(d *migrateSerenaRunDeps) { d.newInstallAPI = func() *api.API { return nil } }, "install API is unavailable"},
		{"factory refusal", func(d *migrateSerenaRunDeps) {
			d.newInstallOperation = func(*api.API) (migrateSerenaInstallOperation, error) {
				return migrateSerenaInstallOperation{}, factoryCause
			}
		}, "controlled operation factory refusal"},
		{"missing prepare", func(d *migrateSerenaRunDeps) {
			d.newInstallOperation = func(*api.API) (migrateSerenaInstallOperation, error) {
				return migrateSerenaInstallOperation{install: func(context.Context, *config.ServerManifest, api.InstallParsedManifestOpts) (string, error, error) {
					t.Fatal("partial operation reached install")
					return "", nil, nil
				}}, nil
			}
		}, "operation prepare binding"},
		{"missing install", func(d *migrateSerenaRunDeps) {
			d.newInstallOperation = func(*api.API) (migrateSerenaInstallOperation, error) {
				return migrateSerenaInstallOperation{prepare: func(context.Context, *config.ServerManifest, api.InstallParsedManifestOpts) error {
					t.Fatal("partial operation reached preparation")
					return nil
				}}, nil
			}
		}, "operation install binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, manifests := migrateSerenaTestEnv(t)
			manifestPath := seedSerenaManifest(t, manifests, legacy2DaemonManifestYAML)
			seedSerenaWorkspaceNoPort(t, t.TempDir())
			registryPath, err := api.DefaultRegistryPath()
			if err != nil {
				t.Fatal(err)
			}
			client, err := clients.NewClaudeCode()
			if err != nil {
				t.Fatal(err)
			}
			clientPath := client.ConfigPath()
			if err := api.SecureCreateParentDirForConfigLock(filepath.Dir(clientPath)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(clientPath, []byte("{\"mcpServers\":{}}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			intentPath := filepath.Join(root, "supervisor-intent.json")
			if err := os.WriteFile(intentPath, []byte("{\"version\":1,\"daemons\":[]}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := map[string][]byte{}
			for _, path := range []string{manifestPath, registryPath, clientPath, intentPath} {
				before[path], err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			effects := 0
			defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) { effects++; return nil, nil })()
			defer stubReap(t, func(context.Context, io.Writer) error { effects++; return nil })()
			defer stubStart(t, func(context.Context, io.Writer) error { effects++; return nil })()
			defer stubInstall(t, func(context.Context, *api.API, *config.ServerManifest, api.InstallParsedManifestOpts) (string, error) {
				effects++
				return "", nil
			})()
			deps := defaultMigrateSerenaRunDeps()
			deps.acquireInitialRegistry = func(*api.Registry) (func() error, error) {
				effects++
				return nil, errors.New("unexpected registry acquire")
			}
			tc.change(&deps)
			err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), io.Discard, deps)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("binding error=%v, want %q", err, tc.want)
			}
			if tc.name == "factory refusal" && !errors.Is(err, factoryCause) {
				t.Fatalf("operation factory cause lost: %v", err)
			}
			if effects != 0 {
				t.Fatalf("unbound operation reached %d downstream effects", effects)
			}
			for path, preimage := range before {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(preimage, after) {
					t.Errorf("binding refusal changed %s: %v", path, err)
				}
			}
		})
	}
}

// stubReconcile overrides reconcileSerenaClientsFn for the test scope.
func stubReconcile(t *testing.T, fn func(ctx context.Context, w io.Writer) (*api.MigrateReport, error)) func() {
	t.Helper()
	orig := reconcileSerenaClientsFn
	reconcileSerenaClientsFn = fn
	return func() { reconcileSerenaClientsFn = orig }
}

// stubReap overrides migrateSerenaReapFn for the test scope (the §7.1
// reap-first primitive — runs BEFORE the spec-bearing intent write).
func stubReap(t *testing.T, fn func(ctx context.Context, w io.Writer) error) func() {
	t.Helper()
	orig := migrateSerenaReapFn
	migrateSerenaReapFn = fn
	return func() { migrateSerenaReapFn = orig }
}

// stubStart overrides migrateSerenaStartFn for the test scope (starts the
// successor supervisor AFTER the intent write commits).
func stubStart(t *testing.T, fn func(ctx context.Context, w io.Writer) error) func() {
	t.Helper()
	orig := migrateSerenaStartFn
	migrateSerenaStartFn = fn
	return func() { migrateSerenaStartFn = orig }
}

// stubSupervisorHealthy overrides migrateSerenaSupervisorHealthyFn for the test
// scope (Fix 5 idempotency-recovery health probe). The default impl probes the
// real supervisor lock / IPC; tests inject a deterministic verdict.
func stubSupervisorHealthy(t *testing.T, fn func() (bool, error)) func() {
	t.Helper()
	orig := migrateSerenaSupervisorHealthyFn
	migrateSerenaSupervisorHealthyFn = fn
	return func() { migrateSerenaSupervisorHealthyFn = orig }
}

// stubSupervisorRunning overrides migrateSerenaSupervisorRunningFn for the test
// scope (finding #3 pre-reap liveness probe). The default impl probes the real
// supervisor lock; cutover tests inject a deterministic verdict — true to model
// a running supervisor that gets reaped, false to model the no-supervisor cutover
// (write + start, no reap).
func stubSupervisorRunning(t *testing.T, fn func() (bool, error)) func() {
	t.Helper()
	orig := migrateSerenaSupervisorRunningFn
	migrateSerenaSupervisorRunningFn = fn
	return func() { migrateSerenaSupervisorRunningFn = orig }
}

// stubStartSupported overrides migrateSerenaStartSupportedFn for the test scope
// (finding #3 preflight). The default impl is the per-platform binding (true on
// Windows, false elsewhere); tests inject a deterministic verdict so the
// unsupported-start preflight can be exercised on any host (these tests run on
// Windows where the real binding returns true).
func stubStartSupported(t *testing.T, fn func() bool) func() {
	t.Helper()
	orig := migrateSerenaStartSupportedFn
	migrateSerenaStartSupportedFn = fn
	return func() { migrateSerenaStartSupportedFn = orig }
}

// stubAcquireInterlock overrides acquireSupervisorInterlockFn for the test scope
// (Phase 2 interlock seam). The default per-platform binding only acquires a real
// lock on Windows; tests inject a deterministic acquire so the interlock lifetime
// (held across reap→write→start, released before the start) is exercised on any
// host. realInterlockAcquire below is the canonical stub: it acquires the REAL
// supervisor.lock on the gate's exact path (api.DaemonStateDir()), matching the
// Windows production binding cross-platform.
func stubAcquireInterlock(t *testing.T, fn func(context.Context) (*migrateSerenaInterlock, error)) func() {
	t.Helper()
	orig := acquireSupervisorInterlockFn
	acquireSupervisorInterlockFn = fn
	return func() { acquireSupervisorInterlockFn = orig }
}

// realInterlockAcquire uses the production observed owner on Windows. POSIX
// caller fixtures retain the historical quiet real-lock adapter, without a native
// observed-close claim. Neither form overwrites the supervisor owner sidecar.
func realInterlockAcquire(ctx context.Context) (*migrateSerenaInterlock, error) {
	if runtime.GOOS == "windows" {
		return defaultAcquireMigrateSerenaInterlock(ctx)
	}
	// Portable caller fixtures retain the historical real-lock adapter. The
	// observed single-attempt native owner is Windows-only; these tests do not
	// claim its native close proof on POSIX.
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		return nil, err
	}
	lock, err := api.AcquireSupervisorLockQuiet(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		return nil, err
	}
	released := false
	return &migrateSerenaInterlock{
		borrow: func(ctx context.Context, body func(api.InstallParsedManifestBypass) error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return body(lock.AllowSpecBearingWriteBypass())
		},
		close: func() error {
			if !released {
				released = true
				lock.Release()
			}
			return nil
		},
	}, nil
}

// seedSerenaWorkspace registers one serena workspace (sentinel row) WITH a port,
// rooted at an existing dir (so the install fan-out does not prune it as stale).
func seedSerenaWorkspace(t *testing.T, wsPath string) {
	t.Helper()
	seedSerenaWorkspaceWithPort(t, wsPath, 9150)
}

// seedSerenaWorkspaceNoPort registers a serena workspace WITHOUT a port so the
// migrate driver allocates one (the registry mutation rollback must undo).
func seedSerenaWorkspaceNoPort(t *testing.T, wsPath string) {
	t.Helper()
	seedSerenaWorkspaceWithPort(t, wsPath, 0)
}

func seedSerenaWorkspaceWithPort(t *testing.T, wsPath string, port int) {
	t.Helper()
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey:  api.WorkspaceKey(wsPath),
		WorkspacePath: wsPath,
		Language:      api.SerenaLanguageSentinel,
		Backend:       "serena",
		Port:          port,
	}); err != nil {
		t.Fatalf("put serena workspace: %v", err)
	}
	if err := reg.Save(); err != nil {
		t.Fatalf("save registry: %v", err)
	}
}

// loadRegistrySerenaPorts returns the workspace_key → port map of serena rows.
func loadRegistrySerenaPorts(t *testing.T, regPath string) map[string]int {
	t.Helper()
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	out := map[string]int{}
	for _, e := range reg.SerenaEntries() {
		out[e.WorkspaceKey] = e.Port
	}
	return out
}

// ---------------------------------------------------------------------------
// 1. Already-migrated → idempotent exit-0.
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// 2. Malformed → error.
// ---------------------------------------------------------------------------

func TestMigrateSerena_Malformed_Errors(t *testing.T) {
	_, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, malformedManifestYAML)

	installInvoked := false
	restoreInstall := stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})
	defer restoreInstall()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("malformed manifest must error")
	}
	if !strings.Contains(err.Error(), "unrecognized state") || !strings.Contains(err.Error(), "manual reconciliation") {
		t.Errorf("error should name the malformed-state detection; got %v", err)
	}
	if installInvoked {
		t.Errorf("malformed manifest must fail before any install")
	}
}

// ---------------------------------------------------------------------------
// 3. Empty registry (zero workspaces) → installs zero-workspace intent, success.
//    claim #7 guard. Uses the REAL install so the zero-row intent is actually
//    written; reconcile + restart are stubbed (no live GUI; no spec rows means
//    the driver skips the restart anyway).
// ---------------------------------------------------------------------------

func TestMigrateSerena_EmptyRegistry_InstallsZeroWorkspaceIntent(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	reconcileInvoked := false
	reapInvoked := false
	startInvoked := false
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapInvoked = true
		return nil
	})
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
		startInvoked = true
		return nil
	})
	defer restoreStart()

	// No serena workspaces registered → registry stays empty.
	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("empty-registry migrate must succeed (claim #7); got error: %v", err)
	}
	// Intent file written with ZERO serena daemon rows.
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("empty-registry migrate must write supervisor-intent.json; read err = %v", err)
	}
	for _, d := range intent.Daemons {
		if d.Server == "serena" {
			t.Errorf("zero-workspace install must write no serena daemon rows; found %+v", d)
		}
	}
	if intent.HasRuntimeSpecRow() {
		t.Errorf("zero-workspace install must have no runtime_spec rows")
	}
	// reconcile runs (clients still get pointed at the router); reap + start do
	// NOT (no spec-bearing write → no old-supervisor split-brain risk → no
	// cutover reap-first sequence).
	if !reconcileInvoked {
		t.Errorf("client-reconcile should run even on a zero-workspace migrate")
	}
	if reapInvoked {
		t.Errorf("no candidate workspaces → §7.1 reap must be skipped")
	}
	if startInvoked {
		t.Errorf("no candidate workspaces → §7.1 supervisor start must be skipped")
	}
	if !strings.Contains(buf.String(), "zero daemon rows") {
		t.Errorf("output should explain the zero-workspace install; got %q", buf.String())
	}
	// Fix 6: a NON-cutover (zero workspaces, no reap) must NOT print the outage
	// warning — the legacy daemons stay online.
	if strings.Contains(buf.String(), "briefly takes serena OFFLINE") {
		t.Errorf("a zero-workspace install must NOT print the cutover outage warning; got %q", buf.String())
	}
}

// ---------------------------------------------------------------------------
// 5. Driver rollback restores the registry on install failure (reap-first
//    ordering: reconcile + reap have ALREADY run by the time the install/intent
//    write fails). The deferred outer rollback restores the prior registry rows;
//    the recovery start fires to restore a running supervisor (the still-on-disk
//    OLD intent), and the reconcile-restore undo runs.
// ---------------------------------------------------------------------------

func TestMigrateSerena_RollbackRestoresRegistry_OnInstallFailure(t *testing.T) {
	_, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a serena workspace WITHOUT a port so the driver allocates one
	// (the registry mutation the rollback must undo).
	ws := t.TempDir()
	seedSerenaWorkspaceNoPort(t, ws)
	// Model a running supervisor so the cutover reaps it; the reap is what makes
	// the recovery start fire after the install failure (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install path (which then fails) runs on non-Windows
	// CI too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	// Snapshot the registry BEFORE the migrate.
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	beforeReg := loadRegistrySerenaPorts(t, regPath)

	// Reconcile + reap succeed (they run BEFORE the install in the reap-first
	// ordering); the install/intent write then fails. Its OWN inner rollback
	// already ran by contract; the driver's outer stack must then restore the
	// registry + reconcile, and the recovery start must fire (a supervisor was
	// reaped, so a successor must be restored to read the still-on-disk OLD
	// intent — never leave no-supervisor-running silently).
	reconcileRan := false
	reapRan := false
	recoveryStartRan := false
	restoreInstall := stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		return "", errors.New("synthetic install failure (intent write)")
	})
	defer restoreInstall()
	restoreReconcile := stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileRan = true
		return &api.MigrateReport{}, nil
	})
	defer restoreReconcile()
	restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapRan = true
		return nil
	})
	defer restoreReap()
	restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
		recoveryStartRan = true
		return nil
	})
	defer restoreStart()

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps)
	if err == nil {
		t.Fatal("install failure must propagate as a migrate error")
	}
	if !strings.Contains(err.Error(), "synthetic install failure") {
		t.Errorf("error should carry the install failure; got %v", err)
	}
	if !reconcileRan || !reapRan {
		t.Errorf("reap-first ordering: reconcile + reap must run BEFORE the install (reconcile=%v reap=%v)", reconcileRan, reapRan)
	}
	if !recoveryStartRan {
		t.Errorf("recovery invariant: a supervisor was reaped then the write failed, so the recovery start must fire to restore a running supervisor")
	}

	// The registry must be restored to its pre-migrate serena port state.
	afterReg := loadRegistrySerenaPorts(t, regPath)
	if len(afterReg) != len(beforeReg) {
		t.Fatalf("registry row count changed after rollback: before=%v after=%v", beforeReg, afterReg)
	}
	for key, port := range beforeReg {
		if afterReg[key] != port {
			t.Errorf("registry rollback mismatch for %s: before port=%d, after port=%d", key, port, afterReg[key])
		}
	}
}

// TestMigrateSerena_RegistryRollback_SurgicalPreservesConcurrentSerenaRow is the
// finding #1 regression guard. The registry rollback (restoreSerenaRegistryRelocking)
// runs after the lock was released during the reconcile/reap window (round-2
// Fix 3), so a CONCURRENT `mcphub workspace register` for serena may have
// committed a NEW serena row during that window. The old blanket
// "drop every serena row, re-add the snapshot" reset DELETED that concurrent
// row even though the migrate never touched it. The surgical restore must
// revert ONLY the snapshotted workspace keys and leave the concurrent serena
// row (and any non-serena row) intact.
func TestMigrateSerena_RegistryRollback_SurgicalPreservesConcurrentSerenaRow(t *testing.T) {
	migrateSerenaTestEnv(t)
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	// Snapshot = the serena rows as the migrate saw them BEFORE allocation:
	// workspace A with NO port yet (the migrate would allocate one).
	wsA := api.WorkspaceKey("/ws/a")
	snapshot := []api.WorkspaceEntry{{
		WorkspaceKey:  wsA,
		WorkspacePath: "/ws/a",
		Language:      api.SerenaLanguageSentinel,
		Backend:       "serena",
		Port:          0,
	}}

	// On-disk registry as it stands at rollback time:
	//   - workspace A: the migrate allocated port 9150 (must be reverted to 0).
	//   - workspace B: a CONCURRENT serena registration that committed during
	//     the released-lock window (NOT in the snapshot → must survive).
	//   - workspace C: a non-serena LSP row (must survive).
	wsB := api.WorkspaceKey("/ws/b")
	wsC := api.WorkspaceKey("/ws/c")
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey: wsA, WorkspacePath: "/ws/a", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 9150,
	}); err != nil {
		t.Fatalf("put serena A: %v", err)
	}
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey: wsB, WorkspacePath: "/ws/b", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 9151,
	}); err != nil {
		t.Fatalf("put serena B (concurrent): %v", err)
	}
	if err := reg.PutLSP(api.WorkspaceEntry{
		WorkspaceKey: wsC, WorkspacePath: "/ws/c", Language: "go", Port: 9300,
	}); err != nil {
		t.Fatalf("put LSP C: %v", err)
	}
	if err := reg.Save(); err != nil {
		t.Fatalf("save registry: %v", err)
	}

	// Run the surgical rollback.
	if err := restoreSerenaRegistryRelocking(regPath, snapshot); err != nil {
		t.Fatalf("restoreSerenaRegistryRelocking: %v", err)
	}

	// Re-read and assert.
	after := api.NewRegistry(regPath)
	if err := after.Load(); err != nil {
		t.Fatalf("reload registry: %v", err)
	}

	// A: reverted to the pre-migrate snapshot (port 0).
	gotA, okA := after.GetSerena(wsA)
	if !okA {
		t.Fatalf("workspace A serena row missing after rollback")
	}
	if gotA.Port != 0 {
		t.Errorf("workspace A port = %d after rollback, want 0 (reverted to pre-migrate snapshot)", gotA.Port)
	}

	// B: the concurrent serena registration MUST survive unchanged (this is the
	// bug the surgical restore fixes — the old blanket reset deleted it).
	gotB, okB := after.GetSerena(wsB)
	if !okB {
		t.Fatalf("concurrent serena workspace B was DELETED by the rollback — finding #1 regression (surgical restore must preserve serena rows not in the snapshot)")
	}
	if gotB.Port != 9151 {
		t.Errorf("concurrent serena workspace B port = %d after rollback, want 9151 (untouched)", gotB.Port)
	}

	// C: the non-serena LSP row MUST survive unchanged.
	gotC, okC := after.Get(wsC, "go")
	if !okC {
		t.Fatalf("non-serena LSP workspace C was DELETED by the rollback")
	}
	if gotC.Port != 9300 {
		t.Errorf("LSP workspace C port = %d after rollback, want 9300 (untouched)", gotC.Port)
	}
}

// TestMigrateSerena_RegistryRollback_SkipsConcurrentlyUnregisteredKey is the
// finding #1 DUAL regression guard (bot PR #250). The surgical restore fixed the
// concurrent-REGISTER clobber (round-3): keys not in the snapshot are left
// intact. Its dual is the concurrent-UNREGISTER case: a snapshotted workspace may
// have been REMOVED by a concurrent `mcphub workspace unregister --backend serena`
// during the released-lock window. Blindly re-PutSerena-ing it would RESURRECT a
// row the user just removed (and which the migrate no longer owns). The restore
// must SKIP a snapshot key that has disappeared from the reloaded registry, while
// still reverting the snapshot keys that remain.
func TestMigrateSerena_RegistryRollback_SkipsConcurrentlyUnregisteredKey(t *testing.T) {
	migrateSerenaTestEnv(t)
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	// Snapshot = the serena rows as the migrate saw them BEFORE allocation:
	//   - workspace A: present then, with NO port (the migrate allocated one).
	//   - workspace D: present then, with NO port (the migrate allocated one).
	wsA := api.WorkspaceKey("/ws/a")
	wsD := api.WorkspaceKey("/ws/d")
	snapshot := []api.WorkspaceEntry{
		{WorkspaceKey: wsA, WorkspacePath: "/ws/a", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 0},
		{WorkspaceKey: wsD, WorkspacePath: "/ws/d", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 0},
	}

	// On-disk registry as it stands at rollback time:
	//   - workspace A: GONE — a CONCURRENT unregister removed it during the
	//     released-lock window (it is NOT in the reloaded registry).
	//   - workspace D: the migrate allocated port 9152 (must be reverted to 0).
	//   - workspace B: a CONCURRENT serena registration (not in snapshot → survives).
	wsB := api.WorkspaceKey("/ws/b")
	reg := api.NewRegistry(regPath)
	if err := reg.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey: wsD, WorkspacePath: "/ws/d", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 9152,
	}); err != nil {
		t.Fatalf("put serena D: %v", err)
	}
	if err := reg.PutSerena(api.WorkspaceEntry{
		WorkspaceKey: wsB, WorkspacePath: "/ws/b", Language: api.SerenaLanguageSentinel, Backend: "serena", Port: 9151,
	}); err != nil {
		t.Fatalf("put serena B (concurrent): %v", err)
	}
	// NOTE: workspace A is deliberately NOT put — it was concurrently unregistered.
	if err := reg.Save(); err != nil {
		t.Fatalf("save registry: %v", err)
	}

	// Run the surgical rollback.
	if err := restoreSerenaRegistryRelocking(regPath, snapshot); err != nil {
		t.Fatalf("restoreSerenaRegistryRelocking: %v", err)
	}

	after := api.NewRegistry(regPath)
	if err := after.Load(); err != nil {
		t.Fatalf("reload registry: %v", err)
	}

	// A: MUST NOT be resurrected (the concurrent unregister removed it; the migrate
	// no longer owns it). This is the finding #1 dual.
	if _, okA := after.GetSerena(wsA); okA {
		t.Fatalf("concurrently-unregistered workspace A was RESURRECTED by the rollback — finding #1 dual regression (the restore must skip snapshot keys that disappeared)")
	}

	// D: the remaining snapshot key MUST still be reverted to its pre-migrate port 0.
	gotD, okD := after.GetSerena(wsD)
	if !okD {
		t.Fatalf("workspace D serena row missing after rollback (it was present on disk and in the snapshot — must be reverted, not dropped)")
	}
	if gotD.Port != 0 {
		t.Errorf("workspace D port = %d after rollback, want 0 (reverted to pre-migrate snapshot)", gotD.Port)
	}

	// B: the concurrent serena registration MUST survive unchanged.
	gotB, okB := after.GetSerena(wsB)
	if !okB {
		t.Fatalf("concurrent serena workspace B was DELETED by the rollback")
	}
	if gotB.Port != 9151 {
		t.Errorf("concurrent serena workspace B port = %d after rollback, want 9151 (untouched)", gotB.Port)
	}
}

// ---------------------------------------------------------------------------
// 6. REAP-FIRST ordering: the reap fires BEFORE the spec-bearing intent write
//    and the start fires AFTER it; AND the migrate fails loud when the prior
//    supervisor cannot be reaped — WITHOUT writing the new intent (finding #1:
//    the spec-bearing write must never land while a stuck old supervisor runs).
// ---------------------------------------------------------------------------

func setupMigrateSerenaSupervisorRestartTest(t *testing.T) string {
	t.Helper()
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	return setupMigrateSerenaSupervisorRestartScenario(t, stateDir, t.TempDir())
}

func setupMigrateSerenaSupervisorRestartScenario(t *testing.T, stateDir, workspace string) string {
	t.Helper()
	seedSerenaWorkspace(t, workspace)
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	// Model a running supervisor so the cutover must reap before writing.
	t.Cleanup(stubSupervisorRunning(t, func() (bool, error) { return true, nil }))
	// Model start support for the caller contract; preparation is not stubbed here.
	t.Cleanup(stubStartSupported(t, func() bool { return true }))

	t.Cleanup(stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	}))
	return intentPath
}

func TestMigrateSerena_DrivesSupervisorRestart_ReapRefusalKeepsIntentAbsent(t *testing.T) {
	intentPath := setupMigrateSerenaSupervisorRestartTest(t)

	t.Run("fail-loud when the prior supervisor cannot be reaped — intent NOT written", func(t *testing.T) {
		// Reset any intent from a prior subtest run so the absence assertion is real.
		_ = os.Remove(intentPath)

		installCalled := false
		startCalled := false
		restoreInstall := stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
			installCalled = true
			t.Error("a refused reap must not reach the installer")
			return "", errors.New("unexpected install after reap refusal")
		})
		defer restoreInstall()
		reapCause := errors.New("force-kill supervisor failed during reap-before-restart: ACCESS_DENIED")
		reapCalls := 0
		restoreReap := stubReap(t, func(ctx context.Context, w io.Writer) error {
			// Mirror ReapSupervisorForRestart's non-nil return when ExitGraceful
			// fails AND force-kill fails with a non-already-exited cause.
			reapCalls++
			return reapCause
		})
		defer restoreReap()
		restoreStart := stubStart(t, func(ctx context.Context, w io.Writer) error {
			startCalled = true
			t.Error("a refused reap must not start a successor")
			return errors.New("unexpected start after reap refusal")
		})
		defer restoreStart()

		// This caller-only refusal never prepares a package or installs an intent.
		deps := defaultMigrateSerenaRunDeps()
		deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
		var buf bytes.Buffer
		err := runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps)
		if err == nil {
			t.Fatal("migrate must FAIL LOUD when the supervisor reap fails")
		}
		if reapCalls != 1 || !errors.Is(err, reapCause) {
			t.Fatalf("reap refusal was not received: calls=%d err=%v", reapCalls, err)
		}
		if !strings.Contains(err.Error(), "supervisor reap (§7.1) failed BEFORE the runtime_spec intent write") {
			t.Errorf("error should name the §7.1 reap failure; got %v", err)
		}
		if !strings.Contains(err.Error(), "ACCESS_DENIED") {
			t.Errorf("error should preserve the underlying reap failure; got %v", err)
		}
		// THE finding #1 guard: the spec-bearing intent must NEVER be written
		// when the reap fails (no install, no intent file on disk).
		if installCalled {
			t.Errorf("the intent write must NOT run after a reap failure (reap-first: reap is the gate before the write)")
		}
		if _, statErr := os.Stat(intentPath); !os.IsNotExist(statErr) {
			t.Errorf("a reap failure must leave NO spec-bearing intent on disk; stat err = %v", statErr)
		}
		if startCalled {
			t.Errorf("no successor start should fire after a pre-write reap failure (nothing was reaped successfully)")
		}
	})
}

// TestMigrateSerena_ReapViaFakeDeps proves the production REAP binding shape via
// ReapSupervisorForRestart with a fakeUpgradeDeps (the install_upgrade_test.go
// precedent): the reap runs quiesce → exit → (force-kill fallback) WITHOUT a
// binary swap (finding #4 — same binary; rename-aside would abort) and WITHOUT
// starting a successor, and it fails loud when force-kill fails.
func TestMigrateSerena_ReapViaFakeDeps(t *testing.T) {
	// Happy path: quiesce (clean) → exit ACK. No force-kill, no rename, no start.
	happy := &fakeUpgradeDeps{
		quiesceResult: api.IPCResponse{ID: 1, OK: true, Result: map[string]any{"drained": 1.0, "still_running": []any{}}, Final: true},
		exitResult:    api.IPCResponse{ID: 2, OK: true, Result: "exit-acked"},
	}
	if err := ReapSupervisorForRestart(context.Background(), ReapOpts{PipePath: "fake-pipe", Deps: happy}); err != nil {
		t.Fatalf("reap happy path: %v", err)
	}
	if !happy.quiesceCalled || !happy.exitCalled {
		t.Errorf("reap must drive quiesce + exit (quiesce=%v exit=%v)", happy.quiesceCalled, happy.exitCalled)
	}
	// FINDING #4: the reap path must NEVER replace the binary or start a successor.
	if happy.renameAsideCalled {
		t.Error("the reap path must NOT call RenameAsideBinary (same-binary cutover; no replacement)")
	}
	if happy.startCalled {
		t.Error("the reap path must NOT call StartSupervisor (the driver starts the successor itself, after the intent write)")
	}

	// Fail-loud: exit times out AND force-kill fails with a non-already-exited
	// cause → ReapSupervisorForRestart returns non-nil (the driver fails loud
	// BEFORE the intent write). Still no rename, no start.
	stuck := &fakeUpgradeDeps{
		exitErr:      errors.New("timeout"),
		forceKillErr: errors.New("ACCESS_DENIED: insufficient privileges to terminate the supervisor PID"),
	}
	err := ReapSupervisorForRestart(context.Background(), ReapOpts{PipePath: "fake-pipe", ExitTimeoutMs: 5000, Deps: stuck})
	if err == nil {
		t.Fatal("a stuck supervisor (force-kill failure) must make ReapSupervisorForRestart return non-nil so the migrate fails loud before the write")
	}
	if stuck.renameAsideCalled || stuck.startCalled {
		t.Errorf("the reap path must never rename or start (rename=%v start=%v)", stuck.renameAsideCalled, stuck.startCalled)
	}
}

// TestMigrateSerena_ReapVerifiesPortsOnGracefulExit is the Fix 1 BLOCKER
// regression guard (PR #250 deeper review). The supervisor's handleExit writes
// the graceful-exit success ACK BEFORE it tears down its daemon children, and a
// job_protection:false child (PR #242 fallback) can outlive the supervisor exit
// holding its TCP port. So a CLEAN graceful exit (no force-kill) must STILL run
// VerifyPortsUnbound — and if a port stays bound, the reap must fail loud so the
// migrate aborts before the spec-bearing intent write (legacy stays
// recoverable). Before Fix 1 the verify ran only on the force-kill path, so a
// graceful exit with a lingering port-holding child returned nil and the caller
// started a new supervisor straight into EADDRINUSE.
func TestMigrateSerena_ReapVerifiesPortsOnGracefulExit(t *testing.T) {
	// Clean quiesce + clean exit ACK → the force-kill fallback never fires.
	graceful := &fakeUpgradeDeps{
		quiesceResult: api.IPCResponse{ID: 1, OK: true, Result: map[string]any{"drained": 0.0, "still_running": []any{}}, Final: true},
		exitResult:    api.IPCResponse{ID: 2, OK: true, Result: "exit-acked"},
	}
	verifyCalled := false
	verifyPorts := []int{}
	err := ReapSupervisorForRestart(context.Background(), ReapOpts{
		PipePath:      "fake-pipe",
		Deps:          graceful,
		ExpectedPorts: []int{9150, 9151},
		VerifyPortsUnbound: func(ports []int, _ time.Duration) error {
			verifyCalled = true
			verifyPorts = append(verifyPorts, ports...)
			// Model a job_protection:false child still holding 9150 after the
			// graceful exit ACK.
			return errors.New("port 9150 not released within 10s: listen tcp 127.0.0.1:9150: bind: address already in use")
		},
	})
	if err == nil {
		t.Fatal("a graceful exit whose daemon ports stay bound must make the reap fail loud (Fix 1: verify runs on BOTH paths)")
	}
	if !strings.Contains(err.Error(), "port-unbound verification failed after supervisor reap") {
		t.Errorf("error should name the post-reap port-verify failure; got %v", err)
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("error should preserve the underlying bind failure; got %v", err)
	}
	// The verify MUST have run even though force-kill never did (this is the fix).
	if !verifyCalled {
		t.Fatal("VerifyPortsUnbound must run on the CLEAN graceful-exit path (Fix 1); it did not")
	}
	if graceful.forceKillCalled {
		t.Error("a clean graceful exit must NOT force-kill — the verify must run on the graceful path WITHOUT a force-kill")
	}
	if len(verifyPorts) != 2 || verifyPorts[0] != 9150 || verifyPorts[1] != 9151 {
		t.Errorf("verify must receive the OLD on-disk ExpectedPorts; got %v", verifyPorts)
	}
	if graceful.renameAsideCalled || graceful.startCalled {
		t.Errorf("the reap path must never rename or start (rename=%v start=%v)", graceful.renameAsideCalled, graceful.startCalled)
	}

	// Counterpart: graceful exit + ports confirmed unbound → the reap succeeds.
	cleanGraceful := &fakeUpgradeDeps{
		quiesceResult: api.IPCResponse{ID: 1, OK: true, Result: map[string]any{"drained": 0.0, "still_running": []any{}}, Final: true},
		exitResult:    api.IPCResponse{ID: 2, OK: true, Result: "exit-acked"},
	}
	cleanVerifyCalled := false
	if err := ReapSupervisorForRestart(context.Background(), ReapOpts{
		PipePath:      "fake-pipe",
		Deps:          cleanGraceful,
		ExpectedPorts: []int{9150},
		VerifyPortsUnbound: func(_ []int, _ time.Duration) error {
			cleanVerifyCalled = true
			return nil
		},
	}); err != nil {
		t.Fatalf("graceful exit with ports confirmed unbound must succeed: %v", err)
	}
	if !cleanVerifyCalled {
		t.Error("the verify must run on the graceful path even when it passes")
	}
	if cleanGraceful.forceKillCalled {
		t.Error("a clean graceful exit must not force-kill")
	}
}

// stubRestoreReconcile overrides restoreReconcileFn for the test scope.
func stubRestoreReconcile(t *testing.T, fn func(report *api.MigrateReport) error) func() {
	t.Helper()
	orig := restoreReconcileFn
	restoreReconcileFn = fn
	return func() { restoreReconcileFn = orig }
}

// ---------------------------------------------------------------------------
// 8. (finding #5) Already-migrated by RUNTIME state: the committed
//    supervisor-intent.json carries a serena dynamic-pool row (runtime_spec
//    present) even though the CATALOG manifest is still the legacy 2-daemon
//    shape (the migrate never rewrites the catalog). The migrate must be an
//    idempotent no-op — NO reconcile/reap/write/start, never bounce the healthy
//    supervisor.
// ---------------------------------------------------------------------------

func TestMigrateSerena_AlreadyMigratedByRuntimeIntent_Idempotent(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	// CATALOG is still legacy — catalog-shape alone would re-trigger forever.
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a committed supervisor-intent.json whose serena row ALREADY carries a
	// materialized RuntimeSpec (the runtime cutover already happened).
	ws := t.TempDir()
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	migratedIntent := &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName:  api.SerenaTaskNameForWorkspace(ws),
			Server:    "serena",
			Workspace: ws,
			Command:   "mcphub",
			Args:      []string{"daemon-serena-proxy", "--workspace", ws},
			Port:      9150,
			RuntimeSpec: &api.DaemonRuntimeSpec{
				SpecVersion:   api.DaemonRuntimeSpecVersion,
				ChildCommand:  "go",
				ChildArgs:     []string{"--project", ws, "--context", "codex"},
				UpstreamPort:  9150 + 1,
				ExternalPort:  9150,
				WorkspacePath: ws,
			},
		}},
	}
	if err := api.WriteStateFileAtomic(intentPath, migratedIntent); err != nil {
		t.Fatalf("seed already-migrated runtime intent: %v", err)
	}
	before, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("read seeded intent: %v", err)
	}

	installInvoked, reconcileInvoked, reapInvoked, startInvoked := false, false, false, false
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	// Fix 5: a GENUINE no-op requires the supervisor to be running AND
	// reconcile-ready. Stub the health probe healthy so this stays a no-op test
	// (the not-healthy path is the recovery test below).
	healthProbed := false
	defer stubSupervisorHealthy(t, func() (bool, error) { healthProbed = true; return true, nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("already-migrated-by-runtime must be a no-op exit-0; got error: %v", err)
	}
	if installInvoked || reconcileInvoked || reapInvoked || startInvoked {
		t.Errorf("runtime-already-migrated (healthy supervisor) must not install/reconcile/reap/start (install=%v reconcile=%v reap=%v start=%v)",
			installInvoked, reconcileInvoked, reapInvoked, startInvoked)
	}
	if !healthProbed {
		t.Errorf("the idempotency branch must probe supervisor health to decide no-op vs recovery")
	}
	if !strings.Contains(buf.String(), "already migrated") || !strings.Contains(buf.String(), "runtime intent") {
		t.Errorf("output should explain the runtime-state no-op; got %q", buf.String())
	}
	// The committed intent is untouched (we did not bounce the healthy supervisor).
	after, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("re-read intent: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("runtime-already-migrated must not rewrite the committed intent")
	}
}

// TestMigrateSerena_AlreadyMigratedByRuntime_NoHealthySupervisor_Recovers is the
// Fix 5 recovery guard (PR #250 deeper review — consultant Q2). A prior run
// committed the dynamic-pool intent then FAILED the start (Fix 4's readiness
// poll failed, or the host crashed): the committed intent is dynamic-pool but no
// reconcile-ready supervisor is running. Re-running must NOT silently no-op
// (which would leave the operator stuck — clients on the router, no daemons); it
// must drive the start to bring the already-committed intent live. Crucially it
// must NOT re-reap or re-write — the intent is already correct.
func TestMigrateSerena_AlreadyMigratedByRuntime_NoHealthySupervisor_Recovers(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	// CATALOG is still legacy — only the runtime intent says dynamic-pool.
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a committed dynamic-pool intent (the prior run's write that survived
	// even though the start failed).
	ws := t.TempDir()
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	migratedIntent := &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName:  api.SerenaTaskNameForWorkspace(ws),
			Server:    "serena",
			Workspace: ws,
			Command:   "mcphub",
			Args:      []string{"daemon-serena-proxy", "--workspace", ws},
			Port:      9150,
			RuntimeSpec: &api.DaemonRuntimeSpec{
				SpecVersion:   api.DaemonRuntimeSpecVersion,
				ChildCommand:  "go",
				ChildArgs:     []string{"--project", ws, "--context", "codex"},
				UpstreamPort:  9151,
				ExternalPort:  9150,
				WorkspacePath: ws,
			},
		}},
	}
	if err := api.WriteStateFileAtomic(intentPath, migratedIntent); err != nil {
		t.Fatalf("seed already-migrated runtime intent: %v", err)
	}
	before, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("read seeded intent: %v", err)
	}

	installInvoked, reconcileInvoked, reapInvoked, startInvoked := false, false, false, false
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	// Fix 5: NO reconcile-ready supervisor is running → recovery, not no-op.
	defer stubSupervisorHealthy(t, func() (bool, error) { return false, nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("recovery re-run must succeed; got error: %v (out=%s)", err, buf.String())
	}
	// THE Fix 5 guard: the start MUST fire (recovery), but NOT the reap or the
	// install/intent write (the intent is already correct).
	if !startInvoked {
		t.Error("recovery: the start must fire to bring the already-committed intent live")
	}
	if reapInvoked {
		t.Error("recovery must NOT re-reap (the intent is already correct; only the supervisor is missing)")
	}
	if installInvoked {
		t.Error("recovery must NOT re-write the intent (it is already dynamic-pool)")
	}
	if reconcileInvoked {
		t.Error("recovery must NOT re-reconcile clients (they are already on the router)")
	}
	if !strings.Contains(buf.String(), "recovering by starting the supervisor") {
		t.Errorf("output should explain the recovery; got %q", buf.String())
	}
	// The committed intent is byte-identical (no re-write).
	after, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("re-read intent: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("recovery must not rewrite the already-committed intent")
	}
}

// TestMigrateSerena_AlreadyMigratedByRuntime_HealthProbeError_Recovers proves
// the conservative polarity of Fix 5: when supervisor health cannot be
// CONFIRMED (the probe errors — e.g. a lock-probe failure on a hardened host),
// the driver treats it as a recovery situation and drives the start rather than
// silently no-op'ing (which could strand a stuck/dead supervisor). The redundant
// start is benign: the supervisor singleton lock makes a duplicate exit, and the
// start's own readiness poll confirms any live supervisor.
func TestMigrateSerena_AlreadyMigratedByRuntime_HealthProbeError_Recovers(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	ws := t.TempDir()
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	if err := api.WriteStateFileAtomic(intentPath, &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName:  api.SerenaTaskNameForWorkspace(ws),
			Server:    "serena",
			Workspace: ws,
			Port:      9150,
			RuntimeSpec: &api.DaemonRuntimeSpec{
				SpecVersion:   api.DaemonRuntimeSpecVersion,
				ChildCommand:  "go",
				ExternalPort:  9150,
				UpstreamPort:  9151,
				WorkspacePath: ws,
			},
		}},
	}); err != nil {
		t.Fatalf("seed runtime intent: %v", err)
	}

	reapInvoked, startInvoked := false, false
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	// Health probe ERRORS → not confirmed healthy → recovery.
	defer stubSupervisorHealthy(t, func() (bool, error) {
		return false, errors.New("probe supervisor liveness: flock probe failed")
	})()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("health-probe-error recovery must succeed; got error: %v (out=%s)", err, buf.String())
	}
	if !startInvoked {
		t.Error("a health-probe error must drive the recovery start (conservative polarity)")
	}
	if reapInvoked {
		t.Error("recovery must not re-reap")
	}
	if !strings.Contains(buf.String(), "could not determine supervisor health") {
		t.Errorf("output should surface the health-probe uncertainty; got %q", buf.String())
	}
}

// ---------------------------------------------------------------------------
// 9. (finding #3) Partial reconcile (report.Failed non-empty) → the migrate
//    FAILS before the reap; the reconcile-restore + registry rollback fire;
//    legacy is untouched (no install, no reap, no start).
// ---------------------------------------------------------------------------

func TestMigrateSerena_PartialReconcile_FailsBeforeReap_RestoresClientsAndRegistry(t *testing.T) {
	report := &api.MigrateReport{
		Applied: []api.AppliedMigration{
			{Server: "serena", Client: "claude-code", URL: "https://reconcile.invalid/applied-only", BackupPath: "/fake/bak"},
			{Server: "serena", Client: "cursor", URL: "https://reconcile.invalid/mixed", BackupPath: "/fake/bak"},
		},
		Failed: []api.FailedMigration{
			{Server: "serena", Client: "codex-cli", Err: "raw failure for refused client", Reason: api.MigrationFailureClientConfigChanged},
			{Server: "serena", Client: "cursor", Err: "raw failure for mixed client", Reason: api.MigrationFailureLockReleaseUnconfirmed},
		},
	}
	const refusedRow = "Reconcile result \"serena\"/\"codex-cli\": failure reported; current client state unverified; client entry changed after inspection\n"
	const mixedRows = "Reconcile result \"serena\"/\"claude-code\": rewrite reported as applied; current client state and rollback unverified\n" +
		"Reconcile result \"serena\"/\"cursor\": rewrite reported as applied; reconcile also reported a failure; current client state and rollback unverified; releasing the client lock was not confirmed\n" +
		refusedRow
	settlementErr := errors.New("controlled routing lease close failure")
	for _, tc := range []struct {
		name        string
		report      *api.MigrateReport
		cause       error
		wantRestore bool
		wantRows    string
	}{
		{"partial client failure", report, nil, true, mixedRows},
		{"mixed report with settlement error", report, settlementErr, false, mixedRows},
		{"failed report without applied rows", &api.MigrateReport{Failed: report.Failed[:1]}, settlementErr, false, refusedRow},
		{"error before any report", nil, settlementErr, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testMigrateSerenaReconcileAbort(t, tc.report, tc.cause, tc.wantRestore, tc.wantRows)
		})
	}
}

func testMigrateSerenaReconcileAbort(t *testing.T, report *api.MigrateReport, cause error, wantRestore bool, wantRows string) {
	t.Helper()
	_, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a serena workspace WITHOUT a port so the driver allocates one (the
	// registry mutation the rollback must undo).
	ws := t.TempDir()
	seedSerenaWorkspaceNoPort(t, ws)
	// Exercise the caller with inert lifecycle callbacks on every platform.
	defer stubStartSupported(t, func() bool { return true })()
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	beforeReg := loadRegistrySerenaPorts(t, regPath)

	installInvoked, reapInvoked, startInvoked := false, false, false
	restores := 0
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
		if port := loadRegistrySerenaPorts(t, regPath)[api.WorkspaceKey(ws)]; port == 0 {
			t.Fatal("fixture must reach reconcile after allocating its workspace port")
		}
		return report, cause
	})()
	defer stubRestoreReconcile(t, func(original *api.MigrateReport) error {
		restores++
		if !wantRestore || original != report {
			t.Fatalf("only the nil-error branch may restore the original report: %+v", original)
		}
		if port := loadRegistrySerenaPorts(t, regPath)[api.WorkspaceKey(ws)]; port == 0 {
			t.Fatal("registry rollback ran before client restore")
		}
		return nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	defer stubAcquireInterlock(t, func(context.Context) (*migrateSerenaInterlock, error) {
		t.Fatal("reconcile failure reached supervisor exclusion")
		return nil, nil
	})()

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps)
	if cause != nil {
		if !errors.Is(err, cause) || err.Error() != "client-reconcile to /serena/mcp router: "+cause.Error() {
			t.Fatalf("original reconcile cause or phase lost: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "client-reconcile to /serena/mcp router failed on 2 client(s)") ||
		strings.Contains(err.Error(), "legacy serena is untouched") || strings.Contains(err.Error(), "are being restored") {
		t.Fatalf("ordinary partial reconcile must refuse without claiming rollback or no changes: %v", err)
	}
	out := buf.String()
	wantOutput := wantRows
	if wantRows != "" {
		wantOutput += "Review the reported Serena client entries before retrying.\n"
	}
	const rowPrefix = "Reconcile result "
	if (wantOutput != "" && !strings.Contains(out, wantOutput)) || strings.Count(out, rowPrefix) != strings.Count(wantRows, rowPrefix) {
		t.Errorf("reconcile rows mismatch: want %q, got %q", wantOutput, out)
	}
	for _, unwanted := range []string{"✓", "reconcile.invalid", "raw failure", "left on its legacy endpoint", "rollback confirmed"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("reconcile output leaked a raw field or unverified claim %q: %q", unwanted, out)
		}
	}
	// No supervisor reap/start or intent write follows a reconcile failure.
	if reapInvoked {
		t.Errorf("the reap must NOT run after a partial reconcile (legacy stays up)")
	}
	if installInvoked {
		t.Errorf("the intent write must NOT run after a partial reconcile")
	}
	if startInvoked {
		t.Errorf("the supervisor start must NOT run after a partial reconcile")
	}
	wantRestores := 0
	if wantRestore {
		wantRestores = 1
	}
	if restores != wantRestores {
		t.Errorf("client restores=%d, want %d", restores, wantRestores)
	}
	// The registry is restored to its pre-migrate serena port state.
	afterReg := loadRegistrySerenaPorts(t, regPath)
	if len(afterReg) != len(beforeReg) {
		t.Errorf("registry rollback row count: before=%d, after=%d", len(beforeReg), len(afterReg))
	}
	for key, port := range beforeReg {
		if restoredPort, ok := afterReg[key]; !ok || restoredPort != port {
			t.Errorf("registry rollback mismatch for %s: before port=%d, after port=%d, present=%t", key, port, restoredPort, ok)
		}
	}
}

// TestMigrateSerena_PostCommitRecoveryStartTimeout_StillFailsLoud guards the
// CRITICAL SCOPE of the Bug 2 fix: the timeout downgrade is honored ONLY at the
// normal post-commit start (step 10). The post-commit-VERIFY RECOVERY start
// (step 10's scanErr branch — driven here by corrupting the just-committed
// intent so the verify re-read fails) returns on ANY non-nil start error, so the
// SAME reconcile-ready-timeout sentinel must STILL fail loud there.
func TestMigrateSerena_PostCommitRecoveryStartTimeout_StillFailsLoud(t *testing.T) {
	_, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// A registered stale candidate preserves the caller's start decision.
	ws := filepath.Join(t.TempDir(), "no-longer-present")
	seedSerenaWorkspace(t, ws)
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	defer stubStartSupported(t, func() bool { return true })()

	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	// A real zero-live commit is sufficient for this recovery/error oracle.
	// Corrupt only its completed result; no prepared package is claimed.
	installs, starts, restores := 0, 0, 0
	defer stubRestoreReconcile(t, func(*api.MigrateReport) error { restores++; return nil })()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installs++
		path, ierr := installMigrateSerenaNoLiveWorkspacesForTest(t, ctx, a, m, opts)
		if ierr != nil {
			return "", ierr
		}
		if werr := os.WriteFile(path, []byte("{not-valid-json"), 0o600); werr != nil {
			t.Fatalf("corrupt committed intent: %v", werr)
		}
		return path, nil
	})()
	// The recovery start returns the SAME timeout sentinel — it must NOT be
	// downgraded on the recovery path; the migrate must fail loud.
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		starts++
		return fmt.Errorf("supervisor started but did not reach reconcile-ready within 60s: %w: dial pipe: file does not exist",
			ErrMigrateSerenaReconcileReadyTimeout)
	})()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("a RECOVERY-path reconcile-ready timeout must fail loud (the downgrade is post-commit-normal-start-only)")
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) || !errors.Is(err, ErrMigrateSerenaReconcileReadyTimeout) {
		t.Fatalf("recovery lost its independent parse failure or timeout: %v", err)
	}
	if installs != 1 || starts != 1 || restores != 0 {
		t.Fatalf("postcommit install/start/restore calls=%d/%d/%d, want 1/1/0", installs, starts, restores)
	}
	if !strings.Contains(err.Error(), "the supervisor start ALSO failed") {
		t.Errorf("the recovery start failure must surface loudly; got %v", err)
	}
}

// ---------------------------------------------------------------------------
// 11. (Fix 3) The registry flock is released BEFORE the multi-second reap, so a
//     concurrent registry op is not blocked across the reap window. The reap
//     stub TryLocks the registry lock and asserts it succeeds (proving the
//     migrate already released it after its Save).
// ---------------------------------------------------------------------------

func TestMigrateSerena_RegistryLockReleasedBeforeReap(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := t.TempDir()
	seedSerenaWorkspaceNoPort(t, ws) // force an allocation (a real registry mutation under the lock)
	// Model a running supervisor so the cutover reaps it (finding #3); the reap
	// stub is where the lock-released assertion runs.
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Allow the driver to reach the reap on each platform.
	defer stubStartSupported(t, func() bool { return true })()

	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	reapCause := errors.New("controlled reap refusal after the registry lock probe")
	lockFreeAtReap := false
	reapCalls, allocatedPortAtReap, restoreCalls := 0, 0, 0
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubRestoreReconcile(t, func(*api.MigrateReport) error {
		restoreCalls++
		return nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error {
		reapCalls++
		// TryLock the SAME lock file the registry uses (Registry.Lock locks
		// path + ".lock"). If the migrate still held it across the reap (Fix 3
		// regression), TryLock returns false. A separate flock handle from this
		// same process conflicts with the migrate's handle, so this is a real
		// "is the lock free right now" probe.
		fl := flock.New(regPath + ".lock")
		got, lerr := fl.TryLock()
		if lerr != nil {
			t.Errorf("reap-time TryLock errored: %v", lerr)
			return errors.Join(reapCause, lerr)
		}
		if got {
			lockFreeAtReap = true
			if unlockErr := fl.Unlock(); unlockErr != nil {
				t.Errorf("release reap-time registry probe: %v", unlockErr)
				return errors.Join(reapCause, unlockErr)
			}
			allocatedPortAtReap = loadRegistrySerenaPorts(t, regPath)[api.WorkspaceKey(ws)]
		}
		return reapCause
	})()
	defer stubInstall(t, func(context.Context, *api.API, *config.ServerManifest, api.InstallParsedManifestOpts) (string, error) {
		t.Error("the registry lock probe must abort before install")
		return "", errors.New("unexpected install after the registry lock probe")
	})()
	defer stubStart(t, func(context.Context, io.Writer) error {
		t.Error("the registry lock probe must abort before successor start")
		return errors.New("unexpected start after the registry lock probe")
	})()

	// Exercise the real registry exclusion and rollback without claiming a
	// prepared installation. The controlled reap refusal stops before install.
	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps)
	if reapCalls != 1 || !errors.Is(err, reapCause) {
		t.Fatalf("registry probe refusal was not received: calls=%d err=%v (out=%s)", reapCalls, err, buf.String())
	}
	if !lockFreeAtReap {
		t.Fatal("Fix 3: the registry flock must be RELEASED before the reap fires (it was still held)")
	}
	if allocatedPortAtReap == 0 {
		t.Fatal("the reap-time registry probe must observe the driver's saved port allocation")
	}
	ports := loadRegistrySerenaPorts(t, regPath)
	if port, exists := ports[api.WorkspaceKey(ws)]; !exists || port != 0 {
		t.Fatalf("reap refusal must restore the workspace's original port: exists=%v port=%d", exists, port)
	}
	if restoreCalls != 1 {
		t.Fatalf("reap refusal must restore the client reconcile once; calls=%d", restoreCalls)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !os.IsNotExist(statErr) {
		t.Fatalf("reap refusal must not write an intent: %v", statErr)
	}
}

// ---------------------------------------------------------------------------
// 12. (Fix 2) The post-commit intent-verify re-read (intentHasRuntimeSpecRow)
//     fails with a real error AFTER a cutover reap+write. The driver must still
//     drive the recovery start (never leave no-supervisor-running silently)
//     rather than returning with the intent committed but no supervisor.
// ---------------------------------------------------------------------------

func TestMigrateSerena_PostCommitVerifyError_DrivesRecoveryStart(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := filepath.Join(t.TempDir(), "no-longer-present")
	seedSerenaWorkspace(t, ws)
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	// Model a running supervisor so the cutover reaps it; the reap-specific
	// recovery message is what this test asserts (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the install/reap path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()

	// Preserve a real zero-live commit, then inject a parse failure at readback.
	// This is not a native ACL-contention or prepared-package qualification.
	installs, starts, restores := 0, 0, 0
	defer stubRestoreReconcile(t, func(*api.MigrateReport) error { restores++; return nil })()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installs++
		path, ierr := installMigrateSerenaNoLiveWorkspacesForTest(t, ctx, a, m, opts)
		if ierr != nil {
			return "", ierr
		}
		// Corrupt the just-committed intent so the verify re-read errors (NOT
		// os.ErrNotExist — a genuine parse failure).
		if werr := os.WriteFile(path, []byte("{not-valid-json"), 0o600); werr != nil {
			t.Fatalf("corrupt committed intent for verify-error model: %v", werr)
		}
		return path, nil
	})()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { starts++; return nil })()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("a post-commit verify-read error must surface as a migrate error")
	}
	if !strings.Contains(err.Error(), "verify supervisor-intent runtime_spec rows after the committed write") {
		t.Errorf("error should name the post-commit verify failure; got %v", err)
	}
	// THE Fix 2 guard: even though the verify re-read failed, the recovery start
	// MUST fire (a supervisor was reaped; the committed intent must be brought
	// live) so we never leave no-supervisor-running silently.
	if installs != 1 || starts != 1 || restores != 0 {
		t.Fatalf("postcommit install/start/restore calls=%d/%d/%d, want 1/1/0", installs, starts, restores)
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Fatalf("verify error lost its actual JSON parse cause: %v", err)
	}
	if !strings.Contains(buf.String(), "intent-verify re-read failed after the supervisor reap") {
		t.Errorf("output should explain the verify-error recovery; got %q", buf.String())
	}
	// The intent file is still on disk (committed, then corrupted by the model) —
	// the registry must NOT have been rolled back (it is the commit point).
	if after, readErr := os.ReadFile(intentPath); readErr != nil || string(after) != "{not-valid-json" {
		t.Errorf("the committed readback-failure fixture changed after recovery: bytes=%q err=%v", after, readErr)
	}
}

// TestMigrateSerena_PostCommitVerifyError_RecoveryStartAlsoFails surfaces BOTH
// errors when the verify-error recovery start ALSO fails.
func TestMigrateSerena_PostCommitVerifyError_RecoveryStartAlsoFails(t *testing.T) {
	_, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := filepath.Join(t.TempDir(), "no-longer-present")
	seedSerenaWorkspace(t, ws)
	// Model a running supervisor so the cutover reaps it (finding #3).
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()

	// Start-support TRUE so the install/reap path runs on non-Windows CI too
	// (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	// The real zero-live install supplies the commit before either injected error.
	installs, starts, restores := 0, 0, 0
	defer stubRestoreReconcile(t, func(*api.MigrateReport) error { restores++; return nil })()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installs++
		path, ierr := installMigrateSerenaNoLiveWorkspacesForTest(t, ctx, a, m, opts)
		if ierr != nil {
			return "", ierr
		}
		if werr := os.WriteFile(path, []byte("{not-valid-json"), 0o600); werr != nil {
			t.Fatalf("corrupt committed intent: %v", werr)
		}
		return path, nil
	})()
	startCause := errors.New("schtasks /Run failed: supervisor task missing")
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		starts++
		return startCause
	})()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("a verify-error + failed recovery start must surface a migrate error")
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) || !errors.Is(err, startCause) {
		t.Fatalf("recovery lost its independent parse or start cause: %v", err)
	}
	if installs != 1 || starts != 1 || restores != 0 {
		t.Fatalf("postcommit install/start/restore calls=%d/%d/%d, want 1/1/0", installs, starts, restores)
	}
	if !strings.Contains(err.Error(), "verify supervisor-intent runtime_spec rows") {
		t.Errorf("error should carry the verify failure; got %v", err)
	}
	if !strings.Contains(err.Error(), "the supervisor start ALSO failed") {
		t.Errorf("error should surface BOTH the verify failure and the start failure; got %v", err)
	}
}

// ---------------------------------------------------------------------------
// 14. (finding #2 — bot PR #250) The runtime-already-migrated branch reconciles
//     the committed intent against the CURRENT serena registry before declaring a
//     no-op. A serena workspace registered AFTER the initial cutover updates only
//     the registry (router-resolvable, but no daemon row → never spawned). The
//     re-run must fan it out (NOT no-op), reusing the install path; a fully-covered
//     intent + healthy supervisor must still be a genuine no-op.
// ---------------------------------------------------------------------------

// seedDynamicPoolIntentForWorkspaces writes a committed dynamic-pool
// supervisor-intent.json carrying a spec-bearing serena daemon row per workspace
// path (so serenaRuntimeIntentIsDynamicPool reports already-migrated and the
// finding-#2 drift check joins on SerenaTaskNameForWorkspace).
func seedDynamicPoolIntentForWorkspaces(t *testing.T, stateDir string, wsPaths ...string) {
	t.Helper()
	intent := &api.SupervisorIntentFile{Version: 1}
	port := 9150
	for _, ws := range wsPaths {
		intent.Daemons = append(intent.Daemons, api.SupervisorDaemon{
			TaskName:  api.SerenaTaskNameForWorkspace(ws),
			Server:    "serena",
			Workspace: ws,
			Command:   "mcphub",
			Args:      []string{"daemon-serena-proxy", "--workspace", ws},
			Port:      port,
			RuntimeSpec: &api.DaemonRuntimeSpec{
				SpecVersion:   api.DaemonRuntimeSpecVersion,
				ChildCommand:  "go",
				ChildArgs:     []string{"--project", ws, "--context", "codex"},
				UpstreamPort:  port + 100,
				ExternalPort:  port,
				WorkspacePath: ws,
			},
		})
		port++
	}
	if err := api.WriteStateFileAtomic(filepath.Join(stateDir, "supervisor-intent.json"), intent); err != nil {
		t.Fatalf("seed dynamic-pool intent: %v", err)
	}
}

// TestMigrateSerena_AlreadyMigrated_FullyCovered_HealthySupervisor_NoOp is the
// finding #2 negative guard: when the committed intent already covers EVERY
// current serena registry workspace and the supervisor is healthy, the migrate is
// a GENUINE no-op (no install/reconcile/reap/start, no bouncing the supervisor) —
// the drift check must not over-fire.
func TestMigrateSerena_AlreadyMigrated_FullyCovered_HealthySupervisor_NoOp(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	ws := t.TempDir()
	seedSerenaWorkspace(t, ws)
	// The intent covers the only registry serena workspace → no drift.
	seedDynamicPoolIntentForWorkspaces(t, stateDir, ws)
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	before, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("read seeded intent: %v", err)
	}

	installInvoked, reconcileInvoked, reapInvoked, startInvoked := false, false, false, false
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	defer stubSupervisorHealthy(t, func() (bool, error) { return true, nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("fully-covered + healthy must be a no-op; got error: %v (out=%s)", err, buf.String())
	}
	if installInvoked || reconcileInvoked || reapInvoked || startInvoked {
		t.Errorf("fully-covered no-op must not install/reconcile/reap/start (install=%v reconcile=%v reap=%v start=%v)",
			installInvoked, reconcileInvoked, reapInvoked, startInvoked)
	}
	if !strings.Contains(buf.String(), "nothing to do") {
		t.Errorf("output should report the genuine no-op; got %q", buf.String())
	}
	if strings.Contains(buf.String(), "re-fanning out") {
		t.Errorf("a fully-covered intent must NOT trigger the drift re-fanout; got %q", buf.String())
	}
	after, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatalf("re-read intent: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("a no-op must not rewrite the committed intent")
	}
}

// TestMigrateSerena_AlreadyMigrated_StaleRegistryRow_NoDrift_NoOp guards the drift
// check's stale-path filter: a registry serena row whose workspace path no longer
// exists on disk is one the install would DROP before the intent write, so its
// absence from the intent is an INTENTIONAL skip, NOT drift. Counting it as drift
// would force an endless re-fanout loop (install drops it; drift re-detects it).
// With a healthy supervisor this must stay a genuine no-op.
func TestMigrateSerena_AlreadyMigrated_StaleRegistryRow_NoDrift_NoOp(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// A live workspace (covered by the intent) + a STALE one (path removed) that the
	// intent does NOT cover.
	wsLive := t.TempDir()
	wsStaleDir := t.TempDir()
	seedSerenaWorkspace(t, wsLive)
	seedSerenaWorkspace(t, wsStaleDir)
	// Remove the stale workspace's dir so its path no longer exists on disk.
	if err := os.RemoveAll(wsStaleDir); err != nil {
		t.Fatalf("remove stale workspace dir: %v", err)
	}
	// Intent covers only the live workspace; the stale one is absent (as the install
	// itself would leave it).
	seedDynamicPoolIntentForWorkspaces(t, stateDir, wsLive)

	installInvoked, reapInvoked, startInvoked := false, false, false
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()
	defer stubSupervisorHealthy(t, func() (bool, error) { return true, nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("a stale-only uncovered row must NOT count as drift; got error: %v (out=%s)", err, buf.String())
	}
	if installInvoked || reapInvoked || startInvoked {
		t.Errorf("a stale uncovered registry row must not trigger a re-fanout (install=%v reap=%v start=%v)",
			installInvoked, reapInvoked, startInvoked)
	}
	if !strings.Contains(buf.String(), "nothing to do") {
		t.Errorf("output should report the genuine no-op (stale row is not drift); got %q", buf.String())
	}
}

// ---------------------------------------------------------------------------
// 15. (finding #3 — bot PR #250) Non-Windows-style (start unsupported) cutover
//     with registered workspaces and no supervisor must FAIL LOUD BEFORE the
//     intent write / client rewrite — refusing to commit an intent the platform
//     cannot bring live. Asserts no intent committed and no client rewrite.
// ---------------------------------------------------------------------------

func TestMigrateSerena_StartUnsupported_Workspaces_FailsBeforeCommit(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	// Registered serena workspace → the cutover WILL require a start.
	ws := t.TempDir()
	seedSerenaWorkspace(t, ws)
	// No supervisor running (the operator stopped it / fresh host) — round-4 makes
	// willReap false here, but willStart is true so a start IS required.
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	// Model an UNSUPPORTED start platform (non-Windows) regardless of the test host.
	defer stubStartSupported(t, func() bool { return false })()

	reconcileInvoked, reapInvoked, startInvoked, installInvoked := false, false, false, false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		reconcileInvoked = true
		return &api.MigrateReport{}, nil
	})()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("an unsupported-start cutover with workspaces must FAIL LOUD (refuse to commit an intent the platform cannot bring live)")
	}
	if !strings.Contains(err.Error(), "supervisor start primitive is not wired on this platform") {
		t.Errorf("error should name the unsupported-start preflight; got %v", err)
	}
	if !strings.Contains(err.Error(), "NO intent was written") {
		t.Errorf("error should state no intent was written; got %v", err)
	}
	// THE finding #3 guard: the preflight fires BEFORE the reconcile (client
	// rewrite), reap, install, and start — none must run.
	if reconcileInvoked {
		t.Errorf("the preflight must fail BEFORE the client reconcile (no client rewrite); reconcile ran")
	}
	if installInvoked {
		t.Errorf("the preflight must fail BEFORE the intent write; install ran")
	}
	if reapInvoked {
		t.Errorf("the preflight must fail BEFORE the reap; reap ran")
	}
	if startInvoked {
		t.Errorf("the preflight must fail before the (unsupported) start; start ran")
	}
	// No intent committed on disk.
	if _, statErr := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !os.IsNotExist(statErr) {
		t.Errorf("the unsupported-start preflight must leave NO intent on disk; stat err = %v", statErr)
	}
}

// TestMigrateSerena_StartUnsupported_EmptyRegistry_Proceeds proves the preflight
// is scoped to cutovers that REQUIRE a start: a zero-workspace install needs no
// supervisor (willStart false), so even on an unsupported-start platform it
// proceeds and writes the zero-row intent (no reap/start required).
func TestMigrateSerena_StartUnsupported_EmptyRegistry_Proceeds(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	// No serena workspaces → willStart false → no preflight trip.
	defer stubStartSupported(t, func() bool { return false })()

	reapInvoked, startInvoked := false, false
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("a zero-workspace install must proceed even on an unsupported-start platform (no start required); got error: %v (out=%s)", err, buf.String())
	}
	// The zero-row intent was written; no reap/start fired.
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("zero-workspace install must write the intent; read err = %v", err)
	}
	if intent.HasRuntimeSpecRow() {
		t.Errorf("zero-workspace install must have no runtime_spec rows")
	}
	if reapInvoked || startInvoked {
		t.Errorf("a zero-workspace install needs no reap/start (reap=%v start=%v)", reapInvoked, startInvoked)
	}
}

// TestMigrateSerena_StartUnsupported_EmptyFirstSnapshot_WindowRegister_FailsBeforeCommit
// is the finding #1 × finding #3 INTERACTION guard. When the first snapshot is
// EMPTY, Preflight A (pre-reconcile) passes (willStart false). A workspace then
// registers during the released-lock window, the finding-#1 re-read recompute
// flips willStart true — and on an unsupported-start platform the second preflight
// (post-re-read, pre-install) must STILL fail loud BEFORE the intent commit, so the
// platform never commits an intent it cannot bring live. The deferred outer
// rollback restores the already-rewritten clients (reconcile-restore fires).
func TestMigrateSerena_StartUnsupported_EmptyFirstSnapshot_WindowRegister_FailsBeforeCommit(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	// FIRST snapshot EMPTY → Preflight A passes (willStart false, no reap probe).
	// Model an UNSUPPORTED start platform.
	defer stubStartSupported(t, func() bool { return false })()

	wsConcurrent := t.TempDir()
	installInvoked, reapInvoked, startInvoked := false, false, false
	restoreReconcileCalled := false
	// The reconcile runs (Preflight A passed) and is the window-injection point for
	// the concurrent register (the reap is skipped for an empty first snapshot).
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		seedSerenaWorkspaceNoPort(t, wsConcurrent)
		return &api.MigrateReport{Applied: []api.AppliedMigration{{Server: "serena", Client: "claude-code", URL: "http://127.0.0.1:9137/serena/mcp", BackupPath: "/fake/bak"}}}, nil
	})()
	defer stubRestoreReconcile(t, func(report *api.MigrateReport) error { restoreReconcileCalled = true; return nil })()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installInvoked = true
		return "", nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { reapInvoked = true; return nil })()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { startInvoked = true; return nil })()

	var buf bytes.Buffer
	err := runMigrateSerenaDynamicPool(context.Background(), &buf)
	if err == nil {
		t.Fatal("an unsupported-start platform must fail loud when the re-read flips willStart true, even with an empty first snapshot")
	}
	if !strings.Contains(err.Error(), "supervisor start primitive is not wired on this platform") {
		t.Errorf("error should name the unsupported-start preflight; got %v", err)
	}
	// THE interaction guard: the second preflight fires BEFORE the install commit
	// (and before the unsupported start) — neither runs.
	if installInvoked {
		t.Errorf("the post-re-read preflight must fail BEFORE the intent write; install ran")
	}
	if startInvoked {
		t.Errorf("the unsupported start must never run; start ran")
	}
	// Empty first snapshot → no reap fired (probe never ran).
	if reapInvoked {
		t.Errorf("an empty-first-snapshot cutover never reaps; reap ran")
	}
	// No intent committed on disk.
	if _, statErr := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !os.IsNotExist(statErr) {
		t.Errorf("the preflight must leave NO intent on disk; stat err = %v", statErr)
	}
	// The deferred outer rollback restored the already-rewritten clients (the
	// reconcile ran before the preflight tripped).
	if !restoreReconcileCalled {
		t.Errorf("the reconcile-restore must fire so the rewritten clients return to legacy")
	}
}

// ---------------------------------------------------------------------------
// Source-state detection unit coverage (the §D.3 table directly).
// ---------------------------------------------------------------------------

func TestDetectSerenaSourceState(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want serenaSourceState
		err  bool
	}{
		{"legacy 2-daemon", legacy2DaemonManifestYAML, serenaSourceLegacy2Daemon, false},
		{"already migrated", alreadyMigratedManifestYAML, serenaSourceAlreadyMigrated, false},
		{"malformed 3-daemon", malformedManifestYAML, serenaSourceMalformed, true},
		{"unified intermediate", `name: serena
kind: global
transport: native-http
command: go
daemons:
  - name: unified
    context: codex
    port: 9121
weekly_refresh: false
`, serenaSourceUnifiedIntermediate, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := config.ParseManifest(strings.NewReader(tc.yaml))
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			got, derr := detectSerenaSourceState(m)
			if tc.err && derr == nil {
				t.Fatalf("want detection error, got nil (state=%v)", got)
			}
			if !tc.err && derr != nil {
				t.Fatalf("unexpected detection error: %v", derr)
			}
			if got != tc.want {
				t.Errorf("state = %v, want %v", got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 16. (finding #2 — bot PR #250, round-6) On a PRE-COMMIT abort AFTER the re-read,
//     the port reReadAndAllocateSerenaForInstall assigned to a concurrently-added
//     serena row is UNDONE (reverted to its pre-re-read port 0), so the
//     registry/router is never left pointing that workspace at a dead, un-spawned
//     port. The snapshotted row (round-4 #1 surgical rollback owns it) restores
//     normally and independently.
//
// The install is stubbed to fail — standing in for any pre-commit abort landing
// after the re-read (the §7.1 install gate, a scheduler error, the second
// start-support preflight): all run the same deferred outer rollback stack, which
// now carries the finding-#2 re-read-allocation undo in addition to the snapshot
// restore.
// ---------------------------------------------------------------------------

func TestMigrateSerena_PreCommitAbort_UndoesReReadAllocation_OnConcurrentRow(t *testing.T) {
	_, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// A snapshotted serena workspace registered BEFORE the migrate, WITHOUT a port,
	// so the FIRST allocation assigns one (the snapshot rollback must revert it to
	// 0). hasWorkspaces is true → willReap is armed (a supervisor is running).
	wsBefore := t.TempDir()
	seedSerenaWorkspaceNoPort(t, wsBefore)
	// Model a running supervisor so the step-7 cutover reaps it; the reap stub is
	// the window-injection point for the concurrent register.
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// Start-support TRUE so the run reaches the (failing) install on non-Windows CI
	// too (default false off Windows — finding #3).
	defer stubStartSupported(t, func() bool { return true })()

	// The concurrently-added serena row that lands DURING the released-lock window
	// (registered port-less so the re-read re-allocation assigns it a NEW port — the
	// allocation the finding-#2 undo must clear on abort).
	wsConcurrent := t.TempDir()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(ctx context.Context, w io.Writer) error {
		seedSerenaWorkspaceNoPort(t, wsConcurrent)
		return nil
	})()
	// PRE-COMMIT abort: the install fails AFTER the re-read (and the late/step-7
	// reap), so no intent commits and the deferred outer stack runs both the
	// snapshot restore AND the re-read-allocation undo.
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		return "", errors.New("synthetic pre-commit install failure (stands in for the §7.1 gate)")
	})()
	// A supervisor was reaped, so the install-failure path drives a recovery start.
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })()

	regPath, err := api.DefaultRegistryPath()
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	if rerr := runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps); rerr == nil {
		t.Fatalf("the pre-commit install failure must propagate as a migrate error (out=%s)", buf.String())
	} else if !strings.Contains(rerr.Error(), "synthetic pre-commit install failure") {
		t.Errorf("error should carry the install failure; got %v", rerr)
	}

	ports := loadRegistrySerenaPorts(t, regPath)
	// THE finding #2 guard: the concurrently-added row's re-read-allocated port is
	// CLEARED on abort (reverted to its pre-re-read port 0) — NOT left dangling at
	// the allocated value. Before the fix the surgical snapshot rollback left this
	// non-snapshotted row untouched, so its re-read port survived → the router
	// pointed the workspace at a port no supervisor would ever spawn.
	if got, present := ports[api.WorkspaceKey(wsConcurrent)]; !present {
		t.Errorf("the concurrently-added serena row must still EXIST after abort (the undo reverts its port, it does not delete the row); rows=%+v", ports)
	} else if got != 0 {
		t.Errorf("finding #2: the concurrently-added row's re-read-allocated port must be CLEARED on a pre-commit abort; got %d, want 0 (rows=%+v)", got, ports)
	}
	// The snapshotted row restores normally and independently (seeded port-less →
	// the snapshot captured port 0 → the surgical restore reverts the first
	// allocation back to 0).
	if got := ports[api.WorkspaceKey(wsBefore)]; got != 0 {
		t.Errorf("the snapshotted row must restore to its pre-migrate port 0; got %d (rows=%+v)", got, ports)
	}
}

// ---------------------------------------------------------------------------
// Phase 2 — supervisor.lock interlock (.plans/2026-06/plan-serena-lock-interlock).
// ---------------------------------------------------------------------------

// readInterlockEventsLog returns the raw JSONL bytes of the supervisor-events.log
// under stateDir (empty string if absent). Phase-2 tests assert event presence by
// substring — the JSONL `"event":"<name>"` token is stable across schema fields.
// (Named distinctly from supervise_accept_loop_test.go's path-based
// readSupervisorEventsLog to avoid a same-package redeclaration.)
func readInterlockEventsLog(t *testing.T, stateDir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read supervisor-events.log: %v", err)
	}
	return string(raw)
}

// TestMigrateSerena_Interlock_ReleasedBeforeStart proves the hand-off: the
// interlock is RELEASED immediately before the successor start (so the started
// supervisor can AcquireSupervisorLock itself). The start stub observes the lock
// is ACQUIRABLE at start time.
func TestMigrateSerena_Interlock_ReleasedBeforeStart(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := t.TempDir()
	seedSerenaWorkspace(t, ws)
	defer stubStartSupported(t, func() bool { return true })()
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	defer stubAcquireInterlock(t, realInterlockAcquire)()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	// Stub install so the run reaches the start without a real write (the interlock
	// lifetime is the unit under test, not the §7.1 gate).
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		// Write a minimal spec-bearing intent so step-10's verify reads runtime_spec
		// and the NORMAL start path (not the scanErr recovery) fires.
		intentPath := filepath.Join(stateDir, "supervisor-intent.json")
		mi := &api.SupervisorIntentFile{
			Version: 1,
			Daemons: []api.SupervisorDaemon{{
				TaskName: api.SerenaTaskNameForWorkspace(ws),
				Server:   "serena",
				Port:     9150,
				RuntimeSpec: &api.DaemonRuntimeSpec{
					SpecVersion: api.DaemonRuntimeSpecVersion, ChildCommand: "go",
					UpstreamPort: 9151, ExternalPort: 9150, WorkspacePath: ws,
				},
			}},
		}
		if werr := api.WriteStateFileAtomic(intentPath, mi); werr != nil {
			return "", werr
		}
		return intentPath, nil
	})()

	lockAcquirableAtStart := false
	startObserved := false
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		startObserved = true
		if lk, acqErr := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock")); acqErr == nil {
			lockAcquirableAtStart = true
			lk.Release()
		}
		return nil
	})()

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps); err != nil {
		t.Fatalf("migrate must succeed; got error: %v (out=%s)", err, buf.String())
	}
	if !startObserved {
		t.Fatal("the start stub must have run")
	}
	if !lockAcquirableAtStart {
		t.Fatal("the interlock MUST be released before the start (the started supervisor must be able to AcquireSupervisorLock itself)")
	}
}

// TestMigrateSerena_Interlock_ReleasedOnRecoveryStartBranch is the Revision 3
// regression guard. The early recovery-start (alreadyMigrated && !drift &&
// !healthy) fires BEFORE the post-step-7 interlock acquire, so it must NOT release
// a never-acquired lock (the armed-on-acquire closure is a no-op there). The
// assertion is leak-free: a SECOND AcquireSupervisorLock AFTER the function
// returns SUCCEEDS.
func TestMigrateSerena_Interlock_ReleasedOnRecoveryStartBranch(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)

	// Seed a committed dynamic-pool intent (runtime already migrated), no drift.
	ws := t.TempDir()
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	migratedIntent := &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName: api.SerenaTaskNameForWorkspace(ws),
			Server:   "serena",
			Port:     9150,
			RuntimeSpec: &api.DaemonRuntimeSpec{
				SpecVersion: api.DaemonRuntimeSpecVersion, ChildCommand: "go",
				UpstreamPort: 9151, ExternalPort: 9150, WorkspacePath: ws,
			},
		}},
	}
	if err := api.WriteStateFileAtomic(intentPath, migratedIntent); err != nil {
		t.Fatalf("seed already-migrated runtime intent: %v", err)
	}
	// No-drift requires the registry serena row to match the intent's task.
	seedSerenaWorkspaceWithPort(t, ws, 9150)

	// !healthy → recovery start at the EARLY branch (before any interlock acquire).
	defer stubSupervisorHealthy(t, func() (bool, error) { return false, nil })()
	// If the interlock seam is ever called on this path, fail loud — the early
	// recovery start must NOT acquire it.
	defer stubAcquireInterlock(t, func(context.Context) (*migrateSerenaInterlock, error) {
		t.Fatalf("the interlock must NOT be acquired on the early recovery-start branch (acquire is post-step-7)")
		return nil, nil
	})()
	// The early recovery start must see NO interlock held (acquirable).
	lockAcquirableInEarlyStart := false
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		if lk, acqErr := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock")); acqErr == nil {
			lockAcquirableInEarlyStart = true
			lk.Release()
		}
		return nil
	})()
	// Reap/reconcile/install must NOT run on the recovery branch.
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { t.Fatalf("recovery branch must not reap"); return nil })()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		t.Fatalf("recovery branch must not reconcile")
		return nil, nil
	})()
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		t.Fatalf("recovery branch must not install")
		return "", nil
	})()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("recovery-start branch must succeed; got error: %v (out=%s)", err, buf.String())
	}
	if !lockAcquirableInEarlyStart {
		t.Fatal("the early recovery start must run with NO interlock held (it precedes the acquire)")
	}
	// THE leak guard: a SECOND acquire after the function returns must SUCCEED — a
	// leaked interlock would block it (and deadlock the next migrate).
	lk, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatalf("interlock leaked: a post-return AcquireSupervisorLock must succeed, got %v", err)
	}
	lk.Release()
}

// TestMigrateSerena_Interlock_AcquireFailsLoud_WhenForeignHolderWonTheWindow:
// when a foreign holder already owns supervisor.lock at the post-reap acquire
// point, the migrate FAILS LOUD (do not block) and writes NO spec-bearing intent.
func TestMigrateSerena_Interlock_AcquireFailsLoud_WhenForeignHolderWonTheWindow(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := t.TempDir()
	seedSerenaWorkspace(t, ws)
	defer stubStartSupported(t, func() bool { return true })()
	// No supervisor "running" by the probe → no reap; the acquire at step 7e is the
	// failure point (the real binding contends the foreign-held lock).
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	defer stubAcquireInterlock(t, realInterlockAcquire)()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	// A FOREIGN holder owns the lock for the whole run.
	foreign, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatalf("seed foreign holder: %v", err)
	}
	defer foreign.Release()

	installRan := false
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installRan = true
		return "", nil
	})()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })()

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps)
	if err == nil {
		t.Fatalf("the migrate MUST fail loud when a foreign holder won the interlock window (out=%s)", buf.String())
	}
	if !strings.Contains(err.Error(), "acquire the supervisor.lock interlock") {
		t.Errorf("error must name the interlock acquire failure; got %v", err)
	}
	if installRan {
		t.Error("the spec-bearing install must NOT run when the interlock acquire failed (pre-write)")
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "supervisor-intent.json")); !os.IsNotExist(statErr) {
		t.Error("no spec-bearing intent must be written on the acquire-fail path (legacy untouched)")
	}
}

// TestMigrateSerena_Interlock_AcquiredImmediatelyAfterReap_ClosesPostReapGap is the
// bot PR #276 finding-2 regression guard. The interlock was historically acquired
// at step 7e — AFTER the step-7 reap, the registry re-read, the start-supported
// re-check, and the late-reap decision — leaving an UNLOCKED post-reap gap in which
// a foreign supervisor could take supervisor.lock. The fix acquires the interlock
// IMMEDIATELY after the reap (acquireInterlockOnce), so any actor that tries to
// take the lock in the post-reap work window now FAILS.
//
// Deterministic injection: a supervisor IS running at the probe (willReap=true), so
// the step-7 reap fires. The start-supported seam (migrateSerenaStartSupportedFn)
// runs in the post-reap gap — AFTER the step-7 reap, in the OLD code BEFORE the
// step-7e acquire. Inside it we attempt a concurrent api.AcquireSupervisorLock on
// the gate's exact path:
//   - OLD code (acquire at step 7e): the migrate had NOT yet acquired here → the
//     concurrent acquire would SUCCEED → the gap is open.
//   - FIXED code (acquire immediately after the reap): the migrate ALREADY holds
//     the lock here → the concurrent acquire FAILS → the gap is closed.
//
// The test asserts the concurrent acquire FAILS, so a regression that moves the
// acquire back past the post-reap work breaks it.
func TestMigrateSerena_Interlock_AcquiredImmediatelyAfterReap_ClosesPostReapGap(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t)
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := t.TempDir()
	seedSerenaWorkspace(t, ws)
	// A supervisor IS running → step-7 reap fires; the interlock must be taken right
	// after it (the fix), so the post-reap-gap probe below cannot acquire.
	defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
	// The step-7 reap is stubbed to succeed (no real supervisor to kill).
	defer stubReap(t, func(ctx context.Context, w io.Writer) error { return nil })()
	defer stubAcquireInterlock(t, realInterlockAcquire)()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()

	// The post-reap-gap probe: this seam fires AFTER the step-7 reap and (in the OLD
	// code) BEFORE the step-7e acquire. With the fix the migrate already holds the
	// lock here, so a concurrent acquire MUST fail.
	gapProbed := false
	concurrentAcquireBlockedInGap := false
	defer stubStartSupported(t, func() bool {
		gapProbed = true
		if lk, acqErr := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock")); acqErr != nil {
			concurrentAcquireBlockedInGap = true
		} else {
			lk.Release() // gap was open (regression); release so other tests are not wedged
		}
		return true
	})()

	// Stub install + start so the run completes (the §7.1 gate is not the unit under
	// test here; the post-reap-gap exclusion is).
	defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		intentPath := filepath.Join(stateDir, "supervisor-intent.json")
		mi := &api.SupervisorIntentFile{
			Version: 1,
			Daemons: []api.SupervisorDaemon{{
				TaskName: api.SerenaTaskNameForWorkspace(ws),
				Server:   "serena",
				Port:     9150,
				RuntimeSpec: &api.DaemonRuntimeSpec{
					SpecVersion: api.DaemonRuntimeSpecVersion, ChildCommand: "go",
					UpstreamPort: 9151, ExternalPort: 9150, WorkspacePath: ws,
				},
			}},
		}
		if werr := api.WriteStateFileAtomic(intentPath, mi); werr != nil {
			return "", werr
		}
		return intentPath, nil
	})()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error { return nil })()

	deps := defaultMigrateSerenaRunDeps()
	deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPoolWithDeps(context.Background(), &buf, deps); err != nil {
		t.Fatalf("migrate must succeed; got error: %v (out=%s)", err, buf.String())
	}
	if !gapProbed {
		t.Fatal("the post-reap-gap probe (start-supported seam) must have run")
	}
	if !concurrentAcquireBlockedInGap {
		t.Fatal("finding 2 REGRESSION: a concurrent AcquireSupervisorLock SUCCEEDED in the post-reap work window — the interlock was acquired too late (the post-reap gap is open). The fix must acquire the interlock IMMEDIATELY after the reap")
	}
}

// TestMigrateSerena_HandoffWindowEvent_EmittedOnReconcileRetry is the Revision 4
// observability guard: when the START primitive reports the benign
// release→child-acquire hand-off window materialized (the start stub calls
// migrateSerenaHandoffWindowFn), the driver emits the named
// supervisor-interlock-handoff-window event to supervisor-events.log.
func TestMigrateSerena_HandoffWindowEvent_EmittedOnReconcileRetry(t *testing.T) {
	stateDir, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
	seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
	ws := filepath.Join(t.TempDir(), "no-longer-present")
	seedSerenaWorkspace(t, ws)
	defer stubStartSupported(t, func() bool { return true })()
	defer stubSupervisorRunning(t, func() (bool, error) { return false, nil })()
	defer stubAcquireInterlock(t, realInterlockAcquire)()
	defer stubReconcile(t, func(ctx context.Context, w io.Writer) (*api.MigrateReport, error) {
		return &api.MigrateReport{}, nil
	})()
	defer stubReap(t, func(context.Context, io.Writer) error {
		t.Fatal("the no-supervisor handoff fixture must not reap")
		return nil
	})()
	// A real zero-live commit reaches the normal start with its observer wired.
	// It does not qualify a spec-bearing write or prepared-package installation.
	installs, starts := 0, 0
	defer stubInstall(t, func(ctx context.Context, installer *api.API, manifest *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
		installs++
		return installMigrateSerenaNoLiveWorkspacesForTest(t, ctx, installer, manifest, opts)
	})()
	defer stubStart(t, func(ctx context.Context, w io.Writer) error {
		starts++
		if installs != 1 {
			t.Fatalf("start ran before the real intent commit: installs=%d", installs)
		}
		interlock, err := realInterlockAcquire(ctx)
		if interlock != nil {
			err = errors.Join(err, interlock.close())
		}
		if err != nil {
			t.Fatalf("handoff start still holds the migration interlock: %v", err)
		}
		migrateSerenaHandoffWindowFn("reconcile-ready-retry")
		return nil
	})()

	var buf bytes.Buffer
	if err := runMigrateSerenaDynamicPool(context.Background(), &buf); err != nil {
		t.Fatalf("migrate must succeed; got error: %v (out=%s)", err, buf.String())
	}
	if installs != 1 || starts != 1 {
		t.Fatalf("handoff install/start calls=%d/%d, want 1/1", installs, starts)
	}
	log := readInterlockEventsLog(t, stateDir)
	handoffs := 0
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		var event api.SupervisorEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode actual audit event: %v", err)
		}
		if event.Event == "supervisor-interlock-handoff-window" {
			handoffs++
			if event.Source != "migration" || event.Severity != api.SupervisorEventSeverityInfo || event.Body["phase"] != "reconcile-ready-retry" {
				t.Fatalf("unexpected handoff event: %+v", event)
			}
		}
	}
	if handoffs != 1 {
		t.Fatalf("handoff events=%d, want exactly one; log=%s", handoffs, log)
	}
	migrateSerenaHandoffWindowFn("duplicate-spawn-exit")
	if after := readInterlockEventsLog(t, stateDir); after != log {
		t.Fatalf("migration observer remained active after return: %s", after)
	}
}

func TestMigrateRegistryReleaseSettlementMatrix(t *testing.T) {
	for _, tc := range []struct {
		name        string
		releaseErr  error
		wantApplied bool
		wantRestore int
		wantOrder   []string
	}{
		{
			name:        "release-unconfirmed-keeps-committed-registry-and-does-not-arm-rollback",
			releaseErr:  api.ErrLockReleaseUnconfirmed,
			wantApplied: true,
			wantRestore: 0,
			wantOrder:   []string{"release"},
		},
		{
			name:        "confirmed-release-arms-rollback-for-later-failure",
			wantRestore: 1,
			wantOrder:   []string{"release", "arm", "restore"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			releaseCalls := 0
			restoreCalls := 0
			var rollback func()
			err := settleMigrateRegistryRelease(func() error {
				releaseCalls++
				order = append(order, "release")
				return tc.releaseErr
			}, func() {
				order = append(order, "arm")
				rollback = func() {
					restoreCalls++
					order = append(order, "restore")
				}
			})
			if releaseCalls != 1 {
				t.Fatalf("release calls=%d, want 1", releaseCalls)
			}
			if errors.Is(err, api.ErrLockReleaseUnconfirmed) != tc.wantApplied {
				t.Fatalf("release error=%v, applied=%t", err, tc.wantApplied)
			}
			if err == nil && rollback != nil {
				// Simulate a later pre-intent failure: only the confirmed-release
				// case may re-acquire the registry leaf to restore the snapshot.
				rollback()
			}
			if restoreCalls != tc.wantRestore {
				t.Fatalf("restore calls=%d, want %d", restoreCalls, tc.wantRestore)
			}
			if got := strings.Join(order, ","); got != strings.Join(tc.wantOrder, ",") {
				t.Fatalf("order=%v, want %v", order, tc.wantOrder)
			}
		})
	}
}

func TestMigrateRegistryReleaseSettlement_PersistedFileMatrix(t *testing.T) {
	t.Run("release-unconfirmed-keeps-allocated-file-and-stops-driver", func(t *testing.T) {
		_, manifestDir := migrateSerenaTestEnv(t)
		seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
		workspace := t.TempDir()
		seedSerenaWorkspaceNoPort(t, workspace)
		regPath, err := api.DefaultRegistryPath()
		if err != nil {
			t.Fatalf("registry path: %v", err)
		}

		var order []string
		var acquireCalls, releaseCalls, reconcileCalls, reapCalls, installCalls, startCalls int
		defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
			reconcileCalls++
			order = append(order, "reconcile")
			return &api.MigrateReport{}, nil
		})()
		defer stubReap(t, func(context.Context, io.Writer) error {
			reapCalls++
			order = append(order, "reap")
			return nil
		})()
		defer stubInstall(t, func(context.Context, *api.API, *config.ServerManifest, api.InstallParsedManifestOpts) (string, error) {
			installCalls++
			order = append(order, "install")
			return "", nil
		})()
		defer stubStart(t, func(context.Context, io.Writer) error {
			startCalls++
			order = append(order, "start")
			return nil
		})()

		releaseCause := errors.New("injected unconfirmed registry release")
		deps := defaultMigrateSerenaRunDeps()
		deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
		deps.isAppliedInstallError = api.IsAppliedLockReleaseUnconfirmed
		deps.acquireInitialRegistry = func(reg *api.Registry) (func() error, error) {
			acquireCalls++
			order = append(order, "acquire")
			release, lockErr := reg.Lock()
			if lockErr != nil {
				return nil, lockErr
			}
			return func() error {
				releaseCalls++
				order = append(order, "release")
				return errors.Join(release(), api.ErrLockReleaseUnconfirmed, releaseCause)
			}, nil
		}
		err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), io.Discard, deps)
		if !errors.Is(err, api.ErrLockReleaseUnconfirmed) || !errors.Is(err, releaseCause) {
			t.Fatalf("error = %v, want release-unconfirmed and injected cause", err)
		}
		if acquireCalls != 1 || releaseCalls != 1 {
			t.Fatalf("initial registry acquire/release = %d/%d, want 1/1", acquireCalls, releaseCalls)
		}
		if reconcileCalls != 0 || reapCalls != 0 || installCalls != 0 || startCalls != 0 {
			t.Fatalf("downstream reconcile/reap/install/start = %d/%d/%d/%d, want all zero", reconcileCalls, reapCalls, installCalls, startCalls)
		}
		if got := strings.Join(order, ","); got != "acquire,release" {
			t.Fatalf("driver order = %q, want acquire,release", got)
		}
		ports := loadRegistrySerenaPorts(t, regPath)
		if got := ports[api.WorkspaceKey(workspace)]; got == 0 {
			t.Fatal("release-unconfirmed path rolled back the durably allocated port")
		}
	})

	t.Run("confirmed-release-ordinary-install-error-restores-exact-registry", func(t *testing.T) {
		_, manifestDir := migrateSerenaTestEnv(t)
		seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
		workspace := t.TempDir()
		seedSerenaWorkspaceNoPort(t, workspace)
		regPath, err := api.DefaultRegistryPath()
		if err != nil {
			t.Fatalf("registry path: %v", err)
		}
		unrelated := api.WorkspaceEntry{
			WorkspaceKey: "unrelated-lsp", WorkspacePath: t.TempDir(), Language: "python",
			Backend: "mcp-language-server", Port: 9242, TaskName: "unrelated-task",
		}
		seed := api.NewRegistry(regPath)
		if err := seed.Load(); err != nil {
			t.Fatalf("load seed registry: %v", err)
		}
		if err := seed.PutLSP(unrelated); err != nil {
			t.Fatalf("put unrelated LSP: %v", err)
		}
		if err := seed.Save(); err != nil {
			t.Fatalf("save unrelated LSP: %v", err)
		}

		defer stubStartSupported(t, func() bool { return true })()
		defer stubSupervisorRunning(t, func() (bool, error) { return true, nil })()
		defer stubAcquireInterlock(t, realInterlockAcquire)()
		var order []string
		var acquireCalls, releaseCalls, reconcileCalls, restoreCalls, reapCalls, installCalls, startCalls int
		defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
			reconcileCalls++
			order = append(order, "reconcile")
			return &api.MigrateReport{}, nil
		})()
		defer stubRestoreReconcile(t, func(*api.MigrateReport) error {
			restoreCalls++
			order = append(order, "restore-reconcile")
			return nil
		})()
		defer stubReap(t, func(context.Context, io.Writer) error {
			reapCalls++
			order = append(order, "reap")
			return nil
		})()
		installCause := errors.New("injected ordinary install failure")
		defer stubInstall(t, func(context.Context, *api.API, *config.ServerManifest, api.InstallParsedManifestOpts) (string, error) {
			installCalls++
			order = append(order, "install")
			return "", installCause
		})()
		defer stubStart(t, func(context.Context, io.Writer) error {
			startCalls++
			order = append(order, "start")
			return nil
		})()

		deps := defaultMigrateSerenaRunDeps()
		deps.newInstallOperation = callerMigrateSerenaInstallOperationForTest
		deps.isAppliedInstallError = api.IsAppliedLockReleaseUnconfirmed
		deps.acquireInitialRegistry = func(reg *api.Registry) (func() error, error) {
			acquireCalls++
			order = append(order, "acquire")
			release, lockErr := reg.Lock()
			if lockErr != nil {
				return nil, lockErr
			}
			return func() error {
				releaseCalls++
				order = append(order, "release")
				return release()
			}, nil
		}
		err = runMigrateSerenaDynamicPoolWithDeps(context.Background(), io.Discard, deps)
		if !errors.Is(err, installCause) || errors.Is(err, api.ErrLockReleaseUnconfirmed) {
			t.Fatalf("error = %v, want ordinary install cause only", err)
		}
		if acquireCalls != 1 || releaseCalls != 1 || reconcileCalls != 1 || reapCalls != 1 || installCalls != 1 || startCalls != 1 || restoreCalls != 1 {
			t.Fatalf("driver counts acquire/release/reconcile/reap/install/start/restore = %d/%d/%d/%d/%d/%d/%d, want all one", acquireCalls, releaseCalls, reconcileCalls, reapCalls, installCalls, startCalls, restoreCalls)
		}
		if got := strings.Join(order, ","); got != "acquire,release,reconcile,reap,install,start,restore-reconcile" {
			t.Fatalf("driver order = %q", got)
		}
		final := api.NewRegistry(regPath)
		if err := final.Load(); err != nil {
			t.Fatalf("load restored registry: %v", err)
		}
		prior, ok := final.GetSerena(api.WorkspaceKey(workspace))
		if !ok || prior.Port != 0 {
			t.Fatalf("prior serena row after rollback = %+v ok=%t, want port 0", prior, ok)
		}
		if got, ok := final.Get(unrelated.WorkspaceKey, unrelated.Language); !ok ||
			got.WorkspaceKey != unrelated.WorkspaceKey || got.WorkspacePath != unrelated.WorkspacePath ||
			got.Language != unrelated.Language || got.Backend != unrelated.Backend ||
			got.Port != unrelated.Port || got.TaskName != unrelated.TaskName {
			t.Fatalf("unrelated LSP row after rollback = %+v ok=%t, want %+v", got, ok, unrelated)
		}
	})
}

func TestMigrateSerena_AppliedInstallContinuationMatrix(t *testing.T) {
	timeoutErr := fmt.Errorf("reconcile-ready timeout: %w", ErrMigrateSerenaReconcileReadyTimeout)
	tests := []struct {
		name          string
		workspace     bool
		running       bool
		verifyFails   bool
		startErr      error
		livenessAlive bool
		livenessErr   error
		wantReap      int
		wantStart     int
		wantWarning   bool
		wantHardStart bool
	}{
		{name: "zero-workspace-no-start"},
		{name: "no-supervisor-start", workspace: true, wantStart: 1},
		{name: "reaped-supervisor-start", workspace: true, running: true, wantReap: 1, wantStart: 1},
		{name: "verify-failure-still-starts", workspace: true, verifyFails: true, wantStart: 1},
		{name: "verify-and-start-fail-join", workspace: true, verifyFails: true, startErr: errors.New("verify recovery start failed"), wantStart: 1, wantHardStart: true},
		{name: "timeout-alive-warning", workspace: true, startErr: timeoutErr, livenessAlive: true, wantStart: 1, wantWarning: true},
		{name: "timeout-dead-hard", workspace: true, startErr: timeoutErr, wantStart: 1, wantHardStart: true},
		{name: "timeout-probe-error-hard", workspace: true, startErr: timeoutErr, livenessErr: errors.New("liveness probe failed"), wantStart: 1, wantHardStart: true},
		{name: "hard-spawn-error", workspace: true, startErr: errors.New("spawn failed"), wantStart: 1, wantHardStart: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, manifestDir := migrateSerenaTestEnv(t, migrateSerenaTestEnvOptions{canonicalRuntimeFixture: true})
			seedSerenaManifest(t, manifestDir, legacy2DaemonManifestYAML)
			var ws string
			if tc.workspace {
				// Keep the registered candidate and its allocation, but let the
				// real installer commit without live package preparation.
				ws = filepath.Join(t.TempDir(), "no-longer-present")
				seedSerenaWorkspaceNoPort(t, ws)
			}
			defer stubStartSupported(t, func() bool { return true })()
			var livenessCalls int
			defer stubSupervisorRunning(t, func() (bool, error) {
				livenessCalls++
				if livenessCalls <= 2 {
					return tc.running, nil
				}
				return tc.livenessAlive, tc.livenessErr
			})()
			var order []string
			defer stubAcquireInterlock(t, func(ctx context.Context) (*migrateSerenaInterlock, error) {
				interlock, err := realInterlockAcquire(ctx)
				if interlock != nil {
					closeOriginal := interlock.close
					interlock.close = func() error {
						order = append(order, "interlock-release")
						return closeOriginal()
					}
				}
				return interlock, err
			})()
			defer stubReconcile(t, func(context.Context, io.Writer) (*api.MigrateReport, error) {
				return &api.MigrateReport{}, nil
			})()
			var restoreCalls, reapCalls, startCalls, installCalls int
			defer stubRestoreReconcile(t, func(*api.MigrateReport) error {
				restoreCalls++
				return nil
			})()
			defer stubReap(t, func(context.Context, io.Writer) error {
				reapCalls++
				return nil
			})()
			defer stubStart(t, func(ctx context.Context, _ io.Writer) error {
				startCalls++
				order = append(order, "start")
				if ctx.Err() != nil {
					t.Fatalf("migration start received cancelled migration ctx: %v", ctx.Err())
				}
				interlock, lockErr := realInterlockAcquire(ctx)
				if interlock != nil {
					lockErr = errors.Join(lockErr, interlock.close())
				}
				if lockErr != nil {
					t.Fatalf("postcommit start still holds the migration interlock: %v", lockErr)
				}
				return tc.startErr
			})()

			var committedBytes []byte
			appliedCause := errors.New("injected applied migration install release failure")
			defer stubInstall(t, func(ctx context.Context, a *api.API, m *config.ServerManifest, opts api.InstallParsedManifestOpts) (string, error) {
				installCalls++
				path, err := installMigrateSerenaNoLiveWorkspacesForTest(t, ctx, a, m, opts)
				if err != nil {
					return path, err
				}
				if tc.verifyFails {
					if err := os.WriteFile(path, []byte("{not-valid-json"), 0o600); err != nil {
						t.Fatalf("corrupt committed intent: %v", err)
					}
				}
				committedBytes, err = os.ReadFile(path)
				if err != nil {
					t.Fatalf("read committed fixture before continuation: %v", err)
				}
				return path, appliedCause
			})()

			var out bytes.Buffer
			deps := defaultMigrateSerenaRunDeps()
			deps.isAppliedInstallError = func(err error) bool { return errors.Is(err, appliedCause) }
			err := runMigrateSerenaDynamicPoolWithDeps(context.Background(), &out, deps)
			if !errors.Is(err, appliedCause) {
				t.Fatalf("error = %v, want retained applied install cause", err)
			}
			if tc.startErr != nil && tc.wantHardStart && !errors.Is(err, tc.startErr) {
				t.Fatalf("error = %v, want independent hard start cause %v", err, tc.startErr)
			}
			if tc.livenessErr != nil && !errors.Is(err, tc.livenessErr) {
				t.Fatalf("error = %v, want independent liveness cause %v", err, tc.livenessErr)
			}
			if installCalls != 1 {
				t.Fatalf("real install calls=%d, want one", installCalls)
			}
			if reapCalls != tc.wantReap || startCalls != tc.wantStart {
				t.Fatalf("reap/start calls = %d/%d, want %d/%d", reapCalls, startCalls, tc.wantReap, tc.wantStart)
			}
			if restoreCalls != 0 {
				t.Fatalf("outer rollback restore calls = %d, want zero after applied install", restoreCalls)
			}
			if tc.workspace {
				if len(order) < 2 || order[len(order)-2] != "interlock-release" || order[len(order)-1] != "start" {
					t.Fatalf("postcommit order = %v, want interlock release immediately before start", order)
				}
				regPath, pathErr := api.DefaultRegistryPath()
				if pathErr != nil {
					t.Fatalf("registry path: %v", pathErr)
				}
				if got := loadRegistrySerenaPorts(t, regPath)[api.WorkspaceKey(ws)]; got == 0 {
					t.Fatalf("committed registry allocation rolled back; port=%d", got)
				}
			}
			if tc.wantWarning && !strings.Contains(out.String(), "did not report reconcile-ready") {
				t.Fatalf("warning row output = %q", out.String())
			}
			if strings.Contains(out.String(), "migration complete") {
				t.Fatalf("applied install returned false clean terminal output: %q", out.String())
			}
			if tc.verifyFails {
				var syntaxErr *json.SyntaxError
				if !errors.As(err, &syntaxErr) {
					t.Fatalf("error = %v, want independently discoverable committed-intent verification cause", err)
				}
			}
			after, readErr := os.ReadFile(filepath.Join(stateDir, "supervisor-intent.json"))
			if readErr != nil || !bytes.Equal(after, committedBytes) {
				t.Fatalf("postcommit continuation changed the committed fixture: bytes=%q err=%v", after, readErr)
			}
		})
	}
}
