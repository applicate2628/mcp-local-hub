package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

func startJoinedMCPFrontRouteServer(t *testing.T) (int, func() error) {
	t.Helper()
	port, cleanup, err := startJoinedMCPFrontRouteServerAt(0)
	if err != nil {
		t.Fatalf("start route server: %v", err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Errorf("cleanup route server on port %d: %v", port, err)
		}
	})
	return port, cleanup
}

func startJoinedMCPFrontRouteServerAt(requestedPort int) (int, func() error, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(requestedPort)))
	if err != nil {
		return 0, nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	router, _, err := buildRouteServer(&cobra.Command{}, port)
	if err != nil {
		_ = ln.Close()
		return 0, nil, err
	}
	server := &http.Server{Handler: router.RouteHandler()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(ln)
	}()
	var once sync.Once
	var cleanupErr error
	cleanup := func() error {
		once.Do(func() {
			closeErr := server.Close()
			listenerErr := ln.Close()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				cleanupErr = errors.New("route server goroutine did not settle")
			}
			if cleanupErr == nil && closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
				cleanupErr = closeErr
			}
			if cleanupErr == nil && listenerErr != nil && !errors.Is(listenerErr, net.ErrClosed) {
				cleanupErr = listenerErr
			}
		})
		return cleanupErr
	}
	return port, cleanup, nil
}

func useMCPFrontRuntimeImageForTest(t *testing.T, command string) {
	t.Helper()
	previous := mcpFrontRouteRuntimeImageFn
	mcpFrontRouteRuntimeImageFn = func(string) (string, error) { return command, nil }
	t.Cleanup(func() { mcpFrontRouteRuntimeImageFn = previous })
}

