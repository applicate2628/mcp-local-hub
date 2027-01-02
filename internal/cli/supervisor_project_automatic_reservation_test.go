package cli

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
)

type automaticReservationFixture struct {
	controller   *supervisorController
	registry     *api.Registry
	resolver     *lsp_routing.WorkspaceResolver
	registryPath string
	intentPath   string
	command      string
	peer         projectDemandPeer
	projects     [2]api.ProjectDemandEnrollment
	ordinary     []byte
	intent       []byte
}

func newAutomaticReservationFixture(t *testing.T) *automaticReservationFixture {
	t.Helper()
	state := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	f := &automaticReservationFixture{
		registryPath: filepath.Join(state, "workspaces.yaml"),
		intentPath:   filepath.Join(state, "supervisor-intent.json"),
		peer:         projectDemandPeer{original: &daemonCreatorOperation{}, generation: 1, pid: 101},
	}
	command, err := os.Executable()
	if err != nil || !filepath.IsAbs(command) {
		t.Fatal("could not identify the inert fixture descriptor command")
	}
	f.command = command
	f.registry = api.NewRegistry(f.registryPath)
	unlock, err := f.registry.Lock()
	if err != nil {
		t.Fatalf("lock the private ordinary registry: %v", err)
	}
	saveErr := f.registry.Save()
	if err := errors.Join(saveErr, unlock()); err != nil {
		t.Fatalf("save the private ordinary registry: %v", err)
	}
	intent := &api.SupervisorIntentFile{Version: 1}
	if err := api.WriteSupervisorIntent(f.intentPath, intent); err != nil {
		t.Fatalf("save the private Supervisor intent: %v", err)
	}
	for i, label := range []string{"a", "b"} {
		path := filepath.Join(state, label)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "go.mod"), []byte("module example.test/"+label+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := api.ResolveProjectOriginDirectory(path)
		if err != nil {
			t.Fatal(err)
		}
		selector, err := api.ProjectBindingSelector(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.BlessDefaultTrustedRoot(root); err != nil {
			t.Fatal(err)
		}
		f.projects[i] = api.ProjectDemandEnrollment{Directory: root, Selector: selector, Language: "go"}
	}
	f.ordinary = readAutomaticReservationFile(t, f.registryPath)
	f.intent = readAutomaticReservationFile(t, f.intentPath)
	f.resolver = lsp_routing.NewReadOnlyWorkspaceResolver(f.registry, f.registryPath, []config.LanguageSpec{
		{Name: "go", Backend: "gopls-mcp", ProjectMarkers: []string{"go.mod"}},
	})
	ctx, cancel := context.WithCancel(t.Context())
	loop := api.NewEventLoop(16)
	f.controller = &supervisorController{
		ctx: ctx, eventLoop: loop, tracker: NewDaemonRuntimeTracker(),
		intentCache: newIntentCache(), daemonIntent: newDaemonIntentCache(),
		reapIntentReader: func() (*api.SupervisorIntentFile, error) { return api.ReadSupervisorIntent(f.intentPath) },
		spawn: func(api.SupervisorDaemon) error {
			t.Error("automatic test reached the real launch path")
			return errors.New("unexpected launch")
		},
	}
	f.controller.intentCache.Refresh(intent)
	loop.RegisterHandler(f.controller.handleLoopEvent)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		loop.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-loopDone
		f.controller.projectDemandWorkers.join()
	})
	return f
}

func (f *automaticReservationFixture) task(index int) string {
	project := f.projects[index]
	return api.LSPTaskNameForWorkspaceLanguage(api.WorkspaceKey(project.Directory), project.Language)
}

