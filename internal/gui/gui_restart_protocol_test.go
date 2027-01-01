package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

type phaseGOrder struct {
	mu    sync.Mutex
	steps []string
}

func phaseGNow(now *time.Time) func() time.Time {
	return func() time.Time { return *now }
}

func phaseGDeadlines(now *time.Time) RestartDeadlines {
	return RestartDeadlines{
		Now: phaseGNow(now), RecordLock: time.Second, Freshness: 3 * time.Minute,
		Reservation: 10 * time.Second, Proof: 10 * time.Second, Bind: 2 * time.Second,
		Quiesce: 5 * time.Second, Rollback: 5 * time.Second, Grace: 5 * time.Second,
	}
}

func (o *phaseGOrder) add(step string) {
	o.mu.Lock()
	o.steps = append(o.steps, step)
	o.mu.Unlock()
}

func (o *phaseGOrder) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.steps...)
}

func unexpectedPhaseGReleaseFailure(t *testing.T) func(error) error {
	return func(err error) error {
		t.Errorf("unexpected parent lease release failure: %v", err)
		return nil
	}
}

type phaseGLease struct {
	order      *phaseGOrder
	releaseCnt int
	reacquires int
	onRelease  func()
	releaseErr error
}

func (l *phaseGLease) Release() { _ = l.ReleaseErr() }

func (l *phaseGLease) ReleaseErr() error {
	l.releaseCnt++
	l.order.add("flock-release")
	if l.onRelease != nil {
		l.onRelease()
	}
	return l.releaseErr
}

type phaseGChildHandle struct {
	order        *phaseGOrder
	pid          int
	terminated   int
	detached     int
	terminateErr error
	detachErr    error
	onTerminate  func()
}

func (c *phaseGChildHandle) PID() int { return c.pid }

func (c *phaseGChildHandle) TerminateBeforeRelease(context.Context) error {
	c.terminated++
	c.order.add("child-terminate")
	if c.onTerminate != nil {
		c.onTerminate()
	}
	return c.terminateErr
}

func (c *phaseGChildHandle) DetachAtRelease() error {
	c.detached++
	c.order.add("child-detach")
	return c.detachErr
}

type phaseGListener struct {
	order           *phaseGOrder
	enterGraceErr   error
	grace           *restartGraceHandler
	closeErr        error
	bindErr         error
	restoreErr      error
	rebound         net.Listener
	servedFull      int
	restoredFull    int
	bindForRecovery func(context.Context, int) (net.Listener, error)
}

func (l *phaseGListener) EnterGrace(_ context.Context, handler http.Handler) error {
	l.grace, _ = handler.(*restartGraceHandler)
	l.order.add("enter-grace")
	return l.enterGraceErr
}

func (l *phaseGListener) CloseListener(context.Context) error {
	l.order.add("close-gui-listener")
	return l.closeErr
}

func (l *phaseGListener) BindForRecovery(ctx context.Context, port int) (net.Listener, error) {
	l.order.add("bind-for-recovery")
	if l.bindForRecovery != nil {
		return l.bindForRecovery(ctx, port)
	}
	if l.bindErr != nil {
		return nil, l.bindErr
	}
	return l.rebound, nil
}

func (l *phaseGListener) ServeFull(net.Listener, http.Handler) error {
	l.servedFull++
	l.order.add("serve-full")
	return nil
}

func (l *phaseGListener) RestoreFull(http.Handler) error {
	l.restoredFull++
	l.order.add("restore-full")
	return l.restoreErr
}

type phaseGMarkerStore struct {
	record              *HandoffMarkerRecord
	reserveErr          error
	interruptErr        error
	interruptAppliedErr error
	clearErr            error
	clears              int
	interrupts          int
	onReserve           func()
}

func (s *phaseGMarkerStore) CheckRestartAdmission() error { return nil }

func (s *phaseGMarkerStore) Begin(begin HandoffBegin) (*HandoffMarkerRecord, error) {
	s.record = &HandoffMarkerRecord{
		Generation: begin.Generation,
		Phase:      HandoffPhaseInProgress,
		Route:      begin.Route,
		OldPort:    begin.OldPort,
		NewPort:    begin.NewPort,
		OldPID:     begin.OldPID,
		Sequence:   1,
	}
	copy := *s.record
	if s.onReserve != nil {
		s.onReserve()
	}
	return &copy, nil
}

type phaseGPhysicalCloseWaitError struct {
	err error
}

func (e phaseGPhysicalCloseWaitError) Error() string                { return e.err.Error() }
func (e phaseGPhysicalCloseWaitError) Unwrap() error                { return e.err }
func (phaseGPhysicalCloseWaitError) ListenerPhysicallyClosed() bool { return true }

func (s *phaseGMarkerStore) Reserve(generation string, expectedSequence uint64, _ time.Time, _ string, childPID int) (*HandoffMarkerRecord, error) {
	if s.reserveErr != nil {
		return nil, s.reserveErr
	}
	if s.record == nil || s.record.Generation != generation || s.record.Sequence != expectedSequence {
		return nil, ErrHandoffMarkerStateMismatch
	}
	s.record.Phase = HandoffPhaseReserved
	s.record.ChildPID = childPID
	s.record.Sequence++
	copy := *s.record
	return &copy, nil
}

func (s *phaseGMarkerStore) Interrupt(generation, reasonCode, operatorAction string) (*HandoffMarkerRecord, error) {
	s.interrupts++
	if s.interruptErr != nil {
		return nil, s.interruptErr
	}
	if s.record == nil || s.record.Generation != generation {
		return nil, ErrHandoffMarkerStateMismatch
	}
	s.record.Phase = HandoffPhaseInterrupted
	s.record.ReasonCode = reasonCode
	s.record.OperatorAction = operatorAction
	s.record.Sequence++
	copy := *s.record
	return &copy, s.interruptAppliedErr
}

func (s *phaseGMarkerStore) ClearAfterProvedPreReleaseRollback(generation string) (bool, error) {
	if s.clearErr != nil {
		return false, s.clearErr
	}
	if s.record == nil || s.record.Generation != generation || s.record.Phase != HandoffPhaseInProgress {
		return false, ErrHandoffMarkerStateMismatch
	}
	s.clears++
	s.record = nil
	return true, nil
}

type phaseGNetListener struct{}

func (phaseGNetListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (phaseGNetListener) Close() error              { return nil }
func (phaseGNetListener) Addr() net.Addr            { return phaseGNetAddr{} }

type phaseGNetAddr struct{}

func (phaseGNetAddr) Network() string { return "tcp" }
func (phaseGNetAddr) String() string  { return "127.0.0.1:9125" }

func TestRestartV3_HubLifecycleBarrierJoinsPublishersBeforeRelease(t *testing.T) {
	t.Run("initializer", func(t *testing.T) {
		s := NewServer(Config{Port: 9125})
		s.hubEndpointGateFn = func(*api.API) bool { return true }
		producerStarted := make(chan struct{})
		allowProducer := make(chan struct{})
		producerStopped := make(chan struct{})
		var stopOnce sync.Once
		comp := &HubListenerComponents{listenerCancel: func() { stopOnce.Do(func() { close(producerStopped) }) }}
		comp.alive.Store(true)
		s.startHubMcpListenerFn = func(context.Context, bool, *api.API, startHubMcpListenerOptions) (*HubListenerComponents, error) {
			close(producerStarted)
			<-allowProducer // Deliberately ignore cancellation to engineer the join window.
			return comp, nil
		}

		serverCtx, stopServer := context.WithCancel(context.Background())
		serverDone := make(chan error, 1)
		go func() { serverDone <- s.runActivatedGUIListener(serverCtx, make(chan error)) }()
		select {
		case <-producerStarted:
		case <-time.After(time.Second):
			t.Fatal("hub initializer did not start")
		}

		closeDone := make(chan struct{})
		go func() {
			s.closeOwnHubListenerForRestart(context.Background())
			close(closeDone)
		}()
		returnedBeforeProducerSettled := false
		select {
		case <-closeDone:
			returnedBeforeProducerSettled = true
		case <-time.After(100 * time.Millisecond):
		}
		close(allowProducer)
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("restart hub close did not join the initializer")
		}

		deadline := time.After(time.Second)
		for s.hubMcpComp.Load() == nil {
			select {
			case <-producerStopped:
				goto initializerSettled
			case <-deadline:
				goto initializerSettled
			default:
				time.Sleep(time.Millisecond)
			}
		}
	initializerSettled:
		lateComp := s.hubMcpComp.Load()
		stopServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Fatalf("runActivatedGUIListener shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("runActivatedGUIListener did not stop")
		}
		if returnedBeforeProducerSettled {
			t.Fatal("restart hub close returned before the initializer settled")
		}
		if lateComp != nil {
			t.Fatalf("initializer published live component %p after restart hub close", lateComp)
		}
		select {
		case <-producerStopped:
		default:
			t.Fatal("initializer component was not shut down by the lifecycle owner")
		}
	})

	t.Run("restart-driver", func(t *testing.T) {
		s := NewServer(Config{Port: 9125})
		s.hubEndpointGateFn = func(*api.API) bool { return true }
		restartStarted := make(chan struct{})
		allowRestart := make(chan struct{})
		replacementStopped := make(chan struct{})
		var replacementStopOnce sync.Once
		old := &HubListenerComponents{port: 19125}
		old.alive.Store(true)
		replacement := &HubListenerComponents{
			port: 19125,
			listenerCancel: func() {
				replacementStopOnce.Do(func() { close(replacementStopped) })
			},
		}
		replacement.alive.Store(true)
		var startMu sync.Mutex
		startCalls := 0
		s.startHubMcpListenerFn = func(context.Context, bool, *api.API, startHubMcpListenerOptions) (*HubListenerComponents, error) {
			startMu.Lock()
			startCalls++
			call := startCalls
			startMu.Unlock()
			if call == 1 {
				return old, nil
			}
			close(restartStarted)
			<-allowRestart // Deliberately ignore cancellation to engineer the join window.
			return replacement, nil
		}

		serverCtx, stopServer := context.WithCancel(context.Background())
		serverDone := make(chan error, 1)
		go func() { serverDone <- s.runActivatedGUIListener(serverCtx, make(chan error)) }()
		deadline := time.Now().Add(time.Second)
		for s.hubMcpComp.Load() != old && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if s.hubMcpComp.Load() != old {
			stopServer()
			t.Fatal("initial hub component was not published")
		}
		s.enqueueHubListenerRestart(hubListenerRestartRequest{cause: hubListenerRestartCauseUnresponsive})
		select {
		case <-restartStarted:
		case <-time.After(time.Second):
			stopServer()
			t.Fatal("hub restart driver did not enter replacement start")
		}

		closeDone := make(chan struct{})
		go func() {
			s.closeOwnHubListenerForRestart(context.Background())
			close(closeDone)
		}()
		returnedBeforeProducerSettled := false
		select {
		case <-closeDone:
			returnedBeforeProducerSettled = true
		case <-time.After(100 * time.Millisecond):
		}
		close(allowRestart)
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("restart hub close did not join the restart driver")
		}

		deadline = time.Now().Add(time.Second)
		for s.hubMcpComp.Load() == nil && time.Now().Before(deadline) {
			select {
			case <-replacementStopped:
				goto restartDriverSettled
			default:
				time.Sleep(time.Millisecond)
			}
		}
	restartDriverSettled:
		lateComp := s.hubMcpComp.Load()
		stopServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Fatalf("runActivatedGUIListener shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("runActivatedGUIListener did not stop")
		}
		if returnedBeforeProducerSettled {
			t.Fatal("restart hub close returned before the restart driver settled")
		}
		if lateComp != nil {
			t.Fatalf("restart driver published live component %p after restart hub close", lateComp)
		}
		select {
		case <-replacementStopped:
		default:
			t.Fatal("replacement component was not shut down by the lifecycle owner")
		}
	})
}

func TestRestartV3_HubProducerShutdownBoundedWhenProducerDoesNotReturn(t *testing.T) {
	barrier := &hubProducerShutdownBarrier{}
	producerCtx, began := barrier.begin(context.Background())
	if !began {
		t.Fatal("hub producer barrier did not begin")
	}
	producerStarted := make(chan struct{})
	allowProducerReturn := make(chan struct{})
	if !barrier.launch(func() {
		close(producerStarted)
		<-allowProducerReturn
		_ = producerCtx.Err()
	}) {
		t.Fatal("hub producer was not admitted")
	}
	<-producerStarted

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	shutdownDone := make(chan struct{})
	var slot atomic.Pointer[HubListenerComponents]
	go func() {
		barrier.shutdown(shutdownCtx, &slot)
		close(shutdownDone)
	}()

	returnedWithinBound := false
	select {
	case <-shutdownDone:
		returnedWithinBound = true
	case <-time.After(250 * time.Millisecond):
	}
	close(allowProducerReturn)
	if !returnedWithinBound {
		<-shutdownDone
		t.Fatal("hub producer shutdown ignored its bound while a producer was wedged")
	}
}

func TestRestartV3_ConfirmRetriesConnectionRefusedUntilChildBinds(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	lease := &phaseGLease{order: order}
	child := &phaseGChildHandle{order: order, pid: 4241}
	marker := &phaseGMarkerStore{}
	listener := &phaseGListener{order: order}
	ids := []string{"handoff-confirm-retry", "generation-confirm-retry"}
	attempts := 0
	deadlines := phaseGDeadlines(&now)
	deadlines.Bind = 500 * time.Millisecond
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
		Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: deadlines,
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x70}, 32), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			attempts++
			if attempts <= 3 {
				return fmt.Errorf("probe restart standby: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})
			}
			return nil
		},
		CloseHub:             func(context.Context) {},
		WaitGrace:            func(context.Context, time.Duration) error { return nil },
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}

	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	started.AcknowledgeResponseFlushed()
	result := <-started.Done
	if result.Err != nil || !result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want confirmed handoff without rollback", result)
	}
	if attempts != 4 {
		t.Fatalf("confirm attempts = %d, want 4 after three transient connection refusals", attempts)
	}
	if lease.releaseCnt != 1 || child.terminated != 0 || child.detached != 1 {
		t.Fatalf("release=%d terminate=%d detach=%d, want 1/0/1", lease.releaseCnt, child.terminated, child.detached)
	}
}

