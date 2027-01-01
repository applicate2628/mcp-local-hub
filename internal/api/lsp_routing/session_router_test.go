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
