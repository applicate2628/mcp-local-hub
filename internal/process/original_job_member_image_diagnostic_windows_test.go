//go:build windows

package process

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestOriginalJobMemberRevalidationImageRefusalReportsSameHeldHandle(t *testing.T) {
	const memberPID, rootPID = 7, 11
	const memberHandle, rootHandle windows.Handle = 101, 102
	denied := fmt.Errorf("read held identity: %w", pidImageLookupFailure(memberPID, windows.ERROR_ACCESS_DENIED))
	waitFailure := errors.New("controlled wait failure")
	for _, test := range []struct {
		name       string
		cause      error
		waitResult uint32
		waitErr    error
		cancel     bool
		wantState  originalJobMemberImageState
	}{
		{name: "live", cause: denied, waitResult: uint32(windows.WAIT_TIMEOUT), wantState: originalJobMemberImageLive},
		{name: "exited", cause: denied, waitResult: windows.WAIT_OBJECT_0, wantState: originalJobMemberImageExited},
		{name: "unknown wait status", cause: denied, waitResult: windows.WAIT_ABANDONED, wantState: originalJobMemberImageUnknown},
		{name: "failed wait", cause: denied, waitResult: windows.WAIT_OBJECT_0, waitErr: waitFailure, wantState: originalJobMemberImageUnknown},
		{name: "canceled while waiting", cause: denied, waitResult: windows.WAIT_OBJECT_0, cancel: true, wantState: originalJobMemberImageUnknown},
		{name: "wrapped joined failure", cause: fmt.Errorf("read failed: %w", errors.Join(denied, errors.New("independent failure")))},
		{name: "image failure for another member", cause: pidImageLookupFailure(rootPID, windows.ERROR_ACCESS_DENIED)},
		{name: "other access denial", cause: pidObservationFailure(pidObservationTimes, windows.ERROR_ACCESS_DENIED, nil)},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reads, waits, accountingReads := 0, 0, 0
			job := &Job{
				handle: 100,
				terminationOps: &jobTerminationOps{
					accounting: func(*Job) (jobObjectBasicAccountingInformation, error) {
						accountingReads++
						return jobObjectBasicAccountingInformation{TotalProcesses: 2, ActiveProcesses: 2}, nil
					},
					listMembers: func(*Job) (jobProcessIDList, error) {
						return jobProcessIDList{Assigned: 2, PIDs: []uint32{memberPID, rootPID}}, nil
					},
					wait: func(handle windows.Handle) (uint32, error) {
						waits++
						if handle != memberHandle {
							t.Fatalf("wait used handle %v, want %v", handle, memberHandle)
						}
						if test.cancel {
							cancel()
						}
						return test.waitResult, test.waitErr
					},
				},
			}
			bind := func() (originalMemberRootBinding, error) {
				return originalMemberRootBinding{
					job: job, original: containedJobOriginal{job: job, handle: rootHandle, pid: rootPID, atCreate: true}, startedAt: "fixture",
				}, nil
			}
			observation := &OriginalJobMemberObservation{
				view: OriginalJobMemberSnapshotV1{PreTotal: 2, PreActive: 2, Complete: true},
				resources: []*originalMemberResource{
					{view: OriginalJobMemberResourceV1{PID: memberPID}, native: &originalMemberHeld{handle: memberHandle}},
					{view: OriginalJobMemberResourceV1{PID: rootPID, BorrowedOriginal: true}, native: &originalMemberHeld{handle: rootHandle, borrowed: true}},
				},
			}
			read := func(_ context.Context, _ originalMemberRootBinding, pid uint32, handle windows.Handle) (OriginalJobMemberRowV1, error) {
				reads++
				if pid != memberPID || handle != memberHandle {
					t.Fatalf("read used PID and handle (%d, %v), want (%d, %v)", pid, handle, memberPID, memberHandle)
				}
				return OriginalJobMemberRowV1{}, test.cause
			}

			err := revalidateOriginalJobMemberHandles(ctx, bind, observation, memberPID, read)
			if reads != 1 || accountingReads != 1 || !errors.Is(err, test.cause) || errors.Is(err, errOriginalJobMemberSetChanged) {
				t.Fatalf("revalidation = %v, reads = %d, accounting reads = %d", err, reads, accountingReads)
			}
			var refusal *originalJobMemberImageRefusal
			if test.wantState == "" {
				if waits != 0 || err != test.cause || errors.As(err, &refusal) {
					t.Fatalf("unrelated refusal acquired a diagnostic: waits=%d, err=%v", waits, err)
				}
				return
			}
			if waits != 1 || !errors.As(err, &refusal) || refusal.state != test.wantState {
				t.Fatalf("revalidation diagnostic = %v, waits = %d, want %s with one wait", err, waits, test.wantState)
			}
			if role, heldState := OriginalJobMemberImageFailure(err, rootPID); role != "non-root" || heldState != string(test.wantState) {
				t.Fatalf("revalidation public diagnostic role=%q state=%q, want non-root %s", role, heldState, test.wantState)
			}
			if stage, code, ok := PIDHandleObservationFailure(err); !ok || stage != "IMAGE" || code != uint32(windows.ERROR_ACCESS_DENIED) {
				t.Fatalf("revalidation lost the original native failure: stage=%q code=%d defined=%t", stage, code, ok)
			}
			if test.waitErr != nil && !errors.Is(err, test.waitErr) || test.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("revalidation lost a secondary failure: %v", err)
			}
		})
	}
}

func TestOriginalJobMemberImageFailureRedactsRoleAndHeldState(t *testing.T) {
	const rootPID, memberPID = 11, 7
	rootImage := pidImageLookupFailure(rootPID, windows.ERROR_ACCESS_DENIED)
	memberImage := pidImageLookupFailure(memberPID, windows.ERROR_ACCESS_DENIED)
	departed := &originalJobMemberImageRefusal{state: originalJobMemberImageExited, cause: memberImage}
	for _, test := range []struct {
		name            string
		cause           error
		root            int
		wantRole, state string
	}{
		{name: "uncaptured root state", cause: errors.Join(rootImage, context.Canceled), root: rootPID, wantRole: "root"},
		{name: "different native image code", cause: pidImageLookupFailure(memberPID, windows.ERROR_GEN_FAILURE), root: rootPID, wantRole: "non-root"},
		{name: "acquisition closed member change", cause: errors.Join(errOriginalJobMemberSetChanged, departed), root: rootPID, wantRole: "non-root", state: "exited"},
		{name: "unbound native image error", cause: pidObservationFailure(pidObservationImage, windows.ERROR_ACCESS_DENIED, nil), root: rootPID},
		{name: "two image errors", cause: errors.Join(rootImage, departed), root: rootPID},
		{name: "non-image failure", cause: pidObservationFailure(pidObservationTimes, windows.ERROR_ACCESS_DENIED, nil), root: rootPID},
		{name: "unknown root", cause: departed, state: "exited"},
	} {
		t.Run(test.name, func(t *testing.T) {
			role, state := OriginalJobMemberImageFailure(test.cause, test.root)
			if role != test.wantRole || state != test.state {
				t.Fatalf("role=%q state=%q, want role=%q state=%q", role, state, test.wantRole, test.state)
			}
		})
	}
}
