package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func projectOperationWireFixture(t *testing.T) ProjectOperationGrant {
	t.Helper()
	binding, err := NewProjectOperationBinding("LSP-PROJECT", "/mcp/project/go/project-selector", []byte(`{"method":"tools/call"}`))
	if err != nil {
		t.Fatal(err)
	}
	return ProjectOperationGrant{Binding: binding, Reference: "reference-a"}
}

func TestProjectOperationBindingWireShape(t *testing.T) {
	grant := projectOperationWireFixture(t)
	other, err := NewProjectOperationBinding(grant.Binding.Method, grant.Binding.Path, []byte(`{"method": "tools/call"}`))
	if err != nil || other.BodySHA256 == grant.Binding.BodySHA256 {
		t.Fatalf("binding ignored exact body bytes: %v", err)
	}
	for _, requestPath := range []string{"//localhost/mcp/project", "/mcp/../project", "/mcp/project/?q=1", "/mcp/%70roject"} {
		if _, err := NewProjectOperationBinding(grant.Binding.Method, requestPath, nil); err == nil {
			t.Fatalf("noncanonical path was admitted: %q", requestPath)
		}
	}
	raw, err := json.Marshal(grant.Binding)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{
		`{"binding":` + string(raw) + `,"reference":null}`,
		`{"binding":` + string(raw) + `,"reference":"first","reference":"second"}`,
		`{"binding":` + string(raw) + `,"reference":"bad header"}`,
		`{"binding":` + string(raw) + `,"reference":"valid","extra":true}`,
		`{"binding":` + strings.Replace(string(raw), `"method":`, `"method":"POST","method":`, 1) + `,"reference":"valid"}`,
	} {
		if _, ok := decodeProjectOperationGrant(json.RawMessage(candidate)); ok {
			t.Fatal("ambiguous grant was admitted")
		}
	}
}

func TestProjectOperationBoundJoinCorrelatesAndClosesOnCancel(t *testing.T) {
	project := routeProjectDemandEnrollmentFixture(t)
	grant := projectOperationWireFixture(t)
	join := AutomaticProjectTarget{RegistrationID: "registration-a", Port: 9311, ConsumerRef: "consumer-a"}
	in := AutomaticProjectRequest{Project: project, Join: &join, Binding: &grant.Binding}
	request, err := automaticProjectDemandRequest(in)
	if err != nil || request.Cmd != projectDemandAutoJoinBoundCommand {
		t.Fatalf("prepare bound Join: %v", err)
	}
	for _, test := range []struct {
		name string
		edit func(*AutomaticProjectTarget)
	}{
		{name: "exact"},
		{name: "wrong registration", edit: func(target *AutomaticProjectTarget) { target.RegistrationID += "-wrong" }},
		{name: "wrong port", edit: func(target *AutomaticProjectTarget) { target.Port++ }},
		{name: "wrong consumer", edit: func(target *AutomaticProjectTarget) { target.ConsumerRef += "-wrong" }},
		{name: "missing reference", edit: func(target *AutomaticProjectTarget) { target.OperationRef = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := join
			target.OperationRef = grant.Reference
			if test.edit != nil {
				test.edit(&target)
			}
			base, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
				if err := readAutomaticProjectTestOpen(server, request.ID, in); err != nil {
					return err
				}
				if err := sendAutomaticProjectTestAck(server, request.ID, ProjectDemandAck{State: "ready", Target: &target}); err != nil {
					return err
				}
				return expectProjectDemandEOF(server)
			})
			ctx, cancel := context.WithCancel(base)
			defer cancel()
			got, release, err := openAutomaticRouteProjectHold(ctx, conn, request, in)
			if test.edit != nil {
				if !errors.Is(err, errInvalidProjectDemandAck) || release != nil || got != (AutomaticProjectTarget{}) {
					t.Fatalf("uncorrelated reply supplied operation authority: %v", err)
				}
			} else if err != nil || release == nil || got != target {
				t.Fatalf("exact reply failed to provide operation authority: %v", err)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if release != nil {
				if err := release(base); err != nil {
					t.Fatal(err)
				}
			}
			if conn.closes != 1 || conn.writes != 1 {
				t.Fatalf("operation replayed or left open: close=%d writes=%d", conn.closes, conn.writes)
			}
		})
	}
}

