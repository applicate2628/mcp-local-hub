//go:build windows

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

const routeAggregateFixtureChild = "MCPHUB_AGGREGATE_STATUS_TEST_CHILD"

func TestRouteAggregateStatusOpenReadsBoundedFrames(t *testing.T) {
	encoded, err := json.Marshal(api.IPCRequest{Version: 1, ID: 1<<63 - 1, Cmd: api.RouteAggregateControlAttachCommand})
	if err != nil {
		t.Fatal(err)
	}
	valid := string(encoded) + "\n"
	t.Run("underlying discriminator read", func(t *testing.T) {
		input := &routeAggregateReadTrace{source: strings.NewReader(string(api.RouteAggregateStatusMarker) + valid)}
		first, err := readSupervisorIPCFirstByte(input)
		if err != nil || first[0] != api.RouteAggregateStatusMarker || input.maxRead != 1 || input.bytesRead != 1 {
			t.Fatalf("discriminator consumed %d bytes with max Read size %d: %v", input.bytesRead, input.maxRead, err)
		}
	})
	for _, tc := range []struct {
		name      string
		frame     string
		wantBytes int
		wantError bool
	}{
		{name: "largest valid query", frame: valid, wantBytes: len(valid)},
		{name: "short malformed JSON", frame: "{\n", wantBytes: 2, wantError: true},
		{name: "one byte over", frame: string(encoded) + " \n", wantBytes: len(valid), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := &routeAggregateReadTrace{source: strings.NewReader(tc.frame)}
			req, err := api.ReadRouteAggregateStatusOpen(input)
			if (err != nil) != tc.wantError || input.maxRead != 1 || input.bytesRead != tc.wantBytes {
				t.Fatalf("bounded open consumed %d/%d bytes with max Read size %d: %v", input.bytesRead, tc.wantBytes, input.maxRead, err)
			}
			if !tc.wantError && (req.ID != 1<<63-1 || req.Cmd != api.RouteAggregateControlAttachCommand) {
				t.Fatalf("valid frame changed: %+v", req)
			}
		})
	}
}

type routeAggregateReadTrace struct {
	source    *strings.Reader
	maxRead   int
	bytesRead int
}

func (r *routeAggregateReadTrace) Read(p []byte) (int, error) {
	r.maxRead = max(r.maxRead, len(p))
	n, err := r.source.Read(p)
	r.bytesRead += n
	return n, err
}

type routeAggregateNativeCase int

const (
	routeAggregateNativePeers routeAggregateNativeCase = iota
	routeAggregateNativeStop
	routeAggregateNativeWriteFailures
	routeAggregateNativeProjectDemand
	routeAggregateNativeProductDemand
)

func TestRouteAggregateStatusNativePeers(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativePeers)
}

func TestRouteAggregateStatusNativeStopJoinsQuery(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativeStop)
}

func TestRouteAggregateStatusTerminalPipeErrors(t *testing.T) {
	for _, err := range []error{
		io.EOF, net.ErrClosed, os.ErrClosed, winio.ErrFileClosed,
		windows.ERROR_BROKEN_PIPE, windows.ERROR_NO_DATA, windows.ERROR_PIPE_NOT_CONNECTED,
	} {
		if !api.IsRouteAggregatePeerClosed(fmt.Errorf("wrapped pipe failure: %w", err)) {
			t.Errorf("terminal pipe failure classified as uncertain: %v", err)
		}
	}
	for _, err := range []error{nil, winio.ErrTimeout, context.Canceled, io.ErrShortWrite} {
		if api.IsRouteAggregatePeerClosed(err) {
			t.Errorf("nonterminal failure classified as closed pipe: %v", err)
		}
	}
}

func TestRouteAggregateStatusNativeWriteFailures(t *testing.T) {
	testRouteAggregateStatusNative(t, routeAggregateNativeWriteFailures)
}

type routeAggregateFaultAcceptor struct {
	*SupervisorIPCListener
}

func (l routeAggregateFaultAcceptor) Accept() (net.Conn, error) {
	conn, err := l.SupervisorIPCListener.Accept()
	if err != nil {
		return nil, err
	}
	return &routeAggregateFaultConn{Conn: conn}, nil
}

