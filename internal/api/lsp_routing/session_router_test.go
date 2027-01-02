package lsp_routing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

type projectConsumerWaitObserved struct {
	context.Context
	waiting chan struct{}
	resume  <-chan struct{}
	once    sync.Once
}

func (ctx *projectConsumerWaitObserved) Done() <-chan struct{} {
	ctx.once.Do(func() {
		close(ctx.waiting)
		if ctx.resume != nil {
			<-ctx.resume
		}
	})
	return ctx.Context.Done()
}

type projectEnrollmentResult struct {
	ctx    context.Context
	finish func()
	err    error
}

func awaitProjectEnrollment(t *testing.T, session *ProjectSession, ctx *projectConsumerWaitObserved) <-chan projectEnrollmentResult {
	t.Helper()
	done := make(chan projectEnrollmentResult, 1)
	go func() {
		enrollmentCtx, finish, err := session.BeginProjectEnrollment(ctx)
		done <- projectEnrollmentResult{enrollmentCtx, finish, err}
	}()
	select {
	case <-ctx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("competing enrollment did not reach its wait")
	}
	return done
}

func readProjectEnrollment(t *testing.T, done <-chan projectEnrollmentResult) projectEnrollmentResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("competing enrollment did not finish")
		return projectEnrollmentResult{}
	}
}

func TestLocatedProjectEnrollmentSerializesUntilOwnerFinishes(t *testing.T) {
	router := NewSessionRouter()
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go", LocatorDirectory: "fixture"}
	session, _ := router.FindLocatedProjectSession(router.OpenProjectSession("id", scope), scope.Language)
	ownerCtx, cancelOwner := context.WithCancel(t.Context())
	defer cancelOwner()
	active, finish, err := session.BeginProjectEnrollment(ownerCtx)
	if err != nil || active == nil || finish == nil {
		t.Fatalf("first enrollment returned %v", err)
	}
	defer finish()
	cancelOwner()
	if !errors.Is(active.Err(), context.Canceled) {
		t.Fatal("enrollment context ignored its request cancellation")
	}

	waiterCtx, cancelWaiter := context.WithCancel(t.Context())
	defer cancelWaiter()
	resume := make(chan struct{})
	defer close(resume)
	observed := &projectConsumerWaitObserved{Context: waiterCtx, waiting: make(chan struct{}), resume: resume}
	done := awaitProjectEnrollment(t, session, observed)
	cancelWaiter()
	// The wait observes cancellation after the caller has joined the pending lease.
	select {
	case resume <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("could not resume the canceled waiter")
	}
	if result := readProjectEnrollment(t, done); !errors.Is(result.err, context.Canceled) || result.ctx != nil || result.finish != nil {
		t.Fatal("canceled waiter acquired the enrollment before settlement")
	}

	observed = &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
	done = awaitProjectEnrollment(t, session, observed)
	finish()
	result := readProjectEnrollment(t, done)
	if result.err != nil || result.ctx == nil || result.finish == nil {
		t.Fatalf("live waiter failed after settlement: %v", result.err)
	}
	defer result.finish()
	finish()
	if result.ctx.Err() != nil {
		t.Fatal("repeated finish canceled a later owner")
	}
}

func TestLocatedProjectEnrollmentSessionRemovalCancelsOwnerAndWaiter(t *testing.T) {
	for _, mode := range []string{"delete", "expiry", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			router := NewSessionRouterWithClock(func() time.Time { return now })
			t.Cleanup(router.CloseProjectSessions)
			scope := ProjectScope{Selector: "project", Language: "go", LocatorDirectory: "fixture"}
			id := router.OpenProjectSession("id", scope)
			session, _ := router.FindLocatedProjectSession(id, scope.Language)
			active, finish, err := session.BeginProjectEnrollment(t.Context())
			if err != nil || active == nil || finish == nil {
				t.Fatalf("first enrollment returned %v", err)
			}
			defer finish()
			done := awaitProjectEnrollment(t, session, &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})})
			switch mode {
			case "delete":
				if !session.Delete() {
					t.Fatal("could not delete located session")
				}
			case "expiry":
				if router.Cleanup(now.Add(DefaultSessionTTL)) != 1 {
					t.Fatal("could not expire located session")
				}
			case "shutdown":
				router.CloseProjectSessions()
			}
			if !errors.Is(active.Err(), context.Canceled) {
				t.Fatal("session removal did not cancel enrollment")
			}
			if result := readProjectEnrollment(t, done); !errors.Is(result.err, ErrProjectSessionClosed) || result.ctx != nil || result.finish != nil {
				t.Fatal("waiter outlived its session")
			}
			if mode == "shutdown" {
				return
			}
			replacement, _ := router.FindLocatedProjectSession(router.OpenProjectSession("id", scope), scope.Language)
			ctx, settle, err := replacement.BeginProjectEnrollment(t.Context())
			if err != nil || ctx == nil || settle == nil {
				t.Fatalf("replacement enrollment returned %v", err)
			}
			defer settle()
			finish()
			if _, _, err := session.BeginProjectEnrollment(t.Context()); !errors.Is(err, ErrProjectSessionClosed) || ctx.Err() != nil {
				t.Fatal("old handle entered or canceled the replacement enrollment")
			}
		})
	}
}

