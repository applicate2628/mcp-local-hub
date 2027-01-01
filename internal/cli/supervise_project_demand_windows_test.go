//go:build windows

package cli

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
	"mcp-local-hub/internal/projectcontext"
)

const (
	nativeProjectDemandSelectorFile = "demand-selector"
	nativeProjectDemandProductEnv   = "MCPHUB_TEST_DEMAND_PRODUCT"
	nativeProjectDemandOccupiedFile = "demand-check-occupied-port"
	nativeProjectDemandGoplsFile    = "demand-call-gopls"
	nativeProjectDemandModulePrefix = "fixture.invalid/"
	nativeProjectDemandIdleEnv      = "MCPHUB_TEST_DEMAND_IDLE"
	nativeProjectDemandContextEnv   = "MCPHUB_TEST_DEMAND_CONTEXT"
)

func TestRouteProjectDemandNativeWindows(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativeProjectDemand)
}

func TestRouteProjectDemandNativeWindowsProduct(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativeProductDemand)
}

func nativeProjectDemandProduct(t *testing.T) string {
	t.Helper()
	product := os.Getenv(nativeProjectDemandProductEnv)
	if product == "" {
		t.Skip("set " + nativeProjectDemandProductEnv + " to run the workspace-proxy product fixture")
	}
	if !filepath.IsAbs(product) {
		t.Fatalf("%s must name an absolute executable path", nativeProjectDemandProductEnv)
	}
	info, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s must name a regular executable file", nativeProjectDemandProductEnv)
	}
	build, err := buildinfo.ReadFile(product)
	if err != nil {
		t.Fatalf("read workspace-proxy test executable build info: %v", err)
	}
	if build.Path != "mcp-local-hub/cmd/mcphub" {
		t.Fatalf("%s must name a build of mcp-local-hub/cmd/mcphub", nativeProjectDemandProductEnv)
	}
	for _, setting := range build.Settings {
		if setting.Key == "-tags" && slices.Contains(strings.Fields(strings.ReplaceAll(setting.Value, ",", " ")), "test_state_path_env") {
			return product
		}
	}
	t.Fatalf("%s executable must be built with -tags=test_state_path_env", nativeProjectDemandProductEnv)
	return ""
}

type nativeProjectDemandFixture struct {
	h            *loopStaleExitHarness
	active       string
	dormant      string
	terminated   atomic.Int32
	checkProcess func(*testing.T, bool, int32)
	organic      bool
	idle         bool
}