func TestRestartV3_SamePort_EnterGraceFailureRestoresLiveListenerWithoutRebind(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	lease := &phaseGLease{order: order}
	child := &phaseGChildHandle{order: order, pid: 4240}
	listener := &phaseGListener{order: order, enterGraceErr: errors.New("grace admission failed")}
	marker := &phaseGMarkerStore{}
	ids := []string{"handoff-live-listener-rollback", "generation-live-listener-rollback"}
	confirmCalls := 0
	exits := 0
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 9125, nil }, ParentPID: 1111,
		Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x6f}, 32), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { order.add("spawn"); return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			confirmCalls++
			return nil
		},
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() { exits++ },
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}

	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	started.AcknowledgeResponseFlushed()
	result := <-started.Done
	if result.Err == nil || result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want proved pre-release rollback with retained lease", result)
	}
	if listener.restoredFull != 1 || listener.servedFull != 0 {
		t.Fatalf("restore-full=%d serve-full=%d, want 1/0 for retained listener", listener.restoredFull, listener.servedFull)
	}
	if got := order.snapshot(); strings.Contains(","+strings.Join(got, ",")+",", ",bind-for-recovery,") {
		t.Fatalf("rollback order = %v, BindForRecovery must not run while original listener is live", got)
	}
	if lease.releaseCnt != 0 || lease.reacquires != 0 || exits != 0 || confirmCalls != 0 {
		t.Fatalf("release=%d reacquire=%d exits=%d confirm=%d, want all zero", lease.releaseCnt, lease.reacquires, exits, confirmCalls)
	}
	if marker.record != nil || marker.clears != 1 || child.terminated != 1 || child.detached != 0 {
		t.Fatalf("marker=%+v clears=%d terminate=%d detach=%d, want nil/1/1/0", marker.record, marker.clears, child.terminated, child.detached)
	}
}

func TestRestartV3_SamePort_CloseTimeoutAfterPhysicalCloseRebindsForRollback(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	lease := &phaseGLease{order: order}
	child := &phaseGChildHandle{order: order, pid: 4246}
	listener := &phaseGListener{
		order:    order,
		closeErr: phaseGPhysicalCloseWaitError{err: context.DeadlineExceeded},
		rebound:  phaseGNetListener{},
	}
	marker := &phaseGMarkerStore{}
	ids := []string{"handoff-close-timeout", "generation-close-timeout"}
	exits := 0
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 9125, nil }, ParentPID: 1111,
		Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x71}, 32), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			return errors.New("confirm must not run after close timeout")
		},
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() { exits++ },
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}

	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	result := <-started.Done
	if result.Err == nil || result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want proved rollback after physical close timeout", result)
	}
	if listener.servedFull != 1 || listener.restoredFull != 0 {
		t.Fatalf("serve-full=%d restore-full=%d, want recovery rebind 1/0", listener.servedFull, listener.restoredFull)
	}
	if child.terminated != 1 || lease.releaseCnt != 0 || exits != 0 || marker.record != nil || marker.clears != 1 {
		t.Fatalf("terminate=%d release=%d exits=%d marker=%+v clears=%d", child.terminated, lease.releaseCnt, exits, marker.record, marker.clears)
	}
}

func TestRestartV3_NoncePathIsGenerationBoundAndStaleGenerationCannotConsumeNext(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	stateDir := apitest.HardenedTempDir(t)
	order := &phaseGOrder{}
	ids := []string{"handoff-a", "generation-a", "handoff-b", "generation-b"}
	marker := &phaseGMarkerStore{}
	var handoffs []SelfRestartHandoff
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: stateDir,
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: os.Getpid(),
		Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order}, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{byte(len(handoffs) + 1)}, 32), nil },
		Spawn: func(handoff SelfRestartHandoff) (RestartParentChild, error) {
			handoffs = append(handoffs, handoff)
			return nil, errors.New("synthetic spawn failure")
		},
		Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	for generation := 0; generation < 2; generation++ {
		if _, err := coordinator.Start(); err == nil || !strings.Contains(err.Error(), "synthetic spawn failure") {
			t.Fatalf("generation %d Start error = %v, want synthetic spawn failure", generation, err)
		}
	}
	if len(handoffs) != 2 {
		t.Fatalf("captured handoffs = %d, want 2", len(handoffs))
	}
	if handoffs[0].NoncePath == handoffs[1].NoncePath {
		t.Errorf("generation A and B nonce paths are both %q; want distinct generation-bound leaves", handoffs[0].NoncePath)
	}

	staleNonce := bytes.Repeat([]byte{0xa1}, authenticatedReadinessNonceBytes)
	if err := api.WriteStateFileBytesAtomic(handoffs[0].NoncePath, staleNonce); err != nil {
		t.Fatalf("write stale generation-A nonce: %v", err)
	}
	staleForB := handoffs[1]
	staleForB.NoncePath = handoffs[0].NoncePath
	raw, err := EncodeSelfRestartHandoff(staleForB)
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}
	child, consumeErr := NewSpawnedGUIChildFromEnvironment(raw, os.Getpid(), stateDir)
	if child != nil {
		child.Close()
	}
	if consumeErr == nil {
		t.Error("generation B consumed generation A's stale nonce leaf; want canonical generation mismatch")
	}
	got, readErr := os.ReadFile(handoffs[0].NoncePath)
	if readErr != nil || !bytes.Equal(got, staleNonce) {
		t.Fatalf("stale generation-A nonce was consumed or altered: bytes=%x err=%v", got, readErr)
	}
}

func TestRestartV3_BeginSweepsStaleGenerationNonceAndLock(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	stateDir := apitest.HardenedTempDir(t)
	staleNoncePath := restartNoncePath(stateDir, "stale-generation")
	if err := api.WriteStateFileBytesAtomic(staleNoncePath, bytes.Repeat([]byte{0xa5}, authenticatedReadinessNonceBytes)); err != nil {
		t.Fatalf("write stale nonce generation: %v", err)
	}
	staleLockPath := staleNoncePath + ".lock"
	if _, err := os.Stat(staleNoncePath); err != nil {
		t.Fatalf("stale nonce precondition: %v", err)
	}
	if _, err := os.Stat(staleLockPath); err != nil {
		t.Fatalf("stale lock precondition: %v", err)
	}

	order := &phaseGOrder{}
	ids := []string{"handoff-sweep", "generation-sweep"}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: stateDir,
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
		Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order}, FullHandler: http.NotFoundHandler(), MarkerStore: &phaseGMarkerStore{},
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0xa6}, authenticatedReadinessNonceBytes), nil },
		Spawn: func(SelfRestartHandoff) (RestartParentChild, error) {
			return nil, errors.New("synthetic spawn failure after sweep")
		},
		Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	if _, err := coordinator.Start(); err == nil || !strings.Contains(err.Error(), "synthetic spawn failure after sweep") {
		t.Fatalf("Start error = %v, want post-sweep synthetic spawn failure", err)
	}
	for _, path := range []string{staleNoncePath, staleLockPath} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale generation residue %q survived Begin: %v", path, err)
		}
	}
}

func TestRestartV3_PostBeginCleanupFailureTerminalizesMarkerBeforeRunReset(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	clearErr := errors.New("synthetic marker removal failure")
	marker := &phaseGMarkerStore{clearErr: clearErr}
	ids := []string{"handoff-cleanup", "generation-cleanup"}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
		Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order}, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines:            phaseGDeadlines(&now),
		NewID:                func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:             func() ([]byte, error) { return nil, errors.New("synthetic nonce creation failure") },
		Spawn:                func(SelfRestartHandoff) (RestartParentChild, error) { return nil, errors.New("spawn must not run") },
		Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}

	if _, err := coordinator.Start(); !errors.Is(err, clearErr) {
		t.Fatalf("Start error = %v, want surfaced marker cleanup failure", err)
	}
	if marker.record == nil || marker.record.Generation != "generation-cleanup" || marker.record.Phase != HandoffPhaseInterrupted || marker.record.Phase.nonterminal() {
		t.Fatalf("marker after cleanup failure = %+v, want terminal interrupted generation", marker.record)
	}
	if marker.interrupts != 1 || marker.record.ReasonCode != "gui-restart-pre-accept-cleanup-failed" {
		t.Fatalf("interrupts=%d marker=%+v, want one pre-accept cleanup terminalization", marker.interrupts, marker.record)
	}
	if _, err := coordinator.Start(); !errors.Is(err, ErrRestartAlreadyInProgress) {
		t.Fatalf("second Start error = %v, want in-memory guard retained after unproved residue cleanup", err)
	}
}

func TestRestartV3_PostBeginMarkerClearWithNonceCleanupFailureDoesNotWedgeRun(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	marker := &phaseGMarkerStore{}
	ids := []string{"handoff-cleanup-a", "generation-cleanup-a", "handoff-cleanup-b", "generation-cleanup-b"}
	removeErr := errors.New("synthetic nonce removal failure")
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
		Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order}, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines:   phaseGDeadlines(&now),
		NewID:       func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:    func() ([]byte, error) { return bytes.Repeat([]byte{0x74}, authenticatedReadinessNonceBytes), nil },
		RemoveNonce: func(string) error { return removeErr },
		Spawn: func(SelfRestartHandoff) (RestartParentChild, error) {
			return nil, errors.New("synthetic spawn failure")
		},
		Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	if _, err := coordinator.Start(); err == nil || !errors.Is(err, removeErr) {
		t.Fatalf("first Start error = %v, want nonce cleanup failure", err)
	}
	if marker.record != nil || marker.interrupts != 0 {
		t.Fatalf("marker after proved clear = %+v interrupts=%d, want no retained marker", marker.record, marker.interrupts)
	}
	if _, err := coordinator.Start(); errors.Is(err, ErrRestartAlreadyInProgress) {
		t.Fatalf("second Start remained permanently wedged: %v", err)
	}
}

type phaseGClearSettlementStore struct {
	*HandoffMarkerStore
	interrupts int
}

func (s *phaseGClearSettlementStore) Interrupt(generation, reason, action string) (*HandoffMarkerRecord, error) {
	s.interrupts++
	return s.HandoffMarkerStore.Interrupt(generation, reason, action)
}

func TestRestartV3_ClearReleaseFailureKeepsRestoredIncumbent(t *testing.T) {
	for _, preAccept := range []bool{false, true} {
		t.Run(fmt.Sprintf("preAccept=%t", preAccept), func(t *testing.T) {
			now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
			stateDir := apitest.HardenedTempDir(t)
			deadlines := restartTestDeadlines(&now)
			store := &phaseGClearSettlementStore{HandoffMarkerStore: NewHandoffMarkerStore(stateDir, deadlines)}
			unlockErr := errors.New("injected record release error after marker removal")
			rollbackErr := errors.New("synthetic pre-release failure")
			nonceErr := errors.New("synthetic nonce cleanup failure")
			detachErr := errors.New("synthetic retained-handle cleanup failure")
			unlocks := 0
			store.unlockRecordLock = func(lock *flock.Flock) error {
				unlocks++
				if err := lock.Unlock(); err != nil {
					return err
				}
				if unlocks == 2 {
					return unlockErr
				}
				return nil
			}
			order := &phaseGOrder{}
			listener := &phaseGListener{order: order}
			lease := &phaseGLease{order: order}
			child := &phaseGChildHandle{order: order, pid: 4242, detachErr: detachErr}
			events := &phaseFEvents{}
			exits := 0
			coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
				Context: context.Background(), StateDir: stateDir,
				OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil },
				ParentPID: 1111, Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: store,
				Deadlines: phaseGDeadlines(&now), Events: events,
				NewNonce: func() ([]byte, error) { return bytes.Repeat([]byte{0x74}, authenticatedReadinessNonceBytes), nil },
				RemoveNonce: func(path string) error {
					if err := os.Remove(path); err != nil {
						return err
					}
					if preAccept {
						return nonceErr
					}
					return nil
				},
				Spawn: func(SelfRestartHandoff) (RestartParentChild, error) {
					if preAccept {
						return child, rollbackErr
					}
					return child, nil
				},
				Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return rollbackErr },
				CloseHub:             func(context.Context) { order.add("hub-close") },
				ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
				ExitReleaseFailure:   func() {},
				Exit:                 func() { exits++ },
			})
			if err != nil {
				t.Fatal(err)
			}
			start, fault := coordinator.Start()
			if !preAccept {
				if fault != nil {
					t.Fatal(fault)
				}
				start.AcknowledgeResponseFlushed()
				result := <-start.Done
				fault = result.Err
				if result.ParentLeaseReleased || listener.restoredFull != 1 || child.terminated != 1 || child.detached != 0 {
					t.Errorf("ordinary rollback result=%+v operations=%v", result, order.snapshot())
				}
			}
			if !errors.Is(fault, rollbackErr) || !errors.Is(fault, unlockErr) || store.interrupts != 0 || lease.releaseCnt != 0 || exits != 0 {
				t.Errorf("clear release fault=%v interrupts=%d unlocks=%d lease releases=%d exits=%d", fault, store.interrupts, unlocks, lease.releaseCnt, exits)
			}
			if preAccept && (!errors.Is(fault, nonceErr) || !errors.Is(fault, detachErr)) {
				t.Errorf("pre-accept clear lost earlier cleanup failures: %v", fault)
			}
			marker, readErr := NewHandoffMarkerStore(stateDir, deadlines).Read()
			if marker != nil || readErr != nil {
				t.Errorf("independent read after removal=%+v, %v", marker, readErr)
			}
			retry, retryErr := coordinator.Start()
			if retry.HandoffID != "" || !errors.Is(retryErr, unlockErr) {
				t.Errorf("later start=%+v error=%v", retry, retryErr)
			}
			if got := strings.Join(events.types(), ","); !strings.Contains(got, "gui-restart-marker-settlement-failed") {
				t.Errorf("no clear-settlement diagnostic: %s", got)
			}
			for _, event := range events.snapshot() {
				if event.Body["phase"] == HandoffPhaseInterrupted {
					t.Errorf("unconfirmed clear published unsupported interrupted progress: %+v", event)
				}
			}
		})
	}
}