type routeAggregateFaultConn struct {
	net.Conn
	fault atomic.Pointer[routeAggregateWriteFault]
}

type routeAggregateWriteFault struct {
	deliver bool
	err     error
}

func (c *routeAggregateFaultConn) Fd() uintptr {
	return c.Conn.(interface{ Fd() uintptr }).Fd()
}

func (c *routeAggregateFaultConn) Write(p []byte) (int, error) {
	fault := c.fault.Swap(nil)
	if fault == nil {
		return c.Conn.Write(p)
	}
	if !fault.deliver {
		return 0, fault.err
	}
	n, err := c.Conn.Write(p)
	return n, errors.Join(err, fault.err)
}

func testRouteAggregateStatusNative(t *testing.T, scenario routeAggregateNativeCase) {
	t.Helper()
	var product string
	if scenario == routeAggregateNativeProductDemand {
		product = nativeProjectDemandProduct(t)
	}
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("aggregate status transport test requires its runner deadline")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", stateDir)
	lockPath := filepath.Join(stateDir, "supervisor.lock")
	lock, err := api.AcquireSupervisorLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	owner, err := newRouteAggregateSupervisor(ctx, stateDir, lock.Owner())
	if err != nil {
		t.Fatal(err)
	}
	tracker := NewDaemonRuntimeTracker()
	creators := &daemonCreatorRecords{routeAggregate: owner}
	var heldCleanup atomic.Pointer[routeAggregateBinding]
	cleanupEntered := make(chan struct{})
	releaseCleanup := make(chan struct{})
	releaseOldCleanup := sync.OnceFunc(func() { close(releaseCleanup) })
	defer releaseOldCleanup()
	owner.beforeDetach = func(b *routeAggregateBinding) {
		if b == heldCleanup.Load() {
			close(cleanupEntered)
			<-releaseCleanup
		}
	}
	address := api.SupervisorIPCAddress(stateDir)
	if !strings.HasPrefix(address, `\\.\pipe\mcphub-supervisor-test-`) {
		t.Fatalf("refusing to bind a non-test pipe: %q", address)
	}
	listener, err := NewSupervisorIPCListener(address, lock.Owner())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	operation, err := creators.begin(api.BuiltinRouteTaskName)
	if err != nil {
		t.Fatal(err)
	}
	exe := owner.launch.Peer.ImagePath
	fixtureDir := t.TempDir()
	var demand *nativeProjectDemandFixture
	if scenario == routeAggregateNativeProjectDemand || product != "" {
		demand = newNativeProjectDemandFixture(t, fixtureDir, stateDir, exe, product)
		if product != "" {
			// The real proxy commits backend readiness over the same IPC
			// dispatcher that authenticates the original Route generation.
			tracker = demand.h.tracker
		}
	}
	cmd := exec.Command(exe, "-test.run=^TestRouteAggregateStatusNativeChild$", "-test.timeout=20s")
	cmd.Env = append(os.Environ(), routeAggregateFixtureChild+"="+fixtureDir)
	creators.prepareRouteAggregateLaunch(operation, api.BuildBuiltinRouteDaemon(exe, api.DefaultMCPFrontPort), cmd)
	if operation.routeAggregateStarted == nil {
		t.Fatal("canonical route launch was not admitted")
	}
	process.NoConsole(cmd)
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	var creator *process.ProvisionalProcess
	var settled bool
	t.Cleanup(func() {
		if creator != nil && !settled {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
			defer cleanupCancel()
			if result, err := creator.TerminateCreatorAndWait(cleanupCtx); err != nil || result.Closure() == nil {
				t.Errorf("close original aggregate transport fixture: %v", err)
			}
		} else if creator == nil {
			_ = job.Close()
		}
	})
	creator, err = process.StartProvisionalWithJob(job, cmd, func(original *process.ProvisionalProcess) error {
		creator = original
		return creators.retain(operation, original)
	})
	if err != nil {
		t.Fatal(err)
	}
	original, err := api.ObserveSupervisorProcessIdentityV1(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	birth, err := time.Parse(time.RFC3339Nano, original.CreationTime)
	if err != nil {
		t.Fatal(err)
	}

	eventLog, err := api.OpenSupervisorEventLog(filepath.Join(stateDir, "supervisor-events.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eventLog.Close() })
	session := newIPCSession(listener, nil)
	session.acceptDone = make(chan struct{})
	var acceptor ipcAcceptor = listener
	if scenario == routeAggregateNativeWriteFailures {
		acceptor = routeAggregateFaultAcceptor{listener}
	}
	deps := ipcDispatchDeps{daemonCreators: creators, runtimeTracker: tracker, events: eventLog}
	if demand != nil {
		deps.controllerProvider = func() *supervisorController { return demand.h.ctrl }
		deps.reconcileReady = &atomic.Bool{}
		deps.reconcileReady.Store(true)
		deps.automaticProjectLookup = demand.automaticLookup
		if demand.firstUse != nil {
			originalOwner := lock.Owner()
			deps.projectEnrollment = &projectEnrollmentRuntime{
				executable: product,
				resolver:   demand.firstUse.resolver,
				verify: func(ctx context.Context) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					observed, err := api.ReadSupervisorLockOwner(lockPath)
					if err != nil || observed != originalOwner {
						return errors.Join(api.ErrSupervisorControlGenerationChanged, err)
					}
					return ctx.Err()
				},
			}
		}
	}
	go func() {
		defer close(session.acceptDone)
		acceptIPCConnectionsWithSession(acceptor, deps, session)
	}()
	stopIPC := sync.OnceFunc(session.stop)
	t.Cleanup(stopIPC)
	finishRoute := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(fixtureDir, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := creator.WaitCreatorRoot()
		if err != nil || !root.Known || root.ExitCode != 0 {
			t.Fatalf("original route fixture exit: %+v, %v", root, err)
		}
		result, err := creator.CompleteCreatorAfterExit(ctx, true)
		if err != nil || result.Closure() == nil {
			t.Fatalf("original route fixture closure: %v", err)
		}
		settled = true
	}

	creators.mu.Lock()
	operation.generation = tracker.MarkSpawned(api.BuiltinRouteTaskName, original.PID, birth)
	creators.mu.Unlock()
	creators.endStart(operation, nil)
	if demand != nil {
		demand.verify(t, ctx, fixtureDir)
		finishRoute()
		return
	}
	waitBinding := func(prior *routeAggregateBinding) *routeAggregateBinding {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			creators.mu.Lock()
			b := owner.binding
			ready := b != nil && b != prior && b.ready
			creators.mu.Unlock()
			if ready {
				return b
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	first := waitBinding(nil)
	heldCleanup.Store(first)

	query := func(qctx context.Context) (api.RouteAggregateStatus, error) {
		return api.QuerySupervisorAggregateStatus(qctx, stateDir, lock.Owner(), owner.launch.Peer, func(context.Context) error {
			got, err := api.ReadOccupiedSupervisorLockOwner(stateDir)
			if err != nil || got != lock.Owner() {
				return fmt.Errorf("original singleton changed: %w", err)
			}
			return nil
		})
	}
	expectLive := func() {
		t.Helper()
		status, err := query(ctx)
		if err != nil || status != (api.RouteAggregateStatus{Ownership: api.RouteAggregateNotOwner, Generation: operation.generation}) {
			t.Fatalf("live original route result = %+v, error = %v", status, err)
		}
	}
	expectLive()
	expectLive()
	if _, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(fixtureDir, "observation-2")); err != nil {
		t.Fatal(err)
	}

	dialFixture := func() (net.Conn, *json.Decoder) {
		t.Helper()
		conn, err := winio.DialPipeContext(ctx, api.SupervisorIPCAddress(stateDir))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(api.SupervisorAggregateStatusTimeout)); err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(conn)
		var hello struct{ Hello api.IPCHello }
		if err := decoder.Decode(&hello); err != nil || !api.ValidateHandshake(hello.Hello, lock.Owner()) {
			t.Fatalf("fixture hello: %+v, %v", hello, err)
		}
		return conn, decoder
	}
	if scenario == routeAggregateNativePeers {
		t.Run("WrongRoutePeer", func(t *testing.T) {
			conn, decoder := dialFixture()
			defer conn.Close()
			if _, err := conn.Write([]byte{api.RouteAggregateStatusMarker}); err != nil {
				t.Fatal(err)
			}
			var denied api.IPCResponse
			if err := decoder.Decode(&denied); err != nil || denied.ID != 0 || !denied.Final || denied.OK ||
				denied.Error == nil || denied.Error.Code != "ROUTE_AGGREGATE_PEER_DENIED" {
				t.Fatalf("noncreator route mode was not refused before body: %+v, %v", denied, err)
			}
		})
	}
	conn, decoder := dialFixture()
	if _, err := conn.Write(append([]byte{api.OperatorAggregateStatusMarker}, []byte("{\n")...)); err != nil {
		t.Fatal(err)
	}
	var malformed api.IPCResponse
	if err := decoder.Decode(&malformed); err != nil || malformed.ID != 0 || !malformed.Final || malformed.OK ||
		malformed.Error == nil || malformed.Error.Code != "OPERATOR_AGGREGATE_INVALID" {
		t.Fatalf("malformed marked request: %+v, %v", malformed, err)
	}
	_ = conn.Close()

	expired, endExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer endExpired()
	if status, err := query(expired); !errors.Is(err, context.DeadlineExceeded) || status != (api.RouteAggregateStatus{}) {
		t.Fatalf("expired operator returned status %+v, error %v", status, err)
	}

	waitObservation := func(number int) {
		t.Helper()
		path := filepath.Join(fixtureDir, fmt.Sprintf("observation-%d", number))
		if _, err := waitRouteAggregateFixtureFile(ctx, path); err != nil {
			t.Fatal(err)
		}
	}
	allowProof := func(number int) {
		t.Helper()
		path := filepath.Join(fixtureDir, fmt.Sprintf("allow-%d", number))
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	beginOperator := func(number int) (net.Conn, *json.Decoder) {
		t.Helper()
		pipe, replies := dialFixture()
		req := api.IPCRequest{Version: 1, ID: int64(number), Cmd: api.SupervisorAggregateStatusCommand}
		if _, err := pipe.Write([]byte{api.OperatorAggregateStatusMarker}); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(pipe).Encode(req); err != nil {
			t.Fatal(err)
		}
		waitObservation(number)
		return pipe, replies
	}
	if scenario == routeAggregateNativeWriteFailures {
		pipe := first.conn.(*aggregateIPCConn).Conn.(*routeAggregateFaultConn)
		type outcome struct {
			status api.RouteAggregateStatus
			err    error
		}
		startFault := func(fault *routeAggregateWriteFault) <-chan outcome {
			pipe.fault.Store(fault)
			result := make(chan outcome, 1)
			go func() {
				status, err := creators.queryRouteAggregateStatus(ctx, 301, tracker)
				result <- outcome{status, err}
			}()
			return result
		}

		uncertain := errors.New("fixture native write reported failure after delivery")
		result := startFault(&routeAggregateWriteFault{deliver: true, err: uncertain})
		waitObservation(3)
		allowProof(3)
		select {
		case got := <-result:
			if got.status != (api.RouteAggregateStatus{}) || !errors.Is(got.err, uncertain) {
				t.Errorf("late exact proof hid the write failure: status=%+v, error=%v", got.status, got.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		expectLive()
		creators.mu.Lock()
		sameBinding := owner.binding == first
		creators.mu.Unlock()
		if !sameBinding {
			t.Fatal("draining the uncertain write did not preserve the original attachment")
		}

		heldCleanup.Store(nil)
		result = startFault(&routeAggregateWriteFault{err: winio.ErrFileClosed})
		retirementBudget := time.NewTimer(api.SupervisorAggregateStatusTimeout / 2)
		defer retirementBudget.Stop()
		select {
		case got := <-result:
			if got.status != (api.RouteAggregateStatus{}) || !errors.Is(got.err, winio.ErrFileClosed) ||
				errors.Is(got.err, context.DeadlineExceeded) {
				t.Fatalf("closed native pipe = status=%+v, error=%v", got.status, got.err)
			}
		case <-retirementBudget.C:
			t.Fatal("closed native pipe waited for the missing-reply budget")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		next := waitBinding(first)
		allowProof(5)
		expectLive()
		creators.mu.Lock()
		sameReplacement := owner.binding == next
		creators.mu.Unlock()
		if !sameReplacement {
			t.Fatal("closed native pipe retirement invalidated the replacement")
		}
		finishRoute()
		return
	}

	operatorConn, operatorDecoder := beginOperator(3)
	expectBusy := func() {
		t.Helper()
		if _, err := query(ctx); err == nil || err.Error() != "OPERATOR_AGGREGATE_BUSY" {
			t.Fatalf("parallel operator query did not receive busy: %v", err)
		}
	}
	expectBusy()

	// The actual IPC dispatcher still accepts ordinary multi-frame requests
	// while the route is blocked on the original live query.
	conn, decoder = dialFixture()
	for index, command := range []string{api.SupervisorAggregateStatusCommand, "capabilities", "capabilities"} {
		req := api.IPCRequest{ID: int64(index) + 1, Cmd: command}
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			t.Fatal(err)
		}
		var reply api.IPCResponse
		if err := decoder.Decode(&reply); err != nil || reply.ID != req.ID || !reply.Final {
			t.Fatalf("legacy response: %+v, %v", reply, err)
		}
		if command == api.SupervisorAggregateStatusCommand {
			if reply.OK || reply.Error == nil || reply.Error.Code != "UNKNOWN_COMMAND" {
				t.Fatalf("unmarked query was accepted: %+v", reply)
			}
		} else if !reply.OK || reply.Error != nil {
			t.Fatalf("legacy capabilities changed: %+v", reply)
		}
	}
	_ = conn.Close()

	cancelOperator := func(pipe net.Conn, replies *json.Decoder) *routeAggregateQuery {
		t.Helper()
		// An extra byte cancels the marked query. Keep the operator end
		// open to observe server-side closure while its Route proof is held.
		if _, err := pipe.Write([]byte{'\n'}); err != nil {
			t.Fatal(err)
		}
		operatorClosed := make(chan error, 1)
		go func() {
			var reply api.IPCResponse
			operatorClosed <- replies.Decode(&reply)
		}()
		select {
		case err := <-operatorClosed:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("marked operator did not close without a result: %v", err)
			}
		case <-cleanupEntered:
			t.Fatal("operator cancellation detached the original Route before its reply")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		expectBusy()
		creators.mu.Lock()
		original, pending := owner.binding == first, first.pending
		creators.mu.Unlock()
		if !original || pending == nil {
			t.Fatal("operator cancellation lost the original attached query")
		}
		return pending
	}
	expectLateProof := func(number int, pending *routeAggregateQuery) {
		t.Helper()
		allowProof(number)
		select {
		case <-pending.finished:
			want := api.RouteAggregateStatus{Ownership: api.RouteAggregateNotOwner, Generation: operation.generation}
			if pending.err != nil || pending.status != want {
				t.Fatalf("exact late proof = %+v, want %+v, error=%v", pending.status, want, pending.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		expectLive()
		creators.mu.Lock()
		stillOriginal := owner.binding == first
		creators.mu.Unlock()
		if !stillOriginal {
			t.Fatal("next query changed the original Route attachment")
		}
	}

	pending := cancelOperator(operatorConn, operatorDecoder)
	if scenario == routeAggregateNativeStop {
		heldCleanup.Store(nil)
		ipcStopped := make(chan struct{})
		go func() {
			defer close(ipcStopped)
			stopIPC()
		}()
		// Keep the supervisor context live and proof held. The pending
		// worker can settle promptly only when the pipe reader publishes done.
		stopBudget := time.NewTimer(api.SupervisorAggregateStatusTimeout / 2)
		defer stopBudget.Stop()
		select {
		case <-ipcStopped:
		case <-stopBudget.C:
			t.Fatal("stopping IPC did not join the original query before its deadline")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case <-pending.finished:
			if !errors.Is(pending.err, errAggregateUnavailable) || pending.status != (api.RouteAggregateStatus{}) {
				t.Fatalf("stopped Route query returned status=%+v, error=%v", pending.status, pending.err)
			}
		default:
			t.Fatal("stopping IPC left the Route query running")
		}
		creators.mu.Lock()
		retired := owner.binding == nil && first.pending == nil
		creators.mu.Unlock()
		if !retired {
			t.Fatal("stopping IPC retained the original Route binding or query")
		}
		finishRoute()
		t.Log("stopping IPC closed the original reader and joined its pending worker before the Route proof was released")
		return
	}

	expectLateProof(3, pending)
	operatorConn, operatorDecoder = beginOperator(5)
	expectLateProof(5, cancelOperator(operatorConn, operatorDecoder))
	t.Log("two marked operator cancellations returned while Route was blocked, BUSY held, and both next queries used the original attachment")

	// A different request is held through the binding's own deadline.
	finished := make(chan error, 1)
	go func() {
		_, err := query(ctx)
		finished <- err
	}()
	waitObservation(7)
	select {
	case <-cleanupEntered:
	case <-ctx.Done():
		t.Fatal("original binding did not reach its held cleanup", ctx.Err())
	}
	select {
	case <-first.done:
		t.Fatal("old handler settled before the cleanup barrier")
	default:
	}
	allowProof(7)
	next := waitBinding(first)
	expectLive()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("stalled original attachment returned live status")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	releaseOldCleanup()
	select {
	case <-first.done:
	case <-ctx.Done():
		t.Fatal("original binding did not join after cleanup release", ctx.Err())
	}
	creators.mu.Lock()
	replacement := owner.binding
	creators.mu.Unlock()
	if replacement != next {
		t.Fatal("old cleanup removed the replacement")
	}
	t.Log("missing reply retired the old attachment; delayed cleanup preserved its replacement")

	// Hold the exact old-generation reply, advance the runtime generation,
	// then verify there is no successful final from the replaced binding.
	go func() {
		_, err := query(ctx)
		finished <- err
	}()
	waitObservation(9)
	creators.mu.Lock()
	newGeneration := tracker.MarkSpawned(api.BuiltinRouteTaskName, original.PID, birth)
	creators.mu.Unlock()
	if newGeneration == operation.generation {
		t.Fatal("fixture retained the old generation")
	}
	allowProof(9)
	select {
	case err := <-finished:
		if err == nil || err.Error() != "OPERATOR_AGGREGATE_PEER_CHANGED" {
			t.Fatalf("old-generation result survived replacement: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-next.done:
	case <-ctx.Done():
		t.Fatal("replaced generation resource was not settled", ctx.Err())
	}

	t.Run("WrongSupervisorPeer", func(t *testing.T) {
		wrong := api.SupervisorLockOwner{PID: original.PID, StartedAt: original.CreationTime}
		_, err := api.QuerySupervisorAggregateStatus(ctx, stateDir, wrong, original, func(context.Context) error {
			t.Error("wrong supervisor peer reached current-owner check")
			return nil
		})
		if !errors.Is(err, api.ErrSupervisorControlPeerIdentity) {
			t.Fatalf("wrong server was not refused on the connected pipe: %v", err)
		}
	})
	finishRoute()
}

func TestRouteAggregateStatusNativeChild(t *testing.T) {
	fixtureDir := os.Getenv(routeAggregateFixtureChild)
	if fixtureDir == "" {
		t.Skip("dedicated original-process transport child")
	}
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("aggregate proof child requires a deadline")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	var launch api.RouteAggregateLaunch
	if err := json.Unmarshal([]byte(os.Getenv(routeAggregateLaunchEnv)), &launch); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", launch.StateDir)
	if selector, err := os.ReadFile(filepath.Join(fixtureDir, nativeProjectDemandSelectorFile)); err == nil {
		runNativeProjectDemandChild(t, ctx, launch, fixtureDir, string(selector))
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() {
		var observed int
		serveDone <- api.ServeRouteAggregateStatus(ctx, launch, func() string {
			observed++
			if err := os.WriteFile(filepath.Join(fixtureDir, fmt.Sprintf("observation-%d", observed)), nil, 0o600); err != nil {
				t.Error(err)
			}
			switch observed {
			case 3, 5, 7, 9:
				gate := filepath.Join(fixtureDir, fmt.Sprintf("allow-%d", observed))
				if _, err := waitRouteAggregateFixtureFile(ctx, gate); err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}
			return api.RouteAggregateNotOwner
		})
	}()
	if _, err := waitRouteAggregateFixtureFile(ctx, filepath.Join(fixtureDir, "release")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-serveDone; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, winio.ErrTimeout) && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestOperatorAggregateMarkedUnknownPeerConsumesOnlyMarker(t *testing.T) {
	input := &routeAggregateReadTrace{source: strings.NewReader(string(api.OperatorAggregateStatusMarker) + `{"version":1,"id":8,"cmd":"aggregate-status"}` + "\n")}
	conn := &aggregateStatusUnknownConn{input: input}
	owner := &routeAggregateSupervisor{ctx: t.Context()}
	handleIPCConn(conn, ipcDispatchDeps{daemonCreators: &daemonCreatorRecords{routeAggregate: owner}})
	var response api.IPCResponse
	err := json.Unmarshal(conn.output.Bytes(), &response)
	if input.bytesRead != 1 || input.maxRead != 1 || err != nil || response.OK || response.ID != 0 ||
		!response.Final || response.Error == nil || response.Error.Code != "OPERATOR_AGGREGATE_PEER_DENIED" {
		t.Fatalf("pre-body refusal consumed %d bytes, response %s, decode %v", input.bytesRead, conn.output.Bytes(), err)
	}
}

type aggregateStatusUnknownConn struct {
	net.Conn
	input  io.Reader
	output bytes.Buffer
}

func (c *aggregateStatusUnknownConn) Read(p []byte) (int, error)      { return c.input.Read(p) }
func (c *aggregateStatusUnknownConn) Write(p []byte) (int, error)     { return c.output.Write(p) }
func (c *aggregateStatusUnknownConn) SetReadDeadline(time.Time) error { return nil }
func (c *aggregateStatusUnknownConn) SetDeadline(time.Time) error     { return nil }
func (c *aggregateStatusUnknownConn) Close() error                    { return nil }

func TestLiveAggregateStatusCommandRoleAndMissingBinding(t *testing.T) {
	const image = "C:\\Program Files\\Hub\\mcphub.exe"
	for _, tc := range []struct {
		args string
		want bool
	}{
		{"supervise", true},
		{"supervise --strict-mode --strict-job-protection", true},
		{"supervise --ensure-alive", false},
		{"supervise --no-ipc", false},
		{"supervise --state-dir elsewhere", false},
		{"supervise dump-stacks", false},
		{"route", false},
		{"gui", false},
		{"", false},
	} {
		if got := isLiveAggregateSupervisorCommand("\""+image+"\" "+tc.args, image); got != tc.want {
			t.Errorf("%q accepted=%v, want %v", tc.args, got, tc.want)
		}
	}
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"hub-mcp", "status", "--live"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); !errors.Is(err, api.ErrSupervisorIPCUnavailable) || out.Len() != 0 {
		t.Fatalf("missing binding returned output=%q error=%v", out.String(), err)
	}
}

func waitRouteAggregateFixtureFile(ctx context.Context, path string) ([]byte, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		value, err := os.ReadFile(path)
		// The published Windows file can briefly be unavailable for reading.
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return value, err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		if waitErr := ctx.Err(); waitErr != nil {
			return nil, fmt.Errorf("waiting for fixture file %q: %w (last read: %w)", path, waitErr, err)
		}
	}
}

func TestWaitRouteAggregateFixtureFileRetainsSharingViolationAtDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), nativeAutomaticProxyRoutePort)
	want := []byte("9347")
	if err := os.WriteFile(path, want, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("held by a Windows handle", func(t *testing.T) {
		wide, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(wide, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := windows.CloseHandle(handle); err != nil {
				t.Errorf("close held fixture file: %v", err)
			}
		}()
		if _, err := os.ReadFile(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("expected native sharing violation, got %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		got, err := waitRouteAggregateFixtureFile(ctx, path)
		if got != nil || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("waiting for held fixture returned %q, %v", got, err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if got, err := waitRouteAggregateFixtureFile(ctx, path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("reading released fixture returned %q, %v", got, err)
	}
}

func TestRouteOwnerStatusOperatorVersionedClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stateDir := apitest.HardenedTempDir(t)
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", stateDir)
	lock, err := api.AcquireSupervisorLock(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	owner := lock.Owner()
	peer, err := api.ObserveSupervisorProcessIdentityV1(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	address := api.SupervisorIPCAddress(stateDir)
	if !strings.HasPrefix(address, `\\.\pipe\mcphub-supervisor-test-`) {
		t.Fatalf("refusing to use non-test pipe: %q", address)
	}
	listener, err := NewSupervisorIPCListener(address, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	checkCurrent := func(ctx context.Context) error { return ctx.Err() }
	legacy := api.RouteAggregateStatus{Ownership: api.RouteAggregateNotOwner, Generation: 9}
	verified := api.RouteOwnerStatus{Verdict: api.RouteOwnerVerified, Port: 9137, Generation: 9}
	for _, tc := range []struct {
		name      string
		version   int
		reply     any
		runClient func() error
	}{
		{"legacy", 1, legacy, func() error {
			got, err := api.QuerySupervisorAggregateStatus(ctx, stateDir, owner, peer, checkCurrent)
			if got != legacy || err != nil {
				return fmt.Errorf("legacy query: %+v, %v", got, err)
			}
			return nil
		}},
		{"older host refuses v2", api.SupervisorRouteOwnerStatusVersion, nil, func() error {
			got, err := api.QuerySupervisorRouteOwnerStatus(ctx, stateDir, owner, peer, checkCurrent)
			if got != (api.RouteOwnerStatus{}) || err == nil || err.Error() != "OPERATOR_AGGREGATE_INVALID" {
				return fmt.Errorf("refused v2 query: %+v, %v", got, err)
			}
			return nil
		}},
		{"v2 diagnostic", api.SupervisorRouteOwnerStatusVersion, verified, func() error {
			got, err := api.QuerySupervisorRouteOwnerStatus(ctx, stateDir, owner, peer, checkCurrent)
			if got != verified || err != nil {
				return fmt.Errorf("v2 query: %+v, %v", got, err)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finished := make(chan error, 1)
			go func() {
				finished <- func() error {
					conn, err := listener.Accept()
					if err != nil {
						return err
					}
					defer conn.Close()
					deadline, _ := ctx.Deadline()
					if err := conn.SetDeadline(deadline); err != nil {
						return err
					}
					if err := listener.WriteHello(conn); err != nil {
						return err
					}
					reader := bufio.NewReader(conn)
					marker, err := reader.ReadByte()
					if err != nil || marker != api.OperatorAggregateStatusMarker {
						return fmt.Errorf("operator marker %x: %v", marker, err)
					}
					line, err := reader.ReadString('\n')
					if err != nil {
						return err
					}
					req, err := api.ReadOperatorAggregateStatusOpen(strings.NewReader(line))
					want := fmt.Sprintf("{\"version\":%d,\"id\":%d,\"cmd\":\"aggregate-status\"}\n", tc.version, req.ID)
					if err != nil || line != want {
						return fmt.Errorf("operator bytes %q, want %q: %v", line, want, err)
					}
					if tc.reply == nil {
						err = writeAggregateFailure(conn, 0, "OPERATOR_AGGREGATE_INVALID", "unsupported v2 query")
					} else {
						err = writeIPCFrame(conn, api.IPCResponse{ID: req.ID, OK: true, Final: true, Result: tc.reply})
					}
					if err != nil {
						return err
					}
					if n, err := io.Copy(io.Discard, reader); n != 0 || (err != nil && !api.IsRouteAggregatePeerClosed(err)) {
						return fmt.Errorf("query emitted %d extra bytes, read error %v", n, err)
					}
					return nil
				}()
			}()
			if err := tc.runClient(); err != nil {
				t.Error(err)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Error(err)
				}
			case <-ctx.Done():
				_ = listener.Close()
				t.Fatal(errors.Join(ctx.Err(), <-finished))
			}
		})
	}
}