func newNativeProjectDemandFixture(t *testing.T, fixtureDir, stateDir, exe, product string) *nativeProjectDemandFixture {
	t.Helper()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	localAppData := filepath.Join(fixtureDir, "local-app-data")
	t.Setenv("LOCALAPPDATA", localAppData)
	registryPath, err := api.DefaultRegistryPath()
	if err != nil || registryPath != filepath.Join(localAppData, "mcp-local-hub", "workspaces.yaml") {
		t.Fatalf("workspace registry did not resolve inside the fixture: %v", err)
	}
	apitest.HardenedDir(t, filepath.Dir(registryPath))
	registry := api.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	ports := [2]int{9131, 9132}
	if product != "" {
		ports = nativeProjectDemandPorts(t)
		exe = product
	}
	var descriptors []api.SupervisorDaemon
	var selector string
	for i, name := range []string{"active", "dormant"} {
		dir := filepath.Join(fixtureDir, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if product != "" {
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+nativeProjectDemandModulePrefix+name+"\n\ngo 1.22\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		root, err := api.CanonicalWorkspacePath(dir)
		if err != nil {
			t.Fatal(err)
		}
		id, err := api.ProjectBindingSelector(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.BlessDefaultTrustedRoot(root); err != nil {
			t.Fatal(err)
		}
		row := api.WorkspaceEntry{
			WorkspaceKey: api.WorkspaceKey(root), WorkspacePath: root, ProjectSelector: id,
			Language: "go", Backend: "gopls-mcp", Port: ports[i], LSPRegistrationID: "native-" + name,
		}
		row.TaskName = api.LSPTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language)
		registry.Put(row)
		descriptor := api.BuildSupervisorDaemonForLSP(row, exe)
		descriptor.ProjectDemand = api.ProjectDemandRouteOnly
		descriptors = append(descriptors, descriptor)
		if i == 0 {
			selector = id
		}
	}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	intent := &api.SupervisorIntentFile{Version: 1, Daemons: descriptors}
	intentPath, err := api.DefaultSupervisorIntentPathReadOnly()
	if err != nil || intentPath != filepath.Join(stateDir, "supervisor-intent.json") {
		t.Fatalf("supervisor intent did not resolve inside the fixture: %v", err)
	}
	if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtureDir, nativeProjectDemandSelectorFile), []byte(selector), 0o600); err != nil {
		t.Fatal(err)
	}
	organic := product != "" && os.Getenv("MCPHUB_TEST_DEMAND_GOPLS") == "1"
	idle := product != "" && os.Getenv(nativeProjectDemandIdleEnv) == "1"
	if idle && !organic {
		t.Fatalf("%s requires MCPHUB_TEST_DEMAND_GOPLS=1", nativeProjectDemandIdleEnv)
	}
	if organic {
		if _, err := exec.LookPath("gopls"); err != nil {
			t.Fatalf("MCPHUB_TEST_DEMAND_GOPLS requires gopls on PATH: %v", err)
		}
		t.Setenv("APPDATA", apitest.HardenedDir(t, filepath.Join(fixtureDir, "go-config")))
		t.Setenv("GOENV", "off")
		t.Setenv("GOFLAGS", "")
		t.Setenv("GOPACKAGESDRIVER", "off")
		t.Setenv("GOWORK", "off")
		t.Setenv("GOPATH", filepath.Join(fixtureDir, "go-path"))
		t.Setenv("GOMODCACHE", filepath.Join(fixtureDir, "go-mod-cache"))
		t.Setenv("GOCACHE", filepath.Join(fixtureDir, "go-build-cache"))
		t.Setenv("GOPROXY", "off")
		t.Setenv("GONOPROXY", "none")
		t.Setenv("GOSUMDB", "off")
		t.Setenv("GOTOOLCHAIN", "local")
		publishNativeProjectDemandPhase(t, fixtureDir, nativeProjectDemandGoplsFile)
	}

	f := &nativeProjectDemandFixture{active: descriptors[0].TaskName, dormant: descriptors[1].TaskName, organic: organic, idle: idle}
	h := newLoopStaleExitHarness(t, f.active)
	f.h = h
	t.Cleanup(h.ctrl.projectDemandWorkers.join)
	h.ctrl.intentCache.Refresh(intent)
	if product == "" {
		f.attachControlledProcess(t, descriptors[0].Port)
	} else {
		attachNativeDemandProcess(t, f, stateDir, descriptors[0], descriptors[1])
		if f.checkProcess == nil {
			t.Fatal("missing native workspace-proxy verifier")
		}
		publishNativeProjectDemandPhase(t, fixtureDir, nativeProjectDemandOccupiedFile)
	}
	for _, task := range []string{f.active, f.dormant} {
		h.post(api.LoopEvent{Kind: api.EvStart, TaskName: task})
	}
	if h.spawnCalls.Load() != 0 {
		t.Fatal("project spawned before native Route demand")
	}
	return f
}

func nativeProjectDemandContextHelper(t *testing.T) string {
	t.Helper()
	helper := os.Getenv(nativeProjectDemandContextEnv)
	if helper == "" {
		return ""
	}
	if !filepath.IsAbs(helper) || !strings.EqualFold(filepath.Ext(helper), ".exe") {
		t.Fatalf("%s must name an absolute executable path", nativeProjectDemandContextEnv)
	}
	info, err := os.Stat(helper)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s must name a regular executable file", nativeProjectDemandContextEnv)
	}
	build, err := buildinfo.ReadFile(helper)
	if err != nil || build.Path != "mcp-local-hub/cmd/mcphub-context" {
		t.Fatalf("%s must name a build of mcp-local-hub/cmd/mcphub-context", nativeProjectDemandContextEnv)
	}
	return helper
}

