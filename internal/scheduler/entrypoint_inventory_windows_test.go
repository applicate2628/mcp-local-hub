//go:build windows

package scheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"
)

func TestScanOwnedEntrypointTaskReferencesKeepsForeignTasksOutOfManagedInventory(t *testing.T) {
	const name = `\mcp-local-hub-daemon`
	const runtime = `C:\bin\mcphub-runtime.exe`
	const legacy = `C:\bin\mcphub.exe`
	calls := 0
	var current []byte
	withCOMRunner(t, func(_ context.Context, req schedulerCOMRequest) (schedulerCOMResponse, error) {
		if req.Operation != "list" || req.Prefix != ownedEntrypointTaskPrefix {
			t.Fatal("expected a single visible inventory operation per scan")
		}
		calls++
		return schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{
			{Name: name[1:], State: 3, Owner: "test-user", XML: string(current)},
			{Name: "mcp-local-hub-custom", State: 3, Owner: "test-user", XML: string(taskXML(`\mcp-local-hub-custom`, "test-user", `C:\tools\operator.exe`, "serve", "operator"))},
			{Name: "mcp-local-hub-foreign", State: 3, Owner: "other-user"},
		}}, nil
	})
	backend := &windowsScheduler{username: "test-user"}
	for i, command := range []string{runtime, legacy} {
		current = taskXML(name, "test-user", command, "daemon", "hub")
		refs, err := scanOwnedEntrypointTaskReferences(context.Background(), backend, "test-user", legacy, runtime)
		if err != nil {
			t.Fatal(err)
		}
		want := []OwnedEntrypointTaskReference{{TaskName: name, Command: command, XMLSHA256: sha256.Sum256(current)}}
		if calls != i+1 || !reflect.DeepEqual(refs, want) {
			t.Fatal("expected one fresh command and digest from each listing")
		}
	}
}

func TestEntrypointInventoryRejectsIncompleteObservation(t *testing.T) {
	const owner = "test-user"
	const name = "mcp-local-hub-daemon"
	const runtime = `C:\bin\mcphub-runtime.exe`
	task := schedulerCOMTask{Name: name, State: 3, Owner: owner, XML: string(taskXML("\\"+name, owner, runtime, "daemon", "hub"))}
	for _, tc := range []struct {
		name     string
		response schedulerCOMResponse
		want     error
	}{
		{"absent", schedulerCOMResponse{Kind: "task_absent"}, ErrTaskNotFound},
		{"failed list", schedulerCOMResponse{Kind: "scheduler_unavailable"}, ErrUnavailable},
		{"bad state", schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{{Name: name, Owner: owner, State: 9}}}, ErrUnavailable},
		{"empty XML", schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{{Name: name, Owner: owner, State: 3}}}, ErrTaskCorrupt},
		{"malformed XML", schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{{Name: name, Owner: owner, State: 3, XML: "<Task>"}}}, ErrTaskCorrupt},
		{"wrong identity", schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{{Name: name + "-other", Owner: owner, State: 3, XML: task.XML}}}, ErrTaskCorrupt},
		{"duplicate", schedulerCOMResponse{OK: true, Tasks: []schedulerCOMTask{task, task}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCOMRunner(t, func(context.Context, schedulerCOMRequest) (schedulerCOMResponse, error) { return tc.response, nil })
			refs, err := scanOwnedEntrypointTaskReferences(context.Background(), &windowsScheduler{username: owner}, owner, WindowsLegacyEntrypointPath(runtime), runtime)
			if refs != nil || err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("incomplete inventory was accepted or misclassified")
			}
		})
	}
}

func TestEntrypointInventoryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	withCOMRunner(t, func(ctx context.Context, req schedulerCOMRequest) (schedulerCOMResponse, error) {
		calls++
		cancel()
		if ctx.Err() == nil {
			t.Fatal("inventory dropped caller context")
		}
		return schedulerCOMResponse{OK: true}, nil
	})
	for range 2 {
		refs, err := scanOwnedEntrypointTaskReferences(ctx, &windowsScheduler{username: "test-user"}, "test-user", "legacy", "runtime")
		if refs != nil || !errors.Is(err, context.Canceled) {
			t.Fatal("canceled inventory must fail closed")
		}
	}
	if calls != 1 {
		t.Fatal("already canceled scan started inventory")
	}
}

func TestEntrypointInventoryCanceledBridgeFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	withCOMRunner(t, func(context.Context, schedulerCOMRequest) (schedulerCOMResponse, error) {
		cancel()
		return schedulerCOMResponse{}, context.Canceled
	})
	refs, err := scanOwnedEntrypointTaskReferences(ctx, &windowsScheduler{username: "test-user"}, "test-user", "legacy", "runtime")
	if refs != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrUnavailable) {
		t.Fatal("failed observation must retain both caller cancellation and scheduler failure")
	}
}
