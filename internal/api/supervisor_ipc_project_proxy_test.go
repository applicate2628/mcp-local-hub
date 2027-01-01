package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func ordinaryProjectProxyWireFixture(t *testing.T) (ProjectProxyLaunchV1, OrdinaryLSPProxyProofV1) {
	t.Helper()
	launch, bootstrap := projectProxyWireFixture(t)
	return launch, OrdinaryLSPProxyProofV1{
		RegistryPath: bootstrap.RegistryPath, Owner: bootstrap.Owner, CreatorID: bootstrap.CreatorID,
		TaskName: bootstrap.TaskName, Workspace: bootstrap.Workspace, WorkspaceKey: WorkspaceKey(bootstrap.Workspace),
		Language: bootstrap.Language, Selector: bootstrap.Selector, RegistrationID: bootstrap.RegistrationID, Port: bootstrap.Port,
		ProxyPID: 4322, ProxyStartedAt: "2027-01-01T12:01:00Z",
	}
}

type ordinaryBootstrapRecordingConn struct {
	net.Conn
	written bytes.Buffer
}

func (c *ordinaryBootstrapRecordingConn) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data)
	_, _ = c.written.Write(data[:n])
	return n, err
}

func TestOrdinaryLSPProxyBootstrapSingleReadOnlyReply(t *testing.T) {
	refused := errors.New("fixture did not admit the exact local proxy peer")
	for _, name := range []string{"confirmed", "refused", "different authorized creator"} {
		t.Run(name, func(t *testing.T) {
			launch, proof := ordinaryProjectProxyWireFixture(t)
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), SupervisorAggregateStatusTimeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := server.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			out := &ordinaryBootstrapRecordingConn{Conn: server}
			serverDone := make(chan error, 1)
			authorizations := 0
			go func() {
				defer server.Close()
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
					serverDone <- errors.New("ordinary launch did not use the project proxy marker")
					return
				}
				err := ServeProjectProxyBootstrap(ctx, out,
					func(string, uint64) (ProjectProxyBootstrapV1, error) {
						return ProjectProxyBootstrapV1{}, errors.New("ordinary launch entered automatic authorization")
					},
					func() error { return errors.New("ordinary launch requested a bound handshake") },
					func(task string, creatorID uint64) (OrdinaryLSPProxyProofV1, error) {
						authorizations++
						if task != launch.TaskName || creatorID != launch.CreatorID {
							return OrdinaryLSPProxyProofV1{}, errors.New("ordinary launch request did not preserve its selector")
						}
						if name == "refused" {
							return OrdinaryLSPProxyProofV1{}, refused
						}
						selected := proof
						if name == "different authorized creator" {
							selected.CreatorID--
						}
						return selected, nil
					})
				if err == nil {
					err = expectProjectDemandEOF(server)
				}
				serverDone <- err
			}()
			got, clientErr := exchangeOrdinaryLSPProxyLaunch(ctx, client, launch)
			serverErr := <-serverDone
			if authorizations != 1 {
				t.Fatalf("ordinary authorization calls = %d, want 1", authorizations)
			}
			if name != "confirmed" {
				if got != (OrdinaryLSPProxyProofV1{}) || clientErr == nil || serverErr == nil || out.written.Len() != 0 {
					t.Fatalf("failed authorization sent a reply or gave a proof: client=%v server=%v", clientErr, serverErr)
				}
				if name == "refused" && !errors.Is(serverErr, refused) {
					t.Fatalf("ordinary peer refusal was lost: %v", serverErr)
				}
				return
			}
			if clientErr != nil || serverErr != nil || got != proof {
				t.Fatalf("ordinary proof did not preserve the exact registration and admitted local peer: client=%v server=%v", clientErr, serverErr)
			}
			decoder := json.NewDecoder(&out.written)
			var reply IPCResponse
			if err := decoder.Decode(&reply); err != nil || !reply.OK || !reply.Final || decoder.Decode(new(any)) != io.EOF {
				t.Fatal("ordinary bootstrap did not emit exactly one final success reply")
			}
		})
	}
}