func TestRunForwardReconcileMCPFront_CallerLossAfterActivationRequiresAutomaticPriorRestore(t *testing.T) {
	useMCPFrontRuntimeImageForTest(t, canonicalMcphubPath())
	tmp := mcpFrontPR588Env(t)
	assertRedirectedStateDir(t, tmp)
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		t.Fatalf("resolve test state dir: %v", err)
	}
	reportPath := filepath.Join(stateDir, "mcp-front-reconcile-serena-report.json")
	originalReportPath := mcpFrontReconcileSerenaReportPathFn
	mcpFrontReconcileSerenaReportPathFn = func() (string, error) { return reportPath, nil }
	t.Cleanup(func() { mcpFrontReconcileSerenaReportPathFn = originalReportPath })

	configPath := seedClaudeCodeConfig(t, tmp, map[string]any{
		"serena": map[string]any{"url": "http://127.0.0.1:9125/serena/mcp"},
	})
	portA, closeA := startJoinedMCPFrontRouteServer(t)
	seedSupervisorOwnedRoutePort(t, portA)
	if err := api.MutateSupervisorIntentIfChanged(filepath.Join(stateDir, "supervisor-intent.json"), func(intent *api.SupervisorIntentFile) (bool, error) {
		return api.EnsureBuiltinRouteDaemon(intent, canonicalMcphubPath(), portA)
	}); err != nil {
		t.Fatal(err)
	}
	a := api.NewAPI()
	if err := a.SettingsSet(api.MCPFrontPortSettingKey, strconv.Itoa(portA)); err != nil {
		t.Fatalf("set initial front port A: %v", err)
	}
	if err := runReconcileMCPFront(newMCPFrontTestCmd(), false); err != nil {
		t.Fatalf("establish persisted version-4 A baseline: %v", err)
	}

	beforeReport, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read baseline A report: %v", err)
	}
	baseline := readPersistedMCPFrontReport(t, reportPath)
	if baseline.Version != mcpFrontReconcileVersion4 || baseline.ActivePlan == nil || baseline.ActivePlan.Port != portA {
		t.Fatalf("baseline report = %+v, want current version with active plan A=%d", baseline, portA)
	}
	routingA, err := a.MCPFrontRoutingTargetSnapshot()
	if err != nil {
		t.Fatalf("read baseline routing A: %v", err)
	}
	if routingA.State != api.MCPFrontRoutingTargetFront || routingA.Port != portA {
		t.Fatalf("baseline routing = %+v, want FRONT A=%d", routingA, portA)
	}
	beforeConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read baseline client config: %v", err)
	}

	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	portB := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	var closeB func() error
	if err := a.SettingsSet(api.MCPFrontPortSettingKey, strconv.Itoa(portB)); err != nil {
		t.Fatalf("set requested front port B: %v", err)
	}
	recoveryEntered := make(chan struct{})
	releaseRecovery := make(chan struct{})
	var recoveredServerMu sync.Mutex
	var recoveredServerCleanup func() error
	t.Cleanup(func() {
		recoveredServerMu.Lock()
		cleanup := recoveredServerCleanup
		destinationCleanup := closeB
		recoveredServerMu.Unlock()
		if destinationCleanup != nil {
			if err := destinationCleanup(); err != nil {
				t.Errorf("cleanup B route server: %v", err)
			}
		}
		if cleanup != nil {
			if err := cleanup(); err != nil {
				t.Errorf("cleanup recovered A route server: %v", err)
			}
		}
	})
	recoveryOps := newMCPFrontRouteActivationRecoveryOps(a, stateDir, nil)
	recoveryOps.projectRoute = func(ctx context.Context, activation mcpFrontRouteActivation) error {
		close(recoveryEntered)
		select {
		case <-releaseRecovery:
		case <-ctx.Done():
			return ctx.Err()
		}
		return projectMCPFrontRouteActivationSource(ctx, stateDir, a, activation)
	}
	recoveryOps.verifyDescriptor = func(activation mcpFrontRouteActivation, port int) error {
		return verifyMCPFrontRouteActivationDescriptor(stateDir, activation, port)
	}
	recoveryOps.reconcile = func(context.Context) error {
		recoveredServerMu.Lock()
		destinationCleanup := closeB
		recoveredServerMu.Unlock()
		if destinationCleanup == nil {
			return errors.New("destination was never started by the reconcile fixture")
		}
		if err := destinationCleanup(); err != nil {
			return fmt.Errorf("stop B listener during recovery reconcile: %w", err)
		}
		_, cleanup, err := startJoinedMCPFrontRouteServerAt(portA)
		if err != nil {
			return fmt.Errorf("restart A listener during recovery reconcile: %w", err)
		}
		recoveredServerMu.Lock()
		recoveredServerCleanup = cleanup
		recoveredServerMu.Unlock()
		return nil
	}
	recoveryDriver := startMCPFrontRouteActivationRecoveryDriver(context.Background(), nil, func(ctx context.Context) {
		_ = recoverMCPFrontRouteActivation(ctx, stateDir, recoveryOps)
	})
	t.Cleanup(recoveryDriver.Stop)
	activationOps := mcpFrontRouteActivationOps{
		stage: func(ctx context.Context, stage mcpFrontRouteStage) error {
			return stageMCPFrontRouteDaemonWithOps(ctx, stateDir, a, stage, func(context.Context, bool) (api.ReconcileResponse, error) {
				if err := closeA(); err != nil {
					return api.ReconcileResponse{}, fmt.Errorf("stop A listener during supervisor reconcile: %w", err)
				}
				_, destinationCleanup, err := startJoinedMCPFrontRouteServerAt(portB)
				if err != nil {
					return api.ReconcileResponse{}, fmt.Errorf("start B listener during supervisor reconcile: %w", err)
				}
				recoveredServerMu.Lock()
				closeB = destinationCleanup
				recoveredServerMu.Unlock()
				recoveryDriver.Trigger()
				return api.ReconcileResponse{AppliedCount: 1}, nil
			})
		},
		waitListener: waitForMCPFrontRouteListener,
		preflight: func(ctx context.Context, port int) error {
			return api.AssertMCPFrontRoutesLive(ctx, port)
		},
	}
	admissionCallbacks := 0
	admissionOps := mcpFrontGenerationAdmissionOps{
		routingState: func() (api.MCPFrontRoutingTargetSnapshot, error) {
			admissionCallbacks++
			return routingA, errors.New("admission must be unreachable after caller loss")
		},
		transition: func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot) error {
			admissionCallbacks++
			return errors.New("admission transition must be unreachable after caller loss")
		},
		persist: func(string, *mcpFrontReconcileReport) error {
			admissionCallbacks++
			return errors.New("admission persistence must be unreachable after caller loss")
		},
	}

	workerDone := make(chan struct{})
	workerErr := make(chan error, 2)
	go func() {
		defer close(workerDone)
		lock, lockErr := api.AcquireSupervisorLock(filepath.Join(stateDir, mcpFrontReconcileLockLeaf))
		if lockErr != nil {
			workerErr <- fmt.Errorf("acquire transaction lock: %w", lockErr)
			return
		}
		defer lock.Release()
		callErr := runForwardReconcileMCPFrontWithOps(
			newMCPFrontTestCmd(), a, stateDir, reportPath, activationOps, admissionOps,
			func(ctx context.Context, stage mcpFrontRouteStage, ops mcpFrontRouteActivationOps) error {
				if err := activateMCPFrontRoute(ctx, stage, ops); err != nil {
					return err
				}
				runtime.Goexit()
				return nil
			},
		)
		workerErr <- fmt.Errorf("caller returned instead of terminating at cutpoint: %v", callErr)
	}()
	select {
	case <-workerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("caller-loss worker did not settle")
	}
	select {
	case workerFailure := <-workerErr:
		t.Fatal(workerFailure)
	default:
	}
	select {
	case <-recoveryEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("autonomous recovery did not acquire the released transaction lock")
	}

	phaseBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read phase report after caller loss: %v", err)
	}
	phaseReport, err := readMCPFrontReconcileReport(reportPath)
	if err != nil {
		t.Fatalf("strict-read phase report after caller loss: %v", err)
	}
	afterRouting, err := a.MCPFrontRoutingTargetSnapshot()
	if err != nil {
		t.Fatalf("read routing after caller loss: %v", err)
	}
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read intent after caller loss: %v", err)
	}
	intentPort := 0
	for _, daemon := range intent.Daemons {
		if daemon.TaskName == api.BuiltinRouteTaskName {
			intentPort = daemon.Port
			break
		}
	}
	afterConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read client config after caller loss: %v", err)
	}
	phase := phaseReport.RouteActivation
	if bytes.Equal(phaseBytes, beforeReport) || phaseReport.Version != mcpFrontReconcileVersion6 || phaseReport.Generation != baseline.Generation || phaseReport.ActivePlan == nil || phaseReport.ActivePlan.Port != portA || phase == nil || phase.Phase != mcpFrontRouteActivationPrepared || phase.FromEpoch != routingA || phase.ToEpoch.Generation != routingA.Generation+1 || phase.ToEpoch.Port != portB || afterRouting != routingA || intentPort != portB || admissionCallbacks != 0 || !bytes.Equal(afterConfig, beforeConfig) {
		t.Fatalf("caller-loss discriminator mismatch: phase_v5=%t reportA=%t routingA=%t intentB=%t admission_callbacks=%d client_unchanged=%t", phaseReport.Version == mcpFrontReconcileVersion5 && phase != nil, phaseReport.ActivePlan != nil && phaseReport.ActivePlan.Port == portA, afterRouting == routingA, intentPort == portB, admissionCallbacks, bytes.Equal(afterConfig, beforeConfig))
	}
	if err := api.AssertMCPFrontRoutesLive(context.Background(), portB); err != nil {
		t.Fatalf("B is not live after successful activation: %v", err)
	}
	if conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(portA)), 100*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatalf("A listener remained available after B activation on port %d", portA)
	}

	close(releaseRecovery)
	restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := waitForMCPFrontRouteListener(restoreCtx, portA); err != nil {
		t.Fatalf("automatic A restoration missing after caller loss: persisted_A=true routing_A=true intent_B=true live_B=true A_unavailable=true admission_callbacks=0 client_unchanged=true: %v", err)
	}
	var finalReport *mcpFrontReconcileReport
	for restoreCtx.Err() == nil {
		finalReport, err = readMCPFrontReconcileReport(reportPath)
		if err == nil && finalReport != nil && finalReport.RouteActivation == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalReport == nil || finalReport.RouteActivation != nil {
		t.Fatalf("autonomous recovery did not durably clear the phase: report=%+v err=%v", finalReport, err)
	}
	wantFinal := baseline
	wantFinal.Version = mcpFrontReconcileVersion6
	if !reflect.DeepEqual(finalReport, &wantFinal) {
		t.Fatalf("final report changed the A baseline: got=%+v want=%+v", finalReport, &wantFinal)
	}
	finalRouting, err := a.MCPFrontRoutingTargetSnapshot()
	if err != nil || finalRouting != routingA {
		t.Fatalf("final routing=%+v err=%v, want A=%+v", finalRouting, err, routingA)
	}
	finalIntent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("read final intent: %v", err)
	}
	if err := validateMCPFrontRouteDescriptorAtPorts(finalIntent, canonicalMcphubPath(), portA); err != nil {
		t.Fatalf("final descriptor is not exact A: %v", err)
	}
	if err := assertMCPFrontRouteListenerAbsent(context.Background(), portB); err != nil {
		t.Fatalf("B remained served after recovery: %v", err)
	}
	finalConfig, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(finalConfig, beforeConfig) || admissionCallbacks != 0 {
		t.Fatalf("recovery touched client/admission state: config_unchanged=%t admission_callbacks=%d err=%v", bytes.Equal(finalConfig, beforeConfig), admissionCallbacks, err)
	}
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer lockCancel()
	release, err := acquireMCPFrontReconcileLockContext(lockCtx, filepath.Join(stateDir, mcpFrontReconcileLockLeaf))
	if err != nil {
		t.Fatalf("autonomous recovery retained transaction lock: %v", err)
	}
	release()
}