func TestProjectEnrollmentRejectsNonlocatedOrPreviouslyBoundSession(t *testing.T) {
	router := NewSessionRouter()
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go"}
	urlSession := router.FindProjectSession(router.OpenProjectSession("url", scope), scope)
	refuse := func(session *ProjectSession) {
		t.Helper()
		ctx, finish, err := session.BeginProjectEnrollment(t.Context())
		if !errors.Is(err, ErrProjectSessionRegistration) || ctx != nil || finish != nil {
			t.Fatalf("enrollment accepted an ineligible session: %v", err)
		}
	}
	refuse(urlSession)
	scope.LocatorDirectory = "fixture"
	located, _ := router.FindLocatedProjectSession(router.OpenProjectSession("located", scope), scope.Language)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registered", Port: 41001}
	started, ready := make(chan struct{}), make(chan struct{}, 1)
	defer close(ready)
	pinned := make(chan bool, 1)
	go func() {
		managed, err := located.AcquireConsumer(t.Context(), ws, func(context.Context) (func(), error) {
			close(started)
			<-ready
			return func() {}, nil
		})
		pinned <- managed && err == nil
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("existing binding did not begin consumer acquisition")
	}
	refuse(located)
	ready <- struct{}{}
	select {
	case ok := <-pinned:
		if !ok {
			t.Fatal("could not pin fixture registration")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("consumer acquisition did not finish")
	}
	refuse(located)
	if router.ReleaseIdleProjectConsumers(time.Now().Add(time.Minute), time.Minute) != 1 {
		t.Fatal("fixture consumer did not go idle")
	}
	refuse(located)
}

func TestLSPProjectDemandIdleReleaseUsesLastOperationAndKeepsRegistration(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	router := NewSessionRouterWithClock(func() time.Time { return now })
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go"}
	id := router.OpenProjectSession("id", scope)
	session := router.FindProjectSession(id, scope)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
	const idle = time.Minute
	var acquisitions, releases atomic.Int32
	acquire := func(context.Context) (func(), error) {
		acquisitions.Add(1)
		return func() { releases.Add(1) }, nil
	}
	begin := func() func() {
		t.Helper()
		finish, ok := session.BeginProjectOperation()
		if !ok {
			t.Fatal("current session did not admit an operation")
		}
		return finish
	}
	first, second := begin(), begin()
	if managed, err := session.AcquireConsumer(t.Context(), ws, acquire); !managed || err != nil {
		t.Fatalf("acquisition managed=%v err=%v", managed, err)
	}
	now = now.Add(2 * idle)
	first()
	first() // A late repeated finish cannot consume the other operation.
	if retired := router.ReleaseIdleProjectConsumers(now, idle); retired != 0 {
		t.Fatalf("released %d holds with an operation active", retired)
	}
	second()
	now = now.Add(idle - time.Nanosecond)
	if retired := router.ReleaseIdleProjectConsumers(now, idle); retired != 0 {
		t.Fatalf("released %d holds before the final operation's idle deadline", retired)
	}
	now = now.Add(time.Nanosecond)
	if !session.Refresh() {
		t.Fatal("ordinary session refresh failed")
	}
	if retired := router.ReleaseIdleProjectConsumers(now, idle); retired != 1 || releases.Load() != 1 {
		t.Fatalf("idle deadline retired=%d releases=%d", retired, releases.Load())
	}
	if router.FindProjectSession(id, scope) == nil || router.Len() != 1 {
		t.Fatal("idle hold release removed the initialized session")
	}

	finish := begin()
	defer finish()
	for _, drift := range []api.WorkspaceEntry{
		{LSPRegistrationID: "replacement", Port: ws.Port},
		{LSPRegistrationID: ws.LSPRegistrationID, Port: ws.Port + 1},
	} {
		if managed, err := session.AcquireConsumer(t.Context(), drift, acquire); managed || !errors.Is(err, ErrProjectSessionRegistration) {
			t.Fatalf("registration drift managed=%v err=%v", managed, err)
		}
	}
	if acquisitions.Load() != 1 {
		t.Fatal("a replaced registration reached the acquisition callback")
	}
	if managed, err := session.AcquireConsumer(t.Context(), ws, func(context.Context) (func(), error) { return nil, nil }); managed || !errors.Is(err, ErrProjectSessionRegistration) {
		t.Fatalf("legacy fallback for a pinned session managed=%v err=%v", managed, err)
	}
	if managed, err := session.AcquireConsumer(t.Context(), ws, acquire); !managed || err != nil || acquisitions.Load() != 2 {
		t.Fatalf("same-session reacquisition managed=%v err=%v acquisitions=%d", managed, err, acquisitions.Load())
	}
	if expired := router.Cleanup(now.Add(DefaultSessionTTL)); expired != 1 || releases.Load() != 2 {
		t.Fatalf("session expiry expired=%d releases=%d", expired, releases.Load())
	}
}

func TestLSPProjectDemandIdleReleaseFencesNewNotifications(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	router := NewSessionRouterWithClock(func() time.Time { return now })
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go"}
	session := router.FindProjectSession(router.OpenProjectSession("id", scope), scope)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
	const idle = time.Minute
	if finish, managed := session.BeginProjectNotification(ws); finish != nil || managed {
		t.Fatal("unpinned session lost ordinary notification forwarding")
	}
	if managed, err := session.AcquireConsumer(t.Context(), ws, func(context.Context) (func(), error) { return func() {}, nil }); !managed || err != nil {
		t.Fatalf("acquisition managed=%v err=%v", managed, err)
	}
	refuse := func(ws api.WorkspaceEntry) {
		t.Helper()
		if finish, managed := session.BeginProjectNotification(ws); finish != nil || !managed {
			t.Fatal("notification was allowed to use an idle or mismatched consumer")
		}
	}
	drift := ws
	drift.Port++
	refuse(drift)
	accept := func() func() {
		t.Helper()
		finish, managed := session.BeginProjectNotification(ws)
		if finish == nil || !managed {
			t.Fatal("live managed notification did not pin its consumer")
		}
		return finish
	}
	first, second := accept(), accept()
	now = now.Add(idle)
	if released := router.ReleaseIdleProjectConsumers(now, idle); released != 0 {
		t.Fatal("idle sweep interrupted detached notifications")
	}
	refuse(ws)
	first()
	first()
	if released := router.ReleaseIdleProjectConsumers(now, idle); released != 0 {
		t.Fatal("duplicate finish consumed the other notification's pin")
	}
	operation, ok := session.BeginProjectOperation()
	if !ok {
		t.Fatal("idle notification fence also prevented real work")
	}
	third := accept()
	second()
	operation()
	now = now.Add(idle)
	if released := router.ReleaseIdleProjectConsumers(now, idle); released != 0 {
		t.Fatal("idle sweep interrupted the last detached notification")
	}
	refuse(ws)
	third()
	if released := router.ReleaseIdleProjectConsumers(now, idle); released != 1 {
		t.Fatal("notification completion refreshed the tool-call idle clock")
	}
	refuse(ws)
}

func TestLSPProjectDemandIdleSweepLeavesOtherSessionUsable(t *testing.T) {
	for _, mode := range []string{"operation", "delete"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			router := NewSessionRouterWithClock(func() time.Time { return now })
			t.Cleanup(router.CloseProjectSessions)
			const idle = time.Minute
			started := make(chan int, 1)
			resume := make(chan struct{}, 1)
			defer close(resume)
			var releases atomic.Int32
			var projects [2]struct {
				session *ProjectSession
				ws      api.WorkspaceEntry
			}
			for i, id := range []string{"alpha", "beta"} {
				scope := ProjectScope{Selector: id, Language: "go"}
				session := router.FindProjectSession(router.OpenProjectSession(id, scope), scope)
				ws := api.WorkspaceEntry{LSPRegistrationID: id, Port: 41001 + i}
				projects[i].session, projects[i].ws = session, ws
				managed, err := session.AcquireConsumer(t.Context(), ws, func(context.Context) (func(), error) {
					return func() {
						if releases.Add(1) == 1 {
							started <- i
							<-resume
						}
					}, nil
				})
				if !managed || err != nil {
					t.Fatalf("%s acquisition managed=%v err=%v", id, managed, err)
				}
			}
			sweepNow := now.Add(2 * idle)
			swept := make(chan int, 1)
			go func() { swept <- router.ReleaseIdleProjectConsumers(sweepNow, idle) }()
			var first int
			select {
			case first = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("first idle release did not start")
			}
			other := projects[1-first]
			if mode == "delete" {
				deleted := make(chan bool, 1)
				go func() { deleted <- other.session.Delete() }()
				select {
				case ok := <-deleted:
					if !ok || releases.Load() != 2 {
						t.Fatalf("DELETE returned %v with %d releases while the unrelated release was blocked", ok, releases.Load())
					}
				case <-time.After(5 * time.Second):
					t.Fatal("DELETE waited for the unrelated release")
				}
			} else {
				finish, ok := other.session.BeginProjectOperation()
				if !ok {
					t.Fatal("other session did not admit the operation")
				}
				defer finish()
				ctx := &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
				operation := make(chan error, 1)
				go func() {
					managed, err := other.session.AcquireConsumer(ctx, other.ws, func(context.Context) (func(), error) {
						return nil, errors.New("unnecessary reacquisition")
					})
					if !managed && err == nil {
						err = errors.New("other operation did not receive its existing hold")
					}
					operation <- err
				}()
				select {
				case <-ctx.waiting:
				case <-time.After(5 * time.Second):
					t.Fatal("other operation did not reach acquisition")
				}
				router.mu.Lock()
				stillHeld := other.session.binding.consumer != nil && other.session.binding.consumer.release != nil
				router.mu.Unlock()
				if !stillHeld {
					t.Fatal("idle sweep preclaimed the other operation's hold")
				}
				select {
				case err := <-operation:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("other operation waited for the unrelated release")
				}
				// Keep completion before the old cutoff to require activity
				// revalidation in addition to the original time comparison.
				now = now.Add(time.Second)
				finish()
			}
			resume <- struct{}{}
			select {
			case count := <-swept:
				if count != 1 {
					t.Fatalf("stale sweep released %d holds", count)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("idle sweep did not finish")
			}
			if mode == "operation" {
				if releases.Load() != 1 {
					t.Fatal("stale sweep released after intervening work completed")
				}
				if count := router.ReleaseIdleProjectConsumers(now.Add(idle), idle); count != 1 {
					t.Fatalf("new sweep at the other session's deadline released %d holds", count)
				}
			}
		})
	}
}

