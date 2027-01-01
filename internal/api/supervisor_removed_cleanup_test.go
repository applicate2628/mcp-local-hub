package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"mcp-local-hub/internal/scheduler"
)

func seedForceStopDescriptor(t *testing.T, server string, port int) (string, string) {
	t.Helper()
	dir := phaseFStateDir(t)
	task := `\mcp-local-hub-` + server + "-default"
	intent := &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{TaskName: task, Server: server, Daemon: "default", Port: port}}}
	if err := WriteSupervisorIntent(filepath.Join(dir, supervisorIntentFileLeaf), intent); err != nil {
		t.Fatal(err)
	}
	return dir, task
}

// An API mapping fixture, not a native creator proof.
func forceStopClosedFixture(task string, port int) ForceStopResultV1 {
	portState := "free"
	if port == 0 {
		portState = "unspecified"
	}
	return ForceStopResultV1{ProtocolVersion: 1, Target: ForceStopTargetV1{TaskName: task, PID: 4242, StartedAt: "2026-11-24T00:00:00Z", PIDGeneration: 7, ExpectedPort: port},
		State: ForceStopClosed, Reason: ForceStopClosed, RootExited: true, TreeClosed: true, HandlesClosed: true, Action: "request-succeeded", PortState: portState}
}

func sealForceStopNumericalFallbacks(t *testing.T) {
	t.Helper()
	previousPID, previousPort, previousLookup, previousKill := stopForceKillPIDFn, forceKillByPortFn, stopPortPIDProbe, killByPortFn
	stopForceKillPIDFn = func(int) error { t.Fatal("force-stop used numerical PID termination"); return nil }
	forceKillByPortFn = func(int, time.Duration) (portKillOutcome, error) {
		t.Fatal("force-stop used listener-based termination")
		return portKillNoListener, nil
	}
	killByPortFn = func(int, time.Duration) error { t.Fatal("force-stop fell through to the legacy kill path"); return nil }
	stopPortPIDProbe = func(int) (int, bool, error) {
		t.Fatal("force-stop rediscovered a port owner in the API")
		return 0, false, nil
	}
	t.Cleanup(func() {
		stopForceKillPIDFn, forceKillByPortFn, stopPortPIDProbe, killByPortFn = previousPID, previousPort, previousLookup, previousKill
	})
}

// Mapping/ordering model only. Native closure and authenticated transport are
// exercised separately by the CLI Windows named-pipe fixture.
type removedStopFixture struct {
	complete func(context.Context) (ForceStopResultV1, error)
	closed   int
	closeErr error
}

func (stop *removedStopFixture) Complete(ctx context.Context) (ForceStopResultV1, error) {
	return stop.complete(ctx)
}
func (stop *removedStopFixture) Close() error { stop.closed++; return stop.closeErr }

func installRemovedPrepareFixture(t *testing.T, prepare func(context.Context, string, int) (supervisorRemovedStop, error)) {
	t.Helper()
	previous := prepareSupervisorRemovedStopFn
	prepareSupervisorRemovedStopFn = func(ctx context.Context, descriptor SupervisorDaemon) (supervisorRemovedStop, error) {
		port, _ := EffectiveDaemonPort(descriptor)
		return prepare(ctx, canonicalIntentTaskKey(descriptor.TaskName), port)
	}
	t.Cleanup(func() { prepareSupervisorRemovedStopFn = previous })
	sealForceStopNumericalFallbacks(t)
}

func TestRemovedSupervisorCaptureCannotTransferToReplacementOrLateRow(t *testing.T) {
	descriptor := SupervisorDaemon{TaskName: `\mcp-local-hub-demo-old`, Server: "demo", Command: "original"}
	completed := 0
	stop := &removedStopFixture{complete: func(context.Context) (ForceStopResultV1, error) {
		completed++
		return forceStopClosedFixture(descriptor.TaskName, 0), nil
	}}
	installRemovedPrepareFixture(t, func(context.Context, string, int) (supervisorRemovedStop, error) { return stop, nil })
	captures := captureRemovedSupervisorTargets(context.Background(), []SupervisorDaemon{descriptor})
	defer captures.close()
	replacement := descriptor
	replacement.Command = "successor"
	late := descriptor
	late.TaskName += "-late"
	for _, target := range []SupervisorDaemon{replacement, late} {
		if err := captures.complete(context.Background(), target); !errors.Is(err, ErrOriginalProcessOwnerRequired) {
			t.Fatalf("uncaptured descriptor inherited authority: %v", err)
		}
	}
	if completed != 0 {
		t.Fatal("uncaptured target reached original stop owner")
	}
	if err := captures.complete(context.Background(), descriptor); err != nil || completed != 1 {
		t.Fatalf("original capture lost: count=%d err=%v", completed, err)
	}
}