func (f *automaticReservationFixture) nestedProject(t *testing.T, index int) api.ProjectDemandEnrollment {
	t.Helper()
	project := f.projects[index]
	project.Directory = filepath.Join(project.Directory, "src")
	if err := os.Mkdir(project.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return project
}

func (f *automaticReservationFixture) changeOnRouteCheck(index int, phase projectDemandPhase, change func() error) func() error {
	ledger := &f.controller.projectDemand
	task := canonicalSupervisorTaskName(f.task(index))
	var invoked atomic.Bool
	return func() error {
		ledger.mu.Lock()
		generation := ledger.byTask[task]
		atPhase := generation != nil && generation.phase == phase
		ledger.mu.Unlock()
		if atPhase && invoked.CompareAndSwap(false, true) {
			return change()
		}
		return nil
	}
}

func (f *automaticReservationFixture) unchangedOrdinaryStores(t *testing.T) {
	t.Helper()
	if !bytes.Equal(readAutomaticReservationFile(t, f.registryPath), f.ordinary) ||
		!bytes.Equal(readAutomaticReservationFile(t, f.intentPath), f.intent) {
		t.Fatal("automatic enrollment published to an ordinary store")
	}
}

func readAutomaticReservationFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := api.ReadStateFileInodeAnchoredWithAuditSink(path, nil)
	if err != nil {
		t.Fatalf("read private fixture state: %v", err)
	}
	return data
}

type automaticReservationStart func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error

type automaticReservationResult struct {
	claim *projectDemandClaim
	err   error
}

func (f *automaticReservationFixture) begin(ctx context.Context, project api.ProjectDemandEnrollment, start automaticReservationStart) <-chan automaticReservationResult {
	result := make(chan automaticReservationResult, 1)
	go func() {
		request := api.AutomaticProjectRequest{Project: project}
		claim, err := f.controller.openReservedAutomaticProject(ctx, request, f.peer, func() error { return nil }, f.registry, f.resolver, f.command, start)
		result <- automaticReservationResult{claim, err}
	}()
	return result
}

func receiveAutomaticReservation[T any](t *testing.T, result <-chan T) T {
	t.Helper()
	select {
	case r := <-result:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("automatic reservation fixture did not reach the expected handoff")
		var zero T
		return zero
	}
}

func TestSupervisorAutomaticProjectStopParityAcrossIntentViews(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	project := f.projects[0]
	task := canonicalSupervisorTaskName(f.task(0))
	bare := toggleSupervisorTaskNameBackslash(task)
	row := api.WorkspaceEntry{
		WorkspacePath: project.Directory, WorkspaceKey: api.WorkspaceKey(project.Directory), ProjectSelector: project.Selector,
		Language: project.Language, Backend: "gopls-mcp", Port: 9131, LSPRegistrationID: "stop-parity", TaskName: task,
	}
	descriptor := api.BuildSupervisorDaemonForLSP(row, f.command)
	descriptor.ProjectDemand = api.ProjectDemandRouteOnly
	descriptor.ProjectDemandSelector = project.Selector
	now := time.Now().UTC()
	running := api.DaemonIntent{Desired: api.IntentDesiredRunning, Reason: api.IntentReasonRegister, UpdatedAt: now}
	stopped := api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: now}
	olderStop := stopped
	olderStop.UpdatedAt = now.Add(-time.Minute)
	expiredStop := stopped
	expiredStop.UpdatedAt = now.Add(-2 * api.StopIntentTTL)
	if active, reason := expiredStop.IsActiveStop(now); active || reason != "" {
		t.Fatal("ordinary stop evaluation did not honor the user-stop expiration")
	}
	for _, tc := range []struct {
		name  string
		stops map[string]api.DaemonIntent
		block bool
	}{
		{name: "newer canonical running", stops: map[string]api.DaemonIntent{task: running, bare: olderStop}},
		{name: "newer bare running", stops: map[string]api.DaemonIntent{task: olderStop, bare: running}},
		{name: "canonical running wins tie", stops: map[string]api.DaemonIntent{task: running, bare: stopped}},
		{name: "canonical stop wins tie", stops: map[string]api.DaemonIntent{task: stopped, bare: running}, block: true},
		{name: "absent record"},
		{name: "present empty record", stops: map[string]api.DaemonIntent{bare: {}}, block: true},
		{name: "expired stop persists for project demand", stops: map[string]api.DaemonIntent{task: expiredStop}, block: true},
		{name: "newer running clears expired stop", stops: map[string]api.DaemonIntent{task: running, bare: expiredStop}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := &api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{descriptor}, Stops: tc.stops}
			serializing := *raw
			serializing.Stops = maps.Clone(raw.Stops)
			if err := api.WriteSupervisorIntent(f.intentPath, &serializing); err != nil {
				t.Fatal(err)
			}
			persisted, err := api.ReadSupervisorIntent(f.intentPath)
			if err != nil {
				t.Fatal(err)
			}
			check := func(view string, err error) {
				t.Helper()
				if (err != nil) != tc.block {
					t.Errorf("%s blocked=%t, want %t: %v", view, err != nil, tc.block, err)
				}
			}
			neutral := &api.SupervisorIntentFile{Version: 1}
			f.controller.intentCache.Refresh(raw)
			check("automatic project, raw cache", f.controller.checkAutomaticProjectStop(task, neutral))
			f.controller.intentCache.Refresh(neutral)
			check("automatic project, normalized disk intent", f.controller.recheckAutomaticProjectStop(task))
			_, err = selectedProjectDemandDescriptor(raw, row)
			check("fixed project, raw intent", err)
			_, err = selectedProjectDemandDescriptor(persisted, row)
			check("fixed project, normalized disk intent", err)
		})
	}
}

