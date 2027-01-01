package cli

import (
	"context"
	"errors"
	"testing"

	"mcp-local-hub/internal/api"
)

func TestPreparedDaemonStarterRejectsWrongCancelledAndConsumedOperations(t *testing.T) {
	var records, foreign daemonCreatorRecords
	descriptor := api.SupervisorDaemon{TaskName: "fixture-daemon"}
	operation, err := records.begin(descriptor.TaskName)
	if err != nil {
		t.Fatal(err)
	}
	defer records.endStart(operation, nil)
	foreignOperation, err := foreign.begin(descriptor.TaskName)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.endStart(foreignOperation, nil)

	next, err := records.begin(descriptor.TaskName + "-next")
	if err != nil {
		t.Fatal(err)
	}
	defer records.endStart(next, nil)
	records.mu.Lock()
	originalOwned := records.ownsOperationLocked(operation)
	nextOwned := records.ownsOperationLocked(next)
	foreignOwned := records.ownsOperationLocked(foreignOperation)
	outsideOwned := records.ownsOperationLocked(&daemonCreatorOperation{slot: len(records.operations)})
	records.mu.Unlock()
	if operation.slot != foreignOperation.slot || next.slot != operation.slot+1 ||
		!originalOwned || !nextOwned || foreignOwned || outsideOwned {
		t.Fatal("creator membership did not use the original roster slot and pointer")
	}

	// No diagnostics, tracker or executable are configured. All the refused
	// requests must stop at the creator operation, before native setup.
	start := makePreparedDaemonStarter(nil, nil, "", nil, "", nil, t.Context(), nil, false, nil, &records)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := start(cancelled, descriptor, operation); !errors.Is(err, context.Canceled) || operation.preparedEntered {
		t.Fatalf("cancelled prepared start = %v, entered = %t", err, operation.preparedEntered)
	}
	if err := start(t.Context(), descriptor, foreignOperation); err == nil || foreignOperation.preparedEntered {
		t.Fatalf("foreign prepared start = %v, entered = %t", err, foreignOperation.preparedEntered)
	}
	wrongTask := descriptor
	wrongTask.TaskName += "-other"
	if err := start(t.Context(), wrongTask, operation); err == nil || operation.preparedEntered {
		t.Fatalf("wrong-task prepared start = %v, entered = %t", err, operation.preparedEntered)
	}
	if ticket, err := records.enterPreparedDaemon(t.Context(), descriptor, operation); err != nil || ticket != nil || !operation.preparedEntered {
		t.Fatalf("original record entry failed: %v", err)
	}
	if err := start(t.Context(), descriptor, operation); err == nil {
		t.Fatal("a second starter consumed the original operation")
	}
}