func TestRestartV3_ParentLeaseReleaseFaultDoesNotClaimRelease(t *testing.T) {
	for _, failedRollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("failedRollback=%t", failedRollback), func(t *testing.T) {
			now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
			stateDir := apitest.HardenedTempDir(t)
			store := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now))
			releaseErr := errors.New("injected owner lease release fault")
			order := &phaseGOrder{}
			lease := &phaseGLease{order: order, releaseErr: releaseErr}
			listener := &phaseGListener{order: order}
			detachErr := errors.New("synthetic retained-child detach failure")
			child := &phaseGChildHandle{order: order, pid: 4242, detachErr: detachErr}
			restoreErr := errors.New("synthetic incumbent restore failure")
			if failedRollback {
				listener.restoreErr = restoreErr
			}
			graces, exits := 0, 0
			var reported error
			diagnosticErr := errors.New("synthetic failure to persist release diagnostic")
			coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
				Context: context.Background(), StateDir: stateDir,
				OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil },
				ParentPID: 1111, Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: store,
				Deadlines: phaseGDeadlines(&now),
				NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x74}, authenticatedReadinessNonceBytes), nil },
				Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { return child, nil },
				Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
					if failedRollback {
						return errors.New("synthetic child proof failure")
					}
					return nil
				},
				WaitGrace: func(context.Context, time.Duration) error { graces++; return nil },
				CloseHub:  func(context.Context) { order.add("hub-close") },
				Exit:      func() { exits++ },
				ReportReleaseFailure: func(cause error) error {
					reported = cause
					order.add("release-failure-report")
					return diagnosticErr
				},
				ExitReleaseFailure: func() {
					order.add("release-failure-exit")
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			start, err := coordinator.Start()
			if err != nil {
				t.Fatal(err)
			}
			start.AcknowledgeResponseFlushed()
			result := <-start.Done
			if result.ParentLeaseReleased || !errors.Is(result.Err, releaseErr) || !errors.Is(result.Err, diagnosticErr) ||
				!errors.Is(reported, releaseErr) || !errors.Is(reported, detachErr) || lease.releaseCnt != 1 ||
				child.detached != 1 || graces != 0 || exits != 0 {
				t.Errorf("lease failure result=%+v operations=%v grace waits=%d clean exits=%d", result, order.snapshot(), graces, exits)
			}
			if operations := strings.Join(order.snapshot(), ","); !strings.HasSuffix(operations, "release-failure-report,release-failure-exit") {
				t.Errorf("failure report must complete before exit: %s", operations)
			}
			if failedRollback {
				if child.terminated != 1 || !errors.Is(result.Err, restoreErr) {
					t.Errorf("failed rollback did not retain earlier outcomes: result=%+v operations=%v", result, order.snapshot())
				}
			} else {
				if child.terminated != 0 || listener.grace == nil || listener.grace.released.Load() {
					t.Errorf("uncertain release advertised grace or touched candidate: operations=%v", order.snapshot())
				}
				marker, err := store.Read()
				if err != nil || marker == nil || marker.Phase != HandoffPhaseReserved || marker.Generation != start.Generation {
					t.Errorf("recovery reservation=%+v error=%v", marker, err)
				}
			}
		})
	}
}

func TestRestartV3_ParentChecksInheritedSettlementBeforeRestartPreparation(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	stateDir := apitest.HardenedTempDir(t)
	store := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now))
	settled := store.DeferBeginUntilChildSettled()
	defer settled()
	order := &phaseGOrder{}
	preparations := 0
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: stateDir,
		OldPort:    func() int { return 9125 },
		TargetPort: func(int) (int, error) { preparations++; return 19125, nil },
		ParentPID:  1111, Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order},
		FullHandler: http.NotFoundHandler(), MarkerStore: store, Deadlines: phaseGDeadlines(&now),
		Spawn: func(SelfRestartHandoff) (RestartParentChild, error) {
			return nil, errors.New("unexpected spawn during inherited settlement")
		},
		Confirm:  func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub: func(context.Context) {}, Exit: func() {}, ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t), ExitReleaseFailure: func() {},
	})
	if err != nil {
		t.Fatal(err)
	}
	start, err := coordinator.Start()
	if err == nil || start.HandoffID != "" || preparations != 0 {
		t.Fatalf("restart while inherited handoff settles: start=%+v error=%v preparations=%d", start, err, preparations)
	}
}

func TestRestartV3_ParentKeepsServingWhenMarkerReleaseFails(t *testing.T) {
	releaseErr := errors.New("injected record lock release failure")
	reapErr := errors.New("injected retained child reap failure")
	restoreErr := errors.New("injected incumbent restoration failure")
	for _, tc := range []struct {
		name         string
		failUnlock   int
		target       int
		failRecovery bool
	}{
		{name: "begin", failUnlock: 1, target: 19125},
		{name: "reserve same port rebind", failUnlock: 2, target: 9125},
		{name: "reserve changed port restore", failUnlock: 2, target: 19125},
		{name: "reserve still reports cleanup and listener errors", failUnlock: 2, target: 19125, failRecovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
			stateDir := apitest.HardenedTempDir(t)
			store := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now))
			unlocks := 0
			store.unlockRecordLock = func(lock *flock.Flock) error {
				unlocks++
				if err := lock.Unlock(); err != nil {
					return err
				}
				if unlocks == tc.failUnlock {
					return releaseErr
				}
				return nil
			}
			order := &phaseGOrder{}
			lease := &phaseGLease{order: order}
			listener := &phaseGListener{order: order}
			child := &phaseGChildHandle{order: order, pid: 4242}
			if tc.failRecovery {
				child.terminateErr = reapErr
				listener.restoreErr = restoreErr
			}
			ids, spawns, exits := 0, 0, 0
			coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
				Context: context.Background(), StateDir: stateDir,
				OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return tc.target, nil },
				ParentPID: 1111, Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(),
				MarkerStore: store, OwnerLifecycle: &GUIOwnerLifecycle{}, Deadlines: phaseGDeadlines(&now),
				NewID:                func() (string, error) { ids++; return fmt.Sprintf("synthetic-%d", ids), nil },
				NewNonce:             func() ([]byte, error) { return bytes.Repeat([]byte{0x74}, authenticatedReadinessNonceBytes), nil },
				Spawn:                func(SelfRestartHandoff) (RestartParentChild, error) { spawns++; return child, nil },
				Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
				CloseHub:             func(context.Context) { order.add("hub-close") },
				ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
				ExitReleaseFailure:   func() {},
				Exit:                 func() { exits++ },
			})
			if err != nil {
				t.Fatal(err)
			}
			start, err := coordinator.Start()
			wantPhase := HandoffPhaseInProgress
			if tc.failUnlock == 1 {
				if !errors.Is(err, releaseErr) || start.HandoffID != "" || spawns != 0 {
					t.Fatalf("begin fault: start=%+v error=%v spawns=%d", start, err, spawns)
				}
			} else {
				if err != nil {
					t.Fatalf("start reservation scenario: %v", err)
				}
				start.AcknowledgeResponseFlushed()
				result := <-start.Done
				if !errors.Is(result.Err, releaseErr) || result.ParentLeaseReleased {
					t.Errorf("reservation fault: result=%+v", result)
				}
				if child.terminated != 1 || child.detached != 0 ||
					(tc.target == 9125 && listener.servedFull != 1) ||
					(tc.target != 9125 && listener.restoredFull != 1) {
					t.Errorf("termination/restoration calls=%v", order.snapshot())
				}
				if tc.failRecovery && (!errors.Is(result.Err, reapErr) || !errors.Is(result.Err, restoreErr)) {
					t.Errorf("result did not retain cleanup and restore failures: %v", result.Err)
				}
				wantPhase = HandoffPhaseReserved
			}
			observed, readErr := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now)).Read()
			if readErr != nil || observed == nil || observed.Phase != wantPhase {
				t.Errorf("readback=%+v error=%v, want %s", observed, readErr, wantPhase)
			}
			second, secondErr := coordinator.Start()
			if secondErr == nil && second.Done != nil {
				second.AcknowledgeResponseFlushed()
				<-second.Done
			}
			if second.HandoffID != "" || !errors.Is(secondErr, releaseErr) {
				t.Errorf("later start=%+v error=%v, want held admission with original cause", second, secondErr)
			}
			server := NewServer(Config{Port: 9125, RestartV3Enabled: true})
			defer server.Broadcaster().Close()
			server.restartCoordinator = coordinator
			response := httptest.NewRecorder()
			server.guiRestartV3Handler(response)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "gui-restart-marker-release-unconfirmed") ||
				strings.Contains(response.Body.String(), `"handoff_id"`) {
				t.Errorf("restart API advertised a held handoff: status=%d body=%s", response.Code, response.Body)
			}
			if lease.releaseCnt != 0 || exits != 0 || unlocks != tc.failUnlock {
				t.Errorf("release/exit/mutation after fault: lease=%d exits=%d record unlocks=%d", lease.releaseCnt, exits, unlocks)
			}
		})
	}
}

func TestRestartV3_PortChange_ParentClosesHubBeforeFlockReleaseThenChildActivatesImmediately(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	stateDir := apitest.HardenedTempDir(t)
	order := &phaseGOrder{}
	child := &phaseGChildHandle{order: order, pid: 4242}
	lease := &phaseGLease{order: order}
	lease.onRelease = func() { order.add("child-activates") }
	ids := []string{"handoff-g1", "generation-g1"}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context:     context.Background(),
		StateDir:    stateDir,
		OldPort:     func() int { return 9125 },
		TargetPort:  func(int) (int, error) { return 19125, nil },
		ParentPID:   1111,
		Lease:       lease,
		Listener:    &phaseGListener{order: order},
		FullHandler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		MarkerStore: NewHandoffMarkerStore(stateDir, RestartDeadlines{
			Now: phaseGNow(&now), RecordLock: time.Second, Freshness: 3 * time.Minute,
			Reservation: 10 * time.Second, Proof: 10 * time.Second, Bind: 2 * time.Second,
			Quiesce: 5 * time.Second, Rollback: 5 * time.Second, Grace: 5 * time.Second,
		}),
		Deadlines: RestartDeadlines{
			Now: phaseGNow(&now), RecordLock: time.Second, Freshness: 3 * time.Minute,
			Reservation: 10 * time.Second, Proof: 10 * time.Second, Bind: 2 * time.Second,
			Quiesce: 5 * time.Second, Rollback: 5 * time.Second, Grace: 5 * time.Second,
		},
		NewID: func() (string, error) {
			id := ids[0]
			ids = ids[1:]
			return id, nil
		},
		NewNonce: func() ([]byte, error) { return bytes.Repeat([]byte{0x71}, 32), nil },
		Spawn: func(handoff SelfRestartHandoff) (RestartParentChild, error) {
			order.add("spawn")
			if handoff.TargetPort != 19125 || handoff.OldPort != 9125 {
				t.Fatalf("spawn handoff ports = %d->%d, want 9125->19125", handoff.OldPort, handoff.TargetPort)
			}
			return child, nil
		},
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			order.add("confirm-authenticated-standby")
			return nil
		},
		Events: &phaseFEvents{},
		CloseHub: func(context.Context) {
			order.add("hub-close")
		},
		WaitGrace: func(context.Context, time.Duration) error {
			order.add("grace-finished")
			return nil
		},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() { order.add("process-exit") },
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}

	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	started.AcknowledgeResponseFlushed()
	result := <-started.Done
	if result.Err != nil || !result.ParentLeaseReleased {
		t.Fatalf("coordinator result = %+v, want successful released handoff", result)
	}
	got := order.snapshot()
	want := []string{
		"spawn", "confirm-authenticated-standby", "enter-grace", "hub-close",
		"flock-release", "child-activates", "child-detach", "grace-finished",
		"close-gui-listener", "process-exit",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("handoff order = %v, want %v", got, want)
	}
	if lease.releaseCnt != 1 || child.detached != 1 || child.terminated != 0 {
		t.Fatalf("release=%d detach=%d terminate=%d, want 1/1/0", lease.releaseCnt, child.detached, child.terminated)
	}
}

func TestRestartV3_SamePort_PreReleaseRollbackRetainsLeaseAndRebindsWithoutReacquire(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	lease := &phaseGLease{order: order}
	child := &phaseGChildHandle{order: order, pid: 4243}
	listener := &phaseGListener{order: order, rebound: phaseGNetListener{}}
	marker := &phaseGMarkerStore{reserveErr: errors.New("reservation failed")}
	exits := 0
	ids := []string{"handoff-g2", "generation-g2"}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 9125, nil }, ParentPID: 1111,
		Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x72}, 32), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { order.add("spawn"); return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			order.add("confirm-authenticated-standby")
			return nil
		},
		CloseHub:             func(context.Context) { order.add("hub-close") },
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() { exits++ },
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	started.AcknowledgeResponseFlushed()
	result := <-started.Done
	if result.Err == nil || result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want pre-release rollback error with retained lease", result)
	}
	if lease.releaseCnt != 0 || lease.reacquires != 0 {
		t.Fatalf("release=%d reacquire=%d, want 0/0", lease.releaseCnt, lease.reacquires)
	}
	if child.terminated != 1 || listener.servedFull != 1 || marker.clears != 1 || marker.record != nil {
		t.Fatalf("terminate=%d served-full=%d clears=%d marker=%+v", child.terminated, listener.servedFull, marker.clears, marker.record)
	}
	if exits != 0 {
		t.Fatalf("process exits = %d, want 0 after proved rollback", exits)
	}
	want := []string{"spawn", "enter-grace", "close-gui-listener", "confirm-authenticated-standby", "child-terminate", "bind-for-recovery", "serve-full"}
	if got := order.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rollback order = %v, want %v", got, want)
	}
}