func TestSupervisorAutomaticProjectReservationSharesOneStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAutomaticReservationFixture(t)
		var starts [2]atomic.Int32
		type startRecord struct {
			reservation api.ProjectDemandReservation
			descriptor  api.SupervisorDaemon
			activation  *projectDemandActivation
		}
		enteredA, enteredB := make(chan startRecord, 1), make(chan startRecord, 1)
		readyA := make(chan struct{})
		start := func(ctx context.Context, reservation api.ProjectDemandReservation, descriptor api.SupervisorDaemon, activation *projectDemandActivation) error {
			entry := startRecord{reservation, descriptor, activation}
			switch canonicalSupervisorTaskName(descriptor.TaskName) {
			case canonicalSupervisorTaskName(f.task(0)):
				if starts[0].Add(1) != 1 {
					return errors.New("two callers started project A")
				}
				enteredA <- entry
				select {
				case <-readyA:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			case canonicalSupervisorTaskName(f.task(1)):
				if starts[1].Add(1) != 1 {
					return errors.New("two callers started project B")
				}
				enteredB <- entry
				return nil
			default:
				return errors.New("unexpected controlled project start")
			}
		}
		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()
		nested := f.nestedProject(t, 0)
		leader := f.begin(leaderCtx, nested, start)
		a := receiveAutomaticReservation(t, enteredA)
		if a.activation == nil || a.descriptor.Workspace != f.projects[0].Directory ||
			starts[0].Load() != 1 || starts[1].Load() != 0 || f.controller.projectDemand.current(f.task(1)) != nil {
			t.Fatal("nested demand did not select its original project while leaving the sibling cold")
		}
		// Observing the exact persisted reservation while A is blocked in
		// start also proves that start does not hold the tuple lease.
		project := f.projects[0]
		if err := f.registry.WithProjectDemandReservation(t.Context(), project.Directory, project.Selector, project.Language,
			a.descriptor.LSPRegistrationID, func(current api.ProjectDemandReservation, newlyReserved bool) error {
				if newlyReserved || !current.SameAttempt(a.reservation) {
					return errors.New("persisted A reservation changed before readiness")
				}
				return nil
			}); err != nil {
			t.Fatal(err)
		}
		follower := f.begin(t.Context(), f.projects[0], start)
		synctest.Wait()
		ledger := &f.controller.projectDemand
		ledger.mu.Lock()
		generation := ledger.byTask[canonicalSupervisorTaskName(f.task(0))]
		shared := generation == a.activation.generation && generation.phase == projectDemandStarting && len(generation.consumers) == 2
		ledger.mu.Unlock()
		if !shared || len(follower) != 0 || starts[0].Load() != 1 {
			t.Fatal("second A did not wait on the first activation")
		}
		secondProject := f.begin(t.Context(), f.projects[1], start)
		b := receiveAutomaticReservation(t, enteredB)
		bResult := receiveAutomaticReservation(t, secondProject)
		if b.activation == nil || bResult.err != nil || bResult.claim == nil || bResult.claim.generation != b.activation.generation ||
			a.reservation.SameAttempt(b.reservation) || a.descriptor.Port == b.descriptor.Port || len(follower) != 0 {
			t.Fatalf("B did not obtain independent readiness and a different reserved port: %v", bResult.err)
		}
		cancelLeader()
		if canceled := receiveAutomaticReservation(t, leader); canceled.claim != nil || !errors.Is(canceled.err, context.Canceled) {
			t.Fatalf("canceled leader unexpectedly acquired the claim: %v", canceled.err)
		}
		close(readyA)
		aResult := receiveAutomaticReservation(t, follower)
		if aResult.err != nil || aResult.claim == nil || aResult.claim.generation != a.activation.generation ||
			starts[0].Load() != 1 || starts[1].Load() != 1 {
			t.Fatalf("live follower did not keep the sole A activation: %v", aResult.err)
		}
		for _, claim := range []*projectDemandClaim{aResult.claim, bResult.claim} {
			drain := claim.release()
			if drain == nil || drain.generation != claim.generation || claim.release() != nil {
				t.Fatal("final release did not issue a single exact drain ticket")
			}
			// The controlled start has no native child to settle. Complete
			// the issued ticket without invoking a real termination.
			drain.complete(nil)
			if claim.release() != nil || ledger.current(drain.key().taskName) != nil {
				t.Fatal("duplicate release changed a finished generation")
			}
		}
		f.unchangedOrdinaryStores(t)
	})
}