func TestLSPProjectDemandIdleReleaseSerializesReacquisitionAndDelete(t *testing.T) {
	for _, mode := range []string{"reacquire", "delete"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			router := NewSessionRouterWithClock(func() time.Time { return now })
			t.Cleanup(router.CloseProjectSessions)
			scope := ProjectScope{Selector: "project", Language: "go"}
			session := router.FindProjectSession(router.OpenProjectSession("id", scope), scope)
			ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
			const idle = time.Minute
			started, resume := make(chan struct{}), make(chan struct{}, 1)
			defer close(resume)
			var releases, acquisitions atomic.Int32
			var settled atomic.Bool
			firstRelease := func() {
				if releases.Add(1) == 1 {
					close(started)
					<-resume
					settled.Store(true)
				}
			}
			if managed, err := session.AcquireConsumer(t.Context(), ws, func(context.Context) (func(), error) { return firstRelease, nil }); !managed || err != nil {
				t.Fatalf("acquisition managed=%v err=%v", managed, err)
			}
			swept := make(chan int, 1)
			go func() { swept <- router.ReleaseIdleProjectConsumers(now.Add(idle), idle) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("idle release did not start")
			}
			ctx := &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
			done := make(chan error, 1)
			go func() {
				finish, ok := session.BeginProjectOperation()
				if !ok {
					done <- ErrProjectSessionClosed
					return
				}
				defer finish()
				managed, err := session.AcquireConsumer(ctx, ws, func(context.Context) (func(), error) {
					acquisitions.Add(1)
					if !settled.Load() {
						return nil, errors.New("reacquisition overlapped the idle release")
					}
					return func() {}, nil
				})
				if err == nil && !managed {
					err = errors.New("fresh operation did not receive a held consumer")
				}
				done <- err
			}()
			select {
			case <-ctx.waiting:
			case <-time.After(5 * time.Second):
				t.Fatal("fresh operation did not wait for settlement")
			}
			if finish, managed := session.BeginProjectNotification(ws); finish != nil || !managed {
				t.Fatal("notification was allowed through the settling hold")
			}
			if mode == "delete" && !session.Delete() {
				t.Fatal("could not DELETE during idle release")
			}
			resume <- struct{}{}
			select {
			case err := <-done:
				if mode == "delete" {
					if !errors.Is(err, ErrProjectSessionClosed) || acquisitions.Load() != 0 {
						t.Fatalf("deleted session returned %v, acquisitions=%d", err, acquisitions.Load())
					}
				} else if err != nil || acquisitions.Load() != 1 {
					t.Fatalf("waiting operation returned %v, acquisitions=%d", err, acquisitions.Load())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("fresh operation did not complete after settlement")
			}
			select {
			case count := <-swept:
				if count != 1 || releases.Load() != 1 {
					t.Fatalf("idle sweep released=%d callback runs=%d", count, releases.Load())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("idle release did not finish")
			}
		})
	}
}

