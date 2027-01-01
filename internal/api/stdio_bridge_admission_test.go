package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/mcpcompat/readinesswire"
	"mcp-local-hub/internal/process"
	"mcp-local-hub/internal/scheduler"
)

const (
	stdioBridgeAdmissionHelperEnv     = "MCPHUB_STDIO_BRIDGE_ADMISSION_HELPER"
	stdioBridgeAdmissionHelperPortEnv = "MCPHUB_STDIO_BRIDGE_ADMISSION_PORT"
)

// Direct probe tests own the same API custody path as install. Their terminal
// boundary must not discard a child if an assertion or probe fails.
func admitFrozenStdioBridgeRequest(t *testing.T, ctx context.Context, request FrozenStdioBridgeAdmissionRequest) (err error) {
	t.Helper()
	a := NewAPI()
	var helperParent string
	var helperStartUnconfirmed bool
	defer func() {
		if closeErr := a.CloseStdioBridgeAdmissions(context.Background()); closeErr != nil {
			if helperParent != "" {
				closeErr = fmt.Errorf("admission helper temp parent retained at %q: %w", helperParent, closeErr)
				t.Error(closeErr)
			}
			err = errors.Join(err, closeErr)
			return
		}
		if helperParent != "" {
			if helperStartUnconfirmed {
				t.Errorf("admission helper startup unconfirmed; retained temp parent %q", helperParent)
				return
			}
			if cleanupErr := apitest.RemoveTestMainRoot(helperParent); cleanupErr != nil {
				t.Error(cleanupErr)
			}
		}
	}()
	const helperRun = "-test.run=^TestFrozenStdioBridgeAdmissionHelper$"
	if request.Command == os.Args[0] && len(request.Args) == 1 && request.Args[0] == helperRun {
		helperParent, err = newAPITestChildTempParent()
		if err != nil {
			return err
		}
		start := startStdioBridgeProvisionalFn
		startStdioBridgeProvisionalFn = func(cmd *exec.Cmd) (*process.ProvisionalProcess, error) {
			if len(cmd.Args) != 2 || cmd.Args[0] != request.Command || cmd.Args[1] != helperRun {
				return start(cmd)
			}
			cmd.Env = append(cmd.Environ(), apiTestChildTempParentEnv+"="+helperParent)
			helperStartUnconfirmed = true
			child, startErr := start(cmd)
			noProcess, _ := startErr.(*process.ProvisionalNoProcessError)
			helperStartUnconfirmed = child == nil && noProcess == nil
			return child, startErr
		}
		defer func() { startStdioBridgeProvisionalFn = start }()
	}
	owners, err := a.reserveStdioBridgeAdmissions(ctx, []FrozenStdioBridgeAdmissionRequest{request})
	if err != nil {
		return err
	}
	defer a.releaseStdioBridgeReservations(owners)
	return a.admitFrozenStdioBridgeRequest(ctx, request, owners[0])
}

func admitFrozenStdioBridgeRequests(t *testing.T, ctx context.Context, requests []FrozenStdioBridgeAdmissionRequest) error {
	t.Helper()
	for _, request := range requests {
		if err := admitFrozenStdioBridgeRequest(t, ctx, request); err != nil {
			return err
		}
	}
	return nil
}

func admitFrozenStdioBridgeBeforeMutation(ctx context.Context, manifest *config.ServerManifest, plan *Plan, opts InstallOpts) (err error) {
	a := NewAPI()
	defer func() {
		if closeErr := a.CloseStdioBridgeAdmissions(context.Background()); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	return a.admitFrozenStdioBridgeBeforeMutation(ctx, manifest, plan, opts)
}

func TestFrozenStdioBridgeAdmissionHelper(t *testing.T) {
	mode := os.Getenv(stdioBridgeAdmissionHelperEnv)
	if mode == "" {
		return
	}
	port, err := strconv.Atoi(os.Getenv(stdioBridgeAdmissionHelperPortEnv))
	if err != nil || port <= 0 {
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		os.Exit(3)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if mode == "hang" {
			<-r.Context().Done()
			return
		}
		if mode == "legacy" && strings.Contains(string(body), `"method":"initialize"`) {
			_ = readinesswire.WriteFailure(w, readinesswire.Failure{
				FailureID: readinesswire.FailureBackingProtocolUnsupported, Stage: readinesswire.StageInitialize,
				HTTPStatus: http.StatusBadGateway, RequestedProtocol: "2025-03-26", NegotiatedProtocol: "2024-11-05", SupportedFloor: "2025-03-26",
			})
			return
		}
		var request struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &request)
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			if mode == "slow-initialize" {
				timer := time.NewTimer(MCPReadinessProbeBudget + 200*time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		default:
			http.Error(w, "unexpected method", http.StatusBadRequest)
		}
	})}
	_ = server.Serve(listener)
}