func TestSupervisorAutomaticProjectReservationRefusesIneligibleOpen(t *testing.T) {
	for _, mode := range []string{"orphan", "operator stop", "stale registration", "stale Route", "canceled", "wrong locator", "operation join"} {
		t.Run(mode, func(t *testing.T) {
			f := newAutomaticReservationFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := api.AutomaticProjectRequest{Project: f.projects[0]}
			currentRoute := func() error { return nil }
			var wantErr error
			var existing []byte
			sidecar := f.registryPath + ".project-demand.yaml"
			switch mode {
			case "orphan":
				p := request.Project
				if err := f.registry.WithProjectDemandReservation(ctx, p.Directory, p.Selector, p.Language, "",
					func(_ api.ProjectDemandReservation, newlyReserved bool) error {
						if !newlyReserved {
							return errors.New("fixture failed to create an unhanded reservation")
						}
						return nil
					}); err != nil {
					t.Fatal(err)
				}
				existing = readAutomaticReservationFile(t, sidecar)
			case "operator stop":
				stopped := &api.SupervisorIntentFile{Version: 1, Stops: map[string]api.DaemonIntent{
					canonicalSupervisorTaskName(f.task(0)): {
						Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC(),
					},
				}}
				if err := api.WriteSupervisorIntent(f.intentPath, stopped); err != nil {
					t.Fatal(err)
				}
				// Deliberately leave the in-memory intent one observation behind.
				f.intent = readAutomaticReservationFile(t, f.intentPath)
			case "stale registration":
				request.ExpectedRegistrationID = "old-registration"
			case "stale Route":
				wantErr = errAggregatePeerChanged
				currentRoute = func() error { return errAggregatePeerChanged }
			case "canceled":
				wantErr = context.Canceled
				cancel()
			case "wrong locator":
				request.Project.Directory = f.projects[1].Directory
			case "operation join":
				request.Join = &api.AutomaticProjectTarget{RegistrationID: "old-registration", Port: 9131, ConsumerRef: "old-consumer"}
			}
			start := func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error {
				t.Error("ineligible automatic request invoked the start callback")
				return errors.New("unexpected controlled start")
			}
			claim, err := f.controller.openReservedAutomaticProject(ctx, request, f.peer, currentRoute, f.registry, f.resolver, f.command, start)
			if claim != nil || err == nil || (wantErr != nil && !errors.Is(err, wantErr)) ||
				f.controller.projectDemand.current(f.task(0)) != nil || f.controller.projectDemand.current(f.task(1)) != nil {
				t.Fatalf("unsafe open acquired or attached a generation: claim=%t err=%v", claim != nil, err)
			}
			if existing != nil {
				if !bytes.Equal(readAutomaticReservationFile(t, sidecar), existing) {
					t.Fatal("refused open changed the orphan reservation")
				}
			} else if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ineligible open created a reservation")
			}
			f.unchangedOrdinaryStores(t)
		})
	}
}