func nativeProjectDemandContextHeader(t *testing.T, ctx context.Context, helper, directory string) string {
	t.Helper()
	runCtx, cancel := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, helper)
	cmd.Dir = directory
	cmd.WaitDelay = api.SupervisorAggregateStatusTimeout
	process.NoConsole(cmd)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("project-context executable did not complete successfully")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		t.Fatal("project-context executable did not return a JSON object")
	}
	if key, err := decoder.Token(); err != nil || key != projectcontext.Header {
		t.Fatal("project-context executable did not return the expected header")
	}
	var value string
	if err := decoder.Decode(&value); err != nil {
		t.Fatal("project-context executable did not return a string header value")
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		t.Fatal("project-context executable returned more than one header entry or object")
	}
	if decoded, err := projectcontext.Decode(value); err != nil || decoded != directory {
		t.Fatal("project-context executable did not identify the exact fixture directory")
	}
	return value
}

func nativeProjectDemandPorts(t *testing.T) (ports [2]int) {
	t.Helper()
	// Keep both reservations open together so the two fixture projects get
	// distinct ports. The supervisor's prelaunch gate verifies vacancy again.
	for i := range ports {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		}()
		ports[i] = listener.Addr().(*net.TCPAddr).Port
	}
	return ports
}

func (f *nativeProjectDemandFixture) attachControlledProcess(t *testing.T, activePort int) {
	t.Helper()
	h := f.h
	h.ctrl.portOwnerFn = func(port int) (int, bool, error) {
		if port != activePort {
			return 0, false, nil
		}
		child, _ := h.tracker.Get(f.active)
		return child.CurrentPID, child.CurrentPID > 0, nil
	}
	h.ctrl.targetLivenessProbe = func(_ context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, _ time.Time) supervisorLivenessVerdict {
		if d.TaskName != f.active || entry.CurrentPID == 0 {
			t.Errorf("unexpected fixture liveness probe for %s", d.TaskName)
			return supervisorLivenessVerdict{}
		}
		return supervisorLivenessVerdict{Live: true, PortBound: true, OwnershipProof: supervisorLivenessProofPortOwnerPID}
	}
	h.ctrl.terminateOutcome = func(d api.SupervisorDaemon, child terminationExpectedTuple) terminationOutcome {
		f.terminated.Add(1)
		if d.TaskName != f.active || child != terminationExpectedTupleForTask(h.tracker, f.active) {
			t.Errorf("unexpected fixture termination: %s, %+v", d.TaskName, child)
		}
		h.tracker.MarkExited(d.TaskName)
		if !h.loop.PostSelf(boundProjectTestExit(evOwnedChildWaitExit, child)) {
			t.Error("could not post fixture project exit")
		}
		return terminationOutcome{Kind: terminationOutcomeTerminated, Expected: child}
	}
}

func (f *nativeProjectDemandFixture) verify(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if f.checkProcess != nil {
		awaitNativeProjectDemandPhase(t, ctx, dir, "occupied-port-refused")
		if f.h.spawnCalls.Load() != 0 || f.terminated.Load() != 0 {
			t.Fatalf("occupied port caused a project process effect: launches=%d terminations=%d",
				f.h.spawnCalls.Load(), f.terminated.Load())
		}
		publishNativeProjectDemandPhase(t, dir, "release-occupied-port")
	}
	if f.organic {
		awaitNativeProjectDemandPhase(t, ctx, dir, "route-tools-listed")
		if f.h.spawnCalls.Load() != 0 || f.terminated.Load() != 0 ||
			f.h.ctrl.projectDemand.current(f.active) != nil || f.h.ctrl.projectDemand.current(f.dormant) != nil {
			t.Fatal("Route acquired project demand before the authorized tool call")
		}
		publishNativeProjectDemandPhase(t, dir, "call-route-tool")
	}
	awaitNativeProjectDemandPhase(t, ctx, dir, "operation-released")
	f.checkHeldProcess(t, 1)
	publishNativeProjectDemandPhase(t, dir, "release-consumer")
	awaitNativeProjectDemandPhase(t, ctx, dir, "consumer-released")
	f.checkSettledProcess(t, 1)
	if f.idle {
		publishNativeProjectDemandPhase(t, dir, "resume-route-session")
		awaitNativeProjectDemandPhase(t, ctx, dir, "resumed-operation-released")
		f.checkHeldProcess(t, 2)
		publishNativeProjectDemandPhase(t, dir, "delete-resumed-session")
		awaitNativeProjectDemandPhase(t, ctx, dir, "resumed-consumer-released")
		f.checkSettledProcess(t, 2)
	}
}