func TestRestartV3_SamePort_TerminalConfirmFailureTerminatesUnauthenticatedChildBeforeRecoveryBind(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	lease := &phaseGLease{order: order}
	childAlive := true
	child := &phaseGChildHandle{order: order, pid: 4247}
	listener := &phaseGListener{order: order}
	child.onTerminate = func() { childAlive = false }
	listener.bindForRecovery = func(context.Context, int) (net.Listener, error) {
		if childAlive {
			return nil, errors.New("standby child still owns old port")
		}
		return phaseGNetListener{}, nil
	}
	marker := &phaseGMarkerStore{}
	ids := []string{"handoff-terminal-confirm", "generation-terminal-confirm"}
	exits := 0
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 9125, nil }, ParentPID: 1111,
		Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x75}, authenticatedReadinessNonceBytes), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			return errors.New("terminal proof wire mismatch")
		},
		CloseHub:             func(context.Context) {},
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() { exits++ },
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	result := <-started.Done
	if result.Err == nil || result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want proved pre-release rollback", result)
	}
	if child.terminated != 1 || childAlive || listener.servedFull != 1 || listener.restoredFull != 0 {
		t.Fatalf("terminate=%d childAlive=%v serve-full=%d restore-full=%d", child.terminated, childAlive, listener.servedFull, listener.restoredFull)
	}
	if lease.releaseCnt != 0 || exits != 0 || marker.record != nil || marker.clears != 1 {
		t.Fatalf("release=%d exits=%d marker=%+v clears=%d", lease.releaseCnt, exits, marker.record, marker.clears)
	}
}

func TestRestartV3_PreReleaseRollbackFailureInterruptsReleasesLeaseAndExits(t *testing.T) {
	for _, tc := range []struct {
		name          string
		interruptErr  error
		wantReason    string
		wantInterrupt int
	}{
		{name: "interrupted marker written", wantReason: "gui-restart-pre-release-rollback-failed", wantInterrupt: 1},
		{name: "interrupted marker write fails", interruptErr: errors.New("marker write failed"), wantReason: "gui-restart-marker-write-failed", wantInterrupt: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
			order := &phaseGOrder{}
			lease := &phaseGLease{order: order}
			child := &phaseGChildHandle{order: order, pid: 4244}
			listener := &phaseGListener{order: order, restoreErr: errors.New("full handler restoration failed")}
			marker := &phaseGMarkerStore{reserveErr: errors.New("reservation failed"), interruptErr: tc.interruptErr}
			events := &phaseFEvents{}
			exits := 0
			ids := []string{"handoff-g3", "generation-g3"}
			coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
				Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
				OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
				Lease: lease, Listener: listener, FullHandler: http.NotFoundHandler(), MarkerStore: marker,
				Deadlines:            phaseGDeadlines(&now),
				NewID:                func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
				NewNonce:             func() ([]byte, error) { return bytes.Repeat([]byte{0x73}, 32), nil },
				Spawn:                func(SelfRestartHandoff) (RestartParentChild, error) { order.add("spawn"); return child, nil },
				Confirm:              func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
				Events:               events,
				CloseHub:             func(context.Context) { order.add("hub-close") },
				ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
				ExitReleaseFailure:   func() {},
				Exit:                 func() { exits++ },
			})
			if err != nil {
				t.Fatalf("NewRestartCoordinator: %v", err)
			}
			started, err := coordinator.Start()
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			started.AcknowledgeResponseFlushed()
			result := <-started.Done
			if result.Err == nil || !result.ParentLeaseReleased {
				t.Fatalf("result = %+v, want terminal rollback failure", result)
			}
			if lease.releaseCnt != 1 || child.terminated != 1 || child.detached != 1 || exits != 1 {
				t.Fatalf("release=%d terminate=%d detach=%d exits=%d, want 1/1/1/1", lease.releaseCnt, child.terminated, child.detached, exits)
			}
			if marker.interrupts != tc.wantInterrupt {
				t.Fatalf("interrupt writes = %d, want %d", marker.interrupts, tc.wantInterrupt)
			}
			if tc.interruptErr == nil && (marker.record == nil || marker.record.Phase != HandoffPhaseInterrupted) {
				t.Fatalf("marker = %+v, want interrupted", marker.record)
			}
			foundReason := false
			var terminalEvent Event
			for _, event := range events.snapshot() {
				if event.Body["reason_code"] == tc.wantReason || event.Body["failure_id"] == tc.wantReason {
					foundReason = true
					terminalEvent = event
				}
			}
			if !foundReason {
				t.Fatalf("events = %+v, want reason %q", events.snapshot(), tc.wantReason)
			}
			if tc.interruptErr != nil {
				if !errors.Is(result.Err, tc.interruptErr) || terminalEvent.Type != "gui-restart-marker-settlement-failed" ||
					terminalEvent.Body["phase"] != nil || terminalEvent.Body["outcome"] != "not-applied" {
					t.Fatalf("unapplied interrupt result=%v diagnostic=%+v", result.Err, terminalEvent)
				}
			} else if terminalEvent.Type != "gui-restart-progress" || terminalEvent.Body["phase"] != HandoffPhaseInterrupted {
				t.Fatalf("terminal event = %#v, want gui-restart-progress/interrupted with body reason_code", terminalEvent)
			}
		})
	}
}

func TestRestartV3_ParentPerformsNoProtocolWriteWaitTerminateOrReclaimAfterRelease(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	order := &phaseGOrder{}
	released := false
	lease := &phaseGLease{order: order, onRelease: func() { released = true }}
	child := &phaseGChildHandle{order: order, pid: 4245}
	listener := &phaseGListener{order: order}
	marker := &phaseGMarkerStore{}
	postReleaseMarkerWrites := 0
	guardedMarker := &phaseGPostReleaseMarkerStore{
		inner:             marker,
		released:          func() bool { return released },
		postReleaseWrites: &postReleaseMarkerWrites,
	}
	postReleaseWaits := 0
	postReleaseBinds := 0
	ids := []string{"handoff-g4", "generation-g4"}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: context.Background(), StateDir: apitest.HardenedTempDir(t),
		OldPort: func() int { return 9125 }, TargetPort: func(int) (int, error) { return 19125, nil }, ParentPID: 1111,
		Lease: lease, Listener: &phaseGPostReleaseListener{
			phaseGListener:   listener,
			released:         func() bool { return released },
			postReleaseBinds: &postReleaseBinds,
		}, FullHandler: http.NotFoundHandler(), MarkerStore: guardedMarker,
		Deadlines: phaseGDeadlines(&now),
		NewID:     func() (string, error) { id := ids[0]; ids = ids[1:]; return id, nil },
		NewNonce:  func() ([]byte, error) { return bytes.Repeat([]byte{0x74}, 32), nil },
		Spawn:     func(SelfRestartHandoff) (RestartParentChild, error) { return child, nil },
		Confirm: func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error {
			if released {
				postReleaseWaits++
			}
			return nil
		},
		CloseHub:             func(context.Context) {},
		WaitGrace:            func(context.Context, time.Duration) error { return nil },
		ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t),
		ExitReleaseFailure:   func() {},
		Exit:                 func() {},
	})
	if err != nil {
		t.Fatalf("NewRestartCoordinator: %v", err)
	}
	started, err := coordinator.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	started.AcknowledgeResponseFlushed()
	result := <-started.Done
	if result.Err != nil || !result.ParentLeaseReleased {
		t.Fatalf("result = %+v, want successful handoff", result)
	}
	if postReleaseMarkerWrites != 0 || postReleaseWaits != 0 || postReleaseBinds != 0 || child.terminated != 0 || lease.reacquires != 0 {
		t.Fatalf("post-release marker=%d wait=%d bind=%d terminate=%d reacquire=%d, want all zero",
			postReleaseMarkerWrites, postReleaseWaits, postReleaseBinds, child.terminated, lease.reacquires)
	}
	if lease.releaseCnt != 1 || child.detached != 1 {
		t.Fatalf("release=%d detach=%d, want exactly 1/1", lease.releaseCnt, child.detached)
	}
}

type phaseGPostReleaseMarkerStore struct {
	inner             RestartCoordinatorMarkerStore
	released          func() bool
	postReleaseWrites *int
}

func (s *phaseGPostReleaseMarkerStore) count() {
	if s.released() {
		*s.postReleaseWrites++
	}
}

func (s *phaseGPostReleaseMarkerStore) CheckRestartAdmission() error {
	return s.inner.CheckRestartAdmission()
}

func (s *phaseGPostReleaseMarkerStore) Begin(begin HandoffBegin) (*HandoffMarkerRecord, error) {
	s.count()
	return s.inner.Begin(begin)
}

func (s *phaseGPostReleaseMarkerStore) Reserve(generation string, sequence uint64, expires time.Time, hash string, pid int) (*HandoffMarkerRecord, error) {
	s.count()
	return s.inner.Reserve(generation, sequence, expires, hash, pid)
}

func (s *phaseGPostReleaseMarkerStore) Interrupt(generation, reason, action string) (*HandoffMarkerRecord, error) {
	s.count()
	return s.inner.Interrupt(generation, reason, action)
}

func (s *phaseGPostReleaseMarkerStore) ClearAfterProvedPreReleaseRollback(generation string) (bool, error) {
	s.count()
	return s.inner.ClearAfterProvedPreReleaseRollback(generation)
}

type phaseGPostReleaseListener struct {
	*phaseGListener
	released         func() bool
	postReleaseBinds *int
}

func (l *phaseGPostReleaseListener) BindForRecovery(ctx context.Context, port int) (net.Listener, error) {
	if l.released() {
		*l.postReleaseBinds++
	}
	return l.phaseGListener.BindForRecovery(ctx, port)
}

func TestRestartV3_GraceAllowlistRedirectAndMutatorRejection(t *testing.T) {
	eventsCalls := 0
	handler := newRestartGraceHandler("handoff-g6", 19125, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eventsCalls++
		w.WriteHeader(http.StatusNoContent)
	}))

	eventsReq := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	eventsRes := httptest.NewRecorder()
	handler.ServeHTTP(eventsRes, eventsReq)
	if eventsRes.Code != http.StatusNoContent || eventsCalls != 1 {
		t.Fatalf("events status=%d calls=%d, want 204/1", eventsRes.Code, eventsCalls)
	}

	preRelease := httptest.NewRecorder()
	handler.ServeHTTP(preRelease, httptest.NewRequest(http.MethodGet, "/api/gui/restart/redirect?handoff_id=handoff-g6&target_url=https://attacker.invalid/", nil))
	if preRelease.Code != http.StatusAccepted || !strings.Contains(preRelease.Body.String(), `"released":false`) {
		t.Fatalf("pre-release redirect = %d %s, want 202 released:false", preRelease.Code, preRelease.Body.String())
	}

	handler.released.Store(true)
	postRelease := httptest.NewRecorder()
	handler.ServeHTTP(postRelease, httptest.NewRequest(http.MethodGet, "/api/gui/restart/redirect?handoff_id=handoff-g6&target_url=https://attacker.invalid/", nil))
	if postRelease.Code != http.StatusOK || !strings.Contains(postRelease.Body.String(), `"target_url":"http://127.0.0.1:19125/"`) || strings.Contains(postRelease.Body.String(), "attacker.invalid") {
		t.Fatalf("post-release redirect = %d %s, want trusted loopback target only", postRelease.Code, postRelease.Body.String())
	}

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader("{}")),
		httptest.NewRequest(http.MethodGet, "/api/health", nil),
		httptest.NewRequest(http.MethodGet, "/api/gui/restart/redirect?handoff_id=wrong", nil),
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "GUI_RESTART_IN_PROGRESS") {
			t.Fatalf("%s %s = %d %q, want 503 GUI_RESTART_IN_PROGRESS", request.Method, request.URL, response.Code, response.Body.String())
		}
	}
}

func TestRestartV3_GraceNavigationIsBestEffortAndNeverClaimsCommit(t *testing.T) {
	events := &phaseFEvents{}
	coordinator := &RestartCoordinator{deps: RestartCoordinatorDependencies{Events: events}}
	start := RestartCoordinatorStart{
		HandoffID:  "handoff-navigation",
		Generation: "generation-navigation",
		OldPort:    19125,
		TargetPort: 19126,
	}
	coordinator.publishProgress(start, HandoffPhaseReserved, "")

	published := events.snapshot()
	if len(published) != 1 {
		t.Fatalf("published events = %d, want one reserved navigation event", len(published))
	}
	event := published[0]
	if event.Type != "gui-restart-progress" || event.Body["phase"] != HandoffPhaseReserved {
		t.Fatalf("navigation event = %#v, want gui-restart-progress/reserved", event)
	}
	if event.Body["old_port"] != 19125 || event.Body["new_port"] != 19126 || event.Body["same_port"] != false {
		t.Fatalf("navigation ports = %#v, want old=19125 new=19126 same_port=false", event.Body)
	}
	for _, forbidden := range []string{"committed", "child_committed", "activation_committed"} {
		if _, ok := event.Body[forbidden]; ok {
			t.Fatalf("best-effort navigation event asserts %q: %#v", forbidden, event.Body)
		}
	}

	handler := newRestartGraceHandler(start.HandoffID, start.TargetPort, http.NotFoundHandler())
	handler.released.Store(true)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/gui/restart/redirect?handoff_id="+start.HandoffID, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"target_url":"http://127.0.0.1:19126/"`) {
		t.Fatalf("released redirect = %d %s, want trusted best-effort target", response.Code, response.Body.String())
	}
	if strings.Contains(strings.ToLower(response.Body.String()), "committed") {
		t.Fatalf("best-effort redirect claims child commit: %s", response.Body.String())
	}
}

