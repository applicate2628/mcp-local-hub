package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/gui"
)

// TestSelfRestartHandoffEnvMatchesGUI pins the CLI-local handoff env const
// equal to the gui package's canonical name so the parent (gui handler)
// and the child (this CLI startup path) never drift on the signal.
func TestSelfRestartHandoffEnvMatchesGUI(t *testing.T) {
	if selfRestartHandoffEnv != gui.SelfRestartHandoffEnv {
		t.Fatalf("env const drift: cli=%q gui=%q", selfRestartHandoffEnv, gui.SelfRestartHandoffEnv)
	}
}

func TestRestartV3ChildSelectionLeavesLegacyGateOffHandoffPathUnchanged(t *testing.T) {
	structured, err := gui.EncodeSelfRestartHandoff(gui.SelfRestartHandoff{
		Version: 1, HandoffID: "h", Generation: "g", Sequence: 1,
		OldPort: 9125, TargetPort: 19125, ParentPID: 11,
		NoncePath: filepath.Join(t.TempDir(), "gui-restart-nonce"),
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}
	for _, tc := range []struct {
		name    string
		gate    bool
		handoff string
		wantV3  bool
	}{
		{name: "normal gate off", gate: false, handoff: "", wantV3: false},
		{name: "legacy handoff gate off", gate: false, handoff: "1", wantV3: false},
		{name: "structured handoff gate off", gate: false, handoff: structured, wantV3: false},
		{name: "normal gate on", gate: true, handoff: "", wantV3: false},
		{name: "legacy handoff gate on", gate: true, handoff: "1", wantV3: false},
		{name: "structured handoff gate on", gate: true, handoff: structured, wantV3: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRestartV3ChildLaunch(tc.gate, tc.handoff); got != tc.wantV3 {
				t.Fatalf("isRestartV3ChildLaunch(%v,%q) = %v, want %v", tc.gate, tc.handoff, got, tc.wantV3)
			}
		})
	}
}

func TestConsumeSelfRestartHandoffClearsEnvironmentBeforeDispatch(t *testing.T) {
	t.Setenv(selfRestartHandoffEnv, `{"version":1}`)
	if got := consumeSelfRestartHandoff(`{"version":1}`); got != `{"version":1}` {
		t.Fatalf("consumed handoff = %q, want original JSON", got)
	}
	if got := os.Getenv(selfRestartHandoffEnv); got != "" {
		t.Fatalf("handoff environment survived consumption: %q", got)
	}
}

func TestRestartV3ChildStandbyBindUsesDedicatedBindDeadline(t *testing.T) {
	const budget = 75 * time.Millisecond
	var remaining time.Duration
	sentinel := errors.New("bind seam reached")
	_, err := bindRestartV3ChildStandby(context.Background(), budget, func(bindCtx context.Context) (net.Listener, error) {
		deadline, ok := bindCtx.Deadline()
		if !ok {
			t.Fatal("standby bind context has no deadline")
		}
		remaining = time.Until(deadline)
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("bind result = %v, want sentinel", err)
	}
	if remaining <= 0 || remaining > budget {
		t.Fatalf("standby bind budget = %v, want within (0,%v]", remaining, budget)
	}
}

// TestRestartV3ChildStandbyRetriesOnPlatformBindRefused asserts the standby
// bind retry predicate recognizes the REAL platform bind-refused errno and
// retries instead of giving up. This guards the Windows trap: WSAEADDRINUSE
// (10048) does NOT satisfy errors.Is(err, syscall.EADDRINUSE), so only
// api.IsPortBindRefusedErr classifies it — a naive errno check would surface
// the parent's not-yet-released same-port listener as a fatal bind failure and
// abort the handoff. restartV3BindRefusedTestError() supplies the true
// per-platform errno (windows.WSAEADDRINUSE / syscall.EADDRINUSE).
func TestRestartV3ChildStandbyRetriesOnPlatformBindRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve standby listener: %v", err)
	}
	defer func() { _ = ln.Close() }()
	calls := 0
	got, err := bindRestartV3ChildStandby(context.Background(), time.Second, func(context.Context) (net.Listener, error) {
		calls++
		if calls == 1 {
			return nil, restartV3BindRefusedTestError()
		}
		return ln, nil
	})
	if err != nil {
		t.Fatalf("bindRestartV3ChildStandby on platform bind-refused = %v, want retry then success", err)
	}
	if got != ln {
		t.Fatalf("bind returned %v, want the second-attempt listener", got)
	}
	if calls != 2 {
		t.Fatalf("bind attempts = %d, want 2 (retry after platform bind-refused errno)", calls)
	}
}