func TestProjectMCPFrontRouteActivation_RejectsThirdDescriptorWithoutMutation(t *testing.T) {
	useMCPFrontRuntimeImageForTest(t, canonicalMcphubPath())
	tmp := mcpFrontPR588Env(t)
	assertRedirectedStateDir(t, tmp)
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		t.Fatal(err)
	}
	portA, _ := startJoinedMCPFrontRouteServer(t)
	seedSupervisorOwnedRoutePort(t, portA)
	if err := api.MutateSupervisorIntentIfChanged(filepath.Join(stateDir, "supervisor-intent.json"), func(intent *api.SupervisorIntentFile) (bool, error) {
		return api.EnsureBuiltinRouteDaemon(intent, canonicalMcphubPath(), portA)
	}); err != nil {
		t.Fatal(err)
	}
	a := api.NewAPI()
	if err := a.SettingsSet(api.MCPFrontPortSettingKey, strconv.Itoa(portA)); err != nil {
		t.Fatal(err)
	}
	if err := runReconcileMCPFront(newMCPFrontTestCmd(), false); err != nil {
		t.Fatalf("establish A: %v", err)
	}
	routingA, err := a.MCPFrontRoutingTargetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	activation := mcpFrontRouteActivation{
		Phase:     mcpFrontRouteActivationPrepared,
		FromEpoch: routingA,
		ToEpoch:   api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: routingA.Generation + 1, Port: portA + 1},
	}
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	if _, err := api.MutateSupervisorIntentIfChangedReturning(intentPath, func(intent *api.SupervisorIntentFile) (bool, error) {
		return api.EnsureBuiltinRouteDaemon(intent, canonicalMcphubPath(), portA+2)
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	err = projectMCPFrontRouteActivationSource(context.Background(), stateDir, a, activation)
	if err == nil || !strings.Contains(err.Error(), "descriptor-mismatch") {
		t.Fatalf("third descriptor recovery error=%v", err)
	}
	after, readErr := os.ReadFile(intentPath)
	if readErr != nil || !bytes.Equal(after, before) {
		t.Fatalf("third descriptor was mutated: bytes_unchanged=%t err=%v", bytes.Equal(after, before), readErr)
	}
}

func TestActivateMCPFrontRoute_StagesDescriptorBeforePreflight(t *testing.T) {
	var order []string
	err := activateMCPFrontRoute(context.Background(), mcpFrontRouteStage{after: &api.SupervisorDaemon{Port: 9555}}, mcpFrontRouteActivationOps{
		stage: func(context.Context, mcpFrontRouteStage) error {
			order = append(order, "stage")
			return nil
		},
		waitListener: func(context.Context, int) error {
			order = append(order, "wait-listener")
			return nil
		},
		preflight: func(context.Context, int) error {
			order = append(order, "preflight")
			return nil
		},
	})
	if err != nil {
		t.Fatalf("activate route: %v", err)
	}
	if got := len(order); got != 3 || order[0] != "stage" || order[1] != "wait-listener" || order[2] != "preflight" {
		t.Fatalf("activation order=%v, want [stage wait-listener preflight]", order)
	}

	preflightCalled := false
	sentinel := errors.New("stage failed")
	err = activateMCPFrontRoute(context.Background(), mcpFrontRouteStage{after: &api.SupervisorDaemon{Port: 9555}}, mcpFrontRouteActivationOps{
		stage: func(context.Context, mcpFrontRouteStage) error { return sentinel },
		waitListener: func(context.Context, int) error {
			t.Fatal("listener wait ran after stage failure")
			return nil
		},
		preflight: func(context.Context, int) error {
			preflightCalled = true
			return nil
		},
	})
	if !errors.Is(err, sentinel) || preflightCalled {
		t.Fatalf("stage failure err=%v preflightCalled=%v, want failure before probe", err, preflightCalled)
	}
}

func TestActivateMCPFrontRoute_WaitsForReconciledListener(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve delayed-listener port: %v", err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatalf("release delayed-listener reservation: %v", err)
	}

	stageCalls := 0
	preflightCalls := 0
	listenerResult := make(chan net.Listener, 1)
	listenerErr := make(chan error, 1)
	err = activateMCPFrontRoute(ctx, mcpFrontRouteStage{after: &api.SupervisorDaemon{Port: port}}, mcpFrontRouteActivationOps{
		stage: func(context.Context, mcpFrontRouteStage) error {
			stageCalls++
			go func() {
				time.Sleep(100 * time.Millisecond)
				ln, listenErr := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
				if listenErr != nil {
					listenerErr <- listenErr
					return
				}
				listenerResult <- ln
			}()
			return nil
		},
		waitListener: waitForMCPFrontRouteListener,
		preflight: func(context.Context, int) error {
			preflightCalls++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("activate route after delayed listener: %v", err)
	}
	if stageCalls != 1 {
		t.Fatalf("stage calls=%d, want exactly 1", stageCalls)
	}
	if preflightCalls != 1 {
		t.Fatalf("preflight calls=%d, want one strict proof after listener wait", preflightCalls)
	}
	select {
	case ln := <-listenerResult:
		if closeErr := ln.Close(); closeErr != nil {
			t.Fatalf("close delayed listener: %v", closeErr)
		}
	case listenErr := <-listenerErr:
		t.Fatalf("bind delayed listener: %v", listenErr)
	case <-time.After(time.Second):
		t.Fatal("delayed listener was not returned for cleanup")
	}
}

func TestWaitForMCPFrontRouteListener_StopsAtCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitForMCPFrontRouteListener(ctx, 9557)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("wait error=%v, want context.Canceled", err)
	}
}