func TestOrdinaryLSPProxyBootstrapRejectsMismatchedReplyWithoutAnotherSend(t *testing.T) {
	for _, name := range []string{"wrong response ID", "nonfinal reply", "wrong Supervisor", "wrong task", "wrong creator", "invalid registration", "invalid local PID", "invalid local birth"} {
		t.Run(name, func(t *testing.T) {
			launch, proof := ordinaryProjectProxyWireFixture(t)
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), SupervisorAggregateStatusTimeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := server.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			serverDone := make(chan error, 1)
			go func() {
				defer server.Close()
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
					serverDone <- errors.New("ordinary launch marker missing")
					return
				}
				request, err := readRouteProjectDemandRequest(server, SupervisorIPCResponseMaxBytes)
				if err != nil || request.Command != "project-proxy-confirm-ordinary" {
					serverDone <- errors.New("ordinary launch request missing")
					return
				}
				reply := IPCResponse{ID: request.ID, OK: true, Final: true}
				switch name {
				case "wrong response ID":
					reply.ID++
				case "nonfinal reply":
					reply.Final = false
				case "wrong Supervisor":
					proof.Owner.PID++
				case "wrong task":
					proof.Language = "python"
					proof.TaskName = LSPIntentTaskNameForWorkspaceLanguage(proof.WorkspaceKey, proof.Language)
				case "wrong creator":
					proof.CreatorID--
				case "invalid registration":
					proof.RegistrationID = ""
				case "invalid local PID":
					proof.ProxyPID = 0
				case "invalid local birth":
					proof.ProxyStartedAt = "not a process creation time"
				}
				reply.Result = proof
				if err := json.NewEncoder(server).Encode(reply); err != nil {
					serverDone <- err
					return
				}
				serverDone <- expectProjectDemandEOF(server)
			}()
			got, err := exchangeOrdinaryLSPProxyLaunch(ctx, client, launch)
			serverErr := <-serverDone
			if err == nil || got != (OrdinaryLSPProxyProofV1{}) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("ordinary launch did not immediately reject the invalid reply: %v", err)
			}
			if serverErr != nil {
				t.Fatalf("invalid ordinary reply did not end its exchange: %v", serverErr)
			}
		})
	}
}

func projectProxyWireFixture(t *testing.T) (ProjectProxyLaunchV1, ProjectProxyBootstrapV1) {
	t.Helper()
	base := t.TempDir()
	workspace := projectBindingFixtureDir(t, filepath.Join(base, "project"))
	owner := SupervisorLockOwner{PID: 4321, StartedAt: "2027-01-01T12:00:00Z"}
	bootstrap := ProjectProxyBootstrapV1{
		RegistryPath: filepath.Join(base, "workspaces.yaml"), Owner: owner, CreatorID: ^uint64(0),
		TaskName:  LSPIntentTaskNameForWorkspaceLanguage(WorkspaceKey(workspace), "go"),
		Workspace: workspace, Language: "go", Backend: "gopls-mcp", Selector: projectBindingFixtureSelector(t, workspace),
		RegistrationID: "fixture-registration", AttemptID: "fixture-attempt", Port: 9311,
	}
	if !bootstrap.Valid() {
		t.Fatal("test bootstrap has an invalid tuple")
	}
	launch := ProjectProxyLaunchV1{
		Supervisor: RouteAggregateLaunch{
			StateDir: base, Owner: owner,
			Peer: SupervisorProcessIdentityV1{PID: owner.PID, CreationTime: owner.StartedAt, UserSID: "S-1-5-18", ImagePath: filepath.Join(base, "mcphub.exe")},
		},
		TaskName: bootstrap.TaskName, CreatorID: bootstrap.CreatorID,
	}
	return launch, bootstrap
}