func TestRemovedSupervisorCaptureRefusalAndIncompleteStayWarnings(t *testing.T) {
	for _, mode := range []string{"capture-failed", "root-only", "lost-response"} {
		t.Run(mode, func(t *testing.T) {
			dir, task := seedForceStopDescriptor(t, "time", 0)
			cause := errors.New("original connection failed")
			stop := &removedStopFixture{complete: func(context.Context) (ForceStopResultV1, error) {
				result := forceStopClosedFixture(task, 0)
				if mode == "lost-response" {
					return result, cause
				}
				result.TreeClosed = false
				return result, nil
			}}
			prepared := 0
			installRemovedPrepareFixture(t, func(context.Context, string, int) (supervisorRemovedStop, error) {
				prepared++
				assertSupervisorIntentFlockAvailableDuringIPCStatus(t, dir)
				if mode == "capture-failed" {
					return nil, cause
				}
				return stop, nil
			})
			t.Cleanup(setSupervisorReconcileApplyHookForTest(func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }))
			report := &UninstallReport{}
			NewAPI().removeServerFromSupervisorIntentBestEffort("time", report)
			intent, err := ReadSupervisorIntent(filepath.Join(dir, supervisorIntentFileLeaf))
			if err != nil || len(intent.Daemons) != 0 || prepared != 1 {
				t.Fatalf("durable removal or no-redial contract failed: prepared=%d intent=%+v err=%v", prepared, intent, err)
			}
			if len(report.TaskDeleteWarns) != 1 || !strings.Contains(report.TaskDeleteWarns[0], "cleanup incomplete") {
				t.Fatalf("missing cleanup refusal: %+v", report.TaskDeleteWarns)
			}
			if mode != "capture-failed" && stop.closed != 1 {
				t.Fatalf("original capture close count=%d", stop.closed)
			}
		})
	}
}

func TestRemovedSupervisorCaptureClosesWhenMutationIsNoop(t *testing.T) {
	dir, _ := seedForceStopDescriptor(t, "time", 0)
	stop := &removedStopFixture{complete: func(context.Context) (ForceStopResultV1, error) {
		t.Fatal("no-op mutation consumed a capture")
		return ForceStopResultV1{}, nil
	}}
	installRemovedPrepareFixture(t, func(context.Context, string, int) (supervisorRemovedStop, error) {
		// A concurrent owner removes the row between preliminary capture and
		// the lock-held merge. The no-op return must still close our connection.
		if err := WriteSupervisorIntent(filepath.Join(dir, supervisorIntentFileLeaf), &SupervisorIntentFile{Version: 1}); err != nil {
			t.Fatal(err)
		}
		return stop, nil
	})
	changed, _, captures, err := NewAPI().removeServerFromSupervisorIntentCore(context.Background(), "time", nil, true)
	if err != nil || changed || captures != nil || stop.closed != 1 {
		t.Fatalf("no-op leaked retained connection: changed=%t captures=%v closed=%d err=%v", changed, captures, stop.closed, err)
	}
}

func TestUninstallCapturesOriginalBeforeStopIntentAndSchedulerDeletion(t *testing.T) {
	for _, server := range []string{"time", "gdb"} {
		t.Run(server, func(t *testing.T) {
			dir, task := seedForceStopDescriptor(t, server, 0)
			installRecordingAudit(t, &recordingAuditWriter{})
			sch := newInstallFakeScheduler()
			sch.listSeed = []scheduler.TaskStatus{{Name: task}}
			sch.tasks[task] = true
			installFakeScheduler(t, sch)
			var capturedPort int
			completed := false
			stop := &removedStopFixture{complete: func(context.Context) (ForceStopResultV1, error) {
				assertSupervisorIntentFlockAvailableDuringIPCStatus(t, dir)
				current, err := ReadSupervisorIntent(filepath.Join(dir, supervisorIntentFileLeaf))
				if err != nil || current.FindSupervisorDaemonByTaskName(task) != nil || len(sch.deleteNames) != 1 {
					t.Fatalf("completion preceded removal/delete: intent=%+v deleted=%v err=%v", current, sch.deleteNames, err)
				}
				completed = true
				return forceStopClosedFixture(task, capturedPort), nil
			}}
			installRemovedPrepareFixture(t, func(_ context.Context, _ string, port int) (supervisorRemovedStop, error) {
				capturedPort = port
				assertSupervisorIntentFlockAvailableDuringIPCStatus(t, dir)
				current, err := ReadSupervisorIntent(filepath.Join(dir, supervisorIntentFileLeaf))
				if err != nil || current.FindSupervisorDaemonByTaskName(task) == nil || len(current.Stops) != 0 || len(sch.deleteNames) != 0 {
					t.Fatalf("capture followed first intent/task mutation: intent=%+v deleted=%v err=%v", current, sch.deleteNames, err)
				}
				return stop, nil
			})
			t.Cleanup(setSupervisorReconcileApplyHookForTest(func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }))
			report, err := NewAPI().Uninstall(server)
			if err != nil || !completed || stop.closed != 1 || len(report.TaskDeleteWarns) != 0 {
				t.Fatalf("original cleanup chain failed: completed=%t close=%d report=%+v err=%v", completed, stop.closed, report, err)
			}
		})
	}
}