func TestLSPProjectDemandUnacceptedReadyHoldSettlesBeforeNewAcquisition(t *testing.T) {
	for _, tc := range []struct {
		name   string
		delete bool
	}{
		{name: "fresh request after settlement"},
		{name: "delete during settlement", delete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := NewSessionRouter()
			t.Cleanup(router.CloseProjectSessions)
			scope := ProjectScope{Selector: "project", Language: "go"}
			session := router.FindProjectSession(router.OpenProjectSession("id", scope), scope)
			ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			resume, finishRelease := make(chan struct{}, 1), make(chan struct{}, 1)
			defer close(resume)
			defer close(finishRelease)
			firstCtx := &projectConsumerWaitObserved{Context: ctx, waiting: make(chan struct{}), resume: resume}
			secondCtx := &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
			first, second := make(chan error, 1), make(chan error, 1)
			releasing := make(chan struct{})
			var firstReleases, secondAcquisitions atomic.Int32
			var released atomic.Bool
			wait := func(signal <-chan struct{}, action string) {
				t.Helper()
				select {
				case <-signal:
				case <-time.After(5 * time.Second):
					t.Fatalf("timed out waiting for %s", action)
				}
			}
			awaitResult := func(result <-chan error) error {
				t.Helper()
				select {
				case err := <-result:
					return err
				case <-time.After(5 * time.Second):
					return errors.New("timed out waiting for acquisition result")
				}
			}
			go func() {
				_, err := session.AcquireConsumer(firstCtx, ws, func(context.Context) (func(), error) {
					return func() {
						if firstReleases.Add(1) == 1 {
							close(releasing)
							<-finishRelease
							released.Store(true)
						}
					}, nil
				})
				first <- err
			}()
			wait(firstCtx.waiting, "the first caller to pause")
			router.mu.Lock()
			original := session.binding.consumer
			ready := original.done
			router.mu.Unlock()
			wait(ready, "readiness to be published")
			cancel()
			resume <- struct{}{}
			wait(releasing, "the canceled caller to start releasing its hold")
			go func() {
				managed, err := session.AcquireConsumer(secondCtx, ws, func(context.Context) (func(), error) {
					secondAcquisitions.Add(1)
					if !released.Load() {
						return nil, errors.New("fresh acquisition overlapped the first release")
					}
					return func() {}, nil
				})
				if err == nil && !managed {
					err = errors.New("fresh acquisition did not provide a hold")
				}
				second <- err
			}()
			wait(secondCtx.waiting, "the fresh caller to wait for settlement")
			router.mu.Lock()
			stillSettling := session.binding.consumer == original
			router.mu.Unlock()
			if !stillSettling || secondAcquisitions.Load() != 0 {
				t.Fatal("the session opened a new acquisition before its first release completed")
			}
			if tc.delete && !session.Delete() {
				t.Fatal("could not delete a settling session")
			}
			finishRelease <- struct{}{}
			if err := awaitResult(first); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled acquisition returned %v", err)
			}
			err := awaitResult(second)
			if tc.delete {
				if !errors.Is(err, ErrProjectSessionClosed) || secondAcquisitions.Load() != 0 {
					t.Fatalf("deleted session returned %v after %d new acquisitions", err, secondAcquisitions.Load())
				}
			} else if err != nil || secondAcquisitions.Load() != 1 {
				t.Fatalf("remaining session returned %v after %d new acquisitions", err, secondAcquisitions.Load())
			}
			if firstReleases.Load() != 1 {
				t.Fatalf("first hold was released %d times", firstReleases.Load())
			}
		})
	}
}

