package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// The IPC writer emits one frame per Write. Count attempted sends even
// after peer closure, when the receiver cannot detect a replay.
type forceStopFrameCounter struct {
	net.Conn
	requests int
}

func (c *forceStopFrameCounter) Write(frame []byte) (int, error) {
	c.requests++
	return c.Conn.Write(frame)
}

// Framing/generation model only. Production calls this exchange only after the
// native peer check, which an in-memory net.Pipe deliberately cannot provide.
func TestForceStopExchangePinsGenerationAndNeverRetries(t *testing.T) {
	for _, mode := range []string{"closed", "refused", "incomplete", "stale-status-pid", "old-status", "old-verb", "wrong-generation", "root-only", "not-final", "lost-response", "partial-decode",
		"missing-probe", "no-port-for-configured-listener", "contradictory-free", "occupied-without-owner", "unknown-without-cause", "refusal-with-probe", "unknown-with-cause", "occupied", "portless"} {
		t.Run(mode, func(t *testing.T) {
			client, server := net.Pipe()
			deadline := time.Now().Add(5 * time.Second)
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if err := server.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			defer server.Close()
			owner := SupervisorLockOwner{PID: 1001, StartedAt: "2026-11-24T00:00:00Z"}
			task := `\mcp-local-hub-time-default`
			descriptor := SupervisorDaemon{TaskName: task, Server: "time", Daemon: "default", Port: 9128}
			fixture := ForceStopResultV1{ProtocolVersion: 1, Target: ForceStopTargetV1{
				TaskName: task, PID: 4242, PIDGeneration: 7, StartedAt: "2026-11-24T00:00:00Z", ExpectedPort: 9128, DescriptorFingerprint: supervisorIntentTargetFingerprint(&descriptor),
			}, State: ForceStopClosed, Reason: ForceStopClosed, RootExited: true, TreeClosed: true, HandlesClosed: true, Action: "request-succeeded", PortState: "free"}
			if mode == "portless" {
				descriptor.Server = "portless-fixture"
				descriptor.Port = 0
				fixture.Target.ExpectedPort = 0
				fixture.Target.DescriptorFingerprint = supervisorIntentTargetFingerprint(&descriptor)
				fixture.PortState = "unspecified"
			}
			finished := make(chan error, 1)
			go func() {
				defer server.Close()
				encoder, decoder := json.NewEncoder(server), json.NewDecoder(server)
				if err := encoder.Encode(map[string]any{"hello": IPCHello{Version: 1, PID: owner.PID, StartedAt: owner.StartedAt}}); err != nil {
					finished <- err
					return
				}
				var request IPCRequest
				if err := decoder.Decode(&request); err != nil {
					finished <- err
					return
				}
				if request.Cmd != "status" {
					finished <- fmt.Errorf("first command=%s", request.Cmd)
					return
				}
				daemon := supervisorIPCStatusDaemon{TaskName: task, CurrentPID: fixture.Target.PID, StartedAt: fixture.Target.StartedAt, PIDGeneration: fixture.Target.PIDGeneration}
				if mode == "old-status" {
					daemon.PIDGeneration = 0
				}
				if mode == "stale-status-pid" {
					daemon.StalePID, daemon.CurrentPID = daemon.CurrentPID, 0
				}
				if err := encoder.Encode(IPCResponse{ID: request.ID, OK: true, Result: map[string]any{"daemons": []supervisorIPCStatusDaemon{daemon}}}); err != nil {
					finished <- err
					return
				}
				err := decoder.Decode(&request)
				if mode == "old-status" {
					if err == nil {
						finished <- fmt.Errorf("destructive request sent without generation")
						return
					}
					finished <- nil
					return
				}
				if err != nil {
					finished <- err
					return
				}
				if request.Cmd != "force_stop" {
					finished <- fmt.Errorf("second command=%s", request.Cmd)
					return
				}
				raw, err := json.Marshal(request.Args["command"])
				var command ForceStopCommandV1
				if err == nil {
					err = json.Unmarshal(raw, &command)
				}
				if err != nil || command.Target != fixture.Target {
					finished <- fmt.Errorf("target changed: %+v, %v", command.Target, err)
					return
				}
				if mode == "lost-response" {
					finished <- nil
					return
				}
				response := IPCResponse{ID: request.ID, OK: true, Result: fixture, Final: true}
				switch mode {
				case "partial-decode":
					// All closure flags decode before the invalid final field.
					response.Result = struct {
						ForceStopResultV1
						PortError int `json:"port_error"`
					}{fixture, 1}
				case "missing-probe":
					fixture.PortState = "not_observed"
					response.Result = fixture
				case "no-port-for-configured-listener":
					fixture.PortState = "unspecified"
					response.Result = fixture
				case "contradictory-free":
					fixture.PortError = "probe failed"
					response.Result = fixture
				case "occupied-without-owner":
					fixture.PortState = "occupied"
					response.Result = fixture
				case "unknown-without-cause":
					fixture.PortState = "unknown"
					response.Result = fixture
				case "refusal-with-probe", "refused", "incomplete":
					fixture.State, fixture.Reason, fixture.Error = ForceStopRefused, ForceStopOwnerUnavailable, "not retained"
					if mode != "refusal-with-probe" {
						fixture.PortState = "not_observed"
					}
					if mode == "incomplete" {
						fixture.State, fixture.Reason, fixture.Error = ForceStopIncomplete, ForceStopClosureIncomplete, "closure unknown"
					}
					fixture.RootExited, fixture.TreeClosed, fixture.HandlesClosed = false, false, false
					fixture.Action = "not-requested"
					response.Result = fixture
				case "unknown-with-cause":
					fixture.PortState, fixture.PortError = "unknown", "listener observation unavailable"
					response.Result = fixture
				case "occupied":
					fixture.PortState, fixture.PortOwnerPID = "occupied", 73
					response.Result = fixture
				case "old-verb":
					response.OK, response.Result, response.Error = false, nil, &IPCErr{Code: "UNKNOWN_COMMAND", Message: "old Supervisor"}
				case "wrong-generation":
					fixture.Target.PIDGeneration++
					response.Result = fixture
				case "root-only":
					fixture.TreeClosed = false
					response.Result = fixture
				case "not-final":
					response.Final = false
				}
				if err := encoder.Encode(response); err != nil {
					finished <- err
					return
				}
				if err := decoder.Decode(&request); err == nil {
					finished <- fmt.Errorf("unexpected retry %s", request.Cmd)
					return
				}
				finished <- nil
			}()
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			wire := &forceStopFrameCounter{Conn: client}
			result, err := exchangeSupervisorForceStop(ctx, wire, owner, descriptor)
			client.Close()
			if serverErr := <-finished; serverErr != nil {
				t.Fatal(serverErr)
			}
			wantFrames := 2 // status, then force_stop
			if mode == "old-status" {
				wantFrames = 1
			}
			if wire.requests != wantFrames {
				t.Fatalf("sent %d frames, want %d", wire.requests, wantFrames)
			}
			wantSuccess := mode == "refused" || mode == "incomplete" || mode == "closed" || mode == "stale-status-pid" || mode == "occupied" || mode == "unknown-with-cause" || mode == "portless"
			if (err == nil) != wantSuccess {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if !wantSuccess && result != (ForceStopResultV1{}) {
				t.Fatal("rejected response escaped as an observation")
			}
			if wantSuccess && result != fixture {
				t.Fatalf("reply changed: %+v, want %+v", result, fixture)
			}
			switch mode {
			case "missing-probe", "no-port-for-configured-listener", "contradictory-free", "occupied-without-owner", "unknown-without-cause":
				if !strings.Contains(err.Error(), "observation is inconsistent") {
					t.Fatalf("unexpected validation error: %v", err)
				}
			case "refusal-with-probe":
				if !strings.Contains(err.Error(), "before closure") {
					t.Fatalf("unexpected refusal validation error: %v", err)
				}
			}
			if mode == "old-verb" {
				var refusal *IPCErr
				if !errors.As(err, &refusal) || refusal.Code != "UNKNOWN_COMMAND" {
					t.Fatalf("old verb refusal=%v", err)
				}
			}
			if mode == "lost-response" && !strings.Contains(err.Error(), "outcome unknown; not retried") {
				t.Fatalf("ambiguous error=%v", err)
			}
		})
	}
}
