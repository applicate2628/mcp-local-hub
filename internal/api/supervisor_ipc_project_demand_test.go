package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