func TestSupervisorAutomaticProjectReservationRechecksNestedLocator(t *testing.T) {
	for _, tc := range []struct {
		name        string
		beforeStart bool
		revokeTrust bool
	}{
		{name: "nearer marker before start", beforeStart: true},
		{name: "trust revoked before start", beforeStart: true, revokeTrust: true},
		{name: "nearer marker after start"},
		{name: "trust revoked after start", revokeTrust: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAutomaticReservationFixture(t)
				request := api.AutomaticProjectRequest{Project: f.nestedProject(t, 0)}
				marker := filepath.Join(request.Project.Directory, "go.mod")
				currentRoute := func() error { return nil }
				var changed atomic.Bool
				changeLocator := func() error {
					var err error
					if tc.revokeTrust {
						err = api.RemoveDefaultTrustedRoot(f.projects[0].Directory)
					} else {
						err = os.WriteFile(marker, []byte("module example.test/nearer\n"), 0o600)
					}
					if err == nil {
						changed.Store(true)
					}
					return err
				}
				if tc.beforeStart {
					// The worker checks the peer immediately before it
					// qualifies the locator again.
					currentRoute = f.changeOnRouteCheck(0, projectDemandStarting, changeLocator)
				}
				var starts atomic.Int32
				start := func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error {
					starts.Add(1)
					if tc.beforeStart {
						return errors.New("stale locator reached controlled start")
					}
					return changeLocator()
				}
				claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, start)
				wantStarts := int32(1)
				if tc.beforeStart {
					wantStarts = 0
				}
				if claim != nil || err == nil || !changed.Load() || starts.Load() != wantStarts {
					t.Fatalf("stale locator outcome: claim=%t changed=%t starts=%d, want %d; err=%v", claim != nil, changed.Load(), starts.Load(), wantStarts, err)
				}
				if tc.beforeStart {
					synctest.Wait()
					if f.controller.projectDemand.current(f.task(0)) != nil {
						t.Fatal("unstarted refusal retained a live generation")
					}
					if tc.revokeTrust {
						err = api.BlessDefaultTrustedRoot(f.projects[0].Directory)
					} else {
						err = os.Remove(marker)
					}
					if err != nil {
						t.Fatalf("restore the temporary project binding: %v", err)
					}
					retry := func(_ context.Context, _ api.ProjectDemandReservation, descriptor api.SupervisorDaemon, _ *projectDemandActivation) error {
						starts.Add(1)
						if descriptor.Workspace != f.projects[0].Directory {
							return errors.New("retry used a different project root")
						}
						return nil
					}
					claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, retry)
					if err != nil || claim == nil || starts.Load() != 1 {
						t.Fatalf("restored project could not reserve a fresh start after early refusal: %v", err)
					}
					drain := claim.release()
					if drain == nil {
						t.Fatal("successful retry did not yield its controlled drain ticket")
					}
					drain.complete(nil)
				}
				f.unchangedOrdinaryStores(t)
			})
		})
	}
}