type phaseFLease struct {
	mu       sync.Mutex
	releases int
}

func (l *phaseFLease) Release() {
	l.mu.Lock()
	l.releases++
	l.mu.Unlock()
}

func (l *phaseFLease) releaseCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.releases
}

type phaseFMarkerStore struct {
	mu             sync.Mutex
	record         *HandoffMarkerRecord
	readErr        error
	commitErrs     []error
	interruptErr   error
	commitCalls    int
	interruptCalls int
	commitHook     func()
}

func (s *phaseFMarkerStore) Interrupt(generation, reasonCode, operatorAction string) (*HandoffMarkerRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interruptCalls++
	if s.interruptErr != nil {
		return nil, s.interruptErr
	}
	if s.record == nil || s.record.Generation != generation || !s.record.Phase.nonterminal() {
		return nil, ErrHandoffMarkerStateMismatch
	}
	s.record.Phase = HandoffPhaseInterrupted
	s.record.ReasonCode = reasonCode
	s.record.OperatorAction = operatorAction
	s.record.Sequence++
	copy := *s.record
	return &copy, nil
}

func (s *phaseFMarkerStore) Read() (*HandoffMarkerRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return nil, s.readErr
	}
	if s.record == nil {
		return nil, nil
	}
	copy := *s.record
	return &copy, nil
}

func (s *phaseFMarkerStore) Commit(generation string, boundPort int) (*HandoffMarkerRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCalls++
	if s.commitHook != nil {
		s.commitHook()
	}
	if len(s.commitErrs) > 0 {
		err := s.commitErrs[0]
		s.commitErrs = s.commitErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	if s.record == nil || s.record.Generation != generation || s.record.Phase != HandoffPhaseReserved {
		return nil, ErrHandoffMarkerStateMismatch
	}
	s.record.Phase = HandoffPhaseCommitted
	s.record.NewPort = boundPort
	s.record.Sequence++
	copy := *s.record
	return &copy, nil
}

func (s *phaseFMarkerStore) setRecord(record *HandoffMarkerRecord) {
	s.mu.Lock()
	s.record = record
	s.mu.Unlock()
}

func (s *phaseFMarkerStore) snapshot() (*HandoffMarkerRecord, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var record *HandoffMarkerRecord
	if s.record != nil {
		copy := *s.record
		record = &copy
	}
	return record, s.commitCalls, s.interruptCalls
}

type phaseFStandby struct {
	mu         sync.Mutex
	closes     int
	lastBudget time.Duration
}

func (s *phaseFStandby) CloseListener(ctx context.Context) error {
	s.mu.Lock()
	s.closes++
	if deadline, ok := ctx.Deadline(); ok {
		s.lastBudget = time.Until(deadline)
	}
	s.mu.Unlock()
	return nil
}

func (s *phaseFStandby) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

func (s *phaseFStandby) closeBudget() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastBudget
}

type phaseFEvents struct {
	mu     sync.Mutex
	events []Event
}

type phaseFParentDeathWatcher struct {
	done      chan struct{}
	deathOnce sync.Once
}

func newPhaseFParentDeathWatcher() *phaseFParentDeathWatcher {
	return &phaseFParentDeathWatcher{done: make(chan struct{})}
}

func (w *phaseFParentDeathWatcher) Done() <-chan struct{} { return w.done }

func (w *phaseFParentDeathWatcher) Close() error { return nil }

func (w *phaseFParentDeathWatcher) SignalDeath() {
	w.deathOnce.Do(func() { close(w.done) })
}

func (e *phaseFEvents) Publish(event Event) {
	e.mu.Lock()
	e.events = append(e.events, event)
	e.mu.Unlock()
}

func (e *phaseFEvents) types() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	types := make([]string, len(e.events))
	for i := range e.events {
		types[i] = e.events[i].Type
	}
	return types
}

func (e *phaseFEvents) snapshot() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Event(nil), e.events...)
}

func phaseFChild(stateDir string) *SpawnedGUIChild {
	return &SpawnedGUIChild{
		Handoff: SelfRestartHandoff{
			Version:    1,
			HandoffID:  "handoff-f",
			Generation: "generation-f",
			Sequence:   1,
			OldPort:    9125,
			TargetPort: 19125,
			ParentPID:  1111,
			NoncePath:  restartNoncePath(stateDir, "generation-f"),
		},
		PID:         4242,
		parentDeath: newPhaseFParentDeathWatcher(),
	}
}

func phaseFReservedRecord(now time.Time) *HandoffMarkerRecord {
	return &HandoffMarkerRecord{
		Version:              handoffMarkerVersion,
		Generation:           "generation-f",
		Sequence:             2,
		Phase:                HandoffPhaseReserved,
		Route:                HandoffRoutePortChange,
		OldPort:              9125,
		NewPort:              19125,
		OldPID:               1111,
		ChildPID:             4242,
		DesignatedChildHash:  hashDesignatedChildNonce(bytes.Repeat([]byte{0x5a}, 32)),
		CreatedAt:            now.Add(-time.Second),
		UpdatedAt:            now,
		FreshUntil:           now.Add(3 * time.Minute),
		ReservationExpiresAt: now.Add(10 * time.Second),
	}
}

func TestPhaseFChildNoncePathUsesTestTempDir(t *testing.T) {
	stateDir := t.TempDir()
	child := phaseFChild(stateDir)
	rel, err := filepath.Rel(stateDir, child.Handoff.NoncePath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("fixture nonce path %q is outside test temp dir %q (rel=%q err=%v)", child.Handoff.NoncePath, stateDir, rel, err)
	}
}

func phaseFDependencies(now *time.Time, marker *phaseFMarkerStore, lease *phaseFLease, standby *phaseFStandby, events *phaseFEvents) RestartChildDependencies {
	return RestartChildDependencies{
		MarkerStore: marker,
		Standby:     standby,
		Events:      events,
		Runtime:     NewRestartChildRuntimeSettlement(),
		Deadlines: RestartDeadlines{
			Now:         func() time.Time { return *now },
			Proof:       10 * time.Second,
			Reservation: 10 * time.Second,
		},
		RetryInterval: 10 * time.Millisecond,
		Wait: func(ctx context.Context, d time.Duration) error {
			*now = now.Add(d)
			return ctx.Err()
		},
		Acquire: func(context.Context) (SingleInstanceLease, error) { return lease, nil },
	}
}

func TestRestartV3_NonceRetainedHandleDefeatsPIDReuseAndNeverUsesEnvironment(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	noncePath := restartNoncePath(stateDir, "generation-f")
	nonce := bytes.Repeat([]byte{0x7c}, 32)
	if err := api.WriteStateFileBytesAtomic(noncePath, nonce); err != nil {
		t.Fatalf("write hardened nonce file: %v", err)
	}
	payload := SelfRestartHandoff{
		Version:    1,
		HandoffID:  "handoff-f",
		Generation: "generation-f",
		Sequence:   1,
		OldPort:    9125,
		TargetPort: 19125,
		ParentPID:  os.Getppid(),
		NoncePath:  noncePath,
	}
	raw, err := EncodeSelfRestartHandoff(payload)
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}
	decoded, err := decodeSelfRestartHandoff(raw)
	if err != nil || decoded.NoncePath != noncePath {
		t.Fatalf("handoff environment nonce path = %q, err=%v; want %q", decoded.NoncePath, err, noncePath)
	}
	if strings.Contains(raw, string(nonce)) || strings.Contains(strings.Join(os.Args, "\x00"), string(nonce)) {
		t.Fatal("raw nonce appeared in environment payload or argv")
	}

	child, err := NewSpawnedGUIChildFromEnvironment(raw, 4242, stateDir)
	if err != nil {
		t.Fatalf("NewSpawnedGUIChildFromEnvironment: %v", err)
	}
	t.Cleanup(child.Close)
	if _, err := os.Stat(noncePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("one-shot nonce file still exists after child consumption: %v", err)
	}

	proof, err := child.Readiness.proof("parent-challenge-f")
	if err != nil {
		t.Fatalf("readiness proof: %v", err)
	}
	expected := AuthenticatedReadinessIdentity{
		HandoffID: "handoff-f", Generation: "generation-f", Sequence: 1, PID: 4242, Port: 19125,
	}
	if !VerifyAuthenticatedReadiness(nonce, "parent-challenge-f", proof, expected) {
		t.Fatal("exact retained-child proof did not verify")
	}
	pidReuse := expected
	pidReuse.PID++
	if VerifyAuthenticatedReadiness(nonce, "parent-challenge-f", proof, pidReuse) {
		t.Fatal("same-port PID-reuse identity verified without the matching MAC-bound child")
	}
}

func TestRestartV3_MalformedNonceIsUnlinkedOnConsumeFailure(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	noncePath := restartNoncePath(stateDir, "generation-f")
	if err := api.WriteStateFileBytesAtomic(noncePath, []byte("short")); err != nil {
		t.Fatalf("write malformed nonce file: %v", err)
	}
	raw, err := EncodeSelfRestartHandoff(SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-f", Generation: "generation-f", Sequence: 1,
		OldPort: 9125, TargetPort: 19125, ParentPID: os.Getppid(), NoncePath: noncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}

	if _, err := NewSpawnedGUIChildFromEnvironment(raw, 4242, stateDir); err == nil {
		t.Fatal("malformed nonce unexpectedly produced a spawned child")
	}
	if _, err := os.Stat(noncePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("malformed one-shot nonce survived failed consumption: %v", err)
	}
}

func TestRestartV3_RejectsNonceOutsideCanonicalStateDirBeforeConsume(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	foreignDir := apitest.HardenedTempDir(t)
	foreignNoncePath := restartNoncePath(foreignDir, "generation-f")
	if err := api.WriteStateFileBytesAtomic(foreignNoncePath, bytes.Repeat([]byte{0x65}, 32)); err != nil {
		t.Fatalf("write foreign nonce file: %v", err)
	}
	raw, err := EncodeSelfRestartHandoff(SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-f", Generation: "generation-f", Sequence: 1,
		OldPort: 9125, TargetPort: 19125, ParentPID: os.Getppid(), NoncePath: foreignNoncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}

	if _, err := NewSpawnedGUIChildFromEnvironment(raw, 4242, stateDir); err == nil || !strings.Contains(err.Error(), "canonical state directory") {
		t.Fatalf("foreign nonce path error = %v, want canonical-state-directory refusal", err)
	}
	if _, err := os.Stat(foreignNoncePath); err != nil {
		t.Fatalf("foreign nonce was mutated before path authorization: %v", err)
	}
}

func TestRestartV3_SpawnedChildAcquirePassesDesignatedNonce(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	deadlines := DefaultRestartDeadlines()
	deadlines.Now = func() time.Time { return now }
	stateDir := apitest.HardenedTempDir(t)
	nonce := bytes.Repeat([]byte{0x4d}, 32)
	noncePath := restartNoncePath(stateDir, "generation-f")
	if err := api.WriteStateFileBytesAtomic(noncePath, nonce); err != nil {
		t.Fatalf("write hardened nonce file: %v", err)
	}
	store := NewHandoffMarkerStore(stateDir, deadlines)
	started, err := store.Begin(HandoffBegin{
		Generation: "generation-f", Route: HandoffRoutePortChange, OldPort: 9125, NewPort: 19125, OldPID: 1111,
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.Reserve(started.Generation, started.Sequence, now.Add(deadlines.Reservation), hashDesignatedChildNonce(nonce), os.Getpid()); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	raw, err := EncodeSelfRestartHandoff(SelfRestartHandoff{
		Version: 1, HandoffID: "handoff-f", Generation: started.Generation, Sequence: started.Sequence,
		OldPort: 9125, TargetPort: 19125, ParentPID: 1111, NoncePath: noncePath,
	})
	if err != nil {
		t.Fatalf("EncodeSelfRestartHandoff: %v", err)
	}
	child, err := NewSpawnedGUIChildFromEnvironment(raw, os.Getpid(), stateDir)
	if err != nil {
		t.Fatalf("NewSpawnedGUIChildFromEnvironment: %v", err)
	}
	t.Cleanup(child.Close)

	lease, err := child.AcquireSingleInstanceAt(filepath.Join(stateDir, "gui.pidport"), 19125, store, deadlines)
	if err != nil {
		t.Fatalf("designated child acquire: %v", err)
	}
	lease.Release()
}

func TestRestartV3_ChildStandbyHasNoMutableSideEffectsBeforeFlockAcquisition(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	child := phaseFChild(t.TempDir())
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	lease := &phaseFLease{}
	standby := &phaseFStandby{}
	events := &phaseFEvents{}
	deps := phaseFDependencies(&now, marker, lease, standby, events)

	acquireCalls := 0
	mutable := struct{ hub, tray, browser, poller, mutator int }{}
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		acquireCalls++
		if mutable.hub+mutable.tray+mutable.browser+mutable.poller+mutable.mutator != 0 {
			t.Fatal("mutable runtime work occurred before flock acquisition")
		}
		if acquireCalls == 1 {
			return nil, ErrSingleInstanceBusy
		}
		return lease, nil
	}
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		mutable.hub++
		mutable.tray++
		mutable.browser++
		mutable.poller++
		mutable.mutator++
		return true, nil
	}

	result, err := child.Run(context.Background(), deps)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !result.Activated || result.CommitErr != nil || acquireCalls != 2 {
		t.Fatalf("result=%+v acquireCalls=%d", result, acquireCalls)
	}
	if lease.releaseCount() != 0 {
		t.Fatal("activated runtime lease was released by the child protocol")
	}
	lease.Release()
}

