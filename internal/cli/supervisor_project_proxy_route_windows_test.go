//go:build windows

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/process"
	"mcp-local-hub/internal/projectcontext"
)

const (
	nativeAutomaticProxyRouteChild = "MCPHUB_TEST_OWNED_AUTOMATIC_PROXY_ROUTE"
	nativeAutomaticProxyRoutePort  = "automatic-proxy-route-port"
	nativeAutomaticProxyRouteStop  = "automatic-proxy-route-stop"
	nativeAutomaticProxyModule     = "example.test/a"
)

func TestProjectCreatorProxyNativeRouteTwoSessions(t *testing.T) {
	if os.Getenv(cliOrdinaryLSPFixtureGo) == "" && os.Getenv(cliOrdinaryLSPFixtureGopls) == "" {
		t.Skip("set MCPHUB_TEST_CAPACITY_GO and MCPHUB_TEST_CAPACITY_GOPLS to run authenticated Route with real Go tools")
	}
	goExe, gopls, err := readCLIOrdinaryLSPFixtureTools()
	if err != nil {
		t.Fatal(err)
	}
	goRoot := filepath.Dir(filepath.Dir(goExe))
	if runtimeSource, err := os.Stat(filepath.Join(goRoot, "src", "runtime")); err != nil || !runtimeSource.IsDir() {
		t.Fatal("MCPHUB_TEST_CAPACITY_GO must name bin/go.exe in the selected Go distribution")
	}
	physicalTemp, err := api.ResolveProjectOriginDirectory(os.TempDir())
	if err != nil || strings.EqualFold(filepath.VolumeName(physicalTemp), "C:") {
		t.Fatal("authenticated Route fixture requires a private test temp root outside C:")
	}
	proxy := newNativeProjectProxyFixtureWithTools(t, false, goExe, gopls)
	f := proxy.nativeReadyProjectFixture
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("authenticated Route fixture requires the test runner deadline")
	}
	ctx, cancel := context.WithDeadline(f.ctx, deadline)
	defer cancel()
	finishRoute := launchNativeAutomaticProxyRoute(t, ctx, proxy)
	portBytes, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(proxy.state, nativeAutomaticProxyRoutePort))
	if err != nil {
		t.Fatalf("wait for original Route listener: %v", err)
	}
	port, err := strconv.Atoi(string(portBytes))
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("original Route did not publish its private listening port")
	}
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/lsp/go/mcp"
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	first := openNativeAutomaticProxySession(t, ctx, client, url, f.projects[0].Directory)
	second := openNativeAutomaticProxySession(t, ctx, client, url, f.projects[0].Directory)
	dormant := openNativeAutomaticProxySession(t, ctx, client, url, f.projects[1].Directory)
	if first.id == second.id || first.id == dormant.id || second.id == dormant.id {
		t.Fatal("Route did not create three distinct MCP sessions")
	}
	if f.starts.Load() != 0 || f.controller.projectDemand.current(f.task(0)) != nil || f.controller.projectDemand.current(f.task(1)) != nil {
		t.Fatal("initialization and discovery created project demand")
	}
	if _, err := os.Lstat(f.registryPath + ".project-demand.yaml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initialization or discovery touched automatic registry: %v", err)
	}
	f.unchangedOrdinaryStores(t)

	const workspaceCall = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`
	callCtx, cancelCalls := context.WithCancel(ctx)
	defer cancelCalls()
	calls := make(chan nativeAutomaticProxyCallResult, 2)
	call := func(session int, client nativeAutomaticProxySession) {
		reply := client.request(callCtx, http.MethodPost, workspaceCall)
		calls <- nativeAutomaticProxyCallResult{session, reply, nativeAutomaticProxyProgress(f)}
	}
	go call(1, first)
	go call(2, second)
	var ticket *automaticCreatorTicket
	select {
	case ticket = <-proxy.accounting:
	case result := <-calls:
		result.log(t)
		cancelCalls()
		select {
		case companion := <-calls:
			companion.log(t)
		case <-ctx.Done():
			t.Log("companion response unavailable after cancellation")
		}
		t.Fatal("public tool call ended before cold Open")
	case <-ctx.Done():
		t.Fatal("public tool calls did not reach authenticated Supervisor accounting")
	}
	if ticket == nil || ticket.operation == nil || f.starts.Load() != 1 {
		t.Fatal("cold Open did not retain its single original proxy creator")
	}
	receiveAutomaticReservation(t, ticket.accounted)
	f.records.mu.Lock()
	owner, pid := ticket.operation.owner, ticket.operation.pid
	f.records.mu.Unlock()
	if owner == nil || pid <= 0 {
		t.Fatal("cold Open did not retain the original Job")
	}
	awaitNativeProxyFixtureEntry(t, ctx, proxy.state, proxy.nonce, pid)
	baseline := observeNativeProxyJob(t, ctx, owner, uint32(pid), "authenticated proxy child entered, permit withheld")
	verifyNativeAutomaticProxyBeforeEntry(t, ctx, baseline, uint32(pid))
	if err := api.WriteStateFileBytesAtomic(filepath.Join(proxy.state, cliProjectProxyPermit), []byte(proxy.nonce)); err != nil {
		t.Fatal(err)
	}
	var replies [2]nativeAutomaticProxyCallResult
	for i := range replies {
		select {
		case reply := <-calls:
			reply.log(t)
			replies[i] = reply
		case <-ctx.Done():
			t.Fatal("authenticated tool call did not complete")
		}
	}
	for _, response := range replies {
		verifyNativeAutomaticProxyModule(t, response.reply)
	}
	claim := waitNativeAutomaticProxyHolds(t, ctx, f, 2)
	target := readNativeReadyProject(t, f, claim, 2) // The original Route precedes the automatic proxy.
	if target.operation != ticket.operation || f.starts.Load() != 1 {
		t.Fatal("two sessions did not share the original automatic creator")
	}
	requireNativeProjectProxyListener(t, ctx, target)
	requireNativeDemandBackendReady(t, f.controller.tracker, target.child)
	goplsInFixture := filepath.Join(proxy.state, cliProjectProxyProfile, "empty-path", filepath.Base(gopls))
	observeOrdinaryRuntimeGoplsMember(t, ctx, ticket.operation, goplsInFixture)()
	f.controller.tracker.mu.RLock()
	epoch := f.controller.tracker.lazyReadiness[target.child.CanonicalTaskName].Epoch
	f.controller.tracker.mu.RUnlock()
	first.request(ctx, http.MethodDelete, "").require(t, http.StatusNoContent)
	waitNativeAutomaticProxyHolds(t, ctx, f, 1)
	if f.terminations.Load() != 0 {
		t.Fatal("deleting one session interrupted the surviving consumer")
	}
	warm := second.request(ctx, http.MethodPost, workspaceCall)
	nativeAutomaticProxyCallResult{2, warm, nativeAutomaticProxyProgress(f)}.log(t)
	verifyNativeAutomaticProxyModule(t, warm)
	waitNativeAutomaticProxyHolds(t, ctx, f, 1)
	observeOrdinaryRuntimeGoplsMember(t, ctx, ticket.operation, goplsInFixture)()
	f.controller.tracker.mu.RLock()
	currentEpoch := f.controller.tracker.lazyReadiness[target.child.CanonicalTaskName].Epoch
	f.controller.tracker.mu.RUnlock()
	if currentEpoch != epoch {
		t.Fatal("the surviving Route call did not reuse the original backend epoch")
	}
	dormant.request(ctx, http.MethodDelete, "").require(t, http.StatusNoContent)
	second.request(ctx, http.MethodDelete, "").require(t, http.StatusNoContent)
	requireNativeReadyProjectClosed(t, f, target)
	if f.starts.Load() != 1 || f.terminations.Load() != 1 ||
		f.controller.projectDemand.current(f.task(0)) != nil || f.controller.projectDemand.current(f.task(1)) != nil {
		t.Fatal("last release did not leave both projects dormant")
	}
	f.unchangedOrdinaryStores(t)
	finishRoute()
}

func verifyNativeAutomaticProxyBeforeEntry(t *testing.T, ctx context.Context, baseline process.OriginalJobMemberSnapshotV1, rootPID uint32) {
	t.Helper()
	probe, cancel := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	consoleHost := filepath.Join(os.Getenv("SystemRoot"), "System32", "conhost.exe")
	for _, row := range baseline.Rows {
		if row.PID == rootPID {
			continue
		}
		member, err := process.ObservePIDHandleIdentity(probe, int(row.PID))
		if err != nil || member.ConfirmedAbsent {
			t.Fatalf("could not identify a retained pre-permit Job member (absent=%t error=%s)", member.ConfirmedAbsent, ordinaryJobObservationStatus(err, int(rootPID)))
		}
		path := member.Identity.ExecutablePath
		digest := sha256.Sum256([]byte(path))
		if !filepath.IsAbs(consoleHost) || !samePath(path, consoleHost) || fmt.Sprintf("%x", digest) != row.ImagePathSHA256 {
			t.Fatal("a process other than the original proxy or Windows console host entered the Job before tool activation")
		}
	}
}

func waitNativeAutomaticProxyHolds(t *testing.T, ctx context.Context, f *nativeReadyProjectFixture, want int) *projectDemandClaim {
	t.Helper()
	ledger := &f.controller.projectDemand
	task := canonicalSupervisorTaskName(f.task(0))
	for {
		ledger.mu.Lock()
		g := ledger.byTask[task]
		var claim *projectDemandClaim
		if g != nil && len(g.consumers) == want && len(g.operations) == 0 {
			for held := range g.consumers {
				claim = held
				break
			}
		}
		ledger.mu.Unlock()
		if claim != nil {
			return claim
		}
		if err := waitForNextTargetSettlementProbe(ctx); err != nil {
			t.Fatalf("wait for %d consumer holds and no operation holds: %v", want, err)
		}
	}
}

func launchNativeAutomaticProxyRoute(t *testing.T, ctx context.Context, f *nativeProjectProxyFixture) func() {
	t.Helper()
	operation, err := f.records.begin(api.BuiltinRouteTaskName)
	if err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	cmd := exec.Command(f.command, "-test.run=^TestProjectCreatorProxyNativeRouteChild$", "-test.timeout="+time.Until(deadline).String())
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, cliProjectProxyChildEnv) {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, nativeAutomaticProxyRouteChild+"="+f.nonce)
	f.records.prepareRouteAggregateLaunch(operation, api.BuildBuiltinRouteDaemon(f.command, api.DefaultMCPFrontPort), cmd)
	if operation.routeAggregateStarted == nil {
		t.Fatal("fixture did not admit its original Route creator")
	}
	process.NoConsole(cmd)
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	var owner *process.ProvisionalProcess
	var settled bool
	t.Cleanup(func() {
		if owner == nil {
			_ = job.Close()
			return
		}
		if !settled {
			cleanup, cancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
			defer cancel()
			result, err := f.records.completeTerminal(cleanup, operation, owner.TerminateCreatorAndWait)
			if err != nil || result == nil || result.Closure() == nil {
				t.Errorf("settle original Route fixture: %v", err)
			}
		}
	})
	_, err = process.StartProvisionalWithJob(job, cmd, func(original *process.ProvisionalProcess) error {
		owner = original
		return f.records.retain(operation, original)
	})
	if err != nil {
		f.records.endStart(operation, err)
		t.Fatal(err)
	}
	original, err := api.ObserveSupervisorProcessIdentityV1(cmd.Process.Pid)
	if err != nil {
		f.records.endStart(operation, err)
		t.Fatal(err)
	}
	birth, err := time.Parse(time.RFC3339Nano, original.CreationTime)
	if err != nil {
		f.records.endStart(operation, err)
		t.Fatal(err)
	}
	f.records.mu.Lock()
	generation := f.controller.tracker.MarkSpawned(api.BuiltinRouteTaskName, original.PID, birth)
	operation.pid, operation.startedAt, operation.generation = original.PID, birth, generation
	f.records.mu.Unlock()
	f.records.endStart(operation, nil)
	return func() {
		t.Helper()
		publishNativeProjectDemandPhase(t, f.state, nativeAutomaticProxyRouteStop)
		wait := make(chan error, 1)
		go func() {
			_, err := owner.WaitCreatorRoot()
			wait <- err
		}()
		select {
		case err := <-wait:
			if err != nil {
				t.Fatalf("wait for original Route exit: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("original Route did not exit after fixture shutdown")
		}
		result, err := f.records.completeTerminal(ctx, operation, func(ctx context.Context) (*process.CreatorTerminalResult, error) {
			return owner.CompleteCreatorAfterExit(ctx, true)
		})
		if err != nil || result == nil || result.Closure() == nil {
			t.Fatalf("close original Route Job: %v", err)
		}
		settled = true
		view := result.Snapshot()
		if !view.Root.Known || view.Root.ExitCode != 0 || view.Native.FinalActive != 0 {
			t.Fatal("original Route did not exit cleanly with an empty Job")
		}
	}
}

func TestProjectCreatorProxyNativeRouteChild(t *testing.T) {
	nonce := os.Getenv(nativeAutomaticProxyRouteChild)
	if nonce == "" {
		t.Skip("dedicated authenticated Route fixture child")
	}
	launch, err := routeProjectDemandLaunch()
	if err != nil || !filepath.IsAbs(launch.StateDir) {
		t.Fatal("child requires the exact fixture Supervisor launch")
	}
	state := launch.StateDir
	physical, err := api.ResolveProjectOriginDirectory(state)
	relative, relErr := filepath.Rel(os.TempDir(), state)
	if err != nil || !samePath(physical, state) || relErr != nil || relative == "." || !filepath.IsLocal(relative) {
		t.Fatal("child requires a private local test state below the redirected temp root")
	}
	profile := filepath.Join(state, cliProjectProxyProfile)
	marker, err := api.ReadStateFileInodeAnchored(filepath.Join(state, cliProjectProxyMarker))
	if err != nil || string(marker) != nonce {
		t.Fatal("child requires the original fixture marker")
	}
	// The package TestMain deliberately installs another sandbox before m.Run.
	// Restore this child's exact, independently verified fixture state.
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
	t.Setenv("LOCALAPPDATA", profile)
	t.Setenv("APPDATA", profile)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	api.EnableSupervisorIPCTestPipeIsolation()
	if !strings.HasPrefix(api.SupervisorIPCAddress(state), `\\.\pipe\mcphub-supervisor-test-`) {
		t.Fatal("child refused a non-fixture Supervisor pipe")
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	cmd := &cobra.Command{}
	cmd.SetErr(io.Discard)
	routes, stores, err := buildRouteServer(cmd, port)
	if err != nil || stores.lsp == nil {
		t.Fatalf("build authenticated fixture Route: %v", err)
	}
	defer routes.CloseLSPProjectDemand()
	routes.SetLSPAutomaticProject(routeAutomaticProject)
	server.Config = newRouteHTTPServer(routes.RouteHandler())
	server.Start()
	stopAggregate := startRouteAggregateStatus(t.Context(), io.Discard, func() string { return api.RouteAggregateNotOwner })
	defer stopAggregate()
	if err := api.WriteStateFileBytesAtomic(filepath.Join(state, nativeAutomaticProxyRoutePort), []byte(strconv.Itoa(port))); err != nil {
		t.Fatal(err)
	}
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("child requires a test runner deadline")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	awaitNativeProjectDemandPhase(t, ctx, state, nativeAutomaticProxyRouteStop)
}

type nativeAutomaticProxySession struct {
	client                     *http.Client
	url, locator, id, protocol string
}

type nativeAutomaticProxyReply struct {
	status int
	header http.Header
	body   []byte
	err    error
}

type nativeAutomaticProxyCallResult struct {
	session  int
	reply    nativeAutomaticProxyReply
	progress string
}

func (r nativeAutomaticProxyCallResult) log(t *testing.T) {
	t.Helper()
	code, class := r.reply.diagnostic()
	retryAfter := "absent"
	if value := r.reply.header.Get("Retry-After"); value != "" {
		retryAfter = "invalid-or-date"
		if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
			retryAfter = strconv.FormatUint(seconds, 10)
		}
	}
	t.Logf("go_workspace session=%d http=%d rpc_code=%s retry_after=%s class=%s %s",
		r.session, r.reply.status, code, retryAfter, class, r.progress)
}

func (r nativeAutomaticProxyReply) diagnostic() (rpcCode, class string) {
	if r.err != nil {
		if errors.Is(r.err, context.DeadlineExceeded) {
			return "absent", "client-deadline"
		}
		if errors.Is(r.err, context.Canceled) {
			return "absent", "client-canceled"
		}
		var netErr net.Error
		if errors.As(r.err, &netErr) && netErr.Timeout() {
			return "absent", "transport-timeout"
		}
		return "absent", "transport-or-response-read-error"
	}
	var rpc struct {
		Error *struct {
			Code    *int
			Message string
		}
		Result json.RawMessage
	}
	if json.Unmarshal(r.body, &rpc) != nil {
		if r.status == http.StatusGatewayTimeout {
			return "absent", "route-upstream-timeout"
		}
		return "absent", "non-rpc-response"
	}
	if rpc.Error == nil {
		if len(rpc.Result) != 0 {
			return "absent", "rpc-result"
		}
		return "absent", "unrecognized-rpc-response"
	}
	rpcCode = "absent"
	if rpc.Error.Code != nil {
		rpcCode = strconv.Itoa(*rpc.Error.Code)
	}
	message := rpc.Error.Message
	switch {
	case strings.HasPrefix(message, "LSP project demand requires a current trusted Route-only registration."):
		class = "route-demand-unavailable"
	case message == "no LSP project session matches this endpoint":
		class = "route-session-unavailable"
	case message == "method unavailable on this project proxy":
		class = "proxy-operation-refused"
	case strings.HasPrefix(message, "language backend cold start in progress ("):
		class = "proxy-materialization-wait"
	case strings.HasPrefix(message, "LSP cold-start slots busy ("):
		class = "proxy-cold-capacity-busy"
	case message == "too many pending requests":
		class = "proxy-backend-saturated"
	case strings.Contains(message, "the call was delivered and may have partially executed"):
		class = "proxy-delivered-hold-expired"
	case strings.HasSuffix(message, "context deadline exceeded"):
		class = "rpc-reported-deadline"
	default:
		class = "unclassified-rpc-error"
	}
	return rpcCode, class
}

func nativeAutomaticProxyProgress(f *nativeReadyProjectFixture) string {
	ctrl := f.controller
	task := canonicalSupervisorTaskName(f.task(0))
	ledger := &ctrl.projectDemand
	demandPhase, accounting := "absent", "absent"
	var consumers, granted, redeemed, sent int
	var creatorReady, proxyRequired, proxyClaimed, proxyBound bool
	ledger.mu.Lock()
	if g := ledger.byTask[task]; g != nil {
		switch g.phase {
		case projectDemandStarting:
			demandPhase = "starting"
		case projectDemandReady:
			demandPhase = "ready"
		case projectDemandStartFailed:
			demandPhase = "start-failed"
		case projectDemandDraining:
			demandPhase = "draining"
		case projectDemandDrainFailed:
			demandPhase = "drain-failed"
		case projectDemandDrained:
			demandPhase = "drained"
		}
		consumers, creatorReady = len(g.consumers), g.creatorReady
		for operation := range g.operations {
			switch operation.operationPhase {
			case projectOperationGranted:
				granted++
			case projectOperationRedeemed:
				redeemed++
			case projectOperationSent:
				sent++
			}
		}
		if ticket := g.creator; ticket != nil {
			proxyRequired, proxyClaimed, proxyBound = ticket.proxyRequired.Load(), ticket.proxyClaimed.Load(), ticket.proxyBound.Load()
			select {
			case <-ticket.accounted:
				accounting = "confirmed"
				if ticket.accountingErr != nil {
					accounting = "failed"
				}
			default:
				accounting = "pending"
			}
		}
	}
	ledger.mu.Unlock()
	tracker := ctrl.tracker
	tracker.mu.RLock()
	_, tracked := tracker.entries[task]
	readiness := tracker.lazyReadiness[task].Transition
	tracker.mu.RUnlock()
	switch readiness {
	case "starting", "ready", "idle", "failed":
	case "":
		readiness = "absent"
	default:
		readiness = "unrecognized"
	}
	return fmt.Sprintf("demand=%s accounting=%s creator_ready=%t proxy_required=%t proxy_claimed=%t proxy_bind_ack=%t tracked=%t backend=%s consumers=%d held_granted=%d held_redeemed=%d held_sent=%d",
		demandPhase, accounting, creatorReady, proxyRequired, proxyClaimed, proxyBound, tracked, readiness, consumers, granted, redeemed, sent)
}

func (s nativeAutomaticProxySession) request(ctx context.Context, method, body string) nativeAutomaticProxyReply {
	ctx, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout+api.SupervisorAggregateStatusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.url, strings.NewReader(body))
	if err != nil {
		return nativeAutomaticProxyReply{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(projectcontext.Header, s.locator)
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
		req.Header.Set("MCP-Protocol-Version", s.protocol)
	}
	response, err := s.client.Do(req)
	if err != nil {
		return nativeAutomaticProxyReply{err: err}
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, api.SupervisorIPCResponseMaxBytes+1))
	if len(raw) > api.SupervisorIPCResponseMaxBytes {
		readErr = errors.Join(readErr, errors.New("fixture Route reply exceeded its budget"))
	}
	return nativeAutomaticProxyReply{response.StatusCode, response.Header, raw, errors.Join(readErr, response.Body.Close())}
}

func (r nativeAutomaticProxyReply) require(t *testing.T, status int) []byte {
	t.Helper()
	if r.status != status || r.err != nil {
		t.Fatalf("fixture Route HTTP status=%d, want %d: %v", r.status, status, r.err)
	}
	if r.header.Get(api.ProjectOperationHeader) != "" {
		t.Fatal("Route exposed the internal operation reference")
	}
	return r.body
}

func openNativeAutomaticProxySession(t *testing.T, ctx context.Context, client *http.Client, url, dir string) nativeAutomaticProxySession {
	t.Helper()
	locator, err := projectcontext.Encode(dir)
	if err != nil {
		t.Fatal(err)
	}
	const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"native-automatic-proxy-test","version":"1"}}}`
	s := nativeAutomaticProxySession{client: client, url: url, locator: locator}
	initialized := s.request(ctx, http.MethodPost, initBody)
	var init struct{ ProtocolVersion string }
	result := readNativeProjectDemandRouteResult(t, initialized.require(t, http.StatusOK), "initialize", "1")
	s.id = initialized.header.Get("Mcp-Session-Id")
	if err := json.Unmarshal(result, &init); err != nil || init.ProtocolVersion == "" || !lsp_routing.IsProjectSessionID(s.id) {
		t.Fatal("fixture Route did not initialize a project session")
	}
	s.protocol = init.ProtocolVersion
	s.request(ctx, http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`).require(t, http.StatusAccepted)
	raw := s.request(ctx, http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`).require(t, http.StatusOK)
	var listed struct{ Tools []nativeProxyTool }
	result = readNativeProjectDemandRouteResult(t, raw, "tools/list", "2")
	if err := json.Unmarshal(result, &listed); err != nil || !slices.Contains(listed.Tools, nativeProxyTool{Name: "go_workspace"}) {
		t.Fatal("fixture Route discovery did not advertise go_workspace")
	}
	return s
}

func verifyNativeAutomaticProxyModule(t *testing.T, reply nativeAutomaticProxyReply) {
	t.Helper()
	if reply.err != nil || reply.status != http.StatusOK {
		t.Fatal("go_workspace did not complete with HTTP 200; see the fixed-category response diagnostic")
	}
	result := readNativeProjectDemandRouteResult(t, reply.require(t, http.StatusOK), "go_workspace", "3")
	var toolResult *struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	if err := json.Unmarshal(result, &toolResult); err != nil || toolResult == nil || toolResult.IsError ||
		!slices.ContainsFunc(toolResult.Content, func(content struct{ Type, Text string }) bool {
			return content.Type == "text" && strings.Contains(content.Text, "(module "+nativeAutomaticProxyModule+")")
		}) {
		t.Fatal("real go_workspace did not identify the exact fixture module")
	}
}

func copyNativeProjectProxyExecutable(t *testing.T, dir, source string) {
	t.Helper()
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(filepath.Join(dir, filepath.Base(source)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(output, input); err != nil {
		t.Fatal(errors.Join(err, output.Close()))
	}
	if err := output.Close(); err != nil {
		t.Fatal(fmt.Errorf("close private fixture executable: %w", err))
	}
}