func TestProjectOperationProxyWireExchanges(t *testing.T) {
	launch, _ := projectProxyWireFixture(t)
	grant := projectOperationWireFixture(t)
	for _, test := range []struct {
		name    string
		command string
		grant   *ProjectOperationGrant
		called  string
	}{
		{name: "redeem", command: projectProxyRedeemOperationCommand, grant: &grant, called: "redeem"},
		{name: "check create", command: projectProxyCheckCreateCommand, called: "create"},
		{name: "admit send", command: projectProxyAdmitSendCommand, grant: &grant, called: "send"},
		{name: "check create rejects unexpected grant", command: projectProxyCheckCreateCommand, grant: &grant},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls []string
			validate := func(action, task string, creatorID uint64) error {
				calls = append(calls, action)
				if task != launch.TaskName || creatorID != launch.CreatorID {
					return errors.New("operation did not preserve the launch")
				}
				return nil
			}
			operations := ProjectProxyOperationHandlers{
				Redeem: func(task string, creatorID uint64, got ProjectOperationGrant) error {
					if got != grant {
						return errors.New("redeem received different operation")
					}
					return validate("redeem", task, creatorID)
				},
				CheckCreate: func(task string, creatorID uint64) error { return validate("create", task, creatorID) },
				AdmitSend: func(task string, creatorID uint64, got ProjectOperationGrant) error {
					if got != grant {
						return errors.New("send received different operation")
					}
					return validate("send", task, creatorID)
				},
			}
			ctx, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
					return errors.New("operation did not use project proxy bootstrap")
				}
				if err := ServeProjectProxyBootstrapWithOperation(t.Context(), server, nil, nil, nil, operations); err != nil {
					return err
				}
				return expectProjectDemandEOF(server)
			})
			clientErr := exchangeProjectOperation(ctx, conn, launch, test.command, test.grant)
			serverErr := <-done
			if test.called == "" {
				if clientErr == nil || serverErr == nil || len(calls) != 0 {
					t.Fatalf("invalid request reached authorization: client=%v server=%v", clientErr, serverErr)
				}
			} else if clientErr != nil || serverErr != nil || len(calls) != 1 || calls[0] != test.called {
				t.Fatalf("operation exchange did not call its exact owner once: client=%v server=%v calls=%v", clientErr, serverErr, calls)
			}
			if conn.closes != 1 || conn.writes != 1 {
				t.Fatalf("operation repeated the exchange: close=%d writes=%d", conn.closes, conn.writes)
			}
		})
	}
}

func TestProjectOperationProxyRejectsDifferentReceipt(t *testing.T) {
	launch, _ := projectProxyWireFixture(t)
	grant := projectOperationWireFixture(t)
	ctx, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
		var marker [1]byte
		if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != ProjectProxyBootstrapMarker {
			return errors.New("missing operation mode marker")
		}
		request, err := readRouteProjectDemandRequest(server, SupervisorIPCResponseMaxBytes)
		if err != nil {
			return err
		}
		wrong := projectOperationReceipt{State: projectProxyOperationRedeemed, CreatorID: launch.CreatorID + 1}
		if err := writeProjectProxyResult(server, request.ID, wrong); err != nil {
			return err
		}
		return expectProjectDemandEOF(server)
	})
	if err := exchangeProjectOperation(ctx, conn, launch, projectProxyRedeemOperationCommand, &grant); err == nil {
		t.Fatal("received a proof for a different creator")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if conn.closes != 1 || conn.writes != 1 {
		t.Fatal("receipt failure replayed the request")
	}
}
