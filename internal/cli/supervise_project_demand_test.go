package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestRouteProjectDemandExchangeSettlement(t *testing.T) {
	for _, mode := range []string{"explicit", "disconnect", "shutdown", "changed", "bad release", "failed drain", "early disconnect", "acquire failed with hold"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a, b := net.Pipe()
			defer b.Close()
			if deadline, ok := t.Deadline(); ok {
				if err := b.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			var holds, drops atomic.Int32
			entered := make(chan struct{})
			finished := make(chan error, 1)
			go func() {
				defer a.Close()
				finished <- exchangeRouteProjectDemand(ctx, a, api.ProjectDemandOpen{ID: 7},
					func(wait context.Context) (api.AutomaticProjectTarget, func(context.Context) error, error) {
						var noTarget api.AutomaticProjectTarget
						close(entered)
						if mode == "early disconnect" {
							<-wait.Done()
							return noTarget, nil, wait.Err()
						}
						var acquireErr error
						if mode == "acquire failed with hold" {
							acquireErr = errors.New("failed readiness with a hold to settle")
						}
						holds.Add(1)
						return noTarget, func(cleanup context.Context) error {
							if wait.Err() == nil {
								return errors.New("connection claim still live during release")
							}
							if _, ok := cleanup.Deadline(); !ok || cleanup.Err() != nil {
								return errors.New("no cleanup budget")
							}
							drops.Add(1)
							if mode == "failed drain" {
								return errors.New("retained")
							}
							return nil
						}, acquireErr
					},
					func(context.Context) error {
						if mode == "changed" {
							return errors.New("requester was replaced")
						}
						return nil
					})
			}()
			<-entered
			dec := json.NewDecoder(b)
			verify := func(want string) {
				t.Helper()
				var msg struct {
					ID        int64
					OK, Final bool
					Result    api.ProjectDemandAck
					Error     *api.IPCErr
				}
				if err := dec.Decode(&msg); err != nil {
					t.Fatal("missing correlated reply", err)
				}
				if !msg.Final || msg.ID != 7 || msg.OK != (want != "") || (msg.Error != nil) != (want == "") ||
					msg.Result.State != want || msg.Result.Target != nil {
					t.Fatalf("bad acknowledgement %+v", msg)
				}
			}
			switch mode {
			case "early disconnect":
				_ = b.Close()
			case "changed", "acquire failed with hold":
				verify("")
			default:
				verify("ready")
				switch mode {
				case "disconnect":
					_ = b.Close()
				case "shutdown":
					cancel()
				default:
					id := 7
					if mode == "bad release" {
						id++
					}
					if _, err := fmt.Fprintf(b, `{"version":1,"cmd":"project-demand-release","id":%d}`+"\n", id); err != nil {
						t.Fatal(err)
					}
					if mode == "explicit" {
						verify("released")
					} else {
						verify("")
					}
				}
			}
			select {
			case err := <-finished:
				if (mode == "explicit") != (err == nil) {
					t.Fatalf("settlement error %v", err)
				}
				if mode == "disconnect" && !errors.Is(err, io.EOF) {
					t.Fatalf("lost disconnect %v", err)
				}
			case <-time.After(api.SupervisorAggregateStatusTimeout):
				t.Fatal("hold did not settle")
			}
			want := int32(1)
			if mode == "early disconnect" {
				want = 0
			}
			if holds.Load() != want || drops.Load() != want {
				t.Fatalf("holds=%d drops=%d", holds.Load(), drops.Load())
			}
		})
	}
}

func TestSupervisorProjectDemandPortMustBeVacant(t *testing.T) {
	d := demandProxyFixture(t, "A", 9131)
	for _, mode := range []string{"occupied", "unknown", "missing"} {
		t.Run(mode, func(t *testing.T) {
			h := newLoopStaleExitHarness(t, d.TaskName)
			h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{d}})
			key, _ := projectDemandKeyFor(&d)
			claim, start, err := h.ctrl.projectDemand.acquireWithRoute(t.Context(), key, projectDemandOperation, func() error { return nil })
			if err != nil || start == nil {
				t.Fatal(err)
			}
			h.ctrl.gateCleared.Store(d.TaskName, true)
			if mode != "missing" {
				h.ctrl.portOwnerFn = func(int) (int, bool, error) {
					if mode == "unknown" {
						return 0, false, errors.New("no observation")
					}
					return 4321, true, nil
				}
			}
			result := make(chan error, 1)
			request := claimedProjectLaunchFixture(t, d, start)
			h.post(api.LoopEvent{Kind: api.EvStart, TaskName: d.TaskName, Body: map[string]any{projectDemandAcquireBodyKey: request, idleRespawnResultBodyKey: result}})
			if len(result) != 1 || <-result == nil || h.spawnCalls.Load() != 0 {
				t.Fatal("unconfirmed vacancy permitted startup")
			}
			if st, _ := h.ctrl.GetSMState(d.TaskName); st != api.StIdle {
				t.Fatal(st)
			}
			start.complete(errors.New("port unavailable"), false)
			if claim.release() != nil {
				t.Fatal("no child was launched")
			}
		})
	}
}

func TestSupervisorProjectDemandRevokedDuringPreflight(t *testing.T) {
	for _, reason := range []string{"route", "canceled"} {
		t.Run(reason, func(t *testing.T) {
			d := demandProxyFixture(t, "late", 9131)
			h := newLoopStaleExitHarness(t, d.TaskName)
			h.ctrl.intentCache.Refresh(&api.SupervisorIntentFile{Version: 1, Daemons: []api.SupervisorDaemon{d}})
			key, _ := projectDemandKeyFor(&d)
			open, cancel := context.WithCancel(t.Context())
			defer cancel()
			live := true
			claim, start, err := h.ctrl.projectDemand.acquireWithRoute(open, key, projectDemandConsumer, func() error {
				if !live {
					return errors.New("original route retired")
				}
				return nil
			})
			if err != nil || start == nil {
				t.Fatal(err)
			}
			probed := false
			h.ctrl.spawnPathStatFn = func(path string) (os.FileInfo, error) {
				probed = true
				if reason == "route" {
					live = false
				} else {
					cancel()
				}
				return os.Stat(path)
			}
			h.ctrl.portOwnerFn = func(int) (int, bool, error) { return 0, false, nil }
			result := make(chan error, 1)
			request := claimedProjectLaunchFixture(t, d, start)
			h.post(api.LoopEvent{Kind: api.EvStart, TaskName: d.TaskName, Body: map[string]any{projectDemandAcquireBodyKey: request, idleRespawnResultBodyKey: result}})
			if !probed || len(result) != 1 || <-result == nil || h.spawnCalls.Load() != 0 {
				t.Fatal("launch outlived preflight authorization")
			}
			if state, _ := h.ctrl.GetSMState(d.TaskName); state != api.StIdle {
				t.Fatal(state)
			}
			start.complete(errors.New("preflight refused"), false)
			if claim.release() != nil {
				t.Fatal("unexpected child")
			}
		})
	}
}