func TestProjectProxyLaunchWireSelector(t *testing.T) {
	launch, _ := projectProxyWireFixture(t)
	raw, err := EncodeProjectProxyLaunch(launch)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"creator_id":18446744073709551615`) || !strings.Contains(raw, `"supervisor":`) || !strings.Contains(raw, `"task_name":`) {
		t.Fatal("unexpected JSON layout or rounded creator ID")
	}
	decoded, err := DecodeProjectProxyLaunch(raw)
	if err != nil || decoded != launch {
		t.Fatalf("launch selector round trip failed: %v", err)
	}
	for name, malformed := range map[string]string{
		"ambiguous owner": strings.Replace(raw, `"pid":4321`, `"pid":4322,"pid":4321`, 1),
		"alias":           strings.Replace(raw, `"task_name":`, `"Task_Name":`, 1),
		"trailing value":  raw + `{}`,
		"zero creator":    strings.Replace(raw, `18446744073709551615`, `0`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := DecodeProjectProxyLaunch(malformed); err == nil || got != (ProjectProxyLaunchV1{}) {
				t.Fatal("malformed launch selector accepted")
			}
		})
	}
}

func TestProjectProxyBootstrapWireExchange(t *testing.T) {
	bindFailure := errors.New("test bind or guard release failed")
	refused := errors.New("test native peer refused")
	lateRefusal := errors.New("test native peer changed after bind")
	for _, tc := range []struct {
		name       string
		bindErr    error
		cancelBind bool
		refuse     bool
		wrongOwner bool
		verifyErr  error
		wantBind   int
		wantVerify int
		clientErr  error
		serverErr  error
	}{
		{name: "bound", wantBind: 1, wantVerify: 1},
		{name: "failed bind", bindErr: bindFailure, wantBind: 1, clientErr: bindFailure, serverErr: io.EOF},
		{name: "canceled bind", cancelBind: true, wantBind: 1, clientErr: context.Canceled, serverErr: io.EOF},
		{name: "peer refused", refuse: true, clientErr: io.EOF, serverErr: refused},
		{name: "late refusal", wantBind: 1, wantVerify: 1, verifyErr: lateRefusal, clientErr: io.EOF, serverErr: lateRefusal},
		{name: "wrong owner", wrongOwner: true, serverErr: io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch, bootstrap := projectProxyWireFixture(t)
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			serverDone := make(chan error, 1)
			verifyCalls := 0
			go func() {
				defer server.Close()
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
					serverDone <- errors.New("bootstrap marker missing")
					return
				}
				serverDone <- ServeProjectProxyBootstrap(t.Context(), server, func(task string, id uint64) (ProjectProxyBootstrapV1, error) {
					if task != launch.TaskName || id != launch.CreatorID {
						return ProjectProxyBootstrapV1{}, errors.New("bootstrap selector changed on wire")
					}
					if tc.refuse {
						return ProjectProxyBootstrapV1{}, refused
					}
					result := bootstrap
					if tc.wrongOwner {
						result.Owner.PID++
					}
					return result, nil
				}, func() error {
					verifyCalls++
					return tc.verifyErr
				})
			}()
			bindCalls := 0
			clientErr := exchangeProjectProxyBootstrap(ctx, client, launch, func(got ProjectProxyBootstrapV1) error {
				bindCalls++
				if got != bootstrap {
					return errors.New("bootstrap payload changed on wire")
				}
				if tc.cancelBind {
					cancel()
				}
				return tc.bindErr
			})
			if bindCalls != tc.wantBind {
				t.Fatalf("bind calls = %d, want %d", bindCalls, tc.wantBind)
			}
			if tc.wrongOwner {
				if clientErr == nil {
					t.Fatal("bootstrap from a different owner accepted")
				}
			} else if !errors.Is(clientErr, tc.clientErr) {
				t.Fatalf("client returned %v, want %v", clientErr, tc.clientErr)
			}
			if err := <-serverDone; !errors.Is(err, tc.serverErr) {
				t.Fatalf("server returned %v, want %v", err, tc.serverErr)
			}
			if verifyCalls != tc.wantVerify {
				t.Fatalf("bound verification calls = %d, want %d", verifyCalls, tc.wantVerify)
			}
		})
	}
}

func TestProjectProxyBootstrapRejectsWrongBoundID(t *testing.T) {
	launch, bootstrap := projectProxyWireFixture(t)
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), SupervisorAggregateStatusTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- ServeProjectProxyBootstrap(ctx, server, func(string, uint64) (ProjectProxyBootstrapV1, error) {
			return bootstrap, nil
		}, func() error {
			return errors.New("unexpected verification of wrongly correlated bound notification")
		})
	}()
	request := IPCRequest{Version: 1, ID: 51, Cmd: projectProxyBootstrapCommand, Args: map[string]any{
		"task_name": launch.TaskName, "creator_id": launch.CreatorID,
	}}
	if err := writeSupervisorIPCRequest(client, request); err != nil {
		t.Fatal(err)
	}
	if _, err := readCorrelatedProjectIPCResult(client, request.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := writeSupervisorIPCRequest(client, IPCRequest{Version: 1, ID: 52, Cmd: projectProxyBoundCommand}); err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err == nil || !strings.Contains(err.Error(), "invalid bound notification") {
		t.Fatalf("wrong bound ID returned %v", err)
	}
}

func TestProjectProxyBootstrapRequiresMatchingServeGrant(t *testing.T) {
	for _, name := range []string{"withheld", "canceled", "wrong response ID", "wrong creator", "wrong attempt", "wrong state"} {
		t.Run(name, func(t *testing.T) {
			launch, bootstrap := projectProxyWireFixture(t)
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), SupervisorAggregateStatusTimeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := server.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			serverDone := make(chan error, 1)
			go func() {
				defer server.Close()
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
					serverDone <- errors.New("bootstrap marker missing")
					return
				}
				request, err := readRouteProjectDemandRequest(server, SupervisorIPCResponseMaxBytes)
				if err != nil || request.Command != projectProxyBootstrapCommand {
					serverDone <- errors.New("bootstrap request missing")
					return
				}
				encoder := json.NewEncoder(server)
				if err := encoder.Encode(IPCResponse{ID: request.ID, OK: true, Final: true, Result: bootstrap}); err != nil {
					serverDone <- err
					return
				}
				bound, err := readRouteProjectDemandRequest(server, SupervisorIPCResponseMaxBytes)
				if err != nil || bound.ID != request.ID || bound.Command != projectProxyBoundCommand {
					serverDone <- errors.New("correlated bound frame missing")
					return
				}
				id := request.ID
				grant := projectProxyServeGrant{State: projectProxyServeGranted, CreatorID: bootstrap.CreatorID, AttemptID: bootstrap.AttemptID}
				switch name {
				case "withheld":
					serverDone <- nil
					return
				case "canceled":
					cancel()
					serverDone <- expectProjectDemandEOF(server)
					return
				case "wrong response ID":
					id--
				case "wrong creator":
					grant.CreatorID--
				case "wrong attempt":
					grant.AttemptID = "other-attempt"
				case "wrong state":
					grant.State = "other-state"
				}
				if err := encoder.Encode(IPCResponse{ID: id, OK: true, Final: true, Result: grant}); err != nil {
					serverDone <- err
					return
				}
				serverDone <- expectProjectDemandEOF(server)
			}()
			bindCalls := 0
			err := exchangeProjectProxyBootstrap(ctx, client, launch, func(ProjectProxyBootstrapV1) error {
				bindCalls++
				return nil
			})
			if bindCalls != 1 || err == nil {
				t.Fatalf("local bind calls = %d, serve grant error = %v", bindCalls, err)
			}
			if name == "withheld" && !errors.Is(err, io.EOF) {
				t.Fatalf("withheld serve grant = %v, want EOF", err)
			}
			if name == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled serve grant = %v, want cancellation", err)
			}
			if err := <-serverDone; err != nil {
				t.Fatal(err)
			}
		})
	}
}