func (f *nativeProjectDemandFixture) checkHeldProcess(t *testing.T, launches int32) {
	t.Helper()
	demand := &f.h.ctrl.projectDemand
	demand.mu.Lock()
	generation := demand.byTask[f.active]
	held := generation != nil && generation.phase == projectDemandReady &&
		len(generation.consumers) == 1 && len(generation.operations) == 0
	dormant := demand.byTask[f.dormant] != nil
	demand.mu.Unlock()
	if !held || dormant || f.h.spawnCalls.Load() != launches || f.terminated.Load() != launches-1 {
		t.Fatalf("operation release did not leave one live consumer in launch %d: held=%t dormant=%t launches=%d terminations=%d",
			launches, held, dormant, f.h.spawnCalls.Load(), f.terminated.Load())
	}
	if f.checkProcess != nil {
		f.checkProcess(t, true, launches)
	}
}

func (f *nativeProjectDemandFixture) checkSettledProcess(t *testing.T, launches int32) {
	t.Helper()
	demand := &f.h.ctrl.projectDemand
	state, _ := f.h.ctrl.GetSMState(f.active)
	if state != api.StIdle || demand.current(f.active) != nil || demand.current(f.dormant) != nil ||
		f.h.spawnCalls.Load() != launches || f.terminated.Load() != launches {
		t.Fatalf("last release did not settle project custody for launch %d: state=%s launches=%d terminations=%d",
			launches, state, f.h.spawnCalls.Load(), f.terminated.Load())
	}
	if f.checkProcess != nil {
		f.checkProcess(t, false, launches)
	}
}

func runNativeProjectDemandChild(t *testing.T, ctx context.Context, launch api.RouteAggregateLaunch, dir, selector string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", filepath.Join(dir, "local-app-data"))
	t.Cleanup(api.SetDaemonStateRootForTest(launch.StateDir))
	row, err := api.ResolveProjectDemandBinding(ctx, selector, "go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, nativeProjectDemandOccupiedFile)); err == nil {
		checkNativeProjectDemandOccupiedPort(t, ctx, dir, row)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, nativeProjectDemandGoplsFile)); err == nil {
		runNativeProjectDemandPublicRoute(t, ctx, dir, row)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	acquire := func(consumer bool) func(context.Context) error {
		t.Helper()
		release, err := routeProjectDemand(ctx, row, consumer)
		if err != nil {
			t.Fatalf("acquire native project hold (consumer=%t): %v", consumer, err)
		}
		if release == nil {
			t.Fatalf("fixture intent did not select route-only demand (consumer=%t)", consumer)
		}
		t.Cleanup(func() {
			releaseCtx, cancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
			defer cancel()
			if err := release(releaseCtx); err != nil {
				t.Error(err)
			}
		})
		return release
	}
	releaseConsumer := acquire(true)
	releaseOperation := acquire(false)
	if err := releaseOperation(ctx); err != nil {
		t.Fatal(err)
	}
	publishNativeProjectDemandPhase(t, dir, "operation-released")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release-consumer")
	if err := releaseConsumer(ctx); err != nil {
		t.Fatal(err)
	}
	publishNativeProjectDemandPhase(t, dir, "consumer-released")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release")
}