func TestFrozenStdioBridgeAdmissionRejectsUnsupportedBeforeInstallMutation(t *testing.T) {
	original := frozenStdioBridgeAdmissionFn
	originalScheduler := schedulerFactoryFn
	stateDir := t.TempDir()
	t.Cleanup(func() {
		frozenStdioBridgeAdmissionFn = original
		schedulerFactoryFn = originalScheduler
	})
	t.Cleanup(SetDaemonStateRootForTest(stateDir))

	called := 0
	frozenStdioBridgeAdmissionFn = func(_ context.Context, requests []FrozenStdioBridgeAdmissionRequest) error {
		called++
		if len(requests) != 1 {
			t.Fatalf("requests = %#v, want one selected stdio bridge", requests)
		}
		if got := requests[0]; got.ManifestName != "probe" || got.DaemonName != "default" || got.Port != 19304 || got.Command != "frozen-mcphub" || got.WorkingDir != "C:/frozen" {
			t.Fatalf("request = %#v, want frozen descriptor fields", got)
		}
		return &MCPReadinessError{Result: MCPReadinessResult{
			SchemaVersion: "mcp-readiness-v1", State: MCPReadinessUnready,
			Stage: MCPReadinessStageInitialize, FailureID: "MCP_BACKING_PROTOCOL_UNSUPPORTED",
			RequestedProtocol: "2025-03-26", NegotiatedProtocol: "2024-11-05", SupportedFloor: "2025-03-26",
		}}
	}
	schedulerCalls := 0
	schedulerFactoryFn = func() (scheduler.Scheduler, error) {
		schedulerCalls++
		return nil, errors.New("scheduler must not run after failed admission")
	}

	plan := &Plan{SupervisorIntent: []SupervisorIntentEntry{{
		Name: "mcp-local-hub-probe-default", Command: "frozen-mcphub", Args: []string{"daemon", "--server", "probe", "--daemon", "default"}, WorkingDir: "C:/frozen", StartupBindDeadlineSeconds: 1,
	}}}
	m := &config.ServerManifest{
		Name: "probe", Kind: config.KindGlobal, Transport: config.TransportStdioBridge,
		Daemons: []config.DaemonSpec{{Name: "default", Port: 19304}},
	}

	err := NewAPI().installFrozenPlanCore(context.Background(), m, plan, InstallOpts{Server: "probe", Writer: io.Discard}, CanonicalAtAdmission(), io.Discard, nil)
	var readinessErr *MCPReadinessError
	if !errors.As(err, &readinessErr) || readinessErr.Result.FailureID != "MCP_BACKING_PROTOCOL_UNSUPPORTED" {
		t.Fatalf("error = %v, want typed unsupported protocol", err)
	}
	if called != 1 {
		t.Fatalf("admission calls = %d, want 1", called)
	}
	if schedulerCalls != 0 {
		t.Fatalf("scheduler calls = %d, want 0 after admission failure", schedulerCalls)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, supervisorIntentFileLeaf)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed admission wrote supervisor intent: %v", statErr)
	}
}

