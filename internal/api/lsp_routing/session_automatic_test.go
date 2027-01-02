package lsp_routing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
)

func openAutomaticTestSession(t *testing.T, router *SessionRouter) *ProjectSession {
	t.Helper()
	scope := ProjectScope{Selector: "automatic-project", Language: "go", LocatorDirectory: "selected-directory"}
	id := router.OpenProjectSession("automatic", scope)
	session, _ := router.FindLocatedProjectSession(id, scope.Language)
	if session == nil {
		t.Fatal("located fixture session did not open")
	}
	return session
}

func automaticTestTarget(id string, port int) AutomaticProjectTarget {
	return AutomaticProjectTarget{
		RegistrationID: id,
		Port:           port,
		JoinOperation: func(context.Context) (func(context.Context) error, error) {
			return func(context.Context) error { return nil }, nil
		},
	}
}

func TestAutomaticProjectConsumerSharesFirstOpen(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelFirst bool
	}{
		{name: "both callers"},
		{name: "first caller cancels", cancelFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				router := NewSessionRouter()
				t.Cleanup(router.CloseProjectSessions)
				session := openAutomaticTestSession(t, router)
				firstCtx, cancelFirst := context.WithCancel(t.Context())
				defer cancelFirst()
				entered, ready := make(chan struct{}), make(chan struct{})
				allowReady := sync.OnceFunc(func() { close(ready) })
				defer allowReady()
				var opens, releases atomic.Int32
				want := automaticTestTarget("registration", 41001)
				open := func(ctx context.Context, expected string) (AutomaticProjectTarget, func(), error) {
					if opens.Add(1) != 1 {
						return AutomaticProjectTarget{}, nil, errors.New("more than one provider open for the session")
					}
					close(entered)
					if expected != "" {
						return AutomaticProjectTarget{}, nil, errors.New("first open received a pinned registration ID")
					}
					select {
					case <-ctx.Done():
						return AutomaticProjectTarget{}, nil, ctx.Err()
					case <-ready:
						return want, func() { releases.Add(1) }, ctx.Err()
					}
				}
				type result struct {
					target AutomaticProjectTarget
					err    error
				}
				launch := func(ctx context.Context) <-chan result {
					done := make(chan result, 1)
					go func() {
						target, err := session.AcquireAutomaticConsumer(ctx, open)
						done <- result{target, err}
					}()
					return done
				}
				first := launch(firstCtx)
				select {
				case <-entered:
				case early := <-first:
					t.Fatalf("first request returned before provider open: %v", early.err)
				}
				second := launch(t.Context())
				synctest.Wait()
				select {
				case early := <-second:
					t.Fatalf("second request returned during pending open: %+v", early)
				default:
				}
				if session.AutomaticPinned() {
					t.Fatal("pending open pinned an unpublished target")
				}
				if tc.cancelFirst {
					cancelFirst()
					synctest.Wait()
					select {
					case got := <-first:
						if !errors.Is(got.err, context.Canceled) || got.target.RegistrationID != "" {
							t.Fatalf("canceled waiter obtained a target or wrong error: %+v", got)
						}
					default:
						t.Fatal("canceled waiter is still waiting for the provider")
					}
				}
				allowReady()
				check := func(got result) {
					t.Helper()
					if got.err != nil || got.target.RegistrationID != want.RegistrationID || got.target.Port != want.Port || got.target.JoinOperation == nil {
						t.Fatalf("waiter did not receive the shared target: %+v", got)
					}
				}
				if !tc.cancelFirst {
					check(<-first)
				}
				check(<-second)
				if !session.AutomaticPinned() || opens.Load() != 1 || releases.Load() != 0 {
					t.Fatalf("shared hold: pinned=%t opens=%d releases=%d", session.AutomaticPinned(), opens.Load(), releases.Load())
				}
				if !session.Delete() || releases.Load() != 1 {
					t.Fatalf("deletion did not release the shared hold once: %d", releases.Load())
				}
			})
		})
	}
}

