package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouteProjectDemandWireRequests(t *testing.T) {
	selector := strings.Repeat("ab", 32)
	open := fmt.Sprintf("{\"version\":1,\"id\":45,\"cmd\":\"project-demand-open\",\"args\":{\"selector\":%q,\"language\":\"go\",\"registration_id\":\"generation-a\",\"consumer\":false,\"expected_port\":9311}}\n", selector)
	release := "{\"version\":1,\"id\":45,\"cmd\":\"project-demand-release\"}\n"
	stream := strings.NewReader(open + release)
	got, err := ReadRouteProjectDemandOpen(stream)
	want := ProjectDemandOpen{ID: 45, Selector: selector, Language: "go", RegistrationID: "generation-a", ExpectedPort: 9311}
	if err != nil || got != want {
		t.Fatalf("read open = %+v, %v; want %+v", got, err, want)
	}
	if err := ReadRouteProjectDemandRelease(stream, got.ID); err != nil || stream.Len() != 0 {
		t.Fatalf("read release = %v, %d bytes left", err, stream.Len())
	}

	cases := map[string]string{
		"omitted version":    strings.Replace(open, "\"version\":1,", "", 1),
		"future version":     strings.Replace(open, "\"version\":1", "\"version\":2", 1),
		"ambiguous consumer": strings.Replace(open, "\"consumer\":false,", "", 1),
		"caller command":     strings.Replace(open, "\"consumer\":false,", "\"consumer\":false,\"command\":\"fixture\",", 1),
		"caller directory":   strings.Replace(open, "\"consumer\":false,", "\"consumer\":false,\"directory\":null,", 1),
		"duplicate consumer": strings.Replace(open, "\"consumer\":false", "\"consumer\":true,\"consumer\":false", 1),
		"invalid port":       strings.Replace(open, "9311", "65536", 1),
		"trailing value":     strings.TrimSuffix(open, "\n") + "{}\n",
		"unterminated frame": strings.TrimSuffix(open, "\n"),
	}
	for name, frame := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadRouteProjectDemandOpen(strings.NewReader(frame)); err == nil {
				t.Fatalf("invalid open accepted: %+v", got)
			}
		})
	}
	if err := ReadRouteProjectDemandRelease(strings.NewReader(release), got.ID+1); err == nil {
		t.Fatal("release for another hold accepted")
	}
	// The release reader need only admit the longest canonical frame.
	maxRelease := strings.Replace(release, "45", "9223372036854775807", 1)
	if err := ReadRouteProjectDemandRelease(strings.NewReader(maxRelease), 1<<63-1); err != nil {
		t.Fatal("maximum ID", err)
	}
	overlong := strings.NewReader(strings.Repeat(" ", len(maxRelease)) + release)
	if err := ReadRouteProjectDemandRelease(overlong, got.ID); err == nil || overlong.Len() != len(release) {
		t.Fatalf("overlong release = %v, %d bytes left", err, overlong.Len())
	}
}

func TestRouteProjectDemandEnrollmentWireRequests(t *testing.T) {
	in := routeProjectDemandEnrollmentFixture(t)
	request, err := routeProjectDemandEnrollmentRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	if request.Cmd != "project-demand-enroll" || request.ID <= 0 {
		t.Fatal("invalid generated enrollment envelope")
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	frame := string(raw) + "\n"
	if strings.Contains(frame, in.Directory) {
		t.Fatal("wire contains the raw directory spelling")
	}
	open, err := ReadRouteProjectDemandOpen(strings.NewReader(frame))
	if err != nil || open.Enrollment == nil || *open.Enrollment != in {
		t.Fatalf("enrollment did not round-trip: %v", err)
	}
	open.Enrollment = nil
	if open != (ProjectDemandOpen{ID: request.ID}) {
		t.Fatal("enrollment populated bound-demand fields")
	}

	addArg := func(field string) string {
		return strings.Replace(frame, "\"args\":{", "\"args\":{"+field+",", 1)
	}
	encoded := request.Args["directory"].(string)
	for name, invalid := range map[string]string{
		"registration":        addArg(`"registration_id":null`),
		"port":                addArg(`"expected_port":9311`),
		"consumer":            addArg(`"consumer":false`),
		"command":             addArg(`"command":"fixture"`),
		"claim ID":            addArg(`"claim_id":1`),
		"unknown":             addArg(`"sensitive-field":true`),
		"case alias":          addArg(`"Directory":null`),
		"duplicate directory": addArg(`"\u0064irectory":null`),
		"duplicate envelope":  strings.Replace(frame, `"version":1`, `"version":2,"version":1`, 1),
		"invalid directory":   strings.Replace(frame, encoded, "sensitive-field", 1),
		"invalid selector":    strings.Replace(frame, in.Selector, "sensitive-field", 1),
		"invalid language":    strings.Replace(frame, `"language":"go"`, `"language":3`, 1),
		"other command":       strings.Replace(frame, "project-demand-enroll", "project-demand-open", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadRouteProjectDemandOpen(strings.NewReader(invalid)); err == nil || got != (ProjectDemandOpen{}) {
				t.Fatal("invalid enrollment accepted")
			} else if strings.Contains(err.Error(), "sensitive-field") {
				t.Fatal("error leaked request content")
			}
		})
	}

	in.Directory = "relative/sensitive-field"
	if _, err := routeProjectDemandEnrollmentRequest(in); err == nil || strings.Contains(err.Error(), "sensitive-field") {
		t.Fatal("relative directory accepted or disclosed")
	}
}