func TestFrozenStdioBridgeAdmissionSkipsDryRunAndNonStdioPlans(t *testing.T) {
	original := frozenStdioBridgeAdmissionFn
	t.Cleanup(func() { frozenStdioBridgeAdmissionFn = original })

	called := 0
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error {
		called++
		return errors.New("admission must not run")
	}
	plan := &Plan{supervisorIntentHashesBound: true, SupervisorIntent: []SupervisorIntentEntry{{Name: "mcp-local-hub-probe-default", Command: "frozen", Args: []string{"daemon"}, WorkingDir: "C:/frozen", StartupBindDeadlineSeconds: 1, manifestHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}
	base := &config.ServerManifest{Name: "probe", Kind: config.KindGlobal, Transport: config.TransportStdioBridge, Daemons: []config.DaemonSpec{{Name: "default", Port: 19305}}}

	if err := NewAPI().installFrozenPlanCore(context.Background(), base, plan, InstallOpts{Server: "probe", DryRun: true, Writer: io.Discard}, CanonicalAtAdmission(), io.Discard, nil); err != nil {
		t.Fatalf("dry-run = %v", err)
	}
	native := *base
	native.Transport = config.TransportNativeHTTP
	if err := admitFrozenStdioBridgeBeforeMutation(context.Background(), &native, plan, InstallOpts{Server: "probe"}); err != nil {
		t.Fatalf("native admission gate = %v", err)
	}
	if called != 0 {
		t.Fatalf("admission calls = %d, want 0", called)
	}
}

func TestFrozenStdioBridgeAdmissionProbeReapsSuccessfulProvisionalTree(t *testing.T) {
	port := reserveAdmissionPort(t)
	t.Setenv(stdioBridgeAdmissionHelperEnv, "ready")
	t.Setenv(stdioBridgeAdmissionHelperPortEnv, strconv.Itoa(port))
	t.Cleanup(SetDaemonStateRootForTest(t.TempDir()))

	request := FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", Command: os.Args[0],
		Args: []string{"-test.run=^TestFrozenStdioBridgeAdmissionHelper$"}, WorkingDir: t.TempDir(),
		Port: port, StartDeadline: 2 * time.Second,
	}
	if err := admitFrozenStdioBridgeRequest(t, context.Background(), request); err != nil {
		t.Fatalf("admit = %v", err)
	}
	if portInUse(port) {
		t.Fatalf("provisional admission left port %d in use", port)
	}
}

func TestFrozenStdioBridgeAdmissionAllowsColdInitializeAndReaps(t *testing.T) {
	port := reserveAdmissionPort(t)
	t.Setenv(stdioBridgeAdmissionHelperEnv, "slow-initialize")
	t.Setenv(stdioBridgeAdmissionHelperPortEnv, strconv.Itoa(port))
	t.Cleanup(SetDaemonStateRootForTest(t.TempDir()))

	request := FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", Command: os.Args[0],
		Args: []string{"-test.run=^TestFrozenStdioBridgeAdmissionHelper$"}, WorkingDir: t.TempDir(),
		Port: port, StartDeadline: 3 * MCPReadinessProbeBudget,
	}
	if err := admitFrozenStdioBridgeRequest(t, t.Context(), request); err != nil {
		t.Fatalf("admit cold helper within startup deadline: %v", err)
	}
	if portInUse(port) {
		t.Fatalf("cold provisional admission left port %d in use", port)
	}
}

func TestFrozenStdioBridgeAdmissionProbeReturnsTypedLegacyProtocolFailureAndReaps(t *testing.T) {
	port := reserveAdmissionPort(t)
	t.Setenv(stdioBridgeAdmissionHelperEnv, "legacy")
	t.Setenv(stdioBridgeAdmissionHelperPortEnv, strconv.Itoa(port))
	t.Cleanup(SetDaemonStateRootForTest(t.TempDir()))

	err := admitFrozenStdioBridgeRequest(t, context.Background(), FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", Command: os.Args[0],
		Args: []string{"-test.run=^TestFrozenStdioBridgeAdmissionHelper$"}, WorkingDir: t.TempDir(),
		Port: port, StartDeadline: 2 * time.Second,
	})
	var readinessErr *MCPReadinessError
	if !errors.As(err, &readinessErr) || readinessErr.Result.FailureID != readinesswire.FailureBackingProtocolUnsupported || readinessErr.Result.RequestedProtocol != "2025-03-26" || readinessErr.Result.NegotiatedProtocol != "2024-11-05" {
		t.Fatalf("error = %#v, want typed legacy protocol failure", err)
	}
	if portInUse(port) {
		t.Fatalf("failed provisional admission left port %d in use", port)
	}
}