func TestRestartV3_FailedActivationSettlesOnlyProtocolOwnedLease(t *testing.T) {
	activationErr := errors.New("injected activation failure")
	for _, tc := range []struct {
		name             string
		runtimeOwnsLease bool
		activationErr    error
		wantReleases     int
	}{
		{name: "failure before transfer", activationErr: activationErr, wantReleases: 1},
		{name: "failure after transfer", runtimeOwnsLease: true, activationErr: activationErr},
		{name: "invalid success without transfer", wantReleases: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
			lease := &phaseFLease{}
			standby := &phaseFStandby{}
			deps := phaseFDependencies(&now, marker, lease, standby, &phaseFEvents{})
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
				return tc.runtimeOwnsLease, tc.activationErr
			}

			result, err := phaseFChild(t.TempDir()).Run(t.Context(), deps)
			if err == nil || result.Activated || (tc.activationErr != nil && !errors.Is(err, tc.activationErr)) {
				t.Fatalf("Run result=%+v error=%v, want activation failure", result, err)
			}
			if releases := lease.releaseCount(); releases != tc.wantReleases {
				t.Errorf("protocol releases = %d; want %d", releases, tc.wantReleases)
			}
			if closes := standby.closeCount(); closes != 1 {
				t.Errorf("standby closes = %d; want 1", closes)
			}
			if _, commits, interrupts := marker.snapshot(); commits != 0 || interrupts != 0 {
				t.Errorf("marker writes during failed activation = %d commits, %d interrupts; want none", commits, interrupts)
			}
		})
	}
}

func TestRestartV3_ChildActivatesImmediatelyOnFlockAcquisition(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	child := phaseFChild(t.TempDir())
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	lease := &phaseFLease{}
	standby := &phaseFStandby{}
	events := &phaseFEvents{}
	deps := phaseFDependencies(&now, marker, lease, standby, events)
	order := []string{}
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		order = append(order, "flock")
		return lease, nil
	}
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		order = append(order, "activate")
		return true, nil
	}

	result, err := child.Run(context.Background(), deps)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !result.Activated {
		t.Fatal("child did not report activation")
	}
	if got, want := strings.Join(order, ","), "flock,activate"; got != want {
		t.Fatalf("activation order = %q, want %q (no parent signal/hub wait)", got, want)
	}
	if got, want := strings.Join(events.types(), ","), "gui-restart-lock-acquired,gui-restart-progress"; got != want {
		t.Fatalf("events = %q, want %q", got, want)
	}
	published := events.snapshot()
	if got := published[0].Body["reason_code"]; got != "gui-restart-lock-acquired" {
		t.Fatalf("lock-acquired reason_code = %v", got)
	}
	if got := published[1].Body["reason_code"]; got != "committed" {
		t.Fatalf("committed reason_code = %v", got)
	}
	lease.Release()
}

func TestRestartV3_CommitRetriesThenPublishesCommitted(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{
		record:     phaseFReservedRecord(now),
		commitErrs: []error{errors.New("write one failed"), errors.New("write two failed"), nil},
	}
	lease := &phaseFLease{}
	events := &phaseFEvents{}
	deps := phaseFDependencies(&now, marker, lease, &phaseFStandby{}, events)
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	result, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	record, calls, _ := marker.snapshot()
	if result.CommitErr != nil || calls != 3 || record.Phase != HandoffPhaseCommitted {
		t.Fatalf("result=%+v calls=%d record=%+v", result, calls, record)
	}
	if got := strings.Join(events.types(), ","); got != "gui-restart-lock-acquired,gui-restart-progress" {
		t.Fatalf("events = %q", got)
	}
	lease.Release()
}

func TestRestartV3_CommitSettlementWithRecordStore(t *testing.T) {
	writeErr := errors.New("injected marker writer error")
	releaseErr := errors.New("injected record unlock failure")
	for _, tc := range []struct {
		name          string
		writeOutcome  string
		releaseFails  bool
		wantCommitted bool
		wantRetry     bool
		wantUncertain bool
	}{
		{name: "release failure after successful write", releaseFails: true, wantCommitted: true},
		{name: "writer error after exact publication", writeOutcome: "applied", wantCommitted: true},
		{name: "exact publication with writer and release errors", writeOutcome: "applied", releaseFails: true, wantCommitted: true},
		{name: "intact preimage and clean release permit retry", writeOutcome: "preimage", wantCommitted: true, wantRetry: true},
		{name: "intact preimage and failed release prohibit retry", writeOutcome: "preimage", releaseFails: true},
		{name: "different validated record has no proved outcome", writeOutcome: "different", wantUncertain: true},
		{name: "invalid reread retains write, read and release failures", writeOutcome: "invalid", releaseFails: true, wantUncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			stateDir := apitest.HardenedTempDir(t)
			child := phaseFChild(stateDir)
			store := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now))
			begin, err := store.Begin(HandoffBegin{Generation: child.Handoff.Generation, Route: HandoffRoutePortChange,
				OldPort: child.Handoff.OldPort, NewPort: child.Handoff.TargetPort, OldPID: child.Handoff.ParentPID})
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			before, err := store.Reserve(begin.Generation, begin.Sequence, now.Add(25*time.Millisecond),
				phaseFReservedRecord(now).DesignatedChildHash, child.PID)
			if err != nil {
				t.Fatalf("Reserve: %v", err)
			}
			writes, unlocks := 0, 0
			store.writeStateFileLockHeld = func(path string, raw []byte) error {
				writes++
				if writes > 1 || tc.writeOutcome == "" {
					return api.WriteStateFileBytesLockHeld(path, raw)
				}
				switch tc.writeOutcome {
				case "preimage":
					return writeErr
				case "different":
					// Change a different field in the writer's own buffer while
					// preserving the expected phase, generation and sequence.
					original := []byte(`"old_pid": 1111`)
					position := bytes.Index(raw, original)
					if position < 0 {
						return errors.New("test did not find the marker's old PID")
					}
					copy(raw[position:], []byte(`"old_pid": 1121`))
				case "invalid":
					raw = []byte(`{"version":`)
				}
				if err := api.WriteStateFileBytesLockHeld(path, raw); err != nil {
					return fmt.Errorf("fixture write: %w", err)
				}
				return writeErr
			}
			store.unlockRecordLock = func(lock *flock.Flock) error {
				unlocks++
				if err := lock.Unlock(); err != nil {
					return fmt.Errorf("fixture unlock: %w", err)
				}
				if unlocks == 2 && tc.releaseFails { // Read releases first, then Commit.
					return releaseErr
				}
				return nil
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			events := NewBroadcaster()
			events.DisableGUIEventLog = true
			defer events.Close()
			received := events.Subscribe(ctx)
			lease := &phaseFLease{}
			defer lease.Release()
			deps := phaseFDependencies(&now, nil, lease, &phaseFStandby{}, nil)
			deps.MarkerStore = store
			deps.Events = events
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }
			waits := 0
			wait := deps.Wait
			deps.Wait = func(ctx context.Context, duration time.Duration) error {
				waits++
				return wait(ctx, duration)
			}

			result, outerErr := child.Run(ctx, deps)
			wantWrites, wantWaits := 1, 0
			if tc.wantRetry {
				wantWrites, wantWaits = 2, 1
			}
			if !result.Activated || writes != wantWrites || waits != wantWaits || unlocks != wantWrites+1 || lease.releaseCount() != 0 {
				t.Fatalf("Run result=%+v outer error=%v, writes=%d waits=%d unlocks=%d lease releases=%d", result, outerErr, writes, waits, unlocks, lease.releaseCount())
			}
			if outerErr != nil {
				t.Errorf("healthy activated runtime received a terminal error: %v", outerErr)
			}
			wantWriterCause := tc.writeOutcome != "" && !tc.wantRetry
			if errors.Is(result.CommitErr, writeErr) != wantWriterCause ||
				errors.Is(result.CommitErr, releaseErr) != tc.releaseFails ||
				errors.Is(result.CommitErr, errHandoffMarkerWriteUncertain) != tc.wantUncertain {
				t.Fatalf("returned commit causes=%v", result.CommitErr)
			}
			if outerErr != nil && !errors.Is(outerErr, result.CommitErr) {
				t.Fatalf("outer error=%v, want commit cause %v", outerErr, result.CommitErr)
			}

			admissionErr := store.CheckRestartAdmission()
			wantHold := tc.releaseFails || tc.wantUncertain
			if (admissionErr != nil) != wantHold {
				t.Fatalf("shared store admission=%v, want held=%t", admissionErr, wantHold)
			}
			if wantHold {
				later, laterErr := store.Begin(HandoffBegin{Generation: "later-handoff", Route: before.Route,
					OldPort: before.OldPort, NewPort: before.NewPort, OldPID: before.OldPID})
				if later != nil || laterErr == nil || writes != wantWrites || unlocks != wantWrites+1 {
					t.Fatalf("held store allowed a subsequent write: record=%+v error=%v writes=%d unlocks=%d", later, laterErr, writes, unlocks)
				}
			}

			persisted, readErr := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now)).Read()
			if tc.writeOutcome == "invalid" {
				if readErr == nil || !strings.Contains(result.CommitErr.Error(), "decode v3.1 marker") {
					t.Fatalf("independent read=%+v, %v, commit error=%v", persisted, readErr, result.CommitErr)
				}
			} else {
				want := *before
				if tc.wantCommitted || tc.writeOutcome == "different" {
					want.Phase = HandoffPhaseCommitted
					want.Sequence++
					want.UpdatedAt = now
				}
				if tc.writeOutcome == "different" {
					want.OldPID = 1121
				}
				if readErr != nil || persisted == nil || *persisted != want {
					t.Fatalf("independent read=%+v, %v, want %+v", persisted, readErr, want)
				}
			}
			wantTypes := []string{"gui-restart-lock-acquired"}
			if tc.wantCommitted {
				wantTypes = append(wantTypes, "gui-restart-progress")
			}
			if result.CommitErr != nil {
				wantTypes = append(wantTypes, "gui-restart-commit-settlement-failed")
			}
			for _, wantType := range wantTypes {
				select {
				case event := <-received:
					if event.Type != wantType {
						t.Fatalf("received event=%+v, want %s", event, wantType)
					}
					switch wantType {
					case "gui-restart-progress":
						if event.Body["phase"] != HandoffPhaseCommitted || event.Body["sequence"] != persisted.Sequence {
							t.Fatalf("progress=%+v, persisted=%+v", event, persisted)
						}
					case "gui-restart-commit-settlement-failed":
						if source, severity := classifyEvent(event.Type); source != "gui" || severity != api.GUIEventSeverityError {
							t.Fatalf("diagnostic classification=%s/%s, want gui/error", source, severity)
						}
						wantOutcome := "not-applied"
						if tc.wantCommitted {
							wantOutcome = "applied"
						} else if tc.wantUncertain {
							wantOutcome = "unconfirmed"
						}
						if event.Body["outcome"] != wantOutcome || event.Body["operation"] != "commit" ||
							strings.Contains(fmt.Sprint(event.Body["error"]), "gui-restart.json") {
							t.Fatalf("diagnostic did not project a safe commit outcome: %+v", event.Body)
						}
						if tc.wantCommitted {
							if event.Body["phase"] != HandoffPhaseCommitted || event.Body["sequence"] != persisted.Sequence {
								t.Fatalf("diagnostic=%+v, persisted=%+v", event, persisted)
							}
						} else if event.Body["phase"] != nil || event.Body["sequence"] != nil {
							t.Fatalf("diagnostic claims an unproved phase or sequence: %+v", event)
						}
					}
				default:
					t.Fatalf("missing receiver event %s", wantType)
				}
			}
			select {
			case event := <-received:
				t.Fatalf("unexpected extra event: %+v", event)
			default:
			}
		})
	}
}

func TestRestartV3_CommitFailureIsBoundedAndPublishesFailure(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	record := phaseFReservedRecord(now)
	record.ReservationExpiresAt = now.Add(25 * time.Millisecond)
	marker := &phaseFMarkerStore{record: record, commitErrs: []error{
		errors.New("write one failed"), errors.New("write two failed"), errors.New("write three failed"), errors.New("write four failed"),
	}}
	lease := &phaseFLease{}
	events := &phaseFEvents{}
	deps := phaseFDependencies(&now, marker, lease, &phaseFStandby{}, events)
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	result, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	terminal, calls, interruptCalls := marker.snapshot()
	if result.CommitErr == nil || calls != 4 {
		t.Fatalf("bounded commit result=%+v calls=%d, want terminal error after 4 attempts", result, calls)
	}
	if interruptCalls != 1 || terminal.Phase != HandoffPhaseInterrupted || terminal.ReasonCode != "gui-restart-commit-write-failed" {
		t.Fatalf("terminal settlement calls=%d record=%+v, want one interrupted commit-failure marker", interruptCalls, terminal)
	}
	if terminal.Phase.nonterminal() {
		t.Fatalf("commit-failure terminal phase %q remains recovery-eligible", terminal.Phase)
	}
	if got := strings.Join(events.types(), ","); got != "gui-restart-lock-acquired,gui-restart-commit-write-failed" {
		t.Fatalf("events = %q", got)
	}
	published := events.snapshot()
	if got := published[1].Body["reason_code"]; got != "gui-restart-commit-write-failed" {
		t.Fatalf("commit failure reason_code = %v", got)
	}
	if lease.releaseCount() != 0 {
		t.Fatal("healthy activated child released its lease after Commit exhaustion")
	}
	lease.Release()
}

func TestRestartV3_CommitDoesNotRunAfterRuntimeStops(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	deps := phaseFDependencies(&now, marker, &phaseFLease{}, &phaseFStandby{}, &phaseFEvents{})
	deps.Runtime.Stop(errors.New("runtime stopped"))
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	_, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if err == nil || !strings.Contains(err.Error(), "runtime stopped") {
		t.Fatalf("Run error = %v, want runtime-stop error", err)
	}
	_, commitCalls, interruptCalls := marker.snapshot()
	if commitCalls != 0 || interruptCalls != 0 {
		t.Fatalf("marker writes after runtime stop: commit=%d interrupt=%d, want 0/0", commitCalls, interruptCalls)
	}
}