// TestShouldAutoLaunchBrowser pins bot #563 deep-sec F3: only the INITIAL GUI
// launch (startup == nil, browser not suppressed) opens a browser. A restart
// child (startup != nil) must NEVER open a second window — it inherits a live
// operator tab the frontend redirects — otherwise every self-restart floods a
// fresh browser app window (same family as the autostart browser-flood fix).
func TestShouldAutoLaunchBrowser(t *testing.T) {
	cases := []struct {
		name      string
		startup   *guiServerStartup
		noBrowser bool
		want      bool
	}{
		{name: "initial launch, browser enabled", startup: nil, noBrowser: false, want: true},
		{name: "initial launch, --no-browser", startup: nil, noBrowser: true, want: false},
		{name: "restart child, browser enabled", startup: &guiServerStartup{}, noBrowser: false, want: false},
		{name: "restart child, --no-browser", startup: &guiServerStartup{}, noBrowser: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldAutoLaunchBrowser(tc.startup, tc.noBrowser); got != tc.want {
				t.Fatalf("shouldAutoLaunchBrowser(startup==nil:%v, noBrowser:%v) = %v, want %v",
					tc.startup == nil, tc.noBrowser, got, tc.want)
			}
		})
	}
}

func TestRestartV3_SamePortStandbyBindWaitsForParentClose(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR", stateDir)
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold same-port listener: %v", err)
	}
	t.Cleanup(func() { _ = held.Close() })
	port := held.Addr().(*net.TCPAddr).Port

	deadlines := gui.DefaultRestartDeadlines()
	deadlines.Now = time.Now
	nonce := bytes.Repeat([]byte{0x5b}, 32)
	generation := "generation-cli-same-port-slow-bind"
	generationHash := sha256.Sum256([]byte(generation))
	noncePath := filepath.Join(stateDir, fmt.Sprintf("%s-%x", api.GUIRestartNonceFileLeaf, generationHash[:]))
	if err := api.WriteStateFileBytesAtomic(noncePath, nonce); err != nil {
		t.Fatalf("write nonce file: %v", err)
	}
	store := gui.NewHandoffMarkerStore(stateDir, deadlines)
	started, err := store.Begin(gui.HandoffBegin{
		Generation: generation, Route: gui.HandoffRouteSamePort,
		OldPort: port, NewPort: port, OldPID: os.Getppid(),
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	nonceHash := sha256.Sum256(nonce)
	if _, err := store.Reserve(started.Generation, started.Sequence, time.Now().Add(deadlines.Reservation), "sha256:"+fmt.Sprintf("%x", nonceHash[:]), os.Getpid()); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	raw, err := gui.EncodeSelfRestartHandoff(gui.SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-cli-same-port-slow-bind", Generation: started.Generation,
		Sequence: started.Sequence, OldPort: port, TargetPort: port,
		ParentPID: os.Getppid(), NoncePath: noncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boundListener := make(chan net.Listener, 1)
	done := make(chan error, 1)
	go func() {
		done <- runRestartV3ChildStartup(ctx, restartV3ChildStartupConfig{
			Handoff: raw, PID: os.Getpid(), PidportPath: filepath.Join(stateDir, gui.PidportFileLeaf),
			Port: port, Version: "same-port-slow-bind-test", Deadlines: deadlines,
			StartRuntime: func(ctx context.Context, server *gui.Server, owner *gui.GUIListenerOwner, bound net.Listener, lease gui.SingleInstanceLease, _ *gui.HandoffMarkerStore) error {
				boundListener <- bound
				ready := make(chan struct{})
				defer lease.Release()
				return server.ContinueWithGUIListener(ctx, ready, owner, bound)
			},
		})
	}()

	// Hold address-in-use beyond the old 2s Bind deadline but within the
	// same-port Quiesce+Bind window selected from the default policy.
	releaseTimer := time.NewTimer(3200 * time.Millisecond)
	select {
	case err := <-done:
		releaseTimer.Stop()
		t.Fatalf("restart child exited before parent-close window elapsed: %v", err)
	case <-releaseTimer.C:
	}
	if err := held.Close(); err != nil {
		t.Fatalf("release same-port listener: %v", err)
	}

	select {
	case listener := <-boundListener:
		if listener == nil || listener.Addr().(*net.TCPAddr).Port != port {
			t.Fatalf("bound listener = %v, want live listener on port %d", listener, port)
		}
	case err := <-done:
		t.Fatalf("restart child failed after parent listener close: %v", err)
	case <-time.After(4 * time.Second):
		t.Fatal("restart child did not bind after parent listener close")
	}
	commitDeadline := time.Now().Add(3 * time.Second)
	for {
		record, readErr := store.Read()
		if readErr != nil {
			t.Fatalf("Read committed marker: %v", readErr)
		}
		if record != nil && record.Phase == gui.HandoffPhaseCommitted {
			break
		}
		if time.Now().After(commitDeadline) {
			t.Fatalf("same-port child did not commit after binding; record=%+v", record)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runRestartV3ChildStartup: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart child startup did not stop after cancellation")
	}
}

type phaseGCLIListener struct{}

func (phaseGCLIListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (phaseGCLIListener) Close() error              { return nil }
func (phaseGCLIListener) Addr() net.Addr            { return phaseGCLIAddr{} }

type phaseGCLIAddr struct{}

func (phaseGCLIAddr) Network() string { return "tcp" }
func (phaseGCLIAddr) String() string  { return "127.0.0.1:9125" }

type phaseGCLIChild struct{}

func (phaseGCLIChild) PID() int                                     { return 4260 }
func (phaseGCLIChild) TerminateBeforeRelease(context.Context) error { return nil }
func (phaseGCLIChild) DetachAtRelease() error                       { return nil }

func unexpectedRestartExitReleaseFailure(t *testing.T) func(error) error {
	return func(err error) error {
		t.Errorf("unexpected GUI restart lease release failure: %v", err)
		return nil
	}
}

type phaseGCLILease struct{ releases int }

func (l *phaseGCLILease) Release() { l.releases++ }

func (l *phaseGCLILease) ReleaseErr() error { l.releases++; return nil }

type phaseGSupervisorStopper struct{ stops, quiesces int }

func (s *phaseGSupervisorStopper) Stop(context.Context, int) error {
	s.stops++
	return nil
}

func (s *phaseGSupervisorStopper) Quiesce(context.Context) error {
	s.quiesces++
	return nil
}

func TestRestartV3_SuccessfulHandoffExitSkipsManagerStop(t *testing.T) {
	var exitRequested atomic.Bool
	exits := 0
	exit := selfRestartProcessExitBoundary(&exitRequested, func() { exits++ })
	exit()
	manager := &phaseGSupervisorStopper{}
	if err := stopSupervisorManagerUnlessSelfRestart(context.Background(), manager, &exitRequested); err != nil {
		t.Fatalf("stopSupervisorManagerUnlessSelfRestart: %v", err)
	}
	if exits != 1 || !exitRequested.Load() || manager.stops != 0 || manager.quiesces != 1 {
		t.Fatalf("exits=%d requested=%t manager stops=%d quiesces=%d, want 1/true/0/1", exits, exitRequested.Load(), manager.stops, manager.quiesces)
	}
}

func TestRestartV3_CLIReceiverKeepsActivatedRuntimeOnMarkerFault(t *testing.T) {
	markerErr := errors.New("marker settlement unconfirmed")
	runtimeErr := errors.New("GUI runtime stopped")
	for _, tc := range []struct {
		name                 string
		runErr               error
		runtimeErr           error
		cancelContext        bool
		wantCancelBeforeWait bool
	}{
		{name: "marker fault waits for actual runtime error", runtimeErr: runtimeErr},
		{name: "protocol failure cancels and receives runtime", runErr: markerErr, runtimeErr: runtimeErr, wantCancelBeforeWait: true},
		{name: "requested shutdown preserves the normal command result", runtimeErr: context.Canceled, cancelContext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelContext {
				cancel()
			}
			completion := &guiRunCompletion{done: make(chan struct{}), err: tc.runtimeErr}
			close(completion.done)
			cancellations := 0
			result := gui.RestartChildResult{Activated: true, CommitErr: markerErr}
			got := receiveRestartV3ChildRuntime(ctx, result, tc.runErr, func() { cancellations++ }, completion)
			if tc.cancelContext {
				if got != nil {
					t.Fatalf("requested shutdown returned %v", got)
				}
			} else if !errors.Is(got, runtimeErr) || errors.Is(got, markerErr) != (tc.runErr != nil) {
				t.Fatalf("receiver error=%v, protocol=%v runtime=%v", got, tc.runErr, tc.runtimeErr)
			}
			wantCancellations := 1 // Deferred ownership cleanup after receiving runtime completion.
			if tc.wantCancelBeforeWait {
				wantCancellations++
			}
			if cancellations != wantCancellations {
				t.Fatalf("runtime cancellation calls=%d, want %d", cancellations, wantCancellations)
			}
		})
	}
}

type phaseGLegacyCLILease struct{ releases int }

func (l *phaseGLegacyCLILease) Release() { l.releases++ }

type phaseGObservedCLILease struct {
	phaseGLegacyCLILease
	calls int
	err   error
}

func (l *phaseGObservedCLILease) ReleaseErr() error {
	l.calls++
	return l.err
}

func TestRestartV3_ParentCompositionRequiresObservedReleaseAndCachesFailure(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	runtime := restartV3ParentRuntime{
		SettingsGet: func(string) (string, error) { return "", nil },
		Spawn: func([]string, gui.SelfRestartHandoff) (gui.RestartParentChild, error) {
			return nil, errors.New("unexpected spawn")
		},
		Confirm: func(context.Context, int, []byte, gui.AuthenticatedReadinessIdentity) error { return nil },
		Exit:    func() { t.Error("unexpected clean exit") }, ReportReleaseFailure: unexpectedRestartExitReleaseFailure(t), ExitReleaseFailure: func() {},
	}
	build := func(lease *releaseOnceLease) (gui.RestartCoordinatorDependencies, error) {
		return buildRestartV3ParentDependencies(t.Context(), newGuiCmdReal(), lease,
			filepath.Join(stateDir, gui.PidportFileLeaf), func() int { return 9125 }, nil, runtime)
	}
	legacy := &phaseGLegacyCLILease{}
	if _, err := build(&releaseOnceLease{lease: legacy}); err == nil || legacy.releases != 0 {
		t.Fatalf("legacy lease admission error=%v release attempts=%d", err, legacy.releases)
	}
	releaseErr := errors.New("synthetic release observation")
	observed := &phaseGObservedCLILease{err: releaseErr}
	lease := &releaseOnceLease{lease: observed}
	deps, err := build(lease)
	if err != nil {
		t.Fatal(err)
	}
	if deps.Lease != lease {
		t.Fatal("coordinator did not retain the acquisition-bound release wrapper")
	}
	for i := 0; i < 2; i++ {
		if err := deps.Lease.ReleaseErr(); !errors.Is(err, releaseErr) {
			t.Fatalf("caller %d observed %v, want %v", i, err, releaseErr)
		}
	}
	if observed.calls != 1 || observed.releases != 0 {
		t.Fatalf("observed releases=%d legacy releases=%d", observed.calls, observed.releases)
	}
}

func TestRestartV3_ParentCompositionUsesParserAwareArgvAndRetainedLease(t *testing.T) {
	lease := &releaseOnceLease{lease: &phaseGCLILease{}}
	stateDir := apitest.HardenedTempDir(t)
	store := gui.NewHandoffMarkerStore(stateDir, gui.DefaultRestartDeadlines())
	settled := store.DeferBeginUntilChildSettled()
	var spawnedArgv []string
	var spawnedHandoff gui.SelfRestartHandoff
	runtime := restartV3ParentRuntime{
		markerStore: store,
		SettingsGet: func(string) (string, error) { return "19125", nil },
		Spawn: func(argv []string, handoff gui.SelfRestartHandoff) (gui.RestartParentChild, error) {
			spawnedArgv = append([]string(nil), argv...)
			spawnedHandoff = handoff
			return phaseGCLIChild{}, nil
		},
		Confirm:              func(context.Context, int, []byte, gui.AuthenticatedReadinessIdentity) error { return nil },
		ReportReleaseFailure: unexpectedRestartExitReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	}
	deps, err := buildRestartV3ParentDependencies(
		context.Background(), newGuiCmdReal(), lease,
		filepath.Join(stateDir, gui.PidportFileLeaf),
		func() int { return 9125 },
		[]string{"gui", "--port", "9125", "--no-tray"}, runtime,
	)
	if err != nil {
		t.Fatalf("buildRestartV3ParentDependencies: %v", err)
	}
	if deps.Lease != lease || deps.MarkerStore != store {
		t.Fatal("coordinator did not retain the CLI-owned lease and marker store")
	}
	begin := gui.HandoffBegin{Generation: "synthetic-next-handoff", Route: gui.HandoffRoutePortChange,
		OldPort: 9125, NewPort: 19125, OldPID: os.Getpid()}
	if record, err := deps.MarkerStore.Begin(begin); record != nil || err == nil {
		t.Fatalf("new restart during inherited settlement: record=%+v error=%v", record, err)
	}
	if record, err := store.Read(); record != nil || err != nil {
		t.Fatalf("blocked begin changed marker: record=%+v error=%v", record, err)
	}
	settled()
	if _, err := deps.MarkerStore.Begin(begin); err != nil {
		t.Fatalf("begin after child settlement: %v", err)
	}
	targetPort, err := deps.TargetPort(9125)
	if err != nil || targetPort != 19125 {
		t.Fatalf("TargetPort = %d, %v; want 19125", targetPort, err)
	}
	handoff := gui.SelfRestartHandoff{Version: 1, HandoffID: "h", Generation: "g", Sequence: 1, OldPort: 9125, TargetPort: 19125, ParentPID: os.Getpid(), NoncePath: filepath.Join(t.TempDir(), "nonce")}
	if _, err := deps.Spawn(handoff); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if want := []string{"gui", "--no-tray"}; !reflect.DeepEqual(spawnedArgv, want) {
		t.Fatalf("spawn argv = %q, want parser-rebuilt %q", spawnedArgv, want)
	}
	if spawnedHandoff != handoff {
		t.Fatalf("spawn handoff = %+v, want %+v", spawnedHandoff, handoff)
	}
}

// TestRestartV3_ParentCompositionPrivilegedActualPortRefused asserts the
// coordinator-level defense for bot #563: the restart TargetPort resolver
// refuses any actual port outside [1024,65535] (validPersistedGUIPort), so the
// handoff never forms for a privileged port and Spawn is unreachable. Privileged
// ports are refused at the front door too (validateExplicitGUIPortFlag, unit-
// tested in gui_port_test.go); this is the belt-and-suspenders refusal at the
// restart seam. It replaces an earlier test that stubbed Spawn and asserted
// `--port 80` "reached spawn" — that stub bypassed validateSelfRestartHandoff
// (the real [1024,65535] handoff gate), so it proved nothing about production.
func TestRestartV3_ParentCompositionPrivilegedActualPortRefused(t *testing.T) {
	cmd := newGuiCmdReal()
	lease := &releaseOnceLease{lease: &phaseGCLILease{}}
	runtime := restartV3ParentRuntime{
		SettingsGet: func(string) (string, error) { return "", nil },
		Spawn: func([]string, gui.SelfRestartHandoff) (gui.RestartParentChild, error) {
			t.Fatal("Spawn must be unreachable for a refused privileged actual port")
			return phaseGCLIChild{}, nil
		},
		Confirm:              func(context.Context, int, []byte, gui.AuthenticatedReadinessIdentity) error { return nil },
		ReportReleaseFailure: unexpectedRestartExitReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	}
	deps, err := buildRestartV3ParentDependencies(
		context.Background(), cmd, lease,
		filepath.Join(apitest.HardenedTempDir(t), gui.PidportFileLeaf),
		func() int { return 9125 },
		[]string{"gui", "--no-tray"}, runtime,
	)
	if err != nil {
		t.Fatalf("buildRestartV3ParentDependencies: %v", err)
	}
	// Privileged (<1024) and out-of-range actual ports are refused; the handoff
	// never forms, so Spawn (asserted fatal above) is never reached.
	for _, refused := range []int{0, 22, 80, 443, 1023, 65536} {
		if _, err := deps.TargetPort(refused); err == nil {
			t.Errorf("TargetPort(%d) succeeded, want refusal for a port outside [1024,65535]", refused)
		}
	}
	// A valid loopback port resolves to itself (same-port restart) when no
	// distinct persisted port is configured.
	for _, ok := range []int{1024, 9125, 65535} {
		got, err := deps.TargetPort(ok)
		if err != nil || got != ok {
			t.Fatalf("TargetPort(%d) = %d, %v; want %d, nil", ok, got, err, ok)
		}
	}
}

func setupCLIChildRestart(t *testing.T) (string, int, gui.RestartDeadlines, *gui.HandoffMarkerStore, string) {
	t.Helper()
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR", stateDir)
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve test port: %v", err)
	}
	targetPort := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	now := time.Now().UTC()
	deadlines := gui.DefaultRestartDeadlines()
	deadlines.Now = time.Now
	nonce := bytes.Repeat([]byte{0x39}, 32)
	generation := "generation-cli-f"
	generationHash := sha256.Sum256([]byte(generation))
	noncePath := filepath.Join(stateDir, fmt.Sprintf("%s-%x", api.GUIRestartNonceFileLeaf, generationHash[:]))
	if err := api.WriteStateFileBytesAtomic(noncePath, nonce); err != nil {
		t.Fatalf("write nonce file: %v", err)
	}
	store := gui.NewHandoffMarkerStore(stateDir, deadlines)
	started, err := store.Begin(gui.HandoffBegin{
		Generation: generation, Route: gui.HandoffRoutePortChange,
		OldPort: 9125, NewPort: targetPort, OldPID: os.Getppid(),
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	nonceHash := sha256.Sum256(nonce)
	if _, err := store.Reserve(started.Generation, started.Sequence, now.Add(deadlines.Reservation), "sha256:"+fmt.Sprintf("%x", nonceHash[:]), os.Getpid()); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	raw, err := gui.EncodeSelfRestartHandoff(gui.SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-cli-f", Generation: started.Generation,
		Sequence: started.Sequence, OldPort: 9125, TargetPort: targetPort,
		ParentPID: os.Getppid(), NoncePath: noncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}

	return stateDir, targetPort, deadlines, store, raw
}

func TestRestartV3_ChildStartupUsesStandbyContinuationAndCommits(t *testing.T) {
	stateDir, targetPort, deadlines, store, raw := setupCLIChildRestart(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runRestartV3ChildStartup(ctx, restartV3ChildStartupConfig{
			Handoff: raw, PID: os.Getpid(), PidportPath: filepath.Join(stateDir, "gui.pidport"),
			Port: targetPort, Version: "phase-f-test", Deadlines: deadlines,
			StartRuntime: func(ctx context.Context, server *gui.Server, owner *gui.GUIListenerOwner, bound net.Listener, lease gui.SingleInstanceLease, _ *gui.HandoffMarkerStore) error {
				ready := make(chan struct{})
				defer lease.Release()
				return server.ContinueWithGUIListener(ctx, ready, owner, bound)
			},
		})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		record, readErr := store.Read()
		if readErr != nil {
			cancel()
			t.Fatalf("Read committed marker: %v", readErr)
		}
		if record != nil && record.Phase == gui.HandoffPhaseCommitted {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("child did not commit before deadline; record=%+v", record)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runRestartV3ChildStartup: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart child startup did not stop after cancellation")
	}
}

func TestRestartV3_ActivationFailureDoesNotReleaseUnsettledRuntimeLease(t *testing.T) {
	for _, tc := range []struct {
		name        string
		breakRecord bool
		wantUnheld  bool
	}{
		{name: "terminal record settled", wantUnheld: true},
		{name: "terminal record refused", breakRecord: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, targetPort, deadlines, _, raw := setupCLIChildRestart(t)
			disableRestartV3ForGUICompletionTest(t)
			pidportPath := filepath.Join(stateDir, "gui.pidport")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := newGuiCmdReal()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)

			var runtimeLease gui.SingleInstanceLease
			defer func() {
				if runtimeLease != nil {
					runtimeLease.Release() // Settle test-owned resources after the lock probe.
				}
			}()
			err := runRestartV3ChildStartup(ctx, restartV3ChildStartupConfig{
				Handoff: raw, PID: os.Getpid(), PidportPath: pidportPath,
				Port: targetPort, Version: "phase-f-test", Deadlines: deadlines,
				StartRuntime: func(runtimeCtx context.Context, server *gui.Server, owner *gui.GUIListenerOwner, _ net.Listener, lease gui.SingleInstanceLease, _ *gui.HandoffMarkerStore) error {
					runtimeLease = lease
					if tc.breakRecord {
						if err := os.WriteFile(pidportPath, []byte("{"), 0600); err != nil {
							return fmt.Errorf("inject malformed owner record: %w", err)
						}
					}
					// A missing bound listener stops the runtime before activation.
					return startGuiServerWithStartup(cmd, runtimeCtx, cancel, lease, targetPort, true, true, false, false, pidportPath,
						&guiServerStartup{server: server, listenerOwner: owner})
				},
			})
			if err == nil || !strings.Contains(err.Error(), "continue GUI server: nil bound listener") {
				t.Fatalf("activation error = %v; want rejected listener", err)
			}
			if got := strings.Contains(err.Error(), "settle GUI owner record before flock release"); got != tc.breakRecord {
				t.Errorf("activation error = %v; terminal record failure = %t, want %t", err, got, tc.breakRecord)
			}
			unheld, err := gui.ProbeSingleInstanceLockUnheld(pidportPath)
			if err != nil || unheld != tc.wantUnheld {
				t.Errorf("GUI flock probe = %t, %v; want unheld=%t", unheld, err, tc.wantUnheld)
			}
		})
	}
}

func TestRestartV3_ActivatedChildAcceptsSecondRestart(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR", stateDir)
	t.Setenv("MCPHUB_GUI_RESTART_V3", "1")

	firstProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve child target port: %v", err)
	}
	secondProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = firstProbe.Close()
		t.Fatalf("reserve second restart target port: %v", err)
	}
	childPort := firstProbe.Addr().(*net.TCPAddr).Port
	secondTargetPort := secondProbe.Addr().(*net.TCPAddr).Port
	_ = firstProbe.Close()
	_ = secondProbe.Close()

	now := time.Now().UTC()
	deadlines := gui.DefaultRestartDeadlines()
	deadlines.Now = time.Now
	nonce := bytes.Repeat([]byte{0x4a}, 32)
	generation := "generation-cli-child-second-restart"
	generationHash := sha256.Sum256([]byte(generation))
	noncePath := filepath.Join(stateDir, fmt.Sprintf("%s-%x", api.GUIRestartNonceFileLeaf, generationHash[:]))
	if err := api.WriteStateFileBytesAtomic(noncePath, nonce); err != nil {
		t.Fatalf("write nonce file: %v", err)
	}
	store := gui.NewHandoffMarkerStore(stateDir, deadlines)
	started, err := store.Begin(gui.HandoffBegin{
		Generation: generation, Route: gui.HandoffRoutePortChange,
		OldPort: 9125, NewPort: childPort, OldPID: os.Getppid(),
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	nonceHash := sha256.Sum256(nonce)
	if _, err := store.Reserve(started.Generation, started.Sequence, now.Add(deadlines.Reservation), "sha256:"+fmt.Sprintf("%x", nonceHash[:]), os.Getpid()); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	raw, err := gui.EncodeSelfRestartHandoff(gui.SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-cli-child-second-restart", Generation: started.Generation,
		Sequence: started.Sequence, OldPort: 9125, TargetPort: childPort,
		ParentPID: os.Getppid(), NoncePath: noncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	childServer := make(chan *gui.Server, 1)
	confirmStarted := make(chan struct{}, 1)
	finishConfirm := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- runRestartV3ChildStartup(ctx, restartV3ChildStartupConfig{
			Handoff: raw, PID: os.Getpid(), PidportPath: filepath.Join(stateDir, "gui.pidport"),
			Port: childPort, Version: "phase-j-child-second-restart-test", Deadlines: deadlines,
			StartRuntime: func(runtimeCtx context.Context, server *gui.Server, owner *gui.GUIListenerOwner, bound net.Listener, lease gui.SingleInstanceLease, store *gui.HandoffMarkerStore) error {
				if owner != server.GUIListenerOwner() {
					return errors.New("activated child listener owner differs from server restart owner")
				}
				ownedLease, ok := lease.(*releaseOnceLease)
				if !ok {
					ownedLease = &releaseOnceLease{lease: lease}
				}
				defer ownedLease.Release()
				composed, err := composeGuiServerRestartV3(
					runtimeCtx,
					newGuiCmdReal(),
					ownedLease,
					childPort,
					filepath.Join(stateDir, "gui.pidport"),
					&guiServerStartup{server: server, listenerOwner: owner, bound: bound, markerStore: store},
					[]string{"gui"},
					restartV3ParentRuntime{
						SettingsGet: func(string) (string, error) { return strconv.Itoa(secondTargetPort), nil },
						Spawn:       func([]string, gui.SelfRestartHandoff) (gui.RestartParentChild, error) { return phaseGCLIChild{}, nil },
						Confirm: func(confirmCtx context.Context, _ int, _ []byte, _ gui.AuthenticatedReadinessIdentity) error {
							select {
							case confirmStarted <- struct{}{}:
							default:
							}
							select {
							case <-finishConfirm:
								return errors.New("test releases second restart confirmation for rollback")
							case <-confirmCtx.Done():
								return confirmCtx.Err()
							}
						},
						ReportReleaseFailure: unexpectedRestartExitReleaseFailure(t),
						ExitReleaseFailure:   func() {},
						Exit:                 func() {},
					},
				)
				if err != nil {
					return err
				}
				childServer <- composed
				ready := make(chan struct{})
				return composed.ContinueWithGUIListener(runtimeCtx, ready, owner, bound)
			},
		})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		record, readErr := store.Read()
		if readErr != nil {
			t.Fatalf("Read committed marker: %v", readErr)
		}
		if record != nil && record.Phase == gui.HandoffPhaseCommitted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child did not commit before deadline; record=%+v", record)
		}
		time.Sleep(10 * time.Millisecond)
	}

	var server *gui.Server
	select {
	case server = <-childServer:
	case err := <-done:
		t.Fatalf("child runtime stopped before second restart request: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("activated child server was not published")
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/gui/restart", childPort), nil)
	req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", childPort))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusAccepted {
		t.Fatalf("second restart status = %d body=%s, want 202 without nil-coordinator spawn_error", response.Code, response.Body.String())
	}
	select {
	case <-confirmStarted:
	case <-time.After(time.Second):
		t.Fatal("second restart coordinator did not begin standby confirmation")
	}

	close(finishConfirm)
	waitForHandoffMarkerClear(t, store, 3*time.Second)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runRestartV3ChildStartup: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart child startup did not stop after cancellation")
	}
}

func waitForHandoffMarkerClear(t *testing.T, store *gui.HandoffMarkerStore, timeout time.Duration) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	var lastMarker *gui.HandoffMarkerRecord
	for {
		marker, err := store.Read()
		if err != nil {
			t.Fatalf("Read marker while waiting for second restart cleanup: %v", err)
		}
		if marker == nil {
			return
		}
		lastMarker = marker
		select {
		case <-deadline.C:
			t.Fatalf("second restart coordinator did not clear marker before test cleanup; marker=%+v", lastMarker)
		case <-poll.C:
		}
	}
}

// TestAcquireHandoff_NoEnvSingleShot: without the handoff env, a busy lock
// returns ErrSingleInstanceBusy IMMEDIATELY (no retry) — identical to the
// prior direct AcquireSingleInstanceAt call. We hold the lock for the
// whole test, so a retrying acquire would block; a single-shot returns at
// once.
func TestAcquireHandoff_NoEnvSingleShot(t *testing.T) {
	t.Setenv(selfRestartHandoffEnv, "") // ensure not set
	pidport := filepath.Join(apitest.HardenedTempDir(t), "gui.pidport")

	held, err := gui.AcquireSingleInstanceAt(pidport, 1)
	if err != nil {
		t.Fatalf("seed lock: %v", err)
	}
	defer held.Release()

	start := time.Now()
	lock, err := acquireSingleInstanceWithHandoff(context.Background(), pidport, 1)
	elapsed := time.Since(start)
	if lock != nil {
		lock.Release()
		t.Fatalf("expected busy, got a lock")
	}
	if !errors.Is(err, gui.ErrSingleInstanceBusy) {
		t.Fatalf("err = %v, want ErrSingleInstanceBusy", err)
	}
	// Single-shot must be near-instant; a generous ceiling rules out an
	// accidental retry loop.
	if elapsed > 2*time.Second {
		t.Fatalf("single-shot acquire took %v, want near-instant (retry loop leaked?)", elapsed)
	}
}

// TestAcquireHandoff_OrdinaryEntrantHonorsRestartV3Reservation ensures a
// normal GUI launch cannot steal the flock after a restarting parent releases
// it for its designated child. The ordinary path has no child nonce, so a
// fresh reserved marker must reject it and leave the flock available.
func TestAcquireHandoff_OrdinaryEntrantHonorsRestartV3Reservation(t *testing.T) {
	// Force the RestartV3 gate ON so the reservation-aware path is exercised
	// even when the test process starts with MCPHUB_GUI_RESTART_V3=0 — otherwise
	// the legacy no-options acquire takes the free flock and this test fails
	// (bot #568 P2). Mirrors the gate-on idiom used by the other handoff tests.
	t.Setenv("MCPHUB_GUI_RESTART_V3", "1")
	stateDir := apitest.HardenedTempDir(t)
	pidport := filepath.Join(stateDir, gui.PidportFileLeaf)
	deadlines := gui.DefaultRestartDeadlines()
	store := gui.NewHandoffMarkerStore(stateDir, deadlines)

	started, err := store.Begin(gui.HandoffBegin{
		Generation: "ordinary-entrant-reservation",
		Route:      gui.HandoffRouteSamePort,
		OldPort:    9125,
		NewPort:    9125,
		OldPID:     100,
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.Reserve(
		started.Generation,
		started.Sequence,
		time.Now().Add(deadlines.Reservation),
		"designated-child-hash",
		101,
	); err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	lock, err := acquireSingleInstanceWithHandoff(context.Background(), pidport, 9125)
	if lock != nil {
		lock.Release()
		t.Fatal("ordinary entrant acquired a fresh reserved GUI flock")
	}
	if !errors.Is(err, gui.ErrHandoffReserved) {
		t.Fatalf("ordinary entrant error = %v, want ErrHandoffReserved", err)
	}

	lease, err := gui.AcquireSingleInstanceAt(pidport, 9125)
	if err != nil {
		t.Fatalf("reservation rejection left flock unavailable: %v", err)
	}
	lease.Release()
}

// TestAcquireHandoff_EnvRetriesUntilRelease: with the handoff env set, a
// busy lock is RETRIED; once the holder releases (mid-flight, simulating
// the outgoing parent's exit) the child acquires it. Uses a short test
// deadline so the test is fast.
func TestAcquireHandoff_EnvRetriesUntilRelease(t *testing.T) {
	t.Setenv(selfRestartHandoffEnv, "1")

	// Shrink the handoff window for the test, restore after.
	origDeadline := selfRestartHandoffAcquireDeadline
	origBackoff := selfRestartHandoffAcquireBackoff
	selfRestartHandoffAcquireDeadline = 3 * time.Second
	selfRestartHandoffAcquireBackoff = 20 * time.Millisecond
	t.Cleanup(func() {
		selfRestartHandoffAcquireDeadline = origDeadline
		selfRestartHandoffAcquireBackoff = origBackoff
	})

	pidport := filepath.Join(apitest.HardenedTempDir(t), "gui.pidport")
	held, err := gui.AcquireSingleInstanceAt(pidport, 1)
	if err != nil {
		t.Fatalf("seed lock: %v", err)
	}

	// Release the held lock shortly after the acquire starts polling,
	// simulating the parent exiting and the OS releasing the flock.
	go func() {
		time.Sleep(150 * time.Millisecond)
		held.Release()
	}()

	lock, err := acquireSingleInstanceWithHandoff(context.Background(), pidport, 1)
	if err != nil {
		t.Fatalf("handoff acquire = %v, want success after release", err)
	}
	if lock == nil {
		t.Fatalf("nil lock on success")
	}
	lock.Release()
}

// TestAcquireHandoff_EnvDeadlineExpires: with the handoff env set but the
// holder NEVER releasing, the retry loop gives up at the deadline and
// returns the busy error so the normal handshake/--force flow still runs
// for a genuinely-occupied lock.
func TestAcquireHandoff_EnvDeadlineExpires(t *testing.T) {
	t.Setenv(selfRestartHandoffEnv, "1")

	origDeadline := selfRestartHandoffAcquireDeadline
	origBackoff := selfRestartHandoffAcquireBackoff
	selfRestartHandoffAcquireDeadline = 200 * time.Millisecond
	selfRestartHandoffAcquireBackoff = 20 * time.Millisecond
	t.Cleanup(func() {
		selfRestartHandoffAcquireDeadline = origDeadline
		selfRestartHandoffAcquireBackoff = origBackoff
	})

	pidport := filepath.Join(apitest.HardenedTempDir(t), "gui.pidport")
	held, err := gui.AcquireSingleInstanceAt(pidport, 1)
	if err != nil {
		t.Fatalf("seed lock: %v", err)
	}
	defer held.Release()

	lock, err := acquireSingleInstanceWithHandoff(context.Background(), pidport, 1)
	if lock != nil {
		lock.Release()
		t.Fatalf("expected deadline-expiry busy, got a lock")
	}
	if !errors.Is(err, gui.ErrSingleInstanceBusy) {
		t.Fatalf("err = %v, want ErrSingleInstanceBusy", err)
	}
}