func TestRouteProjectDemandEnrollmentSingleExchange(t *testing.T) {
	for _, mode := range []string{"ready", "canceled", "lost reply"} {
		t.Run(mode, func(t *testing.T) {
			in := routeProjectDemandEnrollmentFixture(t)
			request, err := routeProjectDemandEnrollmentRequest(in)
			if err != nil {
				t.Fatal(err)
			}
			descriptor := BuildSupervisorDaemonForLSP(WorkspaceEntry{Language: in.Language}, "")
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			deadline := time.Now().Add(SupervisorAggregateStatusTimeout)
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			if err := server.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			serverDone := make(chan error, 1)
			go func() {
				defer server.Close()
				var marker [1]byte
				if _, err := io.ReadFull(server, marker[:]); err != nil || marker[0] != RouteProjectDemandMarker {
					serverDone <- errors.New("missing demand mode marker")
					return
				}
				open, err := ReadRouteProjectDemandOpen(server)
				if err != nil || open.ID != request.ID || open.Enrollment == nil || *open.Enrollment != in {
					serverDone <- errors.New("invalid enrollment wire exchange")
					return
				}
				switch mode {
				case "canceled":
					cancel()
					serverDone <- expectProjectDemandEOF(server)
				case "lost reply":
					serverDone <- nil
				case "ready":
					send := func(state string) error {
						return json.NewEncoder(server).Encode(IPCResponse{
							ID: open.ID, OK: true, Final: true, Result: ProjectDemandAck{State: state},
						})
					}
					if err := send("ready"); err != nil {
						serverDone <- err
						return
					}
					if err := ReadRouteProjectDemandRelease(server, open.ID); err != nil {
						serverDone <- err
						return
					}
					if err := send("released"); err != nil {
						serverDone <- err
						return
					}
					serverDone <- expectProjectDemandEOF(server)
				}
			}()
			release, err := openRouteProjectDemandHold(ctx, client, request, descriptor)
			switch mode {
			case "ready":
				if err != nil || release == nil {
					t.Fatalf("enrollment failed: %v", err)
				}
				cancel()
				if err := release(context.Background()); err != nil {
					t.Fatalf("release after acquisition cancellation: %v", err)
				}
			case "canceled":
				if release != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled enrollment returned a hold or wrong error: %v", err)
				}
			case "lost reply":
				if release != nil || !errors.Is(err, io.EOF) {
					t.Fatalf("uncertain enrollment returned a hold or wrong error: %v", err)
				}
			}
			if err := <-serverDone; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func routeProjectDemandEnrollmentFixture(t *testing.T) ProjectDemandEnrollment {
	t.Helper()
	path, err := filepath.Abs("project directory fixture")
	if err != nil {
		t.Fatal(err)
	}
	return ProjectDemandEnrollment{Directory: path, Selector: strings.Repeat("ab", 32), Language: "go"}
}

func TestRouteProjectDemandReleaseOneExchange(t *testing.T) {
	for _, test := range []struct {
		name     string
		response *IPCResponse
		wantErr  error
	}{
		{"confirmed", &IPCResponse{ID: 45, OK: true, Final: true, Result: ProjectDemandAck{State: "released"}}, nil},
		{"wrong ID", &IPCResponse{ID: 46, OK: true, Final: true, Result: ProjectDemandAck{State: "released"}}, nil},
		{"wrong state", &IPCResponse{ID: 45, OK: true, Final: true, Result: ProjectDemandAck{State: "ready"}}, nil},
		{"not final", &IPCResponse{ID: 45, OK: true, Result: ProjectDemandAck{State: "released"}}, nil},
		{"lost reply", nil, io.EOF},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			if err := server.SetDeadline(time.Now().Add(SupervisorAggregateStatusTimeout)); err != nil {
				t.Fatal(err)
			}
			serverDone := make(chan error, 1)
			go func() {
				defer server.Close()
				if err := ReadRouteProjectDemandRelease(server, 45); err != nil {
					serverDone <- err
					return
				}
				if test.response == nil {
					serverDone <- nil
					return
				}
				if err := json.NewEncoder(server).Encode(test.response); err != nil {
					serverDone <- err
					return
				}
				serverDone <- expectProjectDemandEOF(server)
			}()
			release := routeProjectDemandRelease(client, 45)
			first := release(context.Background())
			if (test.name == "confirmed") != (first == nil) ||
				(test.wantErr != nil && !errors.Is(first, test.wantErr)) {
				t.Fatalf("release = %v", first)
			}
			if again := release(context.Background()); again != first {
				t.Fatalf("duplicate release = %v; first release = %v", again, first)
			}
			if err := <-serverDone; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRouteProjectDemandReleaseCancellationClosesConnection(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	if err := server.SetDeadline(time.Now().Add(SupervisorAggregateStatusTimeout)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		err := ReadRouteProjectDemandRelease(server, 45)
		cancel()
		if err == nil {
			err = expectProjectDemandEOF(server)
		}
		serverDone <- err
	}()
	release := routeProjectDemandRelease(client, 45)
	if err := release(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("release waiting for cancelled acknowledgement = %v", err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func expectProjectDemandEOF(conn net.Conn) error {
	var extra [1]byte
	if n, err := conn.Read(extra[:]); n != 0 || err != io.EOF {
		return fmt.Errorf("expected peer close after one exchange: read %d bytes, %v", n, err)
	}
	return nil
}