func TestSupervisorAutomaticProjectReservationRechecksStopAfterRouteProof(t *testing.T) {
	for _, tc := range []struct {
		name       string
		phase      projectDemandPhase
		wantStarts int32
	}{
		{name: "before start", phase: projectDemandStarting},
		{name: "before success", phase: projectDemandReady, wantStarts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutomaticReservationFixture(t)
			request := api.AutomaticProjectRequest{Project: f.nestedProject(t, 0)}
			var stoppedIntent []byte
			currentRoute := f.changeOnRouteCheck(0, tc.phase, func() error {
				intent, err := api.ReadSupervisorIntent(f.intentPath)
				if err != nil {
					return err
				}
				intent.Stops = map[string]api.DaemonIntent{
					canonicalSupervisorTaskName(f.task(0)): {
						Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC(),
					},
				}
				if err := api.WriteSupervisorIntent(f.intentPath, intent); err != nil {
					return err
				}
				stoppedIntent, err = api.ReadStateFileInodeAnchoredWithAuditSink(f.intentPath, nil)
				return err
			})
			var starts atomic.Int32
			start := func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error {
				starts.Add(1)
				return nil
			}
			claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, start)
			if claim != nil {
				if drain := claim.release(); drain != nil {
					drain.complete(nil)
				}
			}
			if len(stoppedIntent) == 0 || starts.Load() != tc.wantStarts || claim != nil || err == nil {
				t.Fatalf("late stop outcome: written=%t starts=%d, want %d; claim=%t err=%v", len(stoppedIntent) != 0, starts.Load(), tc.wantStarts, claim != nil, err)
			}
			f.intent = stoppedIntent
			f.unchangedOrdinaryStores(t)
		})
	}
}

func TestSupervisorAutomaticProjectReservationRetainsUncertainStart(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	request := api.AutomaticProjectRequest{Project: f.nestedProject(t, 0)}
	startErr := errors.New("controlled start returned no process-creation proof")
	type startNotice struct {
		reservation  api.ProjectDemandReservation
		registration string
	}
	started := make(chan startNotice, 1)
	var starts atomic.Int32
	start := func(_ context.Context, reservation api.ProjectDemandReservation, d api.SupervisorDaemon, _ *projectDemandActivation) error {
		if starts.Add(1) == 1 {
			started <- startNotice{reservation: reservation, registration: d.LSPRegistrationID}
		}
		return startErr
	}
	currentRoute := func() error { return nil }
	claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, start)
	if claim != nil || !errors.Is(err, startErr) || starts.Load() != 1 {
		t.Fatalf("uncertain start did not reject the opening claim: %v", err)
	}
	first := receiveAutomaticReservation(t, started)
	sidecar := f.registryPath + ".project-demand.yaml"
	persisted := readAutomaticReservationFile(t, sidecar)
	verificationRejected := errors.New("verification did not adopt the existing reservation")
	root := f.projects[0]
	if err := f.registry.WithProjectDemandReservation(t.Context(), root.Directory, root.Selector, root.Language, first.registration,
		func(current api.ProjectDemandReservation, newlyReserved bool) error {
			if newlyReserved || !current.SameAttempt(first.reservation) {
				return errors.New("uncertain start lost its exact reservation")
			}
			return verificationRejected
		}); !errors.Is(err, verificationRejected) {
		t.Fatalf("could not confirm the retained attempt: %v", err)
	}
	request.ExpectedRegistrationID = first.registration
	if claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, start); claim != nil || err == nil || starts.Load() != 1 {
		t.Fatalf("reopen adopted the uncertain attempt or started a replacement: %v", err)
	}
	if !bytes.Equal(readAutomaticReservationFile(t, sidecar), persisted) {
		t.Fatal("refused reopen changed the retained reservation bytes")
	}
	f.unchangedOrdinaryStores(t)
}

