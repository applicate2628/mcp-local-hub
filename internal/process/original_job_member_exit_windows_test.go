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

func TestOriginalJobMemberImageDeniedDuringAcquisition(t *testing.T) {
	const member, root = 7, 11
	const handle windows.Handle = 321
	denied := func(pid int) error {
		return fmt.Errorf("read held identity: %w", pidImageLookupFailure(pid, windows.ERROR_ACCESS_DENIED))
	}
	failure := errors.New("independent failure")
	for _, tc := range []struct {
		name                                                string
		readErr                                             error
		borrowed, stillListed, rootGone, cancel, cancelRead bool
		wait                                                uint32
		waitErr, postErr, listErr, closeErr                 error
		wantWait, retry                                     bool
	}{
		{name: "departed", wait: windows.WAIT_OBJECT_0, wantWait: true, retry: true},
		{name: "denied during identity verification", readErr: pidImageLookupFailure(member, windows.ERROR_ACCESS_DENIED), wait: windows.WAIT_OBJECT_0, wantWait: true, retry: true},
		{name: "extra identity wrapper", readErr: fmt.Errorf("unrelated stage: %w", denied(member))},
		{name: "borrowed root", borrowed: true},
		{name: "wrong PID", readErr: denied(root)},
		{name: "combined native query failure", readErr: pidImageLookupFailure(member, errors.Join(windows.ERROR_ACCESS_DENIED, failure))},
		{name: "different observation stage", readErr: pidObservationFailure(pidObservationTimes, windows.ERROR_ACCESS_DENIED, nil)},
		{name: "unbound image observation", readErr: pidObservationFailure(pidObservationImage, windows.ERROR_ACCESS_DENIED, nil)},
		{name: "other access denial", readErr: windows.ERROR_ACCESS_DENIED},
		{name: "wrong image error", readErr: fmt.Errorf("read: %w", pidImageLookupFailure(member, windows.ERROR_INVALID_PARAMETER))},
		{name: "combined error", readErr: errors.Join(denied(member), failure)},
		{name: "live", wantWait: true, wait: uint32(windows.WAIT_TIMEOUT)},
		{name: "unknown wait", wantWait: true, wait: windows.WAIT_ABANDONED},
		{name: "wait failed", wantWait: true, waitErr: failure},
		{name: "canceled during read", cancelRead: true},
		{name: "canceled during wait", wantWait: true, cancel: true},
		{name: "still listed", wantWait: true, stillListed: true},
		{name: "creator also exited", wantWait: true, rootGone: true},
		{name: "accounting failed", wantWait: true, postErr: failure},
		{name: "list failed", wantWait: true, listErr: failure},
		{name: "close failed", wantWait: true, closeErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			readErr := tc.readErr
			if readErr == nil {
				readErr = denied(member)
			}
			job := &Job{handle: 101}
			creator := containedJobOriginal{job: job, handle: 102, pid: root, atCreate: true}
			if tc.borrowed {
				creator.pid, creator.handle = member, handle
			}
			binding := func() (originalMemberRootBinding, error) {
				return originalMemberRootBinding{job: job, original: creator, startedAt: "fixture"}, nil
			}
			source, err := installOriginalMemberSource(job, binding)
			if err != nil {
				t.Fatal(err)
			}
			accounts, waits, closes := 0, 0, 0
			pids := []uint32{member, root}
			job.terminationOps = &jobTerminationOps{
				accounting: func(*Job) (jobObjectBasicAccountingInformation, error) {
					accounts++
					if accounts == 2 && !tc.stillListed {
						pids = []uint32{root}
						if tc.rootGone {
							pids = []uint32{23}
						}
						if tc.postErr != nil {
							return jobObjectBasicAccountingInformation{}, tc.postErr
						}
					}
					return jobObjectBasicAccountingInformation{TotalProcesses: 2, ActiveProcesses: uint32(len(pids))}, nil
				},
				listMembers: func(*Job) (jobProcessIDList, error) {
					if accounts == 2 && tc.listErr != nil {
						return jobProcessIDList{}, tc.listErr
					}
					return jobProcessIDList{Assigned: uint32(len(pids)), PIDs: pids}, nil
				},
				openProcess: func(pid uint32) (windows.Handle, error) {
					if pid != member || tc.borrowed {
						t.Fatal("opened a foreign or borrowed member")
					}
					return handle, nil
				},
				wait: func(h windows.Handle) (uint32, error) {
					if h != handle {
						t.Fatal("waited on a different handle")
					}
					waits++
					if tc.cancel {
						cancel()
					}
					return tc.wait, tc.waitErr
				},
				closeProcess: func(h windows.Handle) error {
					if h != handle || tc.borrowed {
						t.Fatal("closed a foreign or borrowed handle")
					}
					closes++
					return tc.closeErr
				},
			}
			source.acquire = func(ctx context.Context, o *OriginalJobMemberObservation) error {
				return acquireOriginalJobMemberHandles(ctx, binding, o,
					func(_ context.Context, _ originalMemberRootBinding, pid uint32, h windows.Handle) (OriginalJobMemberRowV1, error) {
						if pid != member || h != handle {
							t.Fatal("unexpected member read")
						}
						if tc.cancelRead {
							cancel()
						}
						return OriginalJobMemberRowV1{}, readErr
					})
			}
			observation, err := source.ObserveOriginalMembers(ctx)
			if err == nil || observation == nil || observation.Snapshot().Complete {
				t.Fatal("identity failure must never qualify the sampled member")
			}
			proof := observation.ClosedMembershipChange(source)
			if (proof != nil) != tc.retry || proof != nil && proof.Validate(source) != nil {
				t.Fatalf("incorrect membership-change receipt after identity error: %v", err)
			}
			if (waits == 1) != tc.wantWait || waits > 1 || closes > 1 || (closes == 1) == tc.borrowed {
				t.Fatalf("waits=%d closes=%d", waits, closes)
			}
			if tc.retry && (accounts != 2 || observation.Snapshot().PostActive != 1) {
				t.Fatal("member exit was not confirmed by the original Job")
			}
			if !errors.Is(err, readErr) {
				t.Errorf("lost original identity refusal: %v", err)
			}
			for _, cause := range []error{tc.waitErr, tc.postErr, tc.listErr, tc.closeErr, ctx.Err()} {
				if cause != nil && !errors.Is(err, cause) {
					t.Errorf("lost independent failure %v: %v", cause, err)
				}
			}
		})
	}
}