func TestStageMCPFrontRouteDaemon_PersistsExactPortBeforeSupervisorReconcile(t *testing.T) {
	tmp := mcpFrontPR588Env(t)
	assertRedirectedStateDir(t, tmp)
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		t.Fatal(err)
	}
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	const port = 9555
	a := api.NewAPI()
	if err := a.SettingsSet(api.MCPFrontPortSettingKey, strconv.Itoa(port)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	epoch := api.MCPFrontRouteDaemonTarget{State: api.MCPFrontRoutingTargetGUI, Port: port}
	row := api.BuildBuiltinRouteDaemon("mcphub-test", port)
	stage := mcpFrontRouteStage{epoch: epoch, after: &row, reconcile: true}
	reconcileCalls := 0
	err = stageMCPFrontRouteDaemonWithOps(ctx, stateDir, a, stage, func(context.Context, bool) (api.ReconcileResponse, error) {
		reconcileCalls++
		intent, err := api.ReadSupervisorIntent(intentPath)
		if err != nil {
			t.Fatalf("read staged intent: %v", err)
		}
		want := api.BuildBuiltinRouteDaemon("mcphub-test", port)
		if len(intent.Daemons) != 1 || intent.Daemons[0].TaskName != want.TaskName || intent.Daemons[0].Port != port {
			t.Fatalf("reconcile observed intent=%+v, want exact route descriptor at %d", intent.Daemons, port)
		}
		return api.ReconcileResponse{}, nil
	})
	if err != nil {
		t.Fatalf("stage route daemon: %v", err)
	}
	if reconcileCalls != 1 {
		t.Fatalf("reconcile calls=%d, want 1", reconcileCalls)
	}
}

type mcpFrontStagingMigrationFixture struct {
	a               *api.API
	stateDir        string
	intentPath      string
	reportPath      string
	command         string
	source          api.MCPFrontRoutingTargetSnapshot
	destinationPort int
}