func TestLSPProjectDemandConsumerWaiterSurvivesFirstCallerCancellation(t *testing.T) {
	router := NewSessionRouter()
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go"}
	session := router.FindProjectSession(router.OpenProjectSession("id", scope), scope)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	secondCtx := &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
	entered, allowReady := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	var acquisitions, releases atomic.Int32
	acquire := func(ctx context.Context) (func(), error) {
		if acquisitions.Add(1) != 1 {
			return nil, errors.New("attempted a second acquisition")
		}
		close(entered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-allowReady:
			return func() { releases.Add(1) }, nil
		}
	}
	call := func(ctx context.Context, result chan<- error) {
		managed, err := session.AcquireConsumer(ctx, ws, acquire)
		if err == nil && !managed {
			err = errors.New("acquisition did not provide a hold")
		}
		result <- err
	}
	go call(firstCtx, first)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first acquisition did not enter")
	}
	go call(secondCtx, second)
	select {
	case <-secondCtx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("second request did not join the pending acquisition")
	}
	cancelFirst()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("first request returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled request did not return while acquisition was pending")
	}
	close(allowReady)
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("live request lost the shared acquisition: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("live request did not receive the shared hold")
	}
	if !session.Delete() || acquisitions.Load() != 1 || releases.Load() != 1 {
		t.Fatalf("consumer acquisitions=%d releases=%d", acquisitions.Load(), releases.Load())
	}
}

