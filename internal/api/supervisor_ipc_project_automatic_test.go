package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"reflect"
	"testing"
)

func TestAutomaticProjectDemandWireRoundTrip(t *testing.T) {
	project := routeProjectDemandEnrollmentFixture(t)
	target := AutomaticProjectTarget{RegistrationID: "registration-a", Port: 9311, ConsumerRef: "consumer-a"}
	for _, tc := range []struct {
		name    string
		command string
		in      AutomaticProjectRequest
	}{
		{"first open", "project-demand-auto-open", AutomaticProjectRequest{Project: project}},
		{"expected open", "project-demand-auto-open", AutomaticProjectRequest{Project: project, ExpectedRegistrationID: target.RegistrationID}},
		{"join", "project-demand-auto-join", AutomaticProjectRequest{Project: project, Join: &target}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := automaticProjectDemandRequest(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if request.Version != 1 || request.ID <= 0 || request.Cmd != tc.command || request.Args["directory"] == project.Directory {
				t.Fatal("unexpected automatic request envelope")
			}
			expected, hasExpected := request.Args["expected_registration_id"]
			if tc.in.Join == nil && (!hasExpected || expected != tc.in.ExpectedRegistrationID) || tc.in.Join != nil && hasExpected {
				t.Fatal("unexpected registration expectation on the wire")
			}
			var want AutomaticProjectTarget
			ready := ProjectDemandAck{State: "ready"}
			if tc.in.Join == nil {
				want, ready.Target = target, &target
			}
			ctx, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
				if err := readAutomaticProjectTestOpen(server, request.ID, tc.in); err != nil {
					return err
				}
				if err := sendAutomaticProjectTestAck(server, request.ID, ready); err != nil {
					return err
				}
				if err := ReadRouteProjectDemandRelease(server, request.ID); err != nil {
					return err
				}
				if err := sendAutomaticProjectTestAck(server, request.ID, ProjectDemandAck{State: "released"}); err != nil {
					return err
				}
				return expectProjectDemandEOF(server)
			})
			got, release, err := openAutomaticRouteProjectHold(ctx, conn, request, tc.in)
			if err != nil || release == nil || got != want {
				t.Fatalf("automatic acquisition = (%+v, %v), want %+v and a hold", got, err, want)
			}
			if err := release(ctx); err != nil {
				t.Fatal(err)
			}
			if err := release(ctx); err != nil || conn.closes != 1 || conn.writes != 2 {
				t.Fatalf("release repeated an exchange: close=%d write=%d err=%v", conn.closes, conn.writes, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAutomaticProjectDemandRejectsIncompatibleRequests(t *testing.T) {
	project := routeProjectDemandEnrollmentFixture(t)
	target := AutomaticProjectTarget{RegistrationID: "registration-a", Port: 9311, ConsumerRef: "consumer-a"}
	open, err := automaticProjectDemandRequest(AutomaticProjectRequest{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	join, err := automaticProjectDemandRequest(AutomaticProjectRequest{Project: project, Join: &target})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		base   IPCRequest
		change func(*IPCRequest)
	}{
		{"omitted expectation", open, func(p *IPCRequest) { delete(p.Args, "expected_registration_id") }},
		{"null expectation", open, func(p *IPCRequest) { p.Args["expected_registration_id"] = nil }},
		{"join target in open", open, func(p *IPCRequest) { p.Args["target"] = target }},
		{"old open with automatic fields", open, func(p *IPCRequest) { p.Cmd = projectDemandOpenCommand }},
		{"expectation in join", join, func(p *IPCRequest) { p.Args["expected_registration_id"] = "" }},
		{"omitted join target", join, func(p *IPCRequest) { delete(p.Args, "target") }},
		{"empty join reference", join, func(p *IPCRequest) {
			p.Args["target"] = AutomaticProjectTarget{RegistrationID: target.RegistrationID, Port: target.Port}
		}},
		{"empty join registration", join, func(p *IPCRequest) {
			p.Args["target"] = AutomaticProjectTarget{Port: target.Port, ConsumerRef: target.ConsumerRef}
		}},
		{"invalid join port", join, func(p *IPCRequest) {
			p.Args["target"] = AutomaticProjectTarget{RegistrationID: target.RegistrationID, Port: 65536, ConsumerRef: target.ConsumerRef}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := tc.base
			request.Args = maps.Clone(request.Args)
			var wire bytes.Buffer
			tc.change(&request)
			if err := json.NewEncoder(&wire).Encode(request); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadRouteProjectDemandOpen(&wire); err == nil || got != (ProjectDemandOpen{}) {
				t.Fatal("incompatible request produced an opening")
			}
		})
	}
	for _, in := range []AutomaticProjectRequest{
		{Project: project, Join: &target, ExpectedRegistrationID: target.RegistrationID},
		{Project: project, Join: &AutomaticProjectTarget{RegistrationID: target.RegistrationID, Port: target.Port}},
	} {
		if _, err := automaticProjectDemandRequest(in); err == nil {
			t.Fatal("producer accepted an ambiguous or incomplete join")
		}
	}
}

func TestAutomaticProjectDemandRejectsUncertainReadyWithoutReplay(t *testing.T) {
	project := routeProjectDemandEnrollmentFixture(t)
	target := AutomaticProjectTarget{RegistrationID: "registration-a", Port: 9311, ConsumerRef: "consumer-a"}
	open := AutomaticProjectRequest{Project: project, ExpectedRegistrationID: target.RegistrationID}
	join := AutomaticProjectRequest{Project: project, Join: &target}
	for _, tc := range []struct {
		name   string
		in     AutomaticProjectRequest
		result json.RawMessage
	}{
		{"lost ready", open, nil},
		{"missing open target", open, json.RawMessage(`{"state":"ready"}`)},
		{"mismatched generation", open, json.RawMessage(`{"state":"ready","target":{"registration_id":"replaced","port":9311,"consumer_ref":"consumer-a"}}`)},
		{"incomplete open target", open, json.RawMessage(`{"state":"ready","target":{"registration_id":"registration-a","port":9311}}`)},
		{"target in join ready", join, json.RawMessage(`{"state":"ready","target":null}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := automaticProjectDemandRequest(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			ctx, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
				if err := readAutomaticProjectTestOpen(server, request.ID, tc.in); err != nil || tc.result == nil {
					return err
				}
				if err := sendAutomaticProjectTestAck(server, request.ID, tc.result); err != nil {
					return err
				}
				return expectProjectDemandEOF(server)
			})
			got, release, err := openAutomaticRouteProjectHold(ctx, conn, request, tc.in)
			if err == nil || release != nil || got != (AutomaticProjectTarget{}) || tc.result == nil && !errors.Is(err, io.EOF) {
				t.Fatalf("unconfirmed ready returned a target or hold: error=%v", err)
			}
			if conn.closes != 1 || conn.writes != 1 {
				t.Fatalf("uncertain request was not closed after one send: close=%d write=%d", conn.closes, conn.writes)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectDemandLegacyReadyAndReleaseRefuseAutomaticTarget(t *testing.T) {
	for _, state := range []string{"ready", "released"} {
		t.Run(state, func(t *testing.T) {
			const id = 45
			project := routeProjectDemandEnrollmentFixture(t)
			request := IPCRequest{Version: 1, ID: id, Cmd: projectDemandOpenCommand, Args: map[string]any{
				"selector": project.Selector, "language": project.Language, "registration_id": "registration-a", "consumer": false, "expected_port": 9311,
			}}
			ctx, conn, done := automaticProjectTestPipe(t, func(server net.Conn) error {
				if state == "released" {
					if err := ReadRouteProjectDemandRelease(server, id); err != nil {
						return err
					}
				} else {
					if err := readAutomaticProjectTestMarker(server); err != nil {
						return err
					}
					if got, err := ReadRouteProjectDemandOpen(server); err != nil || got.ID != id || got.Automatic != nil {
						return fmt.Errorf("invalid legacy opening: %v", err)
					}
				}
				ack := ProjectDemandAck{State: state, Target: &AutomaticProjectTarget{RegistrationID: "registration-a", Port: 9311, ConsumerRef: "consumer-a"}}
				if err := sendAutomaticProjectTestAck(server, id, ack); err != nil {
					return err
				}
				return expectProjectDemandEOF(server)
			})
			if state == "released" {
				release := routeProjectDemandRelease(conn, id)
				if err := release(ctx); err == nil || release(ctx) != err {
					t.Fatal("release accepted or replayed a target-bearing acknowledgement")
				}
			} else if release, err := openRouteProjectDemandHold(ctx, conn, request, SupervisorDaemon{}); err == nil || release != nil {
				t.Fatal("legacy open accepted an automatic target")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

type automaticProjectTestConn struct {
	net.Conn
	writes int
	closes int
}

func (c *automaticProjectTestConn) Write(p []byte) (int, error) {
	c.writes++
	return c.Conn.Write(p)
}

func (c *automaticProjectTestConn) Close() error {
	c.closes++
	return c.Conn.Close()
}

func automaticProjectTestPipe(t *testing.T, serve func(net.Conn) error) (context.Context, *automaticProjectTestConn, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), SupervisorAggregateStatusTimeout)
	t.Cleanup(cancel)
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	deadline, _ := ctx.Deadline()
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		done <- serve(server)
	}()
	return ctx, &automaticProjectTestConn{Conn: client}, done
}

func readAutomaticProjectTestMarker(server net.Conn) error {
	var marker [1]byte
	if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != RouteProjectDemandMarker {
		return errors.New("missing project demand mode marker")
	}
	return nil
}

func readAutomaticProjectTestOpen(server net.Conn, id int64, in AutomaticProjectRequest) error {
	if err := readAutomaticProjectTestMarker(server); err != nil {
		return err
	}
	got, err := ReadRouteProjectDemandOpen(server)
	if err != nil || !reflect.DeepEqual(got.Automatic, &in) {
		return fmt.Errorf("automatic opening did not round-trip: %v", err)
	}
	got.Automatic = nil
	if got != (ProjectDemandOpen{ID: id}) {
		return errors.New("automatic request populated legacy opening fields or changed the correlation ID")
	}
	return nil
}

func sendAutomaticProjectTestAck(server net.Conn, id int64, result any) error {
	return json.NewEncoder(server).Encode(IPCResponse{ID: id, OK: true, Final: true, Result: result})
}