func TestSupervisorAutomaticProjectReservationAbandonsWhenWorkersAreSealed(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	f.controller.projectDemandWorkers.join()
	start := func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error {
		t.Error("sealed workers invoked the controlled start callback")
		return errors.New("unexpected controlled start")
	}
	request := api.AutomaticProjectRequest{Project: f.nestedProject(t, 0)}
	claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, func() error { return nil }, f.registry, f.resolver, f.command, start)
	if claim != nil || !errors.Is(err, context.Canceled) || f.controller.projectDemand.current(f.task(0)) != nil {
		t.Fatalf("sealed worker admission left a claim or generation: %v", err)
	}
	f.verifyFreshReservation(t, f.projects[0])
	f.unchangedOrdinaryStores(t)
}

func TestSupervisorAutomaticProjectReservationCannotAdoptOrdinaryClaim(t *testing.T) {
	f := newAutomaticReservationFixture(t)
	p := f.projects[0]
	row := api.WorkspaceEntry{
		WorkspacePath: p.Directory, WorkspaceKey: api.WorkspaceKey(p.Directory), ProjectSelector: p.Selector,
		Language: p.Language, Backend: "gopls-mcp", Port: 9131, LSPRegistrationID: "ordinary-claim", TaskName: f.task(0),
	}
	descriptor := api.BuildSupervisorDaemonForLSP(row, f.command)
	descriptor.ProjectDemand = api.ProjectDemandRouteOnly
	key, ok := projectDemandKeyFor(&descriptor)
	if !ok {
		t.Fatal("could not establish the ordinary claim identity")
	}
	ledger := &f.controller.projectDemand
	currentRoute := func() error { return nil }
	ordinary, activation, err := ledger.acquireWithRoute(t.Context(), key, projectDemandConsumer, currentRoute)
	if err != nil || ordinary == nil || activation == nil {
		t.Fatalf("could not establish the competing ordinary claim: %v", err)
	}
	defer func() {
		ordinary.release()
		activation.complete(errors.New("controlled ordinary claim ended before launch"), false)
	}()
	request := api.AutomaticProjectRequest{Project: p}
	start := func(context.Context, api.ProjectDemandReservation, api.SupervisorDaemon, *projectDemandActivation) error {
		t.Error("automatic project started despite an existing ordinary claim")
		return errors.New("unexpected controlled start")
	}
	claim, err := f.controller.openReservedAutomaticProject(t.Context(), request, f.peer, currentRoute, f.registry, f.resolver, f.command, start)
	if claim != nil || err == nil || ledger.current(f.task(0)) != ordinary.generation {
		t.Fatalf("automatic open replaced the ordinary claim: %v", err)
	}
	f.verifyFreshReservation(t, p)
	if ledger.current(f.task(0)) != ordinary.generation {
		t.Fatal("abandonment changed the ordinary claimant")
	}
	f.unchangedOrdinaryStores(t)
}

func (f *automaticReservationFixture) verifyFreshReservation(t *testing.T, p api.ProjectDemandEnrollment) {
	t.Helper()
	var verified api.ProjectDemandReservation
	verificationRejected := errors.New("verification did not attach or start the fresh reservation")
	if err := f.registry.WithProjectDemandReservation(t.Context(), p.Directory, p.Selector, p.Language, "",
		func(reservation api.ProjectDemandReservation, newlyReserved bool) error {
			if !newlyReserved || !reservation.SameAttempt(reservation) {
				return errors.New("rejected fresh reservation still owns the tuple")
			}
			verified = reservation
			return verificationRejected
		}); !errors.Is(err, verificationRejected) {
		t.Fatalf("verification did not reject a new exact reservation: %v", err)
	}
	if err := f.registry.AbandonProjectDemandReservation(t.Context(), verified); err != nil {
		t.Fatalf("could not settle the separate verification reservation: %v", err)
	}
	if err := f.registry.AbandonProjectDemandReservation(t.Context(), verified); err == nil {
		t.Fatal("abandonment was reusable")
	}
}