func TestAutomaticProjectConsumerSettlesLateTargetAfterDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := NewSessionRouter()
		t.Cleanup(router.CloseProjectSessions)
		older := openAutomaticTestSession(t, router)
		entered, ready := make(chan struct{}), make(chan struct{})
		allowReady := sync.OnceFunc(func() { close(ready) })
		defer allowReady()
		var releases atomic.Int32
		done := make(chan error, 1)
		go func() {
			target, err := older.AcquireAutomaticConsumer(t.Context(), func(ctx context.Context, _ string) (AutomaticProjectTarget, func(), error) {
				close(entered)
				<-ready
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Error("DELETE did not cancel the original provider open")
				}
				return automaticTestTarget("older", 41001), func() { releases.Add(1) }, nil
			})
			if target.RegistrationID != "" {
				t.Error("closed session returned its late target")
			}
			done <- err
		}()
		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("first request returned before provider open: %v", err)
		}
		if !older.Delete() {
			t.Fatal("pending session could not be deleted")
		}
		replacement := openAutomaticTestSession(t, router)
		allowReady()
		if err := <-done; !errors.Is(err, ErrProjectSessionClosed) {
			t.Fatalf("stale open returned %v, want session closed", err)
		}
		synctest.Wait()
		if releases.Load() != 1 || replacement.AutomaticPinned() || !replacement.Refresh() {
			t.Fatalf("stale result changed replacement or leaked its hold: releases=%d", releases.Load())
		}
	})
}

func TestAutomaticProjectConsumerRejectsInvalidHold(t *testing.T) {
	valid := automaticTestTarget("registration", 41001)
	providerErr := errors.New("provider did not confirm readiness")
	for _, tc := range []struct {
		name    string
		target  AutomaticProjectTarget
		nilHold bool
		openErr error
	}{
		{name: "missing ID", target: automaticTestTarget("", 41001)},
		{name: "invalid port", target: automaticTestTarget("registration", 65536)},
		{name: "missing operation join", target: AutomaticProjectTarget{RegistrationID: "registration", Port: 41001}},
		{name: "missing hold", target: valid, nilHold: true},
		{name: "failed open with a hold", target: valid, openErr: providerErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := NewSessionRouter()
			t.Cleanup(router.CloseProjectSessions)
			session := openAutomaticTestSession(t, router)
			var releases atomic.Int32
			var release func()
			var wantReleases int32
			if !tc.nilHold {
				release = func() { releases.Add(1) }
				wantReleases = 1
			}
			got, err := session.AcquireAutomaticConsumer(t.Context(), func(context.Context, string) (AutomaticProjectTarget, func(), error) {
				return tc.target, release, tc.openErr
			})
			if err == nil || (tc.openErr != nil && !errors.Is(err, tc.openErr)) || got.RegistrationID != "" || session.AutomaticPinned() {
				t.Fatalf("invalid acquisition published a target or lost its error: target=%+v err=%v", got, err)
			}
			if releases.Load() != wantReleases {
				t.Fatalf("invalid acquisition releases=%d, want %d", releases.Load(), wantReleases)
			}
			if _, finish, ok := session.BorrowAutomaticNotification(); ok || finish != nil {
				t.Fatal("notification acquired an invalid hold")
			}
		})
	}
}