func TestRemovedForceStopOlderServerRefusesPreparationBeforeEffect(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	oldActions := 0
	fixture := forceStopClosedFixture(`\mcp-local-hub-demo-default`, 0)
	go func() {
		var request IPCRequest
		if err := json.NewDecoder(server).Decode(&request); err != nil {
			finished <- err
			return
		}
		response := IPCResponse{ID: request.ID, Final: true, Error: &IPCErr{Code: "UNKNOWN_COMMAND", Message: "old server"}}
		if request.Cmd == "force_stop" {
			// The published v1 implementation ignores unknown JSON fields.
			// Sending preparation to this verb would therefore kill immediately.
			oldActions++
			response.Error, response.OK, response.Result = nil, true, fixture
		}
		finished <- json.NewEncoder(server).Encode(response)
	}()
	command := ForceStopCommandV1{ProtocolVersion: 1, Target: fixture.Target, RemovalPhase: ForceStopRetainRemoved}
	_, err := withForceStopExchangeContext(ctx, client, func() (ForceStopResultV1, error) {
		return exchangeSupervisorForceStopCommand(ctx, client, 1, command)
	})
	if serverErr := <-finished; serverErr != nil {
		t.Fatal(serverErr)
	}
	var refusal *IPCErr
	if !errors.As(err, &refusal) || refusal.Code != "UNKNOWN_COMMAND" || oldActions != 0 {
		t.Fatalf("preparation fell into older destructive verb: actions=%d err=%v", oldActions, err)
	}
}

func TestRemovedForceStopLostResponseConsumesOriginalConnection(t *testing.T) {
	client, server := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	fixture := forceStopClosedFixture(`\mcp-local-hub-demo-default`, 0)
	wire := &forceStopFrameCounter{Conn: client}
	capture := &RetainedSupervisorForceStop{conn: wire, command: ForceStopCommandV1{ProtocolVersion: 1, Target: fixture.Target, RemovalPhase: ForceStopRetainRemoved}, nextID: 3}
	defer capture.Close()
	finished := make(chan IPCRequest, 1)
	go func() {
		var request IPCRequest
		_ = json.NewDecoder(server).Decode(&request)
		_ = server.Close() // action may have happened; its receipt was lost.
		finished <- request
	}()
	_, firstErr := capture.Complete(ctx)
	request := <-finished
	_, secondErr := capture.Complete(ctx)
	if wire.requests != 1 || firstErr == nil || !strings.Contains(firstErr.Error(), "not retried") || secondErr == nil || request.Cmd != "force_stop_removed" || request.ID != 3 || capture.conn != nil {
		t.Fatalf("ambiguous original exchange retried or lost: request=%+v first=%v second=%v", request, firstErr, secondErr)
	}
}

func TestRemovedSupervisorConfirmedClosurePortObservation(t *testing.T) {
	d := SupervisorDaemon{TaskName: "port-fixture", Port: 33000}
	for _, state := range []string{"unknown", "not_observed", "unspecified", "occupied", "free"} {
		t.Run(state, func(t *testing.T) {
			calls := 0
			stop := &removedStopFixture{complete: func(context.Context) (ForceStopResultV1, error) {
				calls++
				result := forceStopClosedFixture(d.TaskName, d.Port)
				result.PortState = state
				if state == "unknown" {
					result.PortError = "probe unavailable"
				}
				if state == "occupied" {
					result.PortOwnerPID = 93
				}
				return result, nil
			}}
			installRemovedPrepareFixture(t, func(context.Context, string, int) (supervisorRemovedStop, error) { return stop, nil })
			captures := captureRemovedSupervisorTargets(t.Context(), []SupervisorDaemon{d})
			defer captures.close()
			dead, cancel := context.WithCancel(t.Context())
			cancel()
			if err := captures.complete(dead, d); !errors.Is(err, context.Canceled) || calls != 0 {
				t.Fatalf("canceled cleanup dispatched: %v", err)
			}
			err := captures.complete(t.Context(), d)
			if calls != 1 || (err == nil) != (state == "free") {
				t.Fatalf("port %s: %v", state, err)
			}
			if state == "unknown" && !strings.Contains(err.Error(), "probe unavailable") {
				t.Fatal("lost probe error")
			}
		})
	}
}