func runNativeProjectDemandPublicRoute(t *testing.T, ctx context.Context, dir string, row api.WorkspaceEntry) {
	t.Helper()
	var locator, otherLocator string
	if helper := nativeProjectDemandContextHelper(t); helper != "" {
		locator = nativeProjectDemandContextHeader(t, ctx, helper, row.WorkspacePath)
		otherDirectory, err := api.CanonicalWorkspacePath(filepath.Join(dir, "dormant"))
		if err != nil {
			t.Fatal("could not resolve the dormant fixture directory")
		}
		otherLocator = nativeProjectDemandContextHeader(t, ctx, helper, otherDirectory)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	cmd := &cobra.Command{}
	cmd.SetErr(io.Discard)
	routes, stores, err := buildRouteServer(cmd, port)
	if err != nil {
		t.Fatalf("build native fixture Route: %v", err)
	}
	t.Cleanup(routes.CloseLSPProjectDemand)
	if stores.lsp == nil {
		t.Fatal("native fixture Route has no LSP session store")
	}
	handler := routes.RouteHandler()
	handled := make(chan struct{}, 1)
	server.Config = newRouteHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		// Wait for Route's deferred operation release even when the HTTP
		// client has already read the complete response body.
		handled <- struct{}{}
	}))
	server.Start()
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	endpoint := "/lsp/" + row.Language + "/mcp"
	if locator == "" {
		endpoint += "/project/" + row.ProjectSelector
	}
	publicURL := clients.HubLoopbackURL(port, endpoint)
	var sessionID, protocolVersion string
	request := func(step, method, body, locator string, wantStatus int) (http.Header, []byte) {
		t.Helper()
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, method, publicURL, strings.NewReader(body))
		if err != nil {
			t.Fatalf("construct public Route %s request: %v", step, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if locator != "" {
			req.Header.Set(projectcontext.Header, locator)
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
			req.Header.Set("MCP-Protocol-Version", protocolVersion)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("public Route %s transport failed: %v", step, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantStatus {
			t.Fatalf("public Route %s returned HTTP %d, want %d", step, resp.StatusCode, wantStatus)
		}
		// The fixture tool catalog and module report fit the existing
		// materialization probe's response budget.
		const responseLimit = 64 << 10
		raw, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
		if err != nil || len(raw) > responseLimit {
			t.Fatalf("could not read the bounded public Route %s response", step)
		}
		select {
		case <-handled:
		case <-reqCtx.Done():
			t.Fatalf("public Route %s did not finish: %v", step, reqCtx.Err())
		}
		return resp.Header, raw
	}

	headers, raw := request("initialize", http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"native-project-demand-test","version":"1"}}}`, locator, http.StatusOK)
	result := readNativeProjectDemandRouteResult(t, raw, "initialize", "1")
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	sessionID = headers.Get("Mcp-Session-Id")
	if err := json.Unmarshal(result, &initialized); err != nil || initialized.ProtocolVersion == "" || !lsp_routing.IsProjectSessionID(sessionID) {
		t.Fatal("public Route initialize did not establish a project session")
	}
	protocolVersion = initialized.ProtocolVersion
	request("initialized notification", http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, locator, http.StatusAccepted)
	_, raw = request("tools/list", http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, locator, http.StatusOK)
	result = readNativeProjectDemandRouteResult(t, raw, "tools/list", "2")
	var listed struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	if err := json.Unmarshal(result, &listed); err != nil || !slices.ContainsFunc(listed.Tools, func(tool struct{ Name string }) bool {
		return tool.Name == "go_workspace"
	}) {
		t.Fatal("public Route tools/list did not advertise go_workspace")
	}
	idle := os.Getenv(nativeProjectDemandIdleEnv) == "1"
	if otherLocator != "" {
		request("conflicting project locator", http.MethodPost, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`, otherLocator, http.StatusBadRequest)
		if !idle {
			_, raw := request("headerless session ping", http.MethodPost, `{"jsonrpc":"2.0","id":10,"method":"ping"}`, "", http.StatusOK)
			readNativeProjectDemandRouteResult(t, raw, "headerless session ping", "10")
		}
	}
	publishNativeProjectDemandPhase(t, dir, "route-tools-listed")
	awaitNativeProjectDemandPhase(t, ctx, dir, "call-route-tool")

	callWorkspace := func(id, locator string) {
		t.Helper()
		_, raw := request("go_workspace", http.MethodPost, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`, locator, http.StatusOK)
		checkNativeProjectDemandGoWorkspace(t, readNativeProjectDemandRouteResult(t, raw, "go_workspace", id))
	}
	activityStarted := time.Now()
	callWorkspace("3", locator)
	activityFinished := time.Now()
	const idleTTL = daemon.DefaultLSPIdleBackendTTL
	if idle && stores.lsp.ReleaseIdleProjectConsumers(activityStarted.Add(idleTTL-time.Nanosecond), idleTTL) != 0 {
		t.Fatal("idle sweep released the public Route session before its demand deadline")
	}
	publishNativeProjectDemandPhase(t, dir, "operation-released")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release-consumer")
	if idle {
		// Bracket the actual activity timestamp with the completed HTTP call.
		// Advance only the sweep event clock. The session and proxy run normally.
		if released := stores.lsp.ReleaseIdleProjectConsumers(activityFinished.Add(idleTTL), idleTTL); released != 1 {
			t.Fatalf("idle sweep released %d Route consumers, want 1", released)
		}
		publishNativeProjectDemandPhase(t, dir, "consumer-released")
		awaitNativeProjectDemandPhase(t, ctx, dir, "resume-route-session")
		callWorkspace("4", "")
		current, err := api.ResolveProjectDemandBinding(ctx, row.ProjectSelector, row.Language)
		if err != nil || current.LSPRegistrationID != row.LSPRegistrationID || current.Port != row.Port || current.WorkspacePath != row.WorkspacePath {
			t.Fatalf("resumed Route session changed the active workspace registration: %v", err)
		}
		publishNativeProjectDemandPhase(t, dir, "resumed-operation-released")
		awaitNativeProjectDemandPhase(t, ctx, dir, "delete-resumed-session")
	}
	request("session DELETE", http.MethodDelete, "", locator, http.StatusNoContent)
	if idle {
		publishNativeProjectDemandPhase(t, dir, "resumed-consumer-released")
	} else {
		publishNativeProjectDemandPhase(t, dir, "consumer-released")
	}
	awaitNativeProjectDemandPhase(t, ctx, dir, "release")
}

func readNativeProjectDemandRouteResult(t *testing.T, raw []byte, step, id string) json.RawMessage {
	t.Helper()
	var reply daemon.JSONRPCResponse
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Jsonrpc != "2.0" || string(reply.ID) != id {
		t.Fatalf("public Route %s did not return the matching JSON-RPC reply", step)
	}
	if reply.Error != nil {
		t.Fatalf("public Route %s returned JSON-RPC error %d", step, reply.Error.Code)
	}
	return reply.Result
}

func checkNativeProjectDemandGoWorkspace(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var result *struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result == nil || result.IsError {
		t.Fatal("go_workspace did not return a successful tool result")
	}
	for _, content := range result.Content {
		if content.Type == "text" && strings.Contains(content.Text, "(module "+nativeProjectDemandModulePrefix+"active)") {
			return
		}
	}
	t.Fatal("go_workspace did not identify the active fixture module")
}

func checkNativeProjectDemandOccupiedPort(t *testing.T, ctx context.Context, dir string, row api.WorkspaceEntry) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: row.Port})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	checkOwner := func() {
		t.Helper()
		pid, found, err := api.LoopbackPortOwnerPIDContext(ctx, row.Port)
		if err != nil || !found || pid != os.Getpid() {
			t.Fatalf("fixture listener lost port %d: pid=%d found=%t error=%v", row.Port, pid, found, err)
		}
	}
	checkOwner()
	release, err := routeProjectDemand(ctx, row, true)
	if release != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.SupervisorAggregateStatusTimeout)
		defer cancel()
		t.Fatalf("occupied port unexpectedly returned a hold: acquire=%v release=%v", err, release(releaseCtx))
	}
	var refusal *api.IPCErr
	if !errors.As(err, &refusal) || refusal.Code != "PROJECT_DEMAND_UNAVAILABLE" {
		t.Fatalf("occupied port did not receive a supervisor refusal: %v", err)
	}
	checkOwner()
	publishNativeProjectDemandPhase(t, dir, "occupied-port-refused")
	awaitNativeProjectDemandPhase(t, ctx, dir, "release-occupied-port")
}

func publishNativeProjectDemandPhase(t *testing.T, dir, phase string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, phase), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func awaitNativeProjectDemandPhase(t *testing.T, ctx context.Context, dir, phase string) {
	t.Helper()
	if _, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(dir, phase)); err != nil {
		t.Fatalf("wait for native project demand phase %s: %v", phase, err)
	}
}
