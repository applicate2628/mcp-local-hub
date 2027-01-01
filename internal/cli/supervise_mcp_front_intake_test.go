package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

const r65PendingEnvelope = `{"version":7,"linked_route_activation":"invalid transaction body"}`

func TestR65LinkedRouteDiscriminator(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		hold bool
	}{
		{"positive", r65PendingEnvelope, true},
		{"wrong revision", `{"version":8,"linked_route_activation":{}}`, false},
		{"legacy revision", `{"version":6,"linked_route_activation":{}}`, false},
		{"no marker", `{"version":7}`, false},
		{"nested marker", `{"version":7,"route_activation":{"linked_route_activation":{}}}`, false},
		{"duplicate version", `{"version":7,"version":7,"linked_route_activation":{}}`, false},
		{"duplicate marker", `{"version":7,"linked_route_activation":{},"linked_route_activation":null}`, false},
		{"ambiguous casing", `{"version":7,"Version":7,"linked_route_activation":{}}`, false},
		{"truncated", `{"version":7,"linked_route_activation":{`, false},
		{"trailing document", r65PendingEnvelope + `{}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			version, linked, unambiguous := readMCPFrontRouteIntakeEnvelope([]byte(test.raw))
			if got := unambiguous && version == 7 && linked; got != test.hold {
				t.Fatalf("qualified linked hold = %t, want %t", got, test.hold)
			}
		})
	}
}

func TestR65CanonicalReportRetainsConfirmedHold(t *testing.T) {
	ctx := context.Background()
	dir := apitest.HardenedTempDir(t)
	path := filepath.Join(dir, mcpFrontReconcileSerenaReportLeaf)
	intake := &mcpFrontRouteIntake{reportPath: path}
	if status, _, err := observeMCPFrontRouteIntake(ctx, path); status != mcpFrontRouteIntakeClear || err != nil {
		t.Fatalf("qualified no-file observation: status=%d err=%v", status, err)
	}
	writeR65Report(t, path, `{"version":7}`)
	if intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("generic future version held Route")
	}
	writeR65Report(t, path, `{`)
	if intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("malformed journal without prior linkage held Route")
	}
	writeR65Report(t, path, r65PendingEnvelope)
	if _, err := readMCPFrontReconcileReport(path); err == nil {
		t.Fatal("ordinary journal reader admitted the future envelope")
	}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("explicit linked-pending envelope failed to hold Route")
	}
	writeR65Report(t, path, `{`)
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("malformed replacement cleared an observed linked hold")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if !intake.acceptObservation(intake.sample(cancelled)) {
		t.Fatal("cancelled read cleared an observed linked hold")
	}
	report := validMCPFrontOwnedRouteActivationReport(t)
	if err := writeMCPFrontReconcileReport(path, report); err != nil {
		t.Fatal(err)
	}
	clearIntake := &mcpFrontRouteIntake{reportPath: path}
	if clearIntake.acceptObservation(clearIntake.sample(ctx)) {
		t.Fatal("legacy V6 alone held Route")
	}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("legacy V6 overwrite released a linked hold")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("verified absence released a linked hold")
	}
}

func TestR65ParentReplacementCannotClearRetainedHold(t *testing.T) {
	ctx := context.Background()
	dir := apitest.HardenedTempDir(t)
	path := filepath.Join(dir, "current", mcpFrontReconcileSerenaReportLeaf)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeR65Report(t, path, r65PendingEnvelope)
	intake := &mcpFrontRouteIntake{reportPath: path}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("positive linked hold was not observed")
	}
	if err := os.Rename(filepath.Dir(path), filepath.Join(dir, "original")); err != nil {
		t.Fatal(err)
	}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("missing parent cleared the original hold")
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	status, _, err := observeMCPFrontRouteIntake(ctx, path)
	if status != mcpFrontRouteIntakeClear || err != nil {
		t.Fatalf("expected qualified absence in replacement directory: status=%d err=%v", status, err)
	}
	if !intake.acceptObservation(intake.sample(ctx)) {
		t.Fatal("absence under a replacement parent cleared the original hold")
	}
}

func TestR65ColdStartupWithholdsOnlyReservedRoute(t *testing.T) {
	ctx := context.Background()
	dir := apitest.HardenedTempDir(t)
	reportPath := filepath.Join(dir, mcpFrontReconcileSerenaReportLeaf)
	writeR65Report(t, reportPath, r65PendingEnvelope)
	intake := &mcpFrontRouteIntake{reportPath: reportPath}
	snapshot, err := prepareSupervisorRouteIntent(dir, nil, nil, intake.acceptObservation(intake.sample(ctx)))
	intentPath := filepath.Join(dir, "supervisor-intent.json")
	if snapshot != nil || err != nil {
		t.Fatalf("cold missing intent produced a snapshot: %+v err=%v", snapshot, err)
	}
	if _, err := os.Stat(intentPath); !os.IsNotExist(err) {
		t.Fatalf("cold Route hold seeded a file: %v", err)
	}

	route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
	sibling := route
	sibling.TaskName, sibling.Server, sibling.Daemon = "\\mcp-local-hub-r65-sibling", "r65-sibling", "proxy"
	stopped := r65Stop()
	intent := &api.SupervisorIntentFile{
		Version: 1, Daemons: []api.SupervisorDaemon{route, sibling},
		Stops: map[string]api.DaemonIntent{route.TaskName: stopped, sibling.TaskName: stopped},
	}
	if err := api.WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = prepareSupervisorRouteIntent(dir, intent, nil, intake.acceptObservation(intake.sample(ctx)))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Daemons) != 1 || !reflect.DeepEqual(snapshot.Daemons[0], sibling) ||
		len(snapshot.Stops) != 1 || !reflect.DeepEqual(snapshot.Stops[sibling.TaskName], stopped) {
		t.Fatalf("wrong mixed cold snapshot: %+v", snapshot)
	}
	after, err := os.ReadFile(intentPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("Route hold changed durable intent: %v", err)
	}
}

func TestR65WarmWatcherAndReconcileRetainRoute(t *testing.T) {
	for _, intakeKind := range []string{"watcher", "reconcile"} {
		t.Run(intakeKind, func(t *testing.T) {
			for _, absent := range []bool{false, true} {
				name := "changed row and stops"
				if absent {
					name = "absent row and stops"
				}
				t.Run(name, func(t *testing.T) {
					route := api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13357)
					sibling := route
					sibling.TaskName, sibling.Server, sibling.Daemon = "\\mcp-local-hub-r65-sibling", "r65-sibling", "proxy"
					stopped := r65Stop()
					old := &api.SupervisorIntentFile{
						Version: 1, Daemons: []api.SupervisorDaemon{route, sibling},
						Stops: map[string]api.DaemonIntent{route.TaskName: stopped},
					}
					fx := newReconcileTestFixture(t, old)
					fx.ctrl.daemonIntent.Refresh(old.StopsAsDaemonIntentFile())
					reportPath := filepath.Join(fx.deps.stateDir, mcpFrontReconcileSerenaReportLeaf)
					writeR65Report(t, reportPath, r65PendingEnvelope)
					fx.deps.routeIntake = &mcpFrontRouteIntake{reportPath: reportPath}
					fx.ctrl.routeIntake = fx.deps.routeIntake
					sibling.Port++
					next := &api.SupervisorIntentFile{
						Version: 1, Daemons: []api.SupervisorDaemon{sibling},
						Stops: map[string]api.DaemonIntent{sibling.TaskName: stopped},
					}
					if !absent {
						next.Daemons = append(next.Daemons, api.BuildBuiltinRouteDaemon(canonicalMcphubPath(), 13359))
						next.Stops[route.TaskName] = api.DaemonIntent{Desired: api.IntentDesiredRunning, UpdatedAt: stopped.UpdatedAt}
					}
					if intakeKind == "watcher" {
						observation := fx.deps.routeIntake.sample(context.Background())
						if _, queued := applyWatcherIntentSnapshot(fx.ctrl, fx.loop, next, nil, false, false, old.StopsAsDaemonIntentFile(), observation); !queued {
							t.Fatal("watcher scan was not accepted")
						}
						select {
						case event := <-fx.postedCh:
							if event.Kind != api.EvIntentUpdate || event.TaskName != sibling.TaskName {
								t.Fatalf("expected only sibling update, got %+v", event)
							}
						case <-time.After(time.Second):
							t.Fatal("sibling update did not reach watcher event intake")
						}
					} else {
						installSchedulerListFake(t, nil)
						intentPath := filepath.Join(fx.deps.stateDir, "supervisor-intent.json")
						if err := api.WriteSupervisorIntent(intentPath, next); err != nil {
							t.Fatal(err)
						}
						conn := newFakeIPCConn()
						request := api.IPCRequest{ID: 65, Cmd: "reconcile", Args: map[string]any{"apply": true}}
						if err := handleReconcile(conn, request, fx.deps); err != nil {
							t.Fatal(err)
						}
						frame, result := decodeReconcileResponse(t, conn)
						if frame.Error != nil || len(result.Drift) != 2 || result.Drift[0].TaskName != sibling.TaskName ||
							result.Drift[1].TaskName != route.TaskName || result.Drift[1].Action != api.ReconcileActionNeedsManualReview {
							t.Fatalf("wrong mixed reconcile response: frame=%+v result=%+v", frame, result)
						}
					}
					gotRoute, ok := fx.ctrl.intentCache.LookupCanonical(route.TaskName)
					if !ok || !reflect.DeepEqual(*gotRoute, route) ||
						!reflect.DeepEqual(fx.ctrl.daemonIntent.Lookup(route.TaskName), stopped) {
						t.Fatalf("last accepted Route or stop changed: route=%+v stop=%+v", gotRoute, fx.ctrl.daemonIntent.Lookup(route.TaskName))
					}
					gotSibling, ok := fx.ctrl.intentCache.LookupCanonical(sibling.TaskName)
					if !ok || gotSibling.Port != sibling.Port || !reflect.DeepEqual(fx.ctrl.daemonIntent.Lookup(sibling.TaskName), stopped) {
						t.Fatalf("sibling did not advance: descriptor=%+v stop=%+v", gotSibling, fx.ctrl.daemonIntent.Lookup(sibling.TaskName))
					}
					if _, pending := fx.ctrl.pendingReap.Load(route.TaskName); pending {
						t.Fatal("warm held Route was scheduled for reap")
					}
					report, err := os.ReadFile(reportPath)
					if err != nil || string(report) != r65PendingEnvelope {
						t.Fatalf("original report changed: %v", err)
					}
				})
			}
		})
	}
}

func writeR65Report(t *testing.T, path, raw string) {
	t.Helper()
	if err := api.WriteStateFileBytesAtomic(path, []byte(raw)); err != nil {
		t.Fatal(err)
	}
}

// Stop-batch admission checks freshness against the live clock.
func r65Stop() api.DaemonIntent {
	return api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC()}
}