func TestFrozenStdioBridgeAdmissionCancellationReapsProvisionalTree(t *testing.T) {
	port := reserveAdmissionPort(t)
	t.Setenv(stdioBridgeAdmissionHelperEnv, "hang")
	t.Setenv(stdioBridgeAdmissionHelperPortEnv, strconv.Itoa(port))
	t.Cleanup(SetDaemonStateRootForTest(t.TempDir()))
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()

	started := time.Now()
	err := admitFrozenStdioBridgeRequest(t, ctx, FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", Command: os.Args[0],
		Args: []string{"-test.run=^TestFrozenStdioBridgeAdmissionHelper$"}, WorkingDir: t.TempDir(),
		Port: port, StartDeadline: 2 * time.Second,
	})
	var reaped *stdioBridgeAdmissionReapedError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &reaped) {
		t.Fatalf("admit canceled = %v, want deadline exceeded with provisional owner reaped", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("canceled admission returned after %s, want bounded cleanup", elapsed)
	}
	if portInUse(port) {
		t.Fatalf("canceled provisional admission left port %d in use", port)
	}
}

func TestFrozenStdioBridgeAdmissionProbesExactExistingGenerationWithoutSpawningDuplicate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"method":"initialize"`) {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
	}))
	defer server.Close()
	port := admissionServerPort(t, server.URL)

	stateDir := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	const hash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	request := FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", ManifestHash: hash,
		// A duplicate-spawn regression would try this and fail; a matching
		// committed generation must probe the existing listener instead.
		Command: "definitely-not-a-real-admission-command", Args: []string{"daemon"}, WorkingDir: t.TempDir(),
		Port: port, StartDeadline: time.Second,
	}
	if err := WriteSupervisorIntent(filepath.Join(stateDir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
		Server: request.ManifestName, Daemon: request.DaemonName, ManifestHash: request.ManifestHash,
		Command: request.Command, Args: request.Args, WorkingDir: request.WorkingDir, StartupBindDeadlineSeconds: 1, Port: request.Port,
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := admitFrozenStdioBridgeRequest(t, context.Background(), request); err != nil {
		t.Fatalf("admit existing = %v", err)
	}
}

func TestFrozenStdioBridgeAdmissionRejectsExistingGenerationWorkingDirAndDeadlineDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SupervisorDaemon)
	}{
		{name: "working directory", mutate: func(d *SupervisorDaemon) { d.WorkingDir = t.TempDir() }},
		{name: "legacy empty working directory", mutate: func(d *SupervisorDaemon) { d.WorkingDir = "" }},
		{name: "start deadline", mutate: func(d *SupervisorDaemon) { d.StartupBindDeadlineSeconds = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := hardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(stateDir))
			request := FrozenStdioBridgeAdmissionRequest{
				ManifestName: "probe", DaemonName: "default", ManifestHash: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
				Command: "definitely-not-a-real-admission-command", Args: []string{"daemon"}, WorkingDir: t.TempDir(), Port: 19307, StartDeadline: time.Second,
			}
			existing := SupervisorDaemon{
				Server: request.ManifestName, Daemon: request.DaemonName, ManifestHash: request.ManifestHash,
				Command: request.Command, Args: request.Args, WorkingDir: request.WorkingDir, StartupBindDeadlineSeconds: 1, Port: request.Port,
			}
			tc.mutate(&existing)
			if err := WriteSupervisorIntent(filepath.Join(stateDir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{existing}}); err != nil {
				t.Fatal(err)
			}
			err := admitFrozenStdioBridgeRequest(t, context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), "does not exactly match") {
				t.Fatalf("admit drifted generation = %v, want exact-generation refusal", err)
			}
		})
	}
}

func TestSameFrozenWorkingDirPreservesBothEmptyLegacyDescriptors(t *testing.T) {
	if !sameFrozenWorkingDir("", "") {
		t.Fatal("two legacy inherited working directories must remain compatible")
	}
	if sameFrozenWorkingDir("", "/frozen") || sameFrozenWorkingDir("/current", "") {
		t.Fatal("a missing legacy working directory must not prove an exact nonempty frozen descriptor")
	}
}

func TestFrozenStdioBridgeAdmissionExistingProbeHonorsFrozenDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		// Deliberately outlast the frozen one-second deadline but remain
		// finite so the test server itself always settles.
		time.Sleep(1500 * time.Millisecond)
	}))
	defer server.Close()
	port := admissionServerPort(t, server.URL)
	stateDir := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	request := FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", ManifestHash: "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		Command: "definitely-not-a-real-admission-command", Args: []string{"daemon"}, WorkingDir: t.TempDir(), Port: port, StartDeadline: time.Second,
	}
	if err := WriteSupervisorIntent(filepath.Join(stateDir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
		Server: request.ManifestName, Daemon: request.DaemonName, ManifestHash: request.ManifestHash,
		Command: request.Command, Args: request.Args, WorkingDir: request.WorkingDir, StartupBindDeadlineSeconds: 1, Port: request.Port,
	}}}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err := admitFrozenStdioBridgeRequest(t, context.Background(), request)
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Fatalf("existing probe elapsed %s, want frozen one-second deadline instead of generic health timeout", elapsed)
	}
	if err == nil {
		t.Fatal("existing hanging probe succeeded")
	}
}

func TestFrozenStdioBridgeAdmissionRejectsMismatchedExistingGenerationBeforeSpawn(t *testing.T) {
	stateDir := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	request := FrozenStdioBridgeAdmissionRequest{
		ManifestName: "probe", DaemonName: "default", ManifestHash: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		Command: "definitely-not-a-real-admission-command", Args: []string{"daemon"}, WorkingDir: t.TempDir(), Port: 19306, StartDeadline: time.Second,
	}
	if err := WriteSupervisorIntent(filepath.Join(stateDir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
		Server: request.ManifestName, Daemon: request.DaemonName, ManifestHash: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		Command: request.Command, Args: request.Args, Port: request.Port,
	}}}); err != nil {
		t.Fatal(err)
	}
	err := admitFrozenStdioBridgeRequest(t, context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "does not exactly match") {
		t.Fatalf("admit mismatched generation = %v, want exact-generation refusal", err)
	}
}

func admissionServerPort(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	_, rawPort, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func reserveAdmissionPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// A provisional child returned alongside a startup error still belongs to the
// installer. Only start and settlement are faked; the install and admission
// paths must retain the original handle through the final command boundary.
func TestInstallAndCloseStdioBridgeCustody(t *testing.T) {
	const name = "setup-custody"
	for _, tc := range []string{"retry", "refusal", "success"} {
		t.Run(tc, func(t *testing.T) {
			first := errors.New("initial cleanup refused")
			terminal := errors.New("terminal cleanup refused")
			startup := errors.New("startup failed after acquisition")
			dir := setupInstallLeaseRemoteFixture(t, name)
			if tc != "success" {
				writeManifest(t, dir, name, "name: "+name+"\nkind: global\ntransport: stdio-bridge\ncommand: go\nbase_args: [version]\ndaemons:\n  - name: default\n    port: 19304\nclient_bindings: []\n")
			}
			previousStart, previousSettle := startStdioBridgeProvisionalFn, settleStdioBridgeProvisionalFn
			previousAdmission, previousPort := frozenStdioBridgeAdmissionFn, preflightPortInUse
			t.Cleanup(func() {
				startStdioBridgeProvisionalFn, settleStdioBridgeProvisionalFn = previousStart, previousSettle
				frozenStdioBridgeAdmissionFn, preflightPortInUse = previousAdmission, previousPort
			})
			frozenStdioBridgeAdmissionFn = nil
			preflightPortInUse = func(int) bool { return false }
			original := new(process.ProvisionalProcess)
			starts, attempts := 0, 0
			startStdioBridgeProvisionalFn = func(*exec.Cmd) (*process.ProvisionalProcess, error) {
				starts++
				return original, startup
			}
			settleStdioBridgeProvisionalFn = func(child *process.ProvisionalProcess, timeout time.Duration) error {
				if child != original || timeout <= 0 {
					t.Fatal("settlement lost original child or deadline")
				}
				attempts++
				if attempts == 1 {
					return first
				}
				if tc == "refusal" {
					return terminal
				}
				return nil
			}
			a := NewAPI()
			err := a.InstallAndClose(InstallOpts{Server: name, Writer: io.Discard})
			if tc == "success" {
				if err != nil || starts != 0 || attempts != 0 {
					t.Fatalf("ordinary command install: err=%v starts=%d attempts=%d", err, starts, attempts)
				}
			} else if starts != 1 || attempts != 2 || !errors.Is(err, startup) || !errors.Is(err, first) || errors.Is(err, terminal) != (tc == "refusal") {
				t.Fatalf("install: starts=%d attempts=%d err=%v", starts, attempts, err)
			}
			if !a.stdioBridgeAdmissionClosed() {
				t.Fatal("command returned with admissions open")
			}
		})
	}
}