func TestRestartV3_CommitDoesNotRunAfterContextCancellation(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	deps := phaseFDependencies(&now, marker, &phaseFLease{}, &phaseFStandby{}, &phaseFEvents{})
	ctx, cancel := context.WithCancel(context.Background())
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		cancel()
		return true, nil
	}

	_, err := phaseFChild(t.TempDir()).Run(ctx, deps)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	_, commitCalls, interruptCalls := marker.snapshot()
	if commitCalls != 0 || interruptCalls != 0 {
		t.Fatalf("marker writes after context cancellation: commit=%d interrupt=%d, want 0/0", commitCalls, interruptCalls)
	}
}

func TestRestartV3_CommitPublicationSerializesWithRuntimeStop(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	commitStarted := make(chan struct{})
	releaseCommit := make(chan struct{})
	marker := &phaseFMarkerStore{
		record: phaseFReservedRecord(now),
		commitHook: func() {
			close(commitStarted)
			<-releaseCommit
		},
	}
	deps := phaseFDependencies(&now, marker, &phaseFLease{}, &phaseFStandby{}, &phaseFEvents{})
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	runDone := make(chan error, 1)
	go func() {
		_, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
		runDone <- err
	}()
	select {
	case <-commitStarted:
	case <-time.After(time.Second):
		t.Fatal("Commit did not start")
	}
	stopDone := make(chan struct{})
	go func() {
		deps.Runtime.Stop(errors.New("runtime stopped"))
		close(stopDone)
	}()
	select {
	case <-stopDone:
		t.Fatal("runtime stop publication raced past an in-flight Commit")
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseCommit)
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("runtime stop did not settle after Commit completed")
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not complete")
	}
}

func TestRestartV3_CommitStaleGenerationStopsWithoutTerminalOverwrite(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{
		record:     phaseFReservedRecord(now),
		commitErrs: []error{ErrHandoffMarkerCASMismatch},
	}
	deps := phaseFDependencies(&now, marker, &phaseFLease{}, &phaseFStandby{}, &phaseFEvents{})
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	result, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if !errors.Is(err, ErrHandoffMarkerCASMismatch) || !errors.Is(result.CommitErr, ErrHandoffMarkerCASMismatch) {
		t.Fatalf("Run result=%+v error=%v, want stale-generation CAS failure", result, err)
	}
	_, commitCalls, interruptCalls := marker.snapshot()
	if commitCalls != 1 || interruptCalls != 0 {
		t.Fatalf("stale generation writes: commit=%d interrupt=%d, want 1/0", commitCalls, interruptCalls)
	}
}

func TestRestartV3_CommitFailureTerminalizationFailureStopsRuntime(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	record := phaseFReservedRecord(now)
	record.ReservationExpiresAt = now.Add(time.Millisecond)
	marker := &phaseFMarkerStore{
		record:       record,
		commitErrs:   []error{errors.New("commit failed"), errors.New("commit failed again")},
		interruptErr: errors.New("terminal write failed"),
	}
	deps := phaseFDependencies(&now, marker, &phaseFLease{}, &phaseFStandby{}, &phaseFEvents{})
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) { return true, nil }

	result, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if err == nil || !strings.Contains(err.Error(), "terminal write failed") {
		t.Fatalf("Run result=%+v error=%v, want fail-closed terminal-write error", result, err)
	}
	terminal, _, interruptCalls := marker.snapshot()
	if interruptCalls != 1 || terminal.Phase != HandoffPhaseReserved {
		t.Fatalf("terminalization failure calls=%d record=%+v, want one failed attempt retaining reserved", interruptCalls, terminal)
	}
}

func TestRestartV3_ParentDeathWithoutReservationClosesStandbyAndExits(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	marker.record.Phase = HandoffPhaseInProgress
	marker.record.ReservationExpiresAt = time.Time{}
	marker.record.DesignatedChildHash = ""
	lease := &phaseFLease{}
	standby := &phaseFStandby{}
	deps := phaseFDependencies(&now, marker, lease, standby, &phaseFEvents{})
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		// Mirrors Phase E: a free tentative lease without matching reserved is
		// released before ErrHandoffReserved reaches the child protocol.
		lease.Release()
		return nil, ErrHandoffReserved
	}
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		t.Fatal("child activated without a matching reservation")
		return true, nil
	}

	_, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if !errors.Is(err, ErrHandoffReserved) {
		t.Fatalf("Run error = %v, want ErrHandoffReserved", err)
	}
	if lease.releaseCount() != 1 || standby.closeCount() != 1 {
		t.Fatalf("tentative release=%d standby close=%d, want 1/1", lease.releaseCount(), standby.closeCount())
	}
}

func TestRestartV3_ParentDeathFinalAcquireConvergesAllEdges(t *testing.T) {
	tests := []struct {
		name         string
		configure    func(context.CancelFunc, *phaseFParentDeathWatcher, *RestartChildDependencies, *int, *int, *phaseFLease)
		wantAcquires int
		wantWaits    int
	}{
		{
			name: "loop precheck",
			configure: func(_ context.CancelFunc, parentDeath *phaseFParentDeathWatcher, deps *RestartChildDependencies, acquireCalls, waitCalls *int, lease *phaseFLease) {
				deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
					*acquireCalls++
					if *acquireCalls == 1 {
						return nil, ErrSingleInstanceBusy
					}
					return lease, nil
				}
				deps.Wait = func(ctx context.Context, _ time.Duration) error {
					*waitCalls++
					parentDeath.SignalDeath()
					<-ctx.Done()
					return nil // force the next loop precheck to observe parent death
				}
			},
			wantAcquires: 2,
			wantWaits:    1,
		},
		{
			name: "interrupted wait",
			configure: func(_ context.CancelFunc, parentDeath *phaseFParentDeathWatcher, deps *RestartChildDependencies, acquireCalls, waitCalls *int, lease *phaseFLease) {
				deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
					*acquireCalls++
					if *acquireCalls == 1 {
						return nil, ErrSingleInstanceBusy
					}
					return lease, nil
				}
				deps.Wait = func(ctx context.Context, _ time.Duration) error {
					*waitCalls++
					parentDeath.SignalDeath()
					<-ctx.Done()
					return ctx.Err()
				}
			},
			wantAcquires: 2,
			wantWaits:    1,
		},
		{
			name: "post acquire cause check",
			configure: func(_ context.CancelFunc, parentDeath *phaseFParentDeathWatcher, deps *RestartChildDependencies, acquireCalls, waitCalls *int, lease *phaseFLease) {
				deps.Acquire = func(acquireCtx context.Context) (SingleInstanceLease, error) {
					*acquireCalls++
					parentDeath.SignalDeath()
					<-acquireCtx.Done()
					return lease, nil
				}
			},
			wantAcquires: 1,
			wantWaits:    0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			child := phaseFChild(t.TempDir())
			parentDeath := newPhaseFParentDeathWatcher()
			child.parentDeath = parentDeath
			t.Cleanup(child.Close)
			marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
			lease := &phaseFLease{}
			standby := &phaseFStandby{}
			events := &phaseFEvents{}
			deps := phaseFDependencies(&now, marker, lease, standby, events)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			acquireCalls := 0
			waitCalls := 0
			activated := 0
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
				activated++
				return true, nil
			}
			tc.configure(cancel, parentDeath, &deps, &acquireCalls, &waitCalls, lease)

			result, err := child.Run(ctx, deps)
			if err != nil || !result.Activated || result.CommitErr != nil {
				t.Fatalf("Run result=%+v error=%v, want activated committed child", result, err)
			}
			if acquireCalls != tc.wantAcquires || waitCalls != tc.wantWaits || activated != 1 {
				t.Fatalf("acquires=%d waits=%d activated=%d, want %d/%d/1", acquireCalls, waitCalls, activated, tc.wantAcquires, tc.wantWaits)
			}
			if lease.releaseCount() != 0 || standby.closeCount() != 0 {
				t.Fatalf("retained lease releases=%d standby closes=%d, want 0/0", lease.releaseCount(), standby.closeCount())
			}
			if got := strings.Join(events.types(), ","); got != "gui-restart-lock-acquired,gui-restart-progress" {
				t.Fatalf("events=%q, want lock-acquired then committed", got)
			}
			lease.Release()
		})
	}
}

func TestRestartV3_CallerCancellationWinsAtAllParentDeathEdges(t *testing.T) {
	for _, edge := range []string{"loop precheck", "interrupted wait", "post acquire cause check"} {
		t.Run(edge, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			child := phaseFChild(t.TempDir())
			parentDeath := newPhaseFParentDeathWatcher()
			child.parentDeath = parentDeath
			t.Cleanup(child.Close)
			lease := &phaseFLease{}
			standby := &phaseFStandby{}
			deps := phaseFDependencies(&now, &phaseFMarkerStore{record: phaseFReservedRecord(now)}, lease, standby, &phaseFEvents{})
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			acquireCalls := 0
			activated := 0
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
				activated++
				return true, nil
			}

			switch edge {
			case "loop precheck":
				cancel()
				parentDeath.SignalDeath()
				deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
					acquireCalls++
					return lease, nil
				}
			case "interrupted wait":
				deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
					acquireCalls++
					return nil, ErrSingleInstanceBusy
				}
				deps.Wait = func(waitCtx context.Context, _ time.Duration) error {
					cancel()
					parentDeath.SignalDeath()
					<-waitCtx.Done()
					return waitCtx.Err()
				}
			case "post acquire cause check":
				deps.Acquire = func(acquireCtx context.Context) (SingleInstanceLease, error) {
					acquireCalls++
					cancel()
					parentDeath.SignalDeath()
					<-acquireCtx.Done()
					return lease, nil
				}
			}

			_, err := child.Run(ctx, deps)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run error=%v, want caller context cancellation", err)
			}
			wantAcquires := 1
			wantReleases := 0
			if edge == "loop precheck" {
				wantAcquires = 0
			}
			if edge == "post acquire cause check" {
				wantReleases = 1
			}
			if acquireCalls != wantAcquires || lease.releaseCount() != wantReleases || standby.closeCount() != 1 || activated != 0 {
				t.Fatalf("acquires=%d releases=%d standby=%d activated=%d, want %d/%d/1/0", acquireCalls, lease.releaseCount(), standby.closeCount(), activated, wantAcquires, wantReleases)
			}
		})
	}
}

func TestRestartV3_ParentDeathFinalAcquireFailuresStayFailClosed(t *testing.T) {
	unknownErr := errors.New("acquire owner unavailable")
	for _, tc := range []struct {
		name      string
		finalErr  error
		nilLease  bool
		wantCause error
	}{
		{name: "busy", finalErr: ErrSingleInstanceBusy, wantCause: ErrSingleInstanceBusy},
		{name: "reservation refused", finalErr: ErrHandoffReserved, wantCause: ErrHandoffReserved},
		{name: "unknown error", finalErr: unknownErr, wantCause: unknownErr},
		{name: "nil lease", nilLease: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			child := phaseFChild(t.TempDir())
			parentDeath := newPhaseFParentDeathWatcher()
			child.parentDeath = parentDeath
			t.Cleanup(child.Close)
			standby := &phaseFStandby{}
			deps := phaseFDependencies(&now, &phaseFMarkerStore{record: phaseFReservedRecord(now)}, &phaseFLease{}, standby, &phaseFEvents{})
			acquireCalls := 0
			deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
				acquireCalls++
				if acquireCalls == 1 {
					return nil, ErrSingleInstanceBusy
				}
				if tc.nilLease {
					return nil, nil
				}
				return nil, tc.finalErr
			}
			deps.Wait = func(waitCtx context.Context, _ time.Duration) error {
				parentDeath.SignalDeath()
				<-waitCtx.Done()
				return waitCtx.Err()
			}
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
				t.Fatal("fail-closed final acquire activated the child")
				return true, nil
			}

			_, err := child.Run(context.Background(), deps)
			if !errors.Is(err, ErrRestartChildParentExited) {
				t.Fatalf("Run error=%v, want ErrRestartChildParentExited", err)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("Run error=%v, want secondary cause %v", err, tc.wantCause)
			}
			if tc.nilLease && !strings.Contains(err.Error(), "nil lease") {
				t.Fatalf("Run error=%v, want nil-lease cause", err)
			}
			if acquireCalls != 2 || standby.closeCount() != 1 {
				t.Fatalf("acquires=%d standby=%d, want exactly 2/1", acquireCalls, standby.closeCount())
			}
		})
	}
}