func TestLSPProjectDemandLateConsumerReleasedAfterSessionReplacement(t *testing.T) {
	router := NewSessionRouter()
	scope := ProjectScope{Selector: "project", Language: "go"}
	id := router.OpenProjectSession("id", scope)
	older := router.FindProjectSession(id, scope)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
	entered, canceled, proceed, released := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	defer close(proceed)
	done := make(chan error, 1)
	go func() {
		managed, err := older.AcquireConsumer(t.Context(), ws, func(ctx context.Context) (func(), error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-proceed // Model a readiness result already in transit at deletion.
			return func() {
				_ = router.Len() // Settlement must not hold the session mutex.
				close(released)
			}, nil
		})
		if managed {
			t.Error("removed session published a consumer")
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("acquisition did not enter")
	}
	if !older.Delete() || router.OpenProjectSession("id", scope) != id {
		t.Fatal("could not replace the session during acquisition")
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("deletion did not cancel the pending acquisition")
	}
	proceed <- struct{}{}
	select {
	case err := <-done:
		if !errors.Is(err, ErrProjectSessionClosed) {
			t.Fatalf("removed session returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("late consumer did not settle")
	}
	select {
	case <-released:
	default:
		t.Fatal("late consumer was not released")
	}
	if current := router.FindProjectSession(id, scope); current == nil || !current.Refresh() {
		t.Fatal("late acquisition changed the replacement session")
	}
}

func TestLSPProjectDemandLastWaiterCancelsBeforeNewAcquisition(t *testing.T) {
	router := NewSessionRouter()
	t.Cleanup(router.CloseProjectSessions)
	scope := ProjectScope{Selector: "project", Language: "go"}
	session := router.FindProjectSession(router.OpenProjectSession("id", scope), scope)
	ws := api.WorkspaceEntry{LSPRegistrationID: "registration", Port: 41001}
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	secondCtx := &projectConsumerWaitObserved{Context: t.Context(), waiting: make(chan struct{})}
	entered, canceled, settle := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	defer close(settle)
	first, second := make(chan error, 1), make(chan error, 1)
	var firstReleased atomic.Bool
	go func() {
		_, err := session.AcquireConsumer(firstCtx, ws, func(ctx context.Context) (func(), error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-settle
			return func() { firstReleased.Store(true) }, ctx.Err()
		})
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first acquisition did not enter")
	}
	cancelFirst()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("last waiter failed to cancel the acquisition")
	}
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("first request returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("departing waiter did not return before settlement")
	}
	go func() {
		managed, err := session.AcquireConsumer(secondCtx, ws, func(context.Context) (func(), error) {
			if !firstReleased.Load() {
				return nil, errors.New("fresh acquisition overlapped unsettled acquisition")
			}
			return func() {}, nil
		})
		if !managed && err == nil {
			err = errors.New("fresh acquisition did not provide a hold")
		}
		second <- err
	}()
	select {
	case <-secondCtx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("fresh waiter did not wait for the canceled acquisition to settle")
	}
	settle <- struct{}{}
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fresh acquisition did not complete after settlement")
	}
}

func TestLocatedProjectSessionRequiresItsIngressAndLanguage(t *testing.T) {
	router := NewSessionRouter()
	urlScope := ProjectScope{Selector: "project", Language: "go"}
	locatedScope := urlScope
	locatedScope.LocatorDirectory = "selected-directory"
	urlID := router.OpenProjectSession("url", urlScope)
	locatedID := router.OpenProjectSession("located", locatedScope)
	router.EnsureSession("legacy")
	if urlID == "" || locatedID == "" || router.Len() != 3 {
		t.Fatal("could not establish URL, located, and legacy sessions")
	}

	located, saved := router.FindLocatedProjectSession(locatedID, "go")
	if located == nil || saved != locatedScope {
		t.Fatal("lookup did not return the original located binding")
	}
	saved.LocatorDirectory = "other-directory"
	if router.FindProjectSession(locatedID, saved) != nil ||
		router.FindProjectSession(locatedID, urlScope) != nil ||
		router.FindProjectSession(urlID, locatedScope) != nil ||
		router.FindProjectSession(locatedID, locatedScope) == nil ||
		router.FindProjectSession(urlID, urlScope) == nil {
		t.Fatal("full-scope lookup crossed an ingress or lost its original binding")
	}
	for _, lookup := range []struct{ id, language string }{
		{urlID, "go"}, {"legacy", "go"}, {projectSessionPrefix + "absent", "go"},
		{locatedID, "python"}, {locatedID, ""},
	} {
		if session, scope := router.FindLocatedProjectSession(lookup.id, lookup.language); session != nil || scope != (ProjectScope{}) {
			t.Fatal("unmatched lookup returned a handle or binding")
		}
	}
	if router.OpenProjectSession("located", urlScope) != "" || router.OpenProjectSession("url", locatedScope) != "" {
		t.Fatal("initializing a second ingress overwrote an existing project ID")
	}
	if router.BeginWorkspaceTouch(locatedID) != nil || router.Len() != 3 {
		t.Fatal("located project ID was admitted by the legacy store or a lookup created state")
	}
}

func TestLocatedProjectSessionObservationCannotAlterReplacement(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	router := NewSessionRouterWithClock(func() time.Time { return now })
	scope := ProjectScope{Selector: "project", Language: "go", LocatorDirectory: "selected-directory"}
	id := router.OpenProjectSession("located", scope)
	now = now.Add(DefaultSessionTTL - time.Second)
	old, saved := router.FindLocatedProjectSession(id, scope.Language)
	if old == nil || saved != scope {
		t.Fatal("located session is missing before its expiry")
	}
	now = now.Add(time.Second)
	if expired := router.Cleanup(now); expired != 1 {
		t.Fatalf("located lookup refreshed the idle lifetime, expired=%d", expired)
	}
	if session, missing := router.FindLocatedProjectSession(id, scope.Language); session != nil || missing != (ProjectScope{}) {
		t.Fatal("expired located lookup returned a handle or binding")
	}
	replacement := scope
	replacement.LocatorDirectory = "replacement-directory"
	if router.OpenProjectSession("located", replacement) != id {
		t.Fatal("could not create a replacement session with the same ID")
	}
	if old.Refresh() || old.Delete() {
		t.Fatal("an expired observation refreshed or removed the replacement")
	}
	if current, currentScope := router.FindLocatedProjectSession(id, scope.Language); current == nil || currentScope != replacement {
		t.Fatal("replacement lookup lost the new binding")
	}
}

func TestProjectSessionObservationCannotRestoreOrAlterReplacement(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	router := NewSessionRouterWithClock(func() time.Time { return now })
	scope := ProjectScope{Selector: "project", Language: "go"}
	id := router.OpenProjectSession("id", scope)
	older := router.FindProjectSession(id, scope)
	if older == nil || router.Len() != 1 {
		t.Fatal("initialize did not create its scoped session")
	}
	now = now.Add(DefaultSessionTTL)
	if count := router.Cleanup(now); count != 1 {
		t.Fatalf("pending request prevented idle expiry: expired=%d", count)
	}
	if router.BeginWorkspaceTouch(id) != nil || older.Refresh() || router.Len() != 0 {
		t.Fatal("an expired scoped session was restored")
	}
	if replacement := router.OpenProjectSession("id", scope); replacement != id {
		t.Fatalf("failed to arrange replacement with the same ID: %q", replacement)
	}
	if older.Refresh() || older.Delete() || router.FindProjectSession(id, scope) == nil {
		t.Fatal("an older observation changed the replacement session")
	}
}

func TestWorkspaceTouch_ProvisionalLegacySession(t *testing.T) {
	s := NewSessionRouter()
	first := s.BeginWorkspaceTouch("legacy")
	second := s.BeginWorkspaceTouch("legacy")
	if s.Len() != 0 || s.Candidates("legacy") != nil {
		t.Fatal("pending legacy call exposed an unestablished session")
	}

	first.Finish(nil)
	second.Finish(&api.WorkspaceEntry{WorkspaceKey: "success"})
	if candidates := s.Candidates("legacy"); len(candidates) != 1 || candidates[0].WorkspaceKey != "success" {
		t.Fatalf("successful sibling did not establish its session after the first call failed: %+v", candidates)
	}
	s.UnbindSession("legacy")

	first = s.BeginWorkspaceTouch("failed")
	second = s.BeginWorkspaceTouch("failed")
	first.Finish(nil)
	if len(s.sessions) != 1 {
		t.Fatal("a failed call removed its sibling's pending session")
	}
	second.Finish(nil)
	if len(s.sessions) != 0 {
		t.Fatal("the last failed call retained a provisional session")
	}
}

func TestWorkspaceTouch_RejectsObservationFromReplacedSession(t *testing.T) {
	for _, expire := range []bool{false, true} {
		name := "DELETE"
		if expire {
			name = "idle expiry"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
			s := NewSessionRouterWithClock(func() time.Time { return now })
			const id = "reused"
			older := &api.WorkspaceEntry{WorkspaceKey: "old"}
			newer := &api.WorkspaceEntry{WorkspaceKey: "new"}

			s.TouchWorkspace(id, older)
			now = now.Add(DefaultSessionTTL)
			old := s.BeginWorkspaceTouch(id)
			if expire {
				if evicted := s.Cleanup(now); evicted != 1 {
					t.Fatalf("expired session at exact TTL retained by BeginWorkspaceTouch, evicted %d", evicted)
				}
			} else {
				s.UnbindSession(id)
			}
			s.BeginWorkspaceTouch(id).Finish(newer)
			replacementTime := now
			now = now.Add(time.Second)

			if candidates := old.Candidates(); len(candidates) != 0 {
				t.Fatalf("stale observation could read replacement workspaces: %+v", candidates)
			}
			old.Finish(older)
			if actual := s.sessions[id].lastSeen; !actual.Equal(replacementTime) {
				t.Fatalf("stale observation refreshed replacement activity to %s, want %s", actual, replacementTime)
			}
			if candidates := s.Candidates(id); len(candidates) != 1 || candidates[0].WorkspaceKey != "new" {
				t.Fatalf("stale observation changed replacement workspaces: %+v", candidates)
			}
		})
	}
}
