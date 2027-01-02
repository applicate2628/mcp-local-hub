package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type projectOperationTestStdin struct{ bytes.Buffer }

func (*projectOperationTestStdin) Close() error { return nil }

func TestProjectOperationCreateSurvivesFirstWaiterCancellation(t *testing.T) {
	first, stop := context.WithCancel(t.Context())
	defer stop()
	checks := 0
	guarded := withProjectOperationGuards(first, func(ctx context.Context) error {
		checks++
		return ctx.Err()
	}, nil)
	stop()
	if err := checkProjectOperationCreate(guarded); !errors.Is(err, errProjectOperationRefused) || !errors.Is(err, context.Canceled) || checks != 0 {
		t.Fatalf("canceled caller check = %v, calls = %d", err, checks)
	}
	if err := checkProjectOperationCreate(context.WithoutCancel(guarded)); err != nil || checks != 1 {
		t.Fatalf("detached generation check = %v, calls = %d", err, checks)
	}
}

func TestProjectOperationSendGuardOwnsOneSerializedWrite(t *testing.T) {
	wire := &projectOperationTestStdin{}
	host := &StdioHost{stdin: wire}
	host.projectBackend.Store(true)
	sendCalls := 0
	ctx := withProjectOperationGuards(t.Context(), nil, func(context.Context) error {
		sendCalls++
		if host.stdinMu.TryLock() {
			host.stdinMu.Unlock()
			return errors.New("send admission did not own the stdin lock")
		}
		return nil
	})
	control := []byte(`{"jsonrpc":"2.0","method":"initialize"}`)
	if err := host.writeRPCStdin(ctx, json.RawMessage(`"initialize"`), control); err != nil || sendCalls != 0 {
		t.Fatalf("control write consumed the operation: %v (%d calls)", err, sendCalls)
	}
	operation := []byte(`{"jsonrpc":"2.0","method":"tools/call","id":1}`)
	method := json.RawMessage(`"tools/\u0063all"`)
	if err := host.writeRPCStdin(t.Context(), method, operation); !errors.Is(err, errProjectOperationRefused) {
		t.Fatalf("unguarded automatic write = %v", err)
	}
	if err := host.writeRPCStdin(ctx, method, operation); err != nil {
		t.Fatal(err)
	}
	if err := host.writeRPCStdin(ctx, method, operation); !errors.Is(err, errProjectOperationRefused) {
		t.Fatalf("reused grant write = %v", err)
	}
	if got, want := wire.String(), string(control)+"\n"+string(operation)+"\n"; got != want || sendCalls != 1 {
		t.Fatalf("stdin = %q, send admissions = %d", got, sendCalls)
	}
}

func TestProjectOperationSendRPCRefusalDoesNotDeliver(t *testing.T) {
	for _, mode := range []string{"guard refused", "canceled during guard"} {
		t.Run(mode, func(t *testing.T) {
			wire := &projectOperationTestStdin{}
			host := &StdioHost{stdin: wire, pending: make(map[int64]chan json.RawMessage)}
			host.projectBackend.Store(true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cause := errors.New("fixture private diagnostic")
			if mode == "canceled during guard" {
				cause = context.Canceled
			}
			ctx = withProjectOperationGuards(ctx, nil, func(context.Context) error {
				if mode == "canceled during guard" {
					cancel()
					return nil
				}
				return cause
			})
			response, err := host.SendRPC(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
			if response != nil || !errors.Is(err, errProjectOperationRefused) || !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) || wire.Len() != 0 || len(host.pending) != 0 {
				t.Fatalf("unexpected refused send: response=%q, err=%v, bytes=%d pending=%d", response, err, wire.Len(), len(host.pending))
			}
		})
	}
}
