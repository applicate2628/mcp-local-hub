//go:build windows

package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
)

type nativeProjectProxyProbeKey struct{}

type nativeProjectProxyFixture struct {
	*nativeReadyProjectFixture
	state, nonce string
	route        *routeAggregateSupervisor
	accepted     *atomic.Int32
	accounting   <-chan *automaticCreatorTicket
	handlerDone  <-chan struct{}
}

func newNativeProjectProxyFixture(t *testing.T, observePostBind bool) *nativeProjectProxyFixture {
	t.Helper()
	return newNativeProjectProxyFixtureWithTools(t, observePostBind, "", "")
}

func newNativeProjectProxyFixtureWithTools(t *testing.T, observePostBind bool, goExe, gopls string) *nativeProjectProxyFixture {
	t.Helper()
	nonce := rand.Text()
	f := newNativeReadyProjectFixtureWithCommand(t, func(regular *automaticReservationFixture, state string) string {
		t.Helper()
		if regular.registryPath != filepath.Join(state, "workspaces.yaml") {
			t.Fatal("proxy registry is not directly inside the fixture Supervisor state")
		}
		profile := apitest.HardenedDir(t, filepath.Join(state, cliProjectProxyProfile))
		apitest.HardenedDir(t, filepath.Join(profile, "mcp-local-hub"))
		t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
		t.Setenv("LOCALAPPDATA", profile)
		t.Setenv("APPDATA", profile)
		// Discovery-only tests leave the child's executable search path empty.
		childBin := apitest.HardenedDir(t, filepath.Join(profile, "empty-path"))
		if goExe != "" {
			setupOrdinaryRuntimeFixtureEnvironment(t, state, goExe)
			t.Setenv("GOMODCACHE", filepath.Join(profile, "go-modules"))
			for _, tool := range []string{goExe, gopls} {
				copyNativeProjectProxyExecutable(t, childBin, tool)
			}
			if err := os.WriteFile(filepath.Join(state, "a", "go.mod"), []byte("module "+nativeAutomaticProxyModule+"\n\ngo 1.22\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "a", "fixture.go"), []byte("package fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv(cliProjectProxyChildEnv, nonce)
		if err := api.WriteStateFileBytesAtomic(filepath.Join(state, cliProjectProxyMarker), []byte(nonce)); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil || !filepath.IsAbs(exe) {
			t.Fatal("fixture needs its absolute Go test executable")
		}
		return filepath.Clean(exe)
	})
	state := filepath.Dir(f.intentPath)
	address := api.SupervisorIPCAddress(state)
	if os.Getenv("MCPHUB_STATE_DIR_OVERRIDE") != state || !strings.HasPrefix(address, `\\.\pipe\mcphub-supervisor-test-`) {
		t.Fatal("refusing to bind a non-fixture Supervisor pipe")
	}
	owner := f.lock.Owner()
	observed, err := api.ReadSupervisorLockOwner(filepath.Join(state, "supervisor.lock"))
	if err != nil || observed != owner {
		t.Fatal("fixture Supervisor lock owner does not match the original")
	}
	routeCtx := f.ctx
	var handlerDone <-chan struct{}
	var handlerFinished func(net.Conn)
	if observePostBind {
		routeCtx = context.WithValue(routeCtx, nativeProjectProxyProbeKey{}, true)
		done := make(chan struct{})
		finish := sync.OnceFunc(func() { close(done) })
		handlerDone, handlerFinished = done, func(net.Conn) { finish() }
	}
	route, err := newRouteAggregateSupervisor(routeCtx, state, owner)
	if err != nil || !samePath(route.launch.Peer.ImagePath, f.command) {
		t.Fatal("fixture Supervisor and child executable identities do not match")
	}
	f.records.routeAggregate = route
	listener, err := NewSupervisorIPCListener(address, owner)
	if err != nil {
		t.Fatal(err)
	}
	session := newIPCSession(listener, nil)
	session.acceptDone = make(chan struct{})
	t.Cleanup(session.stop)
	var ready, loaded atomic.Bool
	ready.Store(true)
	loaded.Store(true)
	var accepted atomic.Int32
	c := f.controller
	var automatic *automaticProjectDemandRuntime
	if goExe != "" {
		project := f.projects[0]
		automatic = &automaticProjectDemandRuntime{
			registry: f.registry, resolver: f.resolver, command: f.command,
			starter: func(ctx context.Context, descriptor api.SupervisorDaemon, operation *daemonCreatorOperation) error {
				if !isNativeAutomaticCreatorFixtureCommand(f.command, descriptor) || descriptor.Workspace != project.Directory ||
					canonicalSupervisorTaskName(descriptor.TaskName) != canonicalSupervisorTaskName(f.task(0)) {
					return errors.New("automatic launch was outside the proxy fixture")
				}
				if f.starts.Add(1) > 1 {
					return errors.New("proxy fixture admitted a second launch")
				}
				return f.prepared(ctx, descriptor, operation)
			},
		}
	}
	go func() {
		defer close(session.acceptDone)
		acceptIPCConnectionsWithSession(listener, ipcDispatchDeps{
			stateDir: state, supervisorLock: f.lock, daemonCreators: f.records, events: c.events, runtimeTracker: c.tracker,
			controllerProvider: func() *supervisorController { return c }, reconcileReady: &ready, intentFilesLoaded: &loaded,
			automaticProjectDemand: automatic,
			afterAccept: func(conn net.Conn, err error) {
				if conn != nil && err == nil {
					accepted.Add(1)
				}
			},
			beforeHandlerDone: handlerFinished,
		}, session)
	}()

	accounting := make(chan *automaticCreatorTicket, 1)
	task := canonicalSupervisorTaskName(f.task(0))
	c.eventLoop.RegisterHandler(func(e api.LoopEvent) {
		if e.Kind == evAutomaticCreatorFinish && e.TaskName == task {
			if call, ok := e.Body[automaticCreatorLoopBodyKey].(*automaticCreatorLoopRequest); ok {
				accounting <- call.ticket
			}
		}
	})
	return &nativeProjectProxyFixture{
		nativeReadyProjectFixture: f, state: state, nonce: nonce, route: route, accepted: &accepted,
		accounting: accounting, handlerDone: handlerDone,
	}
}

func TestProjectCreatorProxyNativeBootstrapAndScopedTools(t *testing.T) {
	proxy := newNativeProjectProxyFixture(t, false)
	f := proxy.nativeReadyProjectFixture
	c := f.controller
	state, nonce, route, accepted, accounting := proxy.state, proxy.nonce, proxy.route, proxy.accepted, proxy.accounting
	project := f.projects[0]
	firstCtx, cancelFirst := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
	defer cancelFirst()
	opened := f.begin(firstCtx, project, f.start)

	var ticket *automaticCreatorTicket
	select {
	case ticket = <-accounting:
	case result := <-opened:
		t.Fatalf("opening ended before the native bootstrap: %v", result.err)
	case <-firstCtx.Done():
		t.Fatal("fixture creator did not reach FIFO accounting")
	}
	if ticket == nil || ticket.operation == nil {
		t.Fatal("fixture creator did not retain its original ticket")
	}
	receiveAutomaticReservation(t, ticket.accounted)
	f.records.mu.Lock()
	original := ticket.operation
	jobOwner, rootPID, rootBirth := original.owner, original.pid, original.startedAt
	owned := len(f.records.operations) == 1 && f.records.operations[0] == original &&
		jobOwner != nil && rootPID > 0 && !rootBirth.IsZero() && original.generation > 0 && original.terminal == nil
	f.records.mu.Unlock()
	if !owned || accepted.Load() != 0 {
		t.Fatal("copied-locator probe requires an original live child that has yet to connect")
	}
	awaitNativeProxyFixtureEntry(t, firstCtx, state, nonce, rootPID)
	copied := api.ProjectProxyLaunchV1{Supervisor: route.launch, TaskName: ticket.descriptor.TaskName, CreatorID: original.id}
	copyCtx, cancelCopy := context.WithTimeout(f.ctx, api.SupervisorAggregateStatusTimeout)
	var copiedBind bool
	copyErr := api.BootstrapProjectProxy(copyCtx, copied, func(api.ProjectProxyBootstrapV1) error {
		copiedBind = true
		return errors.New("fixture parent must never receive bind authority")
	})
	copyDeadlineErr := copyCtx.Err()
	cancelCopy()
	if copyErr == nil || copyDeadlineErr != nil || copiedBind || accepted.Load() != 1 {
		t.Fatal("the original Supervisor pipe did not refuse the copied locator before bind")
	}
	requireOtherProjectProxyCallerRefused(t, f.ctx, copied)
	if accepted.Load() != 2 {
		t.Fatal("the other process did not exercise exactly one fixture pipe connection")
	}
	identityCtx, cancelIdentity := context.WithTimeout(f.ctx, api.SupervisorAggregateStatusTimeout)
	identity, identityErr := jobOwner.ObserveCreatorIdentity(identityCtx)
	cancelIdentity()
	exact := identity.Snapshot()
	if identityErr != nil || !exact.RootAlive || !exact.OriginalJobBound || !exact.CurrentJobMember ||
		exact.OriginalPID != rootPID || exact.OriginalStartedAt != rootBirth.UTC().Format(time.RFC3339Nano) ||
		!samePath(exact.ExecutablePath, f.command) {
		t.Fatal("isolated proxy did not retain the exact live original Job root")
	}
	baseline := observeNativeProxyJob(t, f.ctx, jobOwner, uint32(rootPID), "automatic proxy child entered, permit withheld")
	if err := api.WriteStateFileBytesAtomic(filepath.Join(state, cliProjectProxyPermit), []byte(nonce)); err != nil {
		t.Fatal(err)
	}
	first := receiveAutomaticReservation(t, opened)
	if first.err != nil || first.claim == nil {
		t.Fatalf("the original proxy did not get a confirmed hold after the copied locator was refused: %v", first.err)
	}
	target := readNativeReadyProject(t, f, first.claim, 1)
	if accepted.Load() != 3 || target.operation != original {
		t.Fatal("the ready target did not come from the original proxy bootstrap connection")
	}
	requireNativeProjectProxyListener(t, f.ctx, target)
	verifyNativeProjectProxyTools(t, f.ctx, target.descriptor.Port, project, f.projects[1].Selector)
	afterDiscovery := observeNativeProxyJob(t, f.ctx, jobOwner, uint32(rootPID), "after scoped discovery and refusals")
	requireNoNewNativeProxyJobMembers(t, baseline, afterDiscovery)

	secondCtx, cancelSecond := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
	defer cancelSecond()
	second, err := c.openReservedAutomaticProject(secondCtx, api.AutomaticProjectRequest{
		Project: project, ExpectedRegistrationID: target.registration,
	}, f.peer, func() error { return nil }, f.registry, f.resolver, f.command, f.start)
	if err != nil || second == nil || second == first.claim || second.generation != first.claim.generation || f.starts.Load() != 1 {
		t.Fatalf("proxy holds did not share the same native generation: %v", err)
	}
	cancelFirst()
	closeNativeProjectProxyClaim(t, f.ctx, c, first.claim)
	if f.terminations.Load() != 0 {
		t.Fatal("releasing the first hold stopped the surviving consumer's proxy")
	}
	verifyNativeProjectProxyTools(t, f.ctx, target.descriptor.Port, project, f.projects[1].Selector)
	afterPeerRelease := observeNativeProxyJob(t, f.ctx, jobOwner, uint32(rootPID), "after peer release and surviving requests")
	requireNoNewNativeProxyJobMembers(t, baseline, afterPeerRelease)
	cancelSecond()
	closeNativeProjectProxyClaim(t, f.ctx, c, second)
	requireNativeReadyProjectClosed(t, f, target)
	if f.terminations.Load() != 1 {
		t.Fatal("the last hold did not release the original proxy exactly once")
	}
	f.records.mu.Lock()
	terminalJob := original.terminal.Snapshot().Native
	f.records.mu.Unlock()
	if !terminalJob.FinalAccountingKnown || terminalJob.FinalTotal != baseline.PostTotal || terminalJob.FinalActive != 0 {
		t.Fatalf("closed proxy Job did not preserve lifetime accounting: baseline=%d final=%d active=%d",
			baseline.PostTotal, terminalJob.FinalTotal, terminalJob.FinalActive)
	}
	t.Logf("after final release: proxy Job lifetime=%d active=%d", terminalJob.FinalTotal, terminalJob.FinalActive)
	f.unchangedOrdinaryStores(t)
	if path, err := api.DefaultRegistryPath(); err != nil {
		t.Fatal(err)
	} else if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the automatic proxy wrote an ordinary default-profile registry")
	}
}

func TestProjectCreatorProxyRefusesPersistedStopAfterBind(t *testing.T) {
	proxy := newNativeProjectProxyFixture(t, true)
	f := proxy.nativeReadyProjectFixture
	c := f.controller
	task := canonicalSupervisorTaskName(f.task(0))
	path, err := api.DefaultSupervisorIntentPathReadOnly()
	if err != nil || !samePath(path, f.intentPath) {
		t.Fatal("operator stop does not resolve to the isolated Supervisor intent")
	}
	// Pause only the worker's retry between listener observations. The
	// post-bind IPC handler can still probe the genuine socket and refuse
	// the final grant before the worker assesses the stop independently.
	readinessWaiting := make(chan struct{}, 1)
	c.targetSettlementWait = func(ctx context.Context) error {
		select {
		case readinessWaiting <- struct{}{}:
		default:
		}
		select {
		case <-proxy.handlerDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	type stopEvidence struct {
		intent []byte
		err    error
	}
	injected := make(chan stopEvidence, 1)
	var taggedProbes atomic.Int32
	probeListener := c.targetLivenessProbe
	c.targetLivenessProbe = func(ctx context.Context, d api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		verdict := probeListener(ctx, d, entry, now)
		if ctx.Value(nativeProjectProxyProbeKey{}) != true || canonicalSupervisorTaskName(d.TaskName) != task ||
			!verdict.TargetReady() || verdict.OwnershipProof != supervisorLivenessProofPortOwnerPID ||
			taggedProbes.Add(1) != 1 {
			return verdict
		}
		stop := api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC()}
		err := api.NewAPI().WriteStopIntent(task, stop, "native-project-proxy-stop-fixture")
		raw, readErr := api.ReadStateFileInodeAnchored(path)
		injected <- stopEvidence{intent: raw, err: errors.Join(err, readErr, ctx.Err())}
		return verdict
	}

	request, cancel := context.WithTimeout(f.ctx, api.DefaultReconcileTimeout)
	defer cancel()
	result := f.begin(request, f.projects[0], f.start)
	ticket := receiveAutomaticReservation(t, proxy.accounting)
	if ticket == nil || ticket.operation == nil || !ticket.proxyRequired.Load() {
		t.Fatal("fixture did not account for a proxy that requires native bootstrap")
	}
	receiveAutomaticReservation(t, ticket.accounted)
	receiveAutomaticReservation(t, readinessWaiting)
	if ticket.proxyClaimed.Load() || proxy.accepted.Load() != 0 {
		t.Fatal("fixture child entered the command before the post-bind test was armed")
	}
	if err := api.WriteStateFileBytesAtomic(filepath.Join(proxy.state, cliProjectProxyPermit), []byte(proxy.nonce)); err != nil {
		t.Fatal(err)
	}
	receiveAutomaticReservation(t, proxy.handlerDone)
	open := receiveAutomaticReservation(t, result)
	if open.claim != nil {
		closeNativeProjectProxyClaim(t, f.ctx, c, open.claim)
		t.Fatal("a consumer survived the post-bind operator stop")
	}
	if open.err == nil || request.Err() != nil {
		t.Fatal("post-bind stop did not refuse the live opening")
	}
	stop := receiveAutomaticReservation(t, injected)
	if stop.err != nil || len(stop.intent) == 0 || taggedProbes.Load() != 1 ||
		!ticket.proxyClaimed.Load() || ticket.proxyBound.Load() || proxy.accepted.Load() != 1 {
		t.Fatal("authenticated post-bind ownership did not encounter an exact persisted stop before final grant")
	}
	onDisk, err := api.ReadSupervisorIntent(path)
	if err != nil || onDisk == nil || len(onDisk.Daemons) != 0 || len(onDisk.Stops) != 1 ||
		onDisk.Stops[task].Reason != api.IntentReasonUserDisabled || api.CheckProjectDemandStop(onDisk.Stops, task) == nil {
		t.Fatal("operator stop was not retained by the isolated Supervisor intent")
	}

	waited := receiveAutomaticReservation(t, f.fifoExits)
	op := ticket.operation
	f.records.mu.Lock()
	original := len(f.records.operations) == 1 && f.records.operations[0] == op && op.owner != nil &&
		waited.Valid && waited.PID == op.pid && waited.PIDGeneration == op.generation &&
		waited.StartedAt == op.startedAt.UTC().Format(time.RFC3339Nano)
	terminal, terminalErr := op.terminal, op.terminalErr
	f.records.mu.Unlock()
	if !original || terminalErr != nil || terminal == nil || terminal.Closure() == nil {
		t.Fatal("refused proxy did not publish and close the exact original creator")
	}
	closed := terminal.Snapshot()
	if !closed.Root.Known || closed.Root.OriginalPID != waited.PID || closed.Root.OriginalStartedAt != waited.StartedAt ||
		!closed.CurrentMembersExited || !closed.HandlesClosed || !closed.Native.FinalAccountingKnown || closed.Native.FinalActive != 0 {
		t.Fatal("refused proxy did not settle its original Job and process handles")
	}
	probe, done := context.WithTimeout(f.ctx, portGateProbeDeadline)
	defer done()
	if _, listening, err := api.LoopbackPortOwnerPIDContext(probe, ticket.descriptor.Port); err != nil || listening {
		t.Fatal("refused proxy retained a loopback listener")
	}
	var demand struct {
		Projects []yaml.Node `yaml:"projects"`
	}
	raw := readAutomaticReservationFile(t, f.registryPath+".project-demand.yaml")
	if err := yaml.Unmarshal(raw, &demand); err != nil || len(demand.Projects) != 0 || f.starts.Load() != 1 {
		t.Fatal("the post-bind refusal left a registration or launched a replacement")
	}
	f.intent = stop.intent
	f.unchangedOrdinaryStores(t)
	if path, err := api.DefaultRegistryPath(); err != nil {
		t.Fatal(err)
	} else if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the refused proxy fell back to the ordinary default-profile registry")
	}
}

func awaitNativeProxyFixtureEntry(t *testing.T, ctx context.Context, state, nonce string, pid int) {
	t.Helper()
	probe, cancel := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer cancel()
	if err := waitCLIProjectProxyFixturePermit(probe, filepath.Join(state, cliProjectProxyEntered), cliProjectProxyEnteredProof(nonce, pid)); err != nil {
		if probe.Err() != nil {
			t.Fatalf("original automatic proxy child did not publish entry before permission: %v", probe.Err())
		}
		t.Fatal("automatic proxy child entry did not match the original fixture proof")
	}
	if _, err := os.Lstat(filepath.Join(state, cliProjectProxyPermit)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("automatic proxy entry requires the parent to still withhold permission")
	}
	t.Log("original automatic proxy child confirmed entry before permission")
}

func observeNativeProxyJob(t *testing.T, ctx context.Context, owner *process.ProvisionalProcess, rootPID uint32, stage string) process.OriginalJobMemberSnapshotV1 {
	t.Helper()
	probe, done := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer done()
	source, err := owner.OriginalMemberSource(probe)
	if err != nil {
		t.Fatalf("%s: original Job member source unavailable (%s)", stage, ordinaryJobObservationStatus(err, int(rootPID)))
	}
	observation, observeErr := owner.ObserveOriginalMembers(probe)
	if observation == nil {
		t.Fatalf("%s: original Job membership unavailable (%s)", stage, ordinaryJobObservationStatus(observeErr, int(rootPID)))
	}
	var sourceErr, rootErr error
	if observeErr == nil {
		sourceErr = observation.ValidateSource(probe, source)
		if sourceErr == nil {
			rootErr = observation.MatchOwnerPID(probe, rootPID)
		}
	}
	closed, closeErr := observation.CloseObserved()
	var closeValidation error
	if closed != nil {
		closeValidation = closed.Validate(source)
	}
	view := observation.Snapshot()
	if observeErr != nil || sourceErr != nil || rootErr != nil || closeErr != nil || closeValidation != nil || closed == nil || !view.Complete ||
		view.PrimaryError != nil || len(view.CleanupErrors) != 0 ||
		view.PreTotal != view.PostTotal || view.PreActive != view.PostActive || view.PostActive != uint32(len(view.Rows)) {
		primary := "none"
		if view.PrimaryError != nil {
			primary = view.PrimaryError.Code
		}
		changed := closed != nil && observation.ClosedMembershipChange(source) == closed
		t.Fatalf("%s: original Job observation failed (complete=%t active=%d/%d total=%d/%d rows=%d resources=%d primary=%s membership-changed=%t cleanup-errors=%d close-proved=%t acquisition=%s source=%s root=%s close=%s)",
			stage, view.Complete, view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows), len(view.Resources), primary,
			changed, len(view.CleanupErrors), closed != nil && closeErr == nil && closeValidation == nil,
			ordinaryJobObservationStatus(observeErr, int(rootPID)), ordinaryJobObservationStatus(sourceErr, int(rootPID)), ordinaryJobObservationStatus(rootErr, int(rootPID)),
			ordinaryJobObservationStatus(errors.Join(closeErr, closeValidation), int(rootPID)))
	}
	var fixtureImage string
	for _, row := range view.Rows {
		if row.PID == 0 || row.NativeBirthFILETIME == 0 || row.ImagePathSHA256 == "" || row.PrincipalSIDSHA256 == "" ||
			!row.MembershipDefined || !row.IsMember || !row.LiveDefined || !row.Live {
			t.Fatalf("%s: incomplete original Job member identity", stage)
		}
		if row.PID == rootPID {
			fixtureImage = row.ImagePathSHA256
		}
	}
	if fixtureImage == "" {
		t.Fatalf("%s: original proxy root missing from Job observation", stage)
	}
	fixtureImages := 0
	for _, row := range view.Rows {
		if row.ImagePathSHA256 == fixtureImage {
			fixtureImages++
		}
	}
	t.Logf("%s: proxy Job lifetime=%d active=%d fixture-image=%d other-image=%d",
		stage, view.PostTotal, view.PostActive, fixtureImages, len(view.Rows)-fixtureImages)
	return view
}

func requireNoNewNativeProxyJobMembers(t *testing.T, baseline, current process.OriginalJobMemberSnapshotV1) {
	t.Helper()
	if current.OriginalCreationSHA256 != baseline.OriginalCreationSHA256 || current.OriginalJobSHA256 != baseline.OriginalJobSHA256 ||
		current.PostTotal != baseline.PostTotal {
		t.Fatalf("original proxy Job identity or lifetime accounting changed: baseline=%d current=%d", baseline.PostTotal, current.PostTotal)
	}
	for _, row := range current.Rows {
		if !slices.Contains(baseline.Rows, row) {
			t.Fatal("the original proxy Job gained a new member or member identity")
		}
	}
}

func closeNativeProjectProxyClaim(t *testing.T, ctx context.Context, c *supervisorController, claim *projectDemandClaim) {
	t.Helper()
	wait, done := context.WithTimeout(ctx, api.DefaultReconcileTimeout)
	defer done()
	if err := c.projectDemandRelease(claim)(wait); err != nil {
		t.Fatalf("release original proxy hold: %v", err)
	}
}

func requireNativeProjectProxyListener(t *testing.T, ctx context.Context, target nativeReadyProject) {
	t.Helper()
	probe, cancel := context.WithTimeout(ctx, portGateProbeDeadline)
	defer cancel()
	pid, listening, err := api.LoopbackPortOwnerPIDContext(probe, target.descriptor.Port)
	identity, identityErr := api.ObserveSupervisorProcessIdentityV1(target.child.PID)
	if err != nil || !listening || pid != target.child.PID || identityErr != nil ||
		identity.CreationTime != target.child.StartedAt || !samePath(identity.ImagePath, target.descriptor.Command) {
		t.Fatal("the loopback listener is not owned by the original proxy process")
	}
}

func verifyNativeProjectProxyTools(t *testing.T, ctx context.Context, port int, project api.ProjectDemandEnrollment, wrongSelector string) {
	t.Helper()
	base := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	scoped := daemon.LSPProjectProxyPathPrefix + project.Language + "/" + project.Selector
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	const toolsList = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	const toolCall = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"go_workspace","arguments":{}}}`
	initialized := readNativeProjectProxyRPC(t, ctx, base+scoped, daemon.LSPProjectProxyMethod, initialize)
	if initialized.ID != 1 || initialized.Error != nil || initialized.Result.ProtocolVersion == "" || initialized.Result.ServerInfo.Name == "" {
		t.Fatal("scoped initialize did not return the synthetic server information")
	}
	listed := readNativeProjectProxyRPC(t, ctx, base+scoped, daemon.LSPProjectProxyMethod, toolsList)
	if listed.ID != 2 || listed.Error != nil ||
		!slices.ContainsFunc(listed.Result.Tools, func(tool nativeProxyTool) bool { return tool.Name == "go_workspace" }) {
		t.Fatal("scoped tools/list did not return the synthetic Go catalog")
	}
	if status, _ := requestNativeProjectProxy(t, ctx, base+"/mcp", http.MethodPost, initialize); status != http.StatusNotFound {
		t.Fatalf("unscoped POST was not refused: %d", status)
	}
	wrongScope := daemon.LSPProjectProxyPathPrefix + project.Language + "/" + wrongSelector
	if status, _ := requestNativeProjectProxy(t, ctx, base+wrongScope, daemon.LSPProjectProxyMethod, toolsList); status != http.StatusNotFound {
		t.Fatalf("another project selector was not refused: %d", status)
	}
	refused := readNativeProjectProxyRPC(t, ctx, base+scoped, daemon.LSPProjectProxyMethod, toolCall)
	if refused.ID != 3 || refused.Error == nil || refused.Error.Code != -32601 {
		t.Fatal("scoped materializing tool call was not refused")
	}
}

type nativeProxyTool struct{ Name string }

type nativeProjectProxyRPC struct {
	ID     int
	Result struct {
		ProtocolVersion string
		ServerInfo      struct{ Name string }
		Tools           []nativeProxyTool
	}
	Error *struct{ Code int }
}

func readNativeProjectProxyRPC(t *testing.T, ctx context.Context, url, method, request string) nativeProjectProxyRPC {
	t.Helper()
	status, raw := requestNativeProjectProxy(t, ctx, url, method, request)
	var rpc nativeProjectProxyRPC
	if status != http.StatusOK || json.Unmarshal(raw, &rpc) != nil {
		t.Fatalf("fixture proxy did not return a JSON-RPC response: status=%d", status)
	}
	return rpc
}

func requestNativeProjectProxy(t *testing.T, ctx context.Context, url, method, body string) (int, []byte) {
	t.Helper()
	requestCtx, cancel := context.WithTimeout(ctx, api.SupervisorAggregateStatusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("send request to the fixture proxy: %v", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, api.SupervisorIPCResponseMaxBytes))
	if err := errors.Join(readErr, response.Body.Close()); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, raw
}