func TestAutomaticProjectConsumerKeepsRegistrationAcrossIdle(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	router := NewSessionRouterWithClock(func() time.Time { return now })
	t.Cleanup(router.CloseProjectSessions)
	session := openAutomaticTestSession(t, router)
	const registrationID = "registration"
	var firstReleases, wrongReleases, lastReleases atomic.Int32
	open := func(wantID, offerID string, port int, releases *atomic.Int32) func(context.Context, string) (AutomaticProjectTarget, func(), error) {
		return func(_ context.Context, expectedID string) (AutomaticProjectTarget, func(), error) {
			if expectedID != wantID {
				t.Errorf("provider expected ID=%q, want %q", expectedID, wantID)
			}
			return automaticTestTarget(offerID, port), func() { releases.Add(1) }, nil
		}
	}
	current, err := session.AcquireAutomaticConsumer(t.Context(), open("", registrationID, 41001, &firstReleases))
	if err != nil || current.Port != 41001 {
		t.Fatalf("first automatic acquisition = %+v, %v", current, err)
	}
	now = now.Add(time.Minute)
	if released := router.ReleaseIdleProjectConsumers(now, time.Second); released != 1 || firstReleases.Load() != 1 {
		t.Fatalf("idle sweep released %d slots and %d holds", released, firstReleases.Load())
	}
	if !session.Refresh() || !session.AutomaticPinned() {
		t.Fatal("idle sweep lost the session or its automatic pin")
	}
	if _, finish, ok := session.BorrowAutomaticNotification(); ok || finish != nil {
		t.Fatal("idle session supplied a released notification target")
	}
	explicit := api.WorkspaceEntry{LSPRegistrationID: registrationID, Port: current.Port}
	managed, err := session.AcquireConsumer(t.Context(), explicit, func(context.Context) (func(), error) {
		t.Error("explicit path reached acquire after automatic pin")
		return nil, nil
	})
	if managed || !errors.Is(err, ErrProjectSessionRegistration) {
		t.Fatalf("explicit downgrade = (%t, %v)", managed, err)
	}
	if _, err := session.AcquireAutomaticConsumer(t.Context(), open(registrationID, "foreign", 41002, &wrongReleases)); !errors.Is(err, ErrProjectSessionRegistration) || wrongReleases.Load() != 1 {
		t.Fatalf("foreign registration accepted or retained: err=%v releases=%d", err, wrongReleases.Load())
	}
	current, err = session.AcquireAutomaticConsumer(t.Context(), open(registrationID, registrationID, 41003, &lastReleases))
	if err != nil || current.RegistrationID != registrationID || current.Port != 41003 {
		t.Fatalf("same registration did not reopen on a new port: %+v, %v", current, err)
	}
	if !session.Delete() || firstReleases.Load() != 1 || lastReleases.Load() != 1 {
		t.Fatalf("unexpected releases for initial=%d current=%d", firstReleases.Load(), lastReleases.Load())
	}
}

func TestAutomaticProjectNotificationRetainsHoldAcrossDelete(t *testing.T) {
	router := NewSessionRouter()
	t.Cleanup(router.CloseProjectSessions)
	session := openAutomaticTestSession(t, router)
	var releases atomic.Int32
	want := automaticTestTarget("registration", 41001)
	if _, err := session.AcquireAutomaticConsumer(t.Context(), func(context.Context, string) (AutomaticProjectTarget, func(), error) {
		return want, func() { releases.Add(1) }, nil
	}); err != nil {
		t.Fatal(err)
	}
	borrow := func() func() {
		t.Helper()
		target, finish, ok := session.BorrowAutomaticNotification()
		if !ok || finish == nil || target.RegistrationID != want.RegistrationID || target.Port != want.Port {
			t.Fatalf("notification could not borrow the current target: %+v, %t", target, ok)
		}
		return finish
	}
	first := borrow()
	defer first()
	second := borrow()
	defer second()
	if !session.Delete() || session.Refresh() || releases.Load() != 0 {
		t.Fatalf("DELETE left the session live or released an in-flight target: releases=%d", releases.Load())
	}
	if _, finish, ok := session.BorrowAutomaticNotification(); ok || finish != nil {
		t.Fatal("deleted session admitted a new notification")
	}
	first()
	first()
	if releases.Load() != 0 {
		t.Fatal("the first borrow released the hold while the second was active")
	}
	second()
	second()
	if session.Delete() || releases.Load() != 1 {
		t.Fatalf("last borrow did not settle the deleted hold exactly once: %d", releases.Load())
	}
}
