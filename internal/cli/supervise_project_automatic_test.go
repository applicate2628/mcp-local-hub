package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestAutomaticProjectDemandExchangeTargets(t *testing.T) {
	target := api.AutomaticProjectTarget{RegistrationID: "active-registration", Port: 9450, ConsumerRef: "consumer-reference"}
	for _, test := range []struct {
		name       string
		request    api.AutomaticProjectRequest
		result     api.AutomaticProjectTarget
		wantTarget *api.AutomaticProjectTarget
		wantReady  bool
	}{
		{name: "open", request: api.AutomaticProjectRequest{ExpectedRegistrationID: target.RegistrationID}, result: target, wantTarget: &target, wantReady: true},
		{name: "join", request: api.AutomaticProjectRequest{Join: &target}, wantReady: true},
		{name: "open without a target"},
		{name: "open with changed registration", request: api.AutomaticProjectRequest{ExpectedRegistrationID: "retired"}, result: target},
		{name: "join with unexpected target", request: api.AutomaticProjectRequest{Join: &target}, result: target},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			if err := client.SetDeadline(time.Now().Add(api.SupervisorAggregateStatusTimeout)); err != nil {
				t.Fatal(err)
			}
			releases := 0
			done := make(chan error, 1)
			go func() {
				defer server.Close()
				done <- exchangeRouteProjectDemand(t.Context(), server, api.ProjectDemandOpen{ID: 7, Automatic: &test.request},
					func(wait context.Context) (api.AutomaticProjectTarget, func(context.Context) error, error) {
						return test.result, func(context.Context) error {
							releases++
							return nil
						}, nil
					},
					func(context.Context) error { return nil })
			}()
			dec := json.NewDecoder(client)
			if test.wantReady {
				assertAutomaticExchangeReply(t, dec, "ready", test.wantTarget)
				if _, err := io.WriteString(client, `{"version":1,"cmd":"project-demand-release","id":7}`+"\n"); err != nil {
					t.Fatal(err)
				}
				assertAutomaticExchangeReply(t, dec, "released", nil)
			} else {
				assertAutomaticExchangeReply(t, dec, "", nil)
			}
			select {
			case err := <-done:
				if (err == nil) != test.wantReady || releases != 1 {
					t.Fatalf("exchange err=%v, releases=%d, ready expected=%t", err, releases, test.wantReady)
				}
			case <-time.After(api.SupervisorAggregateStatusTimeout):
				t.Fatal("exchange did not finish")
			}
		})
	}
}

func assertAutomaticExchangeReply(t *testing.T, dec *json.Decoder, state string, target *api.AutomaticProjectTarget) {
	t.Helper()
	var reply struct {
		ID        int64
		OK, Final bool
		Result    api.ProjectDemandAck
		Error     *api.IPCErr
	}
	if err := dec.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	got := reply.Result.Target
	if reply.ID != 7 || !reply.Final || reply.OK != (state != "") || (reply.Error != nil) != (state == "") ||
		reply.Result.State != state || (got == nil) != (target == nil) || (got != nil && *got != *target) {
		t.Fatalf("wrong correlated acknowledgement for state %q: %+v", state, reply)
	}
}

func TestAutomaticProjectDemandDisconnectInvalidatesBeforeCleanup(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	awaitingReady := make(chan struct{})
	done := make(chan error, 1)
	releases := 0
	go func() {
		defer server.Close()
		done <- exchangeRouteProjectDemand(t.Context(), server, api.ProjectDemandOpen{ID: 7, Automatic: &api.AutomaticProjectRequest{}},
			func(wait context.Context) (api.AutomaticProjectTarget, func(context.Context) error, error) {
				target := api.AutomaticProjectTarget{RegistrationID: "active-registration", Port: 9450, ConsumerRef: "consumer-reference"}
				return target, func(cleanup context.Context) error {
					if !errors.Is(wait.Err(), context.Canceled) || cleanup.Err() != nil {
						return errors.New("connection lifetime remained live or cleanup lacked an independent context")
					}
					releases++
					return nil
				}, nil
			},
			func(wait context.Context) error {
				close(awaitingReady)
				<-wait.Done()
				return wait.Err()
			})
	}()
	select {
	case <-awaitingReady:
	case <-time.After(api.SupervisorAggregateStatusTimeout):
		t.Fatal("exchange did not reach ready proof")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || releases != 1 {
			t.Fatalf("disconnect err=%v, releases=%d", err, releases)
		}
	case <-time.After(api.SupervisorAggregateStatusTimeout):
		t.Fatal("disconnect did not cancel the ready proof")
	}
}
