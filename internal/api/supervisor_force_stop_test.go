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

// Framing/generation model only. Production calls this exchange only after the
// native peer check, which an in-memory net.Pipe deliberately cannot provide.
func TestForceStopExchangePinsGenerationAndNeverRetries(t *testing.T) {
	for _, mode := range []string{"closed", "stale-status-pid", "old-status", "old-verb", "wrong-generation", "root-only", "not-final", "lost-response"} {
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
			result, err := exchangeSupervisorForceStop(ctx, client, owner, descriptor)
			client.Close()
			if serverErr := <-finished; serverErr != nil {
				t.Fatal(serverErr)
			}
			wantSuccess := mode == "closed" || mode == "stale-status-pid"
			if (err == nil) != wantSuccess {
				t.Fatalf("result=%+v err=%v", result, err)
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