func seedMCPFrontStagingMigration(t *testing.T) mcpFrontStagingMigrationFixture {
	t.Helper()
	tmp := mcpFrontPR588Env(t)
	assertRedirectedStateDir(t, tmp)
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		t.Fatal(err)
	}
	const sourcePort, requestedPort = 9554, 9555
	a := api.NewAPI()
	ctx := context.Background()
	gui := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetGUI}
	preparing := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: 1, Port: sourcePort}
	active := preparing
	active.State = api.MCPFrontRoutingTargetFront
	if err := a.TransitionMCPFrontRoutingEpochContext(ctx, gui, preparing); err != nil {
		t.Fatal(err)
	}
	if err := a.TransitionMCPFrontRoutingEpochContext(ctx, preparing, active); err != nil {
		t.Fatal(err)
	}
	if err := a.SettingsSet(api.MCPFrontPortSettingKey, strconv.Itoa(requestedPort)); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(stateDir, "mcp-front-reconcile-serena-report.json")
	prior := &mcpFrontReconcileReport{
		Version: mcpFrontReconcileVersion4, SnapshotComplete: true, Generation: 1, Settled: true,
		Rows: map[string]mcpFrontReconcileRow{}, ActivePlan: &mcpFrontReconcilePlan{Generation: 1, Port: sourcePort},
	}
	if err := writeMCPFrontReconcileReport(reportPath, prior); err != nil {
		t.Fatal(err)
	}
	// The running supervisor's selected product image may differ from the
	// helper executable used to invoke the reconcile.
	command := filepath.Join(stateDir, "runtime-product", "mcphub.exe")
	useMCPFrontRuntimeImageForTest(t, command)
	lock, err := api.AcquireSupervisorLock(filepath.Join(stateDir, mcpFrontReconcileLockLeaf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	return mcpFrontStagingMigrationFixture{
		a: a, stateDir: stateDir, intentPath: filepath.Join(stateDir, "supervisor-intent.json"),
		reportPath: reportPath, command: command, source: active, destinationPort: requestedPort,
	}
}

func TestRunForwardReconcileMCPFront_StagingRefusesReplacedRouteDescriptor(t *testing.T) {
	fixture := seedMCPFrontStagingMigration(t)
	if err := api.WriteSupervisorIntent(fixture.intentPath, &api.SupervisorIntentFile{
		Version: 1, Daemons: []api.SupervisorDaemon{api.BuildBuiltinRouteDaemon(fixture.command, fixture.source.Port)},
	}); err != nil {
		t.Fatal(err)
	}
	beforeReport, err := os.ReadFile(fixture.reportPath)
	if err != nil {
		t.Fatal(err)
	}
	reconcileCalls := 0
	mcpFrontSupervisorReconcileFn = func(context.Context, bool) (api.ReconcileResponse, error) {
		reconcileCalls++
		return api.ReconcileResponse{}, nil
	}
	ops := newMCPFrontRouteActivationOps(fixture.a, fixture.stateDir)
	failAfterStage := errors.New("stage completed before the expected refusal")
	ops.waitListener = func(context.Context, int) error { return failAfterStage }
	var thirdBytes []byte
	err = runForwardReconcileMCPFrontWithOps(
		newMCPFrontTestCmd(), fixture.a, fixture.stateDir, fixture.reportPath, ops, newMCPFrontGenerationAdmissionOps(fixture.a),
		func(ctx context.Context, stage mcpFrontRouteStage, ops mcpFrontRouteActivationOps) error {
			// Another owner writes after observation and before the real stage callback.
			if err := api.MutateSupervisorIntentIfChanged(fixture.intentPath, func(f *api.SupervisorIntentFile) (bool, error) {
				const thirdPort = 9556
				return api.EnsureBuiltinRouteDaemon(f, fixture.command, thirdPort)
			}); err != nil {
				t.Fatal(err)
			}
			var readErr error
			thirdBytes, readErr = os.ReadFile(fixture.intentPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			return activateMCPFrontRoute(ctx, stage, ops)
		},
	)
	got, readErr := os.ReadFile(fixture.intentPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	afterReport, readErr := os.ReadFile(fixture.reportPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !errors.Is(err, errMCPFrontRouteProjectionRefused) || errors.Is(err, failAfterStage) ||
		reconcileCalls != 0 || !bytes.Equal(got, thirdBytes) || !bytes.Equal(beforeReport, afterReport) {
		t.Fatalf("descriptor refusal err=%v reconcile=%d preserved intent=%v preserved report=%v",
			err, reconcileCalls, bytes.Equal(got, thirdBytes), bytes.Equal(beforeReport, afterReport))
	}
}

func TestRunForwardReconcileMCPFront_StagingRecoveryOwnership(t *testing.T) {
	for _, tc := range []struct {
		name         string
		alreadyMoved bool
	}{
		{name: "already-present destination survives readiness refusal", alreadyMoved: true},
		{name: "uncertain reconcile leaves written destination pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := seedMCPFrontStagingMigration(t)
			const priorCommandAlias = "mcphub.exe"
			row := api.BuildBuiltinRouteDaemon(fixture.command, fixture.source.Port)
			if tc.alreadyMoved {
				row = api.BuildBuiltinRouteDaemon(priorCommandAlias, fixture.destinationPort)
			}
			sibling := api.SupervisorDaemon{TaskName: `\sibling`, Server: "sibling", Daemon: "default", Port: 9557}
			stop := api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC()}
			if err := api.WriteSupervisorIntent(fixture.intentPath, &api.SupervisorIntentFile{
				Version: 1, Daemons: []api.SupervisorDaemon{row, sibling},
				Stops: map[string]api.DaemonIntent{api.BuiltinRouteTaskName: stop},
			}); err != nil {
				t.Fatal(err)
			}
			beforeIntent, err := os.ReadFile(fixture.intentPath)
			if err != nil {
				t.Fatal(err)
			}
			beforeReport, err := os.ReadFile(fixture.reportPath)
			if err != nil {
				t.Fatal(err)
			}
			reconcileCalls, readinessCalls := 0, 0
			refusal := errors.New("test readiness refusal")
			replyLost := errors.New("test reconcile reply lost")
			mcpFrontSupervisorReconcileFn = func(ctx context.Context, _ bool) (api.ReconcileResponse, error) {
				reconcileCalls++
				// Taking the exclusive settings owner here also proves that
				// no shared routing lease escaped across the reconcile call.
				leaseCtx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				stale := fixture.source
				stale.Generation++
				restoring := stale
				restoring.State = api.MCPFrontRoutingTargetGUIRestoring
				if err := fixture.a.TransitionMCPFrontRoutingEpochContext(leaseCtx, stale, restoring); !errors.Is(err, api.ErrMCPFrontTargetConflict) {
					t.Fatalf("exclusive routing lease probe returned %v, want stale-epoch conflict", err)
				}
				durable := readPersistedMCPFrontReport(t, fixture.reportPath)
				if durable.RouteActivation == nil || durable.RouteActivation.FromEpoch != fixture.source ||
					durable.RouteActivation.ToEpoch.Port != fixture.destinationPort {
					t.Fatalf("durable recovery at reconcile = %+v", durable.RouteActivation)
				}
				return api.ReconcileResponse{}, replyLost
			}
			ops := newMCPFrontRouteActivationOps(fixture.a, fixture.stateDir)
			ops.waitListener = func(context.Context, int) error { return nil }
			ops.preflight = func(context.Context, int) error {
				readinessCalls++
				return refusal
			}
			err = runForwardReconcileMCPFrontWithOps(newMCPFrontTestCmd(), fixture.a, fixture.stateDir, fixture.reportPath,
				ops, newMCPFrontGenerationAdmissionOps(fixture.a), activateMCPFrontRoute)
			intentBytes, readErr := os.ReadFile(fixture.intentPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.alreadyMoved {
				afterReport, readErr := os.ReadFile(fixture.reportPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if !errors.Is(err, refusal) || reconcileCalls != 0 || readinessCalls != 1 ||
					!bytes.Equal(intentBytes, beforeIntent) || !bytes.Equal(afterReport, beforeReport) {
					t.Fatalf("observational destination err=%v reconcile=%d readiness=%d intent-equal=%v report-equal=%v",
						err, reconcileCalls, readinessCalls, bytes.Equal(intentBytes, beforeIntent), bytes.Equal(afterReport, beforeReport))
				}
				return
			}
			intent, readErr := api.ReadSupervisorIntent(fixture.intentPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			wanted := []api.SupervisorDaemon{api.BuildBuiltinRouteDaemon(fixture.command, fixture.destinationPort), sibling}
			savedStop := intent.Stops[api.BuiltinRouteTaskName]
			if !errors.Is(err, errMCPFrontRouteActivationUncertain) || !errors.Is(err, replyLost) ||
				reconcileCalls != 1 || readinessCalls != 0 || !reflect.DeepEqual(intent.Daemons, wanted) ||
				savedStop.Desired != stop.Desired || savedStop.Reason != stop.Reason || !savedStop.UpdatedAt.Equal(stop.UpdatedAt) {
				t.Fatalf("uncertain stage err=%v reconcile=%d readiness=%d rows=%+v stop=%+v", err, reconcileCalls, readinessCalls, intent.Daemons, savedStop)
			}
			durable := readPersistedMCPFrontReport(t, fixture.reportPath)
			if durable.RouteActivation == nil || durable.RouteActivation.FromEpoch != fixture.source ||
				durable.RouteActivation.ToEpoch.Port != fixture.destinationPort || durable.GenerationAdmission != nil {
				t.Fatalf("uncertain stage lost its original recovery: %+v", durable)
			}
		})
	}
}

func TestRecoverMCPFrontRouteActivation_RefusesDifferentRuntimeImagePostimage(t *testing.T) {
	f := seedMCPFrontStagingMigration(t)
	sourceRow := api.BuildBuiltinRouteDaemon(f.command, f.source.Port)
	if err := api.WriteSupervisorIntent(f.intentPath, &api.SupervisorIntentFile{
		Version: 1, Daemons: []api.SupervisorDaemon{sourceRow},
	}); err != nil {
		t.Fatal(err)
	}
	lost := errors.New("reconcile reply lost")
	mcpFrontSupervisorReconcileFn = func(context.Context, bool) (api.ReconcileResponse, error) {
		return api.ReconcileResponse{}, lost
	}
	err := runForwardReconcileMCPFrontWithOps(newMCPFrontTestCmd(), f.a, f.stateDir, f.reportPath,
		newMCPFrontRouteActivationOps(f.a, f.stateDir), newMCPFrontGenerationAdmissionOps(f.a), activateMCPFrontRoute)
	if !errors.Is(err, lost) {
		t.Fatalf("prepare and stage original image: %v", err)
	}
	currentImage := filepath.Join(f.stateDir, "different-product", "mcphub.exe")
	useMCPFrontRuntimeImageForTest(t, currentImage)
	if err := api.MutateSupervisorIntentIfChanged(f.intentPath, func(intent *api.SupervisorIntentFile) (bool, error) {
		return api.EnsureBuiltinRouteDaemon(intent, currentImage, f.destinationPort)
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.intentPath)
	if err != nil {
		t.Fatal(err)
	}
	activation := readPersistedMCPFrontReport(t, f.reportPath).RouteActivation
	if activation == nil {
		t.Fatal("missing durable activation for the original image")
	}
	err = projectMCPFrontRouteActivationSource(context.Background(), f.stateDir, f.a, *activation)
	after, readErr := os.ReadFile(f.intentPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if err == nil || !bytes.Equal(before, after) {
		t.Fatalf("different image recovery err=%v preserved destination bytes=%v", err, bytes.Equal(before, after))
	}
}

func TestRunForwardReconcileMCPFront_ReplaysPendingAdmissionAfterSourceReseed(t *testing.T) {
	f := seedMCPFrontStagingMigration(t)
	ctx := context.Background()
	destination := api.MCPFrontRoutingTargetSnapshot{
		State: api.MCPFrontRoutingTargetFrontPreparing, Generation: f.source.Generation + 1, Port: f.destinationPort,
	}
	sourceRow := api.BuildBuiltinRouteDaemon(f.command, f.source.Port)
	destinationRow := api.BuildBuiltinRouteDaemon(f.command, destination.Port)
	binding, err := newMCPFrontRouteDescriptorBinding(&sourceRow, &destinationRow, true)
	if err != nil {
		t.Fatal(err)
	}
	pending := &mcpFrontReconcileReport{
		Version: mcpFrontReconcileVersion6, SnapshotComplete: true, Generation: destination.Generation,
		Rows: map[string]mcpFrontReconcileRow{}, ActivePlan: &mcpFrontReconcilePlan{Generation: destination.Generation, Port: destination.Port},
		GenerationAdmission: &mcpFrontGenerationAdmission{Phase: mcpFrontGenerationAdmissionPrepared, FromEpoch: f.source, ToEpoch: destination, Descriptors: binding},
	}
	if err := writeMCPFrontReconcileReport(f.reportPath, pending); err != nil {
		t.Fatal(err)
	}
	err = f.a.WithMCPFrontRouteDaemonTargetLease(ctx, func(target api.MCPFrontRouteDaemonTarget) error {
		return api.MutateSupervisorIntentIfChanged(f.intentPath, func(intent *api.SupervisorIntentFile) (bool, error) {
			return api.EnsureBuiltinRouteDaemon(intent, f.command, target.Port)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	reconcileCalls := 0
	mcpFrontSupervisorReconcileFn = func(context.Context, bool) (api.ReconcileResponse, error) {
		reconcileCalls++
		return api.ReconcileResponse{}, nil
	}
	ops := newMCPFrontRouteActivationOps(f.a, f.stateDir)
	ops.waitListener = func(context.Context, int) error { return nil }
	sentinel := errors.New("reached readiness after replay")
	ops.preflight = func(context.Context, int) error { return sentinel }
	err = runForwardReconcileMCPFrontWithOps(newMCPFrontTestCmd(), f.a, f.stateDir, f.reportPath,
		ops, newMCPFrontGenerationAdmissionOps(f.a), activateMCPFrontRoute)
	intent, readErr := api.ReadSupervisorIntent(f.intentPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !errors.Is(err, sentinel) || reconcileCalls != 1 ||
		validateMCPFrontRouteDescriptorAtPorts(intent, f.command, destination.Port) != nil {
		t.Fatalf("pending admission replay err=%v reconcile=%d intent=%+v", err, reconcileCalls, intent.Daemons)
	}
}

func TestMCPFrontGenerationAdmission_RefusesReseedBeforeEpochTransition(t *testing.T) {
	f := seedMCPFrontStagingMigration(t)
	destination := api.MCPFrontRoutingTargetSnapshot{
		State: api.MCPFrontRoutingTargetFrontPreparing, Generation: f.source.Generation + 1, Port: f.destinationPort,
	}
	source := api.BuildBuiltinRouteDaemon(f.command, f.source.Port)
	target := api.BuildBuiltinRouteDaemon(f.command, destination.Port)
	binding, err := newMCPFrontRouteDescriptorBinding(&source, &target, true)
	if err != nil {
		t.Fatal(err)
	}
	report := emptyMCPFrontGeneration(mcpFrontReconcileVersion6, destination.Generation, destination.Port, false)
	admission := &mcpFrontGenerationAdmission{
		Phase: mcpFrontGenerationAdmissionPrepared, FromEpoch: f.source, ToEpoch: destination, Descriptors: binding,
	}
	report.GenerationAdmission = admission
	if err := writeMCPFrontReconcileReport(f.reportPath, report); err != nil {
		t.Fatal(err)
	}
	if err := api.WriteSupervisorIntent(f.intentPath, &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{target}}); err != nil {
		t.Fatal(err)
	}
	activationOps := newMCPFrontRouteActivationOps(f.a, f.stateDir)
	activationOps.waitListener = func(context.Context, int) error { return nil }
	activationOps.preflight = func(context.Context, int) error { return nil }
	ops := newMCPFrontGenerationAdmissionOps(f.a)
	ops.guardRoute = func(ctx context.Context, routing api.MCPFrontRoutingTargetSnapshot, prepared mcpFrontGenerationAdmission) (*api.SupervisorDaemon, error) {
		row, err := guardMCPFrontGenerationRoute(ctx, f.stateDir, routing, prepared, nil, activationOps, activateMCPFrontRoute)
		if err != nil || routing != f.source {
			return row, err
		}
		return row, f.a.WithMCPFrontRouteDaemonTargetLease(ctx, func(current api.MCPFrontRouteDaemonTarget) error {
			return api.MutateSupervisorIntentIfChanged(f.intentPath, func(intent *api.SupervisorIntentFile) (bool, error) {
				return api.EnsureBuiltinRouteDaemon(intent, f.command, current.Port)
			})
		})
	}
	err = reconcileMCPFrontGenerationAdmission(context.Background(), f.reportPath, report, ops)
	current, stateErr := f.a.MCPFrontRoutingTargetSnapshot()
	if err == nil || stateErr != nil || current != f.source {
		t.Fatalf("stale route advanced settings: current=%+v readErr=%v admissionErr=%v", current, stateErr, err)
	}
}

func TestMCPFrontExactTaskSpelling(t *testing.T) {
	ctx := context.Background()
	for _, bare := range []bool{false, true} {
		t.Run(fmt.Sprintf("bare-%v", bare), func(t *testing.T) {
			f := seedMCPFrontStagingMigration(t)
			source := api.BuildBuiltinRouteDaemon(f.command, f.source.Port)
			destination := api.BuildBuiltinRouteDaemon(f.command, f.destinationPort)
			if bare {
				source.TaskName = strings.TrimPrefix(source.TaskName, `\`)
			}
			write := func(rows ...api.SupervisorDaemon) {
				t.Helper()
				if err := api.WriteSupervisorIntent(f.intentPath, &api.SupervisorIntentFile{Version: 1, Daemons: rows}); err != nil {
					t.Fatal(err)
				}
			}
			read := func() []byte {
				t.Helper()
				data, err := os.ReadFile(f.intentPath)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			write(source)
			initial := read()
			stage, err := observeMCPFrontRouteStage(ctx, f.stateDir, f.source, f.source.Port, true)
			if err != nil || stage.before == nil || stage.before.TaskName != source.TaskName || stage.after != stage.before || stage.reconcile || !bytes.Equal(initial, read()) {
				t.Fatalf("observation changed row: %+v %v", stage, err)
			}
			binding, err := newMCPFrontRouteDescriptorBinding(stage.before, &destination, true)
			if err != nil {
				t.Fatal(err)
			}
			activation := mcpFrontRouteActivation{FromEpoch: f.source, ToEpoch: api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: f.source.Generation + 1, Port: f.destinationPort}, Descriptors: binding}
			epoch := api.MCPFrontRouteDaemonTarget(f.source)
			if err := projectMCPFrontRouteDescriptor(ctx, f.intentPath, f.a, epoch, stage.before, &destination, false, nil); err != nil {
				t.Fatal(err)
			}
			recoverSource := func() error {
				return projectMCPFrontRouteActivationSourceWithCommand(ctx, f.stateDir, f.a, activation, f.command)
			}
			otherSource := api.BuildBuiltinRouteDaemon(f.command, f.source.Port)
			if !bare {
				otherSource.TaskName = strings.TrimPrefix(otherSource.TaskName, `\`)
			}
			write(otherSource)
			replaced := read()
			if err := recoverSource(); err == nil || !bytes.Equal(replaced, read()) {
				t.Fatalf("changed source accepted: %v", err)
			}
			if err := verifyMCPFrontRouteActivationDescriptorWithCommand(f.stateDir, activation, f.source.Port, f.command); err == nil {
				t.Fatal("verified a different source spelling")
			}
			if err := projectMCPFrontRouteDescriptor(ctx, f.intentPath, f.a, epoch, stage.before, &destination, false, nil); err == nil || !bytes.Equal(replaced, read()) {
				t.Fatalf("stale source staged: %v", err)
			}
			other := destination
			other.TaskName = strings.TrimPrefix(other.TaskName, `\`)
			write(other)
			stale := read()
			if err := recoverSource(); err == nil || !bytes.Equal(stale, read()) {
				t.Fatalf("changed destination accepted: %v", err)
			}
			write(destination, other)
			duplicate := read()
			if err := recoverSource(); err == nil || !bytes.Equal(duplicate, read()) {
				t.Fatalf("duplicate accepted: %v", err)
			}
			write(destination)
			if err := recoverSource(); err != nil {
				t.Fatal(err)
			}
			if err := verifyMCPFrontRouteActivationDescriptorWithCommand(f.stateDir, activation, f.source.Port, f.command); err != nil {
				t.Fatal(err)
			}
			intent, err := api.ReadSupervisorIntent(f.intentPath)
			if err != nil || len(intent.Daemons) != 1 || intent.Daemons[0].TaskName != source.TaskName {
				t.Fatalf("wrong restored source: %+v %v", intent, err)
			}
			if err := recoverSource(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
