//go:build windows

package daemon

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

const (
	windowsCapacityGoEnv    = "MCPHUB_TEST_CAPACITY_GO"
	windowsCapacityGoplsEnv = "MCPHUB_TEST_CAPACITY_GOPLS"
)

func TestLazyProxyWindowsAutomaticCapacityWithGopls(t *testing.T) {
	goExe, gopls := capacityFixtureExecutables(t)
	state := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	isolateCapacityFixtureGo(t, state, goExe)
	lock, err := api.AcquireSupervisorLock(filepath.Join(state, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	intentPath := filepath.Join(state, "supervisor-intent.json")
	if err := api.WriteSupervisorIntent(intentPath, &api.SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(state, "workspaces.yaml")
	registry := api.NewRegistry(registryPath)
	unlock, err := registry.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(registry.Save(), unlock()); err != nil {
		t.Fatal(err)
	}
	ordinary, err := api.ReadStateFileInodeAnchored(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*api.DefaultReconcileTimeout)
	defer cancel()

	const module = "example.test/capacity-active"
	active := confirmWindowsCapacityProject(t, ctx, registry, lock.Owner(), 1, filepath.Join(state, "active"), module)
	other := confirmWindowsCapacityProject(t, ctx, registry, lock.Owner(), 2, filepath.Join(state, "other"), "example.test/capacity-stop")
	activeBackend := NewGoplsMCPStdio(GoplsMCPStdioConfig{WrapperCommand: gopls, Workspace: active.Workspace})
	proxy := newWindowsCapacityProxy(active, activeBackend)
	t.Cleanup(func() { stopWindowsCapacityProxy(t, proxy) })
	original, epoch := callWindowsCapacityWorkspace(t, ctx, proxy, active, module)

	otherWriter := api.NewProjectProxyRuntimeWriter(other)
	_, applied, err := otherWriter.ReserveMaterializedSlot(ctx, 1, 1, func() bool { return false }, lazyProxyPortLive)
	if err == nil || applied {
		t.Fatal("the live original backend did not hold the shared capacity slot")
	}
	stopWindowsCapacityProxy(t, proxy)
	select {
	case <-original.stopDone:
	default:
		t.Fatal("the actual backend owner did not finish stopping")
	}
	terminal := original.terminal
	native := terminal.NativeSettlement.Snapshot()
	if terminal.NoNativeAttempt || !terminal.Complete() || terminal.OriginalIdentity != original.identity ||
		!native.RootWaitKnown || !native.AccountingKnown || native.FinalActive != 0 {
		t.Fatal("slot release lacked exact original native process and Job settlement")
	}
	after, err := observeWindowsCapacityRuntime(registryPath, active.RegistrationID)
	if err != nil || (after != nil && after.Epoch != "") {
		t.Fatalf("settled backend still occupies its epoch: %v", err)
	}

	t.Run("different trusted native working directory", func(t *testing.T) {
		requested, err := os.Stat(other.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		working, err := os.Stat(active.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(requested, working) {
			t.Fatal("fixture needs two different physical workspaces")
		}
		if err := api.CheckProjectDemandTrust(active.Workspace); err != nil {
			t.Fatalf("working directory must be independently trusted: %v", err)
		}
		if err := registry.CheckProjectProxyReady(ctx, other); err != nil {
			t.Fatalf("the requesting workspace must retain its trusted proxy registration: %v", err)
		}

		// The proxy still identifies other. Only the native gopls working
		// directory points at the first trusted project.
		mismatchedBackend := NewGoplsMCPStdio(GoplsMCPStdioConfig{WrapperCommand: gopls, Workspace: active.Workspace})
		mismatched := newWindowsCapacityProxy(other, mismatchedBackend)
		t.Cleanup(func() { stopWindowsCapacityProxy(t, mismatched) })
		endpoint, generation, err := mismatched.ensureMaterialized(ctx)
		if endpoint != nil {
			mismatched.endBackendRequest()
		}
		var refusal *stdioOriginalSettlementError
		if endpoint != nil || generation != 0 || !errors.As(err, &refusal) ||
			!strings.Contains(refusal.Error(), "automatic backend working directory does not match its project") ||
			!refusal.settlement.NoNativeAttempt || !refusal.settlement.Complete() || refusal.settlement.OriginalIdentity.Known {
			t.Fatalf("the mismatched working directory was not refused before native creation: %v", err)
		}
		stopWindowsCapacityProxy(t, mismatched)
		current, err := observeWindowsCapacityRuntime(registryPath, other.RegistrationID)
		if err != nil || (current != nil && current.Epoch != "") {
			t.Fatalf("working-directory refusal did not settle its backend epoch: %v", err)
		}
	})

	// The second proxy must now acquire capacity. Introduce the operator
	// stop inside Materialize, after Starting and before native entry.
	starting := make(chan string, 1)
	blocked := &windowsCapacityMaterializeGate{
		BackendLifecycle: NewGoplsMCPStdio(GoplsMCPStdioConfig{WrapperCommand: gopls, Workspace: other.Workspace}),
		before: func() error {
			current, err := observeWindowsCapacityRuntime(registryPath, other.RegistrationID)
			if err != nil || current == nil || current.Lifecycle != string(api.LifecycleStarting) ||
				current.Epoch == "" || current.Epoch == epoch {
				return errors.Join(errors.New("second backend did not reserve a fresh starting epoch"), err)
			}
			stop := api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC()}
			if err := api.NewAPI().WriteStopIntent(other.TaskName, stop, "native-capacity-fixture"); err != nil {
				return err
			}
			starting <- current.Epoch
			return nil
		},
	}
	blockedProxy := newWindowsCapacityProxy(other, blocked)
	t.Cleanup(func() { stopWindowsCapacityProxy(t, blockedProxy) })
	endpoint, generation, err := blockedProxy.ensureMaterialized(ctx)
	if endpoint != nil {
		blockedProxy.endBackendRequest()
	}
	select {
	case <-starting:
	default:
		t.Fatalf("second backend did not reach the post-reservation stop gate: %v", err)
	}
	var refusal *stdioOriginalSettlementError
	if endpoint != nil || generation != 0 || !errors.As(err, &refusal) ||
		!refusal.settlement.NoNativeAttempt || !refusal.settlement.Complete() || refusal.settlement.OriginalIdentity.Known {
		t.Fatalf("the persisted stop did not prove refusal before native creation: %v", err)
	}
	stopWindowsCapacityProxy(t, blockedProxy)
	after, err = observeWindowsCapacityRuntime(registryPath, other.RegistrationID)
	if err != nil || (after != nil && after.Epoch != "") {
		t.Fatalf("proved noncreation did not settle the second backend epoch: %v", err)
	}
	if persisted, err := api.ReadSupervisorIntent(intentPath); err != nil || persisted == nil ||
		api.CheckProjectDemandStop(persisted.Stops, other.TaskName) == nil {
		t.Fatal("the failed creation did not preserve the operator stop")
	}
	current, err := api.ReadStateFileInodeAnchored(registryPath)
	if err != nil || !bytes.Equal(current, ordinary) {
		t.Fatal("automatic backend lifecycle modified the ordinary registry")
	}
}

func callWindowsCapacityWorkspace(t *testing.T, ctx context.Context, proxy *LazyProxy, registration api.ProjectProxyBootstrapV1, module string) (*stdioOriginalLifecycle, string) {
	t.Helper()
	endpoint, generation, err := proxy.ensureMaterialized(ctx)
	if err != nil || endpoint == nil || generation == 0 {
		t.Fatalf("materialize the real fixture backend: %v", err)
	}
	defer proxy.endBackendRequest()
	stdio, ok := endpoint.(*stdioHostEndpoint)
	if !ok || stdio.host == nil || stdio.host.original == nil {
		t.Fatal("the backend did not use the retained Windows stdio owner")
	}
	original := stdio.host.original
	if !original.nativeAttempted || original.original == nil || !original.identity.Known || !stdio.BackendAlive() {
		t.Fatal("the original native gopls process was not retained and live")
	}
	starting, err := observeWindowsCapacityRuntime(registration.RegistryPath, registration.RegistrationID)
	if err != nil || starting == nil || starting.Lifecycle != string(api.LifecycleStarting) ||
		starting.Epoch == "" || !starting.LastToolsCallAt.IsZero() {
		t.Fatalf("native backend did not publish its starting epoch: %v", err)
	}
	sent := time.Now()
	const callID = `"capacity-go-workspace"`
	reply, err := endpoint.SendRequest(ctx, &JSONRPCRequest{
		Jsonrpc: "2.0", ID: json.RawMessage(callID), Method: "tools/call",
		Params: json.RawMessage(`{"name":"go_workspace","arguments":{}}`),
	})
	if err != nil || reply == nil || reply.Error != nil || string(reply.ID) != callID {
		t.Fatalf("real gopls go_workspace did not return the matching successful response: %v", err)
	}
	var toolsResult struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	if err := json.Unmarshal(reply.Result, &toolsResult); err != nil || toolsResult.IsError {
		t.Fatal("real gopls did not return a successful go_workspace tool result")
	}
	fixtureModule := false
	for _, item := range toolsResult.Content {
		fixtureModule = fixtureModule || (item.Type == "text" && strings.Contains(item.Text, "(module "+module+")"))
	}
	if !fixtureModule {
		t.Fatal("real gopls go_workspace did not identify the fixture module")
	}
	proxy.markWarmedOnFirstSuccess(generation)
	proxy.debounceWriteToolsCallTimestamp(generation)
	active, err := observeWindowsCapacityRuntime(registration.RegistryPath, registration.RegistrationID)
	if err != nil || active == nil || active.Lifecycle != string(api.LifecycleActive) || active.Epoch != starting.Epoch ||
		active.LastToolsCallAt.Before(sent) || active.LastToolsCallAt.After(time.Now()) {
		t.Fatalf("real tool success did not publish Active and the call timestamp on the original epoch: %v", err)
	}
	return original, active.Epoch
}

type windowsCapacityMaterializeGate struct {
	BackendLifecycle
	before func() error
}

func (g *windowsCapacityMaterializeGate) Materialize(ctx context.Context) (MCPEndpoint, error) {
	if err := g.before(); err != nil {
		return nil, err
	}
	return g.BackendLifecycle.Materialize(ctx)
}

func (g *windowsCapacityMaterializeGate) BackendUnsettled() bool {
	owner, ok := g.BackendLifecycle.(interface{ BackendUnsettled() bool })
	return !ok || owner.BackendUnsettled()
}

func stopWindowsCapacityProxy(t *testing.T, proxy *LazyProxy) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), api.DefaultReconcileTimeout)
	defer cancel()
	if err := proxy.Stop(ctx); err != nil {
		t.Errorf("settle original capacity fixture proxy: %v", err)
	}
}

func capacityFixtureExecutables(t *testing.T) (string, string) {
	t.Helper()
	goExe, gopls := os.Getenv(windowsCapacityGoEnv), os.Getenv(windowsCapacityGoplsEnv)
	if goExe == "" && gopls == "" {
		t.Skip("set " + windowsCapacityGoEnv + " and " + windowsCapacityGoplsEnv + " to opt in to real backend creation")
	}
	for _, executable := range []struct{ path, identity, env string }{
		{goExe, "cmd/go", windowsCapacityGoEnv},
		{gopls, "golang.org/x/tools/gopls", windowsCapacityGoplsEnv},
	} {
		if !filepath.IsAbs(executable.path) {
			t.Fatalf("%s must point to an absolute executable", executable.env)
		}
		info, err := buildinfo.ReadFile(executable.path)
		if err != nil || info.Path != executable.identity {
			t.Fatalf("%s does not identify the expected Go program", executable.env)
		}
	}
	return goExe, gopls
}

func isolateCapacityFixtureGo(t *testing.T, state, goExe string) {
	t.Helper()
	profile := apitest.HardenedDir(t, filepath.Join(state, "profile"))
	telemetry := filepath.Join(profile, "go", "telemetry")
	scratch := filepath.Join(state, "tmp")
	for _, path := range []string{scratch, telemetry} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	goBin := filepath.Dir(goExe)
	for key, value := range map[string]string{
		"MCPHUB_STATE_DIR_OVERRIDE": state,
		"APPDATA":                   profile, "LOCALAPPDATA": profile, "USERPROFILE": profile,
		"PATH": goBin, "GOROOT": filepath.Dir(goBin), "GOENV": "off", "GOFLAGS": "",
		"GOTOOLCHAIN": "local", "GOWORK": "off", "GOPACKAGESDRIVER": "off",
		"GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off", "GONOPROXY": "none", "GOPRIVATE": "",
		"GOPATH": filepath.Join(state, "gopath"), "GOMODCACHE": filepath.Join(state, "modules"),
		"GOCACHE": filepath.Join(state, "go-cache"), "GOTMPDIR": scratch,
		"TMP": scratch, "TEMP": scratch, "TMPDIR": scratch,
		"TEST_TELEMETRY_DIR": telemetry, "GO_TELEMETRY_CHILD": "", "GO_TELEMETRY_CHILD_UPLOAD": "",
	} {
		t.Setenv(key, value)
	}
}

// The test controls the confirmation of the fixture proxy. Backend creation,
// MCP handshake and native exit are owned by the actual stdio implementations.
func confirmWindowsCapacityProject(t *testing.T, ctx context.Context, registry *api.Registry, owner api.SupervisorLockOwner, creatorID uint64, path, module string) api.ProjectProxyBootstrapV1 {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"go.mod":     "module " + module + "\n\ngo 1.22\n",
		"fixture.go": "package fixture\n",
	} {
		if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := api.ResolveProjectOriginDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	var reserved api.ProjectDemandReservation
	if err := registry.WithProjectDemandReservation(ctx, root, selector, "go", "", func(r api.ProjectDemandReservation, fresh bool) error {
		if !fresh {
			return errors.New("fixture did not get a fresh proxy attempt")
		}
		reserved = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var dispatched api.ProjectDemandReservation
	if err := registry.StartProjectDemandReservation(ctx, reserved, func() error {
		var err error
		dispatched, err = registry.DispatchProjectDemandReservation(ctx, reserved, owner, creatorID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := registry.ProjectProxyBootstrap(dispatched, owner, creatorID)
	if err != nil || !bootstrap.Valid() {
		t.Fatalf("fixture bootstrap invalid: %v", err)
	}
	if _, err := registry.ConfirmProjectDemandReservation(ctx, dispatched, owner, creatorID, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := registry.CheckProjectProxyReady(ctx, bootstrap); err != nil {
		t.Fatal(err)
	}
	return bootstrap
}

type windowsCapacityRuntime struct {
	Lifecycle       string    `yaml:"lifecycle"`
	Epoch           string    `yaml:"epoch"`
	LastToolsCallAt time.Time `yaml:"last_tools_call_at"`
}

func observeWindowsCapacityRuntime(registryPath, registration string) (*windowsCapacityRuntime, error) {
	data, err := api.ReadStateFileInodeAnchored(registryPath + ".project-demand.yaml")
	if err != nil {
		return nil, err
	}
	var document struct {
		Projects []struct {
			Definition struct {
				Registration string `yaml:"registration_id"`
			} `yaml:"definition"`
			Runtime *windowsCapacityRuntime `yaml:"runtime"`
		} `yaml:"projects"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	for _, project := range document.Projects {
		if project.Definition.Registration == registration {
			return project.Runtime, nil
		}
	}
	return nil, errors.New("confirmed fixture registration disappeared from its sidecar")
}

func newWindowsCapacityProxy(boot api.ProjectProxyBootstrapV1, lifecycle BackendLifecycle) *LazyProxy {
	return NewLazyProxy(LazyProxyConfig{
		WorkspaceKey: api.WorkspaceKey(boot.Workspace), WorkspacePath: boot.Workspace, ProjectSelector: boot.Selector,
		Language: boot.Language, BackendKind: boot.Backend, LSPRegistrationID: boot.RegistrationID,
		Port: boot.Port, RegistryPath: boot.RegistryPath, Lifecycle: lifecycle, ProjectProxy: &boot,
		MaterializedHardCap: 1, ColdStartConcurrency: 1,
		MaterializeWaitBudget: api.DefaultReconcileTimeout,
	})
}