func TestRestartV3_ParentDeathFinalAcquireUsesSharedMarkerRevalidation(t *testing.T) {
	readErr := errors.New("marker reread failed")
	for _, tc := range []struct {
		name      string
		mutate    func(*phaseFMarkerStore, time.Time)
		wantCause error
	}{
		{name: "missing", mutate: func(store *phaseFMarkerStore, _ time.Time) { store.setRecord(nil) }, wantCause: ErrRestartChildMarkerMismatch},
		{name: "foreign", mutate: func(store *phaseFMarkerStore, now time.Time) {
			record := phaseFReservedRecord(now)
			record.Generation = "foreign"
			store.setRecord(record)
		}, wantCause: ErrRestartChildMarkerMismatch},
		{name: "expired", mutate: func(store *phaseFMarkerStore, now time.Time) {
			record := phaseFReservedRecord(now)
			record.ReservationExpiresAt = now
			store.setRecord(record)
		}, wantCause: ErrRestartChildMarkerMismatch},
		{name: "read error", mutate: func(store *phaseFMarkerStore, _ time.Time) {
			store.mu.Lock()
			store.readErr = readErr
			store.mu.Unlock()
		}, wantCause: readErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
			child := phaseFChild(t.TempDir())
			parentDeath := newPhaseFParentDeathWatcher()
			child.parentDeath = parentDeath
			t.Cleanup(child.Close)
			marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
			lease := &phaseFLease{}
			standby := &phaseFStandby{}
			deps := phaseFDependencies(&now, marker, lease, standby, &phaseFEvents{})
			acquireCalls := 0
			activated := 0
			deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
				acquireCalls++
				if acquireCalls == 1 {
					return nil, ErrSingleInstanceBusy
				}
				tc.mutate(marker, now)
				return lease, nil
			}
			deps.Wait = func(waitCtx context.Context, _ time.Duration) error {
				parentDeath.SignalDeath()
				<-waitCtx.Done()
				return waitCtx.Err()
			}
			deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
				activated++
				return true, nil
			}

			_, err := child.Run(context.Background(), deps)
			if !errors.Is(err, tc.wantCause) {
				t.Fatalf("Run error=%v, want %v", err, tc.wantCause)
			}
			if acquireCalls != 2 || lease.releaseCount() != 1 || standby.closeCount() != 1 || activated != 0 {
				t.Fatalf("acquires=%d releases=%d standby=%d activated=%d, want 2/1/1/0", acquireCalls, lease.releaseCount(), standby.closeCount(), activated)
			}
		})
	}
}

func TestRestartV3_ParentDeathWithoutMatchingReservationStaysFailClosed(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	child := phaseFChild(t.TempDir())
	parentDeath := newPhaseFParentDeathWatcher()
	child.parentDeath = parentDeath
	t.Cleanup(child.Close)
	standby := &phaseFStandby{}
	deps := phaseFDependencies(&now, &phaseFMarkerStore{}, &phaseFLease{}, standby, &phaseFEvents{})
	acquireStarted := make(chan struct{})
	var acquireOnce sync.Once
	acquireCalls := 0
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		acquireCalls++
		acquireOnce.Do(func() { close(acquireStarted) })
		if acquireCalls == 1 {
			return nil, ErrSingleInstanceBusy
		}
		return nil, ErrHandoffReserved
	}
	deps.Wait = waitRestartChild
	deps.RetryInterval = time.Minute
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		t.Fatal("child activated after exact parent death")
		return true, nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := child.Run(context.Background(), deps)
		done <- err
	}()
	select {
	case <-acquireStarted:
	case <-time.After(time.Second):
		t.Fatal("standby acquire did not start")
	}
	parentDeath.SignalDeath()
	select {
	case err := <-done:
		if !errors.Is(err, ErrRestartChildParentExited) {
			t.Fatalf("Run error = %v, want ErrRestartChildParentExited", err)
		}
	case <-time.After(time.Second):
		t.Fatal("exact parent death did not stop standby immediately")
	}
	if acquireCalls != 2 || standby.closeCount() != 1 {
		t.Fatalf("acquires=%d standby close count=%d, want 2/1", acquireCalls, standby.closeCount())
	}
}

func TestRestartV3_StandbyDeadlineExpiryClosesAndExits(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	standby := &phaseFStandby{}
	deps := phaseFDependencies(&now, &phaseFMarkerStore{}, &phaseFLease{}, standby, &phaseFEvents{})
	deps.Deadlines.Proof = 25 * time.Millisecond
	acquireCalls := 0
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		acquireCalls++
		return nil, ErrSingleInstanceBusy
	}
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		t.Fatal("child activated after standby deadline")
		return true, nil
	}

	_, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if !errors.Is(err, ErrRestartChildStandbyExpired) {
		t.Fatalf("Run error = %v, want ErrRestartChildStandbyExpired", err)
	}
	if acquireCalls != 4 || standby.closeCount() != 1 {
		t.Fatalf("acquire calls=%d standby close=%d, want 4/1", acquireCalls, standby.closeCount())
	}
}

func TestRestartV3_StandbyCloseUsesOwnBudgetNotBindDeadline(t *testing.T) {
	standby := &phaseFStandby{}
	closeRestartChildStandby(RestartChildDependencies{
		Standby: standby,
		Deadlines: RestartDeadlines{
			Bind: 37 * time.Second,
		},
	})
	if got := standby.closeBudget(); got < 1500*time.Millisecond || got > 2500*time.Millisecond {
		t.Fatalf("standby close budget = %v, want dedicated 2s budget independent of 37s bind deadline", got)
	}
}

func TestGUIReadHeaderTimeoutIsSingleTenSecondOwner(t *testing.T) {
	if GUIReadHeaderTimeout != 10*time.Second {
		t.Fatalf("GUIReadHeaderTimeout = %v, want 10s", GUIReadHeaderTimeout)
	}
	normal := NewServer(Config{})
	restart := NewGUIListenerOwner(GUIReadHeaderTimeout)
	if got := normal.guiListener.server.ReadHeaderTimeout; got != GUIReadHeaderTimeout {
		t.Fatalf("normal Start owner ReadHeaderTimeout = %v, want %v", got, GUIReadHeaderTimeout)
	}
	if got := restart.server.ReadHeaderTimeout; got != GUIReadHeaderTimeout {
		t.Fatalf("restart child owner ReadHeaderTimeout = %v, want %v", got, GUIReadHeaderTimeout)
	}
}

func TestRestartV3_LateStandbyChildRejectsChangedMarkerAndReleases(t *testing.T) {
	now := time.Date(2026, 7, 18, 10, 0, 0, 0, time.UTC)
	marker := &phaseFMarkerStore{record: phaseFReservedRecord(now)}
	lease := &phaseFLease{}
	standby := &phaseFStandby{}
	deps := phaseFDependencies(&now, marker, lease, standby, &phaseFEvents{})
	activated := 0
	deps.Acquire = func(context.Context) (SingleInstanceLease, error) {
		changed := phaseFReservedRecord(now)
		changed.Phase = HandoffPhaseInterrupted
		changed.DesignatedChildHash = ""
		changed.ReservationExpiresAt = time.Time{}
		changed.ReasonCode = "expired-free"
		changed.OperatorAction = "mcphub gui"
		marker.setRecord(changed)
		return lease, nil
	}
	deps.Activate = func(context.Context, SingleInstanceLease) (bool, error) {
		activated++
		return true, nil
	}

	_, err := phaseFChild(t.TempDir()).Run(context.Background(), deps)
	if !errors.Is(err, ErrRestartChildMarkerMismatch) {
		t.Fatalf("Run error = %v, want ErrRestartChildMarkerMismatch", err)
	}
	if lease.releaseCount() != 1 || standby.closeCount() != 1 || activated != 0 {
		t.Fatalf("release=%d standbyClose=%d activated=%d, want 1/1/0", lease.releaseCount(), standby.closeCount(), activated)
	}
}

type restartDiagnosticSSERecorder struct {
	*httptest.ResponseRecorder
	ready  chan struct{}
	cancel context.CancelFunc
}

func (w *restartDiagnosticSSERecorder) Flush() {
	w.ResponseRecorder.Flush()
	select {
	case <-w.ready:
	default:
		close(w.ready)
	}
	if strings.Contains(w.Body.String(), "event: gui-restart-marker-settlement-failed") {
		w.cancel()
	}
}

func TestRestartV3_ClearFaultDoesNotLeakLocalPathToHTTPStreamOrLogs(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	store := NewHandoffMarkerStore(stateDir, restartTestDeadlines(&now))
	const privateLeaf = "synthetic-private-record.lock"
	cause := fmt.Errorf("unlock R:\\synthetic-root\\%s: %w", privateLeaf, os.ErrPermission)
	unlocks := 0
	store.unlockRecordLock = func(lock *flock.Flock) error {
		unlocks++
		if err := lock.Unlock(); err != nil {
			return err
		}
		if unlocks == 2 {
			return cause
		}
		return nil
	}
	server := NewServer(Config{Port: 9125, RestartV3Enabled: true})
	t.Cleanup(server.Broadcaster().Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	order := &phaseGOrder{}
	coordinator, err := NewRestartCoordinator(RestartCoordinatorDependencies{
		Context: ctx, StateDir: stateDir, OldPort: func() int { return 9125 },
		TargetPort: func(int) (int, error) { return 9125, nil }, ParentPID: 1111,
		Lease: &phaseGLease{order: order}, Listener: &phaseGListener{order: order},
		FullHandler: http.NotFoundHandler(), MarkerStore: store, Deadlines: phaseGDeadlines(&now),
		Events: server.Broadcaster(), NewNonce: func() ([]byte, error) { return nil, errors.New("synthetic rollback") },
		Spawn:    func(SelfRestartHandoff) (RestartParentChild, error) { return nil, errors.New("unexpected spawn") },
		Confirm:  func(context.Context, int, []byte, AuthenticatedReadinessIdentity) error { return nil },
		CloseHub: func(context.Context) {}, Exit: func() {}, ReportReleaseFailure: unexpectedPhaseGReleaseFailure(t), ExitReleaseFailure: func() {},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.restartCoordinator = coordinator
	streamCtx, endStream := context.WithCancel(ctx)
	defer endStream()
	stream := &restartDiagnosticSSERecorder{ResponseRecorder: httptest.NewRecorder(), ready: make(chan struct{}), cancel: endStream}
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(streamCtx)
	req.Header.Set("Accept", "text/event-stream")
	sseDone := make(chan struct{})
	go func() {
		server.mux.ServeHTTP(stream, req)
		close(sseDone)
	}()
	select {
	case <-stream.ready:
	case <-ctx.Done():
		t.Fatal("event stream did not subscribe")
	}
	_, fault := coordinator.Start()
	if !errors.Is(fault, cause) || !errors.Is(fault, os.ErrPermission) {
		t.Fatalf("internal cause was lost: %v", fault)
	}
	response := httptest.NewRecorder()
	server.guiRestartV3Handler(response)
	select {
	case <-sseDone:
	case <-ctx.Done():
		t.Fatal("event stream did not finish")
	}
	server.Broadcaster().Close()
	hubLog, err := os.ReadFile(filepath.Join(stateDir, "hub-mcp.log"))
	if err != nil {
		t.Fatalf("read actual hub audit log: %v", err)
	}
	eventLog, err := json.Marshal(api.NewAPI().ReadGUIEventLogTail(10))
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("HTTP status=%d, want legacy failure status 200", response.Code)
	}
	for _, sink := range []struct{ name, content, outcome string }{
		{"HTTP", response.Body.String(), "outcome applied)"},
		{"SSE", stream.Body.String(), `"outcome":"applied"`},
		{"hub log", string(hubLog), `"outcome":"applied"`},
		{"GUI event log", string(eventLog), `"outcome":"applied"`},
	} {
		if strings.Contains(sink.content, privateLeaf) || !strings.Contains(sink.content, "gui-restart-marker-release-unconfirmed") ||
			!strings.Contains(sink.content, "clear") || !strings.Contains(sink.content, sink.outcome) {
			t.Errorf("%s response did not project the safe confirmed removal: %s", sink.name, sink.content)
		}
	}
}

func TestRestartV3_RollbackInterruptReportsProvedRecordWithReleaseFailure(t *testing.T) {
	private := errors.New("synthetic lock failure at R:\\private\\synthetic-interrupt.lock")
	releaseErr := errors.Join(errHandoffMarkerRecordRelease, private)
	store := &phaseGMarkerStore{
		record:              &HandoffMarkerRecord{Generation: "synthetic-generation", Phase: HandoffPhaseReserved, Sequence: 2},
		interruptAppliedErr: releaseErr,
	}
	events := &phaseFEvents{}
	coordinator := &RestartCoordinator{deps: RestartCoordinatorDependencies{MarkerStore: store, Events: events}}
	cause := errors.New("synthetic listener restoration failure")
	fault := coordinator.interruptRollbackFailure(RestartCoordinatorStart{HandoffID: "synthetic-handoff", Generation: store.record.Generation}, cause)
	later, laterErr := coordinator.Start()
	if later.HandoffID != "" || !errors.Is(laterErr, private) {
		t.Errorf("unconfirmed interrupt release advertised a new or stale handoff: %+v, %v", later, laterErr)
	}
	if !errors.Is(fault, private) || !errors.Is(fault, cause) || store.record.Phase != HandoffPhaseInterrupted || store.interrupts != 1 {
		t.Fatalf("interrupt record=%+v failure=%v calls=%d", store.record, fault, store.interrupts)
	}
	published := events.snapshot()
	if len(published) != 2 ||
		published[0].Body["reason_code"] != "gui-restart-pre-release-rollback-failed" ||
		published[1].Body["failure_id"] != "gui-restart-marker-release-unconfirmed" ||
		published[1].Body["outcome"] != "applied" || published[1].Body["operation"] != "interrupt" ||
		published[1].Body["sequence"] != store.record.Sequence ||
		strings.Contains(fmt.Sprint(published), "synthetic-interrupt.lock") {
		t.Fatalf("published=%+v", published)
	}
}

func TestRestartV3_ChildCASConflictWithUnconfirmedReleaseKeepsPrivateCause(t *testing.T) {
	private := errors.New("synthetic release problem at R:\\private\\synthetic-child-lock")
	cause := &HandoffMarkerError{
		Operation: "commit", FailureID: HandoffMarkerFailureCAS,
		Cause: errors.Join(ErrHandoffMarkerCASMismatch, errHandoffMarkerRecordRelease, private),
	}
	err := restartChildErrorAlongsideMarkerFault(t.Context(), NewRestartChildRuntimeSettlement(), cause)
	if !errors.Is(err, private) || !errors.Is(err, ErrHandoffMarkerCASMismatch) ||
		strings.Contains(err.Error(), "synthetic-child-lock") ||
		!strings.Contains(err.Error(), "gui-restart-marker-release-unconfirmed") {
		t.Fatalf("terminal output did not retain private cause and provide the safe fault: %v", err)
	}
}