// A transport timer and the context timer run independently. Hold the
// context notification back until the actual pipe deadline has fired.
type delayedStopDeadline struct {
	context.Context
	until time.Time
}

func (d delayedStopDeadline) Deadline() (time.Time, bool) { return d.until, true }

func TestForceStopStalledReplyPreservesBothDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		ctx := delayedStopDeadline{t.Context(), time.Now().Add(time.Second)}
		requests := make(chan IPCRequest, 1)
		go func() {
			var req IPCRequest
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				t.Error(err)
			}
			requests <- req
		}()
		_, err := withForceStopExchangeContext(ctx, client, func() (ForceStopResultV1, error) {
			return exchangeSupervisorForceStopCommand(ctx, client, 7, ForceStopCommandV1{ProtocolVersion: 1})
		})
		if got := <-requests; got.ID != 7 || got.Cmd != "force_stop" {
			t.Fatalf("unexpected request: %+v", got)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "not retried") {
			t.Fatalf("lost scheduled deadline or ambiguous transport outcome: %v", err)
		}
	})
}

type removedCloseFault struct {
	*forceStopFrameCounter
	closes int
	err    error
}

func (c *removedCloseFault) Close() error {
	c.closes++
	return errors.Join(c.Conn.Close(), c.err)
}

func TestRemovedForceStopCloseFault(t *testing.T) {
	sentinel := errors.New("synthetic close failure")
	for _, mode := range []string{"occupied", "unknown", "free", "wrong-generation", "nil-context"} {
		t.Run(mode, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			wire := &removedCloseFault{forceStopFrameCounter: &forceStopFrameCounter{Conn: client}, err: sentinel}
			d := SupervisorDaemon{TaskName: "test", Port: 33121}
			r := forceStopClosedFixture(d.TaskName, d.Port)
			r.Target.DescriptorFingerprint = supervisorIntentTargetFingerprint(&d)
			c := &RetainedSupervisorForceStop{conn: wire, command: ForceStopCommandV1{ProtocolVersion: 1, Target: r.Target, RemovalPhase: ForceStopRetainRemoved}, nextID: 3}
			defer func() {
				again, err := c.Complete(t.Context())
				var unavailable *IPCErr
				if !errors.As(err, &unavailable) || unavailable.Code != ForceStopOwnerUnavailable || again != (ForceStopResultV1{}) || wire.closes != 1 {
					t.Fatalf("capture did not stay consumed: closes=%d err=%v", wire.closes, err)
				}
			}()
			if mode == "nil-context" {
				_, err := c.Complete(nil)
				if !errors.Is(err, sentinel) || c.conn != nil || wire.requests != 0 || wire.closes != 1 {
					t.Fatalf("invalid call left capture open or sent a request: writes=%d closes=%d err=%v", wire.requests, wire.closes, err)
				}
				return
			}
			switch mode {
			case "occupied":
				r.PortState, r.PortOwnerPID = "occupied", 93
			case "unknown":
				r.PortState, r.PortError = "unknown", "observation unavailable"
			case "wrong-generation":
				r.Target.PIDGeneration++
			}
			if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var req IPCRequest
				if err := json.NewDecoder(peer).Decode(&req); err != nil {
					done <- err
					return
				}
				if req.Cmd != "force_stop_removed" || req.ID != 3 {
					done <- errors.New("unexpected completion frame")
					_ = peer.Close()
					return
				}
				done <- json.NewEncoder(peer).Encode(IPCResponse{ID: req.ID, OK: true, Final: true, Result: r})
			}()
			captures := supervisorRemovedCaptures{canonicalIntentTaskKey(d.TaskName): {descriptorFingerprint: supervisorIntentTargetFingerprint(&d), stop: c}}
			err := captures.complete(t.Context(), d)
			if peerErr := <-done; peerErr != nil {
				t.Fatal(peerErr)
			}
			if !errors.Is(err, sentinel) || c.conn != nil || captures.close() != nil || wire.requests != 1 || wire.closes != 1 {
				t.Fatalf("writes=%d closes=%d err=%v", wire.requests, wire.closes, err)
			}
			msg := err.Error()
			if mode == "wrong-generation" {
				if !strings.Contains(msg, "requested generation") || strings.Contains(msg, "original tree closed") {
					t.Fatal(err)
				}
				return
			}
			if !strings.Contains(msg, "original tree closed") || mode == "occupied" && !strings.Contains(msg, "pid 93") || mode == "unknown" && !strings.Contains(msg, r.PortError) {
				t.Fatalf("validated receipt lost: %v", err)
			}
		})
	}
}
