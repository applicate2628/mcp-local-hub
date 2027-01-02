//go:build windows

package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"golang.org/x/sys/windows"
)

type originalMemberRootBinding struct {
	job       *Job
	original  containedJobOriginal
	startedAt string
}
type originalMemberHeld struct {
	handle   windows.Handle
	row      OriginalJobMemberRowV1
	borrowed bool
}

type originalJobMemberImageState string

const (
	originalJobMemberImageUnknown originalJobMemberImageState = "unknown"
	originalJobMemberImageLive    originalJobMemberImageState = "live"
	originalJobMemberImageExited  originalJobMemberImageState = "exited"
)

type originalJobMemberImageRefusal struct {
	state originalJobMemberImageState
	cause error
}

func (e *originalJobMemberImageRefusal) Error() string {
	return fmt.Sprintf("same held original Job member status %s after image access denied: %v", e.state, e.cause)
}

func (e *originalJobMemberImageRefusal) Unwrap() error { return e.cause }

// OriginalJobMemberImageFailure reports the process role and any recorded
// same-handle wait state from one unambiguous image failure. Empty values
// mean the corresponding evidence is unavailable. It performs no native read.
func OriginalJobMemberImageFailure(err error, originalRootPID int) (role, heldState string) {
	var image *pidObservationError
	ambiguous := false
	var visit func(error, originalJobMemberImageState)
	visit = func(err error, state originalJobMemberImageState) {
		if ambiguous {
			return
		}
		switch failure := err.(type) {
		case *originalJobMemberImageRefusal:
			if failure != nil {
				visit(failure.cause, failure.state)
			}
		case *pidObservationError:
			if failure == nil {
				return
			}
			if failure.stage == pidObservationImage {
				ambiguous = image != nil
				image, heldState = failure, string(state)
			}
			visit(failure.Unwrap(), state)
		case interface{ Unwrap() []error }:
			for _, cause := range failure.Unwrap() {
				visit(cause, state)
			}
		case interface{ Unwrap() error }:
			visit(failure.Unwrap(), state)
		}
	}
	visit(err, "")
	if ambiguous || image == nil {
		return "", ""
	}
	if originalRootPID <= 0 || image.imagePID <= 0 {
		return "", heldState
	}
	if image.imagePID == originalRootPID {
		return "root", heldState
	}
	return "non-root", heldState
}

func classifyOriginalJobMemberImageRefusal(ctx context.Context, pid uint32, held *originalMemberHeld, wait func(windows.Handle) (uint32, error), cause error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Join(cause, ctxErr)
	}
	if held == nil || held.borrowed || held.handle == 0 || held.handle == windows.InvalidHandle || pid == 0 || wait == nil {
		return cause
	}
	// The first held identity read wraps the typed observation once. Identity
	// verification returns it directly. A joined failure has no such identity.
	image, ok := cause.(*pidObservationError)
	if !ok {
		image, ok = errors.Unwrap(cause).(*pidObservationError)
	}
	if !ok || image == nil || image.imagePID != int(pid) || image.stage != pidObservationImage || !image.hasCode || image.code != uint32(windows.ERROR_ACCESS_DENIED) {
		return cause
	}
	status, waitErr := wait(held.handle)
	state := originalJobMemberImageUnknown
	if ctxErr := ctx.Err(); waitErr != nil || ctxErr != nil {
		cause = errors.Join(cause, waitErr, ctxErr)
	} else {
		switch status {
		case uint32(windows.WAIT_TIMEOUT):
			state = originalJobMemberImageLive
		case windows.WAIT_OBJECT_0:
			state = originalJobMemberImageExited
		}
	}
	return &originalJobMemberImageRefusal{state: state, cause: cause}
}

func installOriginalMemberSource(job *Job, binding func() (originalMemberRootBinding, error)) (*originalMemberSource, error) {
	if job == nil || binding == nil {
		return nil, errors.New("original creator/Job binding required")
	}
	if job.memberCustody != nil {
		return nil, errors.New("original Job custody already registered")
	}
	g := newOriginalMemberCustody()
	source := &originalMemberSource{gate: g}
	g.source = source
	job.memberCustody = g
	source.available = func() error {
		root, err := binding()
		if err != nil {
			return err
		}
		if root.job != job || job.handle == 0 || !root.original.atCreate || root.original.job != job || root.original.handle == 0 || root.original.handle == windows.InvalidHandle || root.original.pid == 0 || root.startedAt == "" {
			return errors.New("original member source is partial, released or unbound")
		}
		return nil
	}
	source.acquire = func(ctx context.Context, o *OriginalJobMemberObservation) error {
		return acquireOriginalJobMemberHandles(ctx, binding, o, readOriginalJobMember)
	}
	source.revalidate = func(ctx context.Context, o *OriginalJobMemberObservation, pid uint32) error {
		return revalidateOriginalJobMemberHandles(ctx, binding, o, pid, readOriginalJobMember)
	}
	return source, nil
}

func originalSourceAvailable(ctx context.Context, source *originalMemberSource) (OriginalJobMemberSource, error) {
	if err := creatorClosureContext(ctx); err != nil {
		return nil, err
	}
	if source == nil || source.gate == nil {
		return nil, errors.New("original source unbound")
	}
	exit, err := source.gate.enterQuery(nil)
	if err != nil {
		return nil, err
	}
	defer exit()
	if source.available == nil {
		return nil, errors.New("original source availability binding missing")
	}
	if err := source.available(); err != nil {
		return nil, err
	}
	return source, ctx.Err()
}

func originalMemberAccountingAndList(ctx context.Context, root originalMemberRootBinding) (jobObjectBasicAccountingInformation, jobProcessIDList, error) {
	if err := creatorClosureContext(ctx); err != nil {
		return jobObjectBasicAccountingInformation{}, jobProcessIDList{}, err
	}
	if root.job == nil || root.job.handle == 0 || !root.original.atCreate || root.original.job != root.job || root.original.handle == 0 || root.original.pid == 0 || root.startedAt == "" {
		return jobObjectBasicAccountingInformation{}, jobProcessIDList{}, errors.New("original member creation binding unavailable")
	}
	ops := root.job.terminationOperations()
	accounting, err := ops.accounting(root.job)
	if err != nil {
		return accounting, jobProcessIDList{}, err
	}
	list, err := ops.listMembers(root.job)
	if err != nil {
		return accounting, list, err
	}
	if accounting.ActiveProcesses == 0 || list.Assigned != accounting.ActiveProcesses || uint32(len(list.PIDs)) != accounting.ActiveProcesses {
		return accounting, list, errors.New("original live Job membership is incomplete or empty")
	}
	sort.Slice(list.PIDs, func(i, j int) bool { return list.PIDs[i] < list.PIDs[j] })
	for i, pid := range list.PIDs {
		if pid == 0 || (i > 0 && list.PIDs[i-1] == pid) {
			return accounting, list, errors.New("original Job membership has zero/duplicate PID")
		}
	}
	return accounting, list, ctx.Err()
}

func readOriginalJobMember(ctx context.Context, root originalMemberRootBinding, pid uint32, handle windows.Handle) (OriginalJobMemberRowV1, error) {
	row := OriginalJobMemberRowV1{PID: pid}
	ops := root.job.terminationOperations()
	held := &heldPIDObservation{heldPIDJobObservation: &heldPIDJobObservation{pid: int(pid), handle: handle, identity: identityFromHandle, verify: verifyHandleIdentity}, ownerSID: processHandleOwnerUserSID}
	// Adapt the existing one-argument Job wait operation to the SAME held read.
	held.wait = func(h windows.Handle, _ uint32) (uint32, error) { return ops.wait(h) }
	native := &PublisherIncarnation{native: PublisherNativeIncarnationV1{PID: pid}}
	wait, err := readHeldPublisherIncarnation(ctx, native, held, publisherCaptureNativeOperations(), false)
	if err != nil {
		return row, err
	}
	member, err := ops.isMember(handle, root.job)
	if err != nil {
		return row, err
	}
	row.NativeBirthFILETIME = native.native.NativeBirthFILETIME
	row.ImagePathSHA256 = native.native.NativeImagePathSHA256
	row.PrincipalSIDSHA256 = native.native.PrincipalSIDSHA256
	row.MembershipDefined = true
	row.IsMember = member
	row.LiveDefined = wait != nil
	row.Live = wait != nil && *wait == uint32(windows.WAIT_TIMEOUT)
	if !row.IsMember || !row.Live {
		return row, errors.New("held original member is not live in its original Job")
	}
	if pid == root.original.pid {
		identity, err := held.Identity()
		if err != nil {
			return row, err
		}
		if identity.StartedAt.UTC().Format(time.RFC3339Nano) != root.startedAt {
			return row, errors.New("borrowed original creator birth differs")
		}
	}
	return row, ctx.Err()
}

func acquireOriginalJobMemberHandles(ctx context.Context, binding func() (originalMemberRootBinding, error), o *OriginalJobMemberObservation,
	read func(context.Context, originalMemberRootBinding, uint32, windows.Handle) (OriginalJobMemberRowV1, error),
) error {
	root, err := binding()
	if err != nil {
		return err
	}
	pre, list, err := originalMemberAccountingAndList(ctx, root)
	if err != nil {
		return err
	}
	o.view.PreTotal = pre.TotalProcesses
	o.view.PreActive = pre.ActiveProcesses
	var departed uint32
	var identityErr error
	ops := root.job.terminationOperations()
	for _, pid := range list.PIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		borrowed := pid == root.original.pid
		handle := root.original.handle
		if !borrowed {
			handle, err = ops.openProcess(pid)
			if err != nil {
				return err
			}
			if handle == 0 || handle == windows.InvalidHandle {
				return errors.New("successful member query has no original handle")
			}
		}
		held := &originalMemberHeld{handle: handle, borrowed: borrowed}
		r := &originalMemberResource{view: OriginalJobMemberResourceV1{PID: pid, BorrowedOriginal: borrowed, Acquired: true}, native: held}
		if !borrowed {
			owned := handle
			r.close = func() error { return ops.closeProcess(owned) }
		}
		o.resources = append(o.resources, r)
		row, err := read(ctx, root, pid, handle)
		if err != nil {
			err = classifyOriginalJobMemberImageRefusal(ctx, pid, held, ops.wait, err)
			refusal, ok := err.(*originalJobMemberImageRefusal)
			if !ok || refusal.state != originalJobMemberImageExited {
				return err
			}
			departed, identityErr = pid, err
			break
		}
		held.row = row
		o.view.Rows = append(o.view.Rows, row)
		o.view.Resources = append(o.view.Resources, r.view)
	}
	post, after, err := originalMemberAccountingAndList(ctx, root)
	if err != nil {
		if identityErr != nil {
			return errors.Join(identityErr, err)
		}
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Join(identityErr, ctxErr)
	}
	// Only a changed original Job with the signaled member gone may
	// reach ClosedMembershipChange after all acquired handles close.
	if identityErr != nil && (slices.Contains(after.PIDs, departed) || !slices.Contains(after.PIDs, root.original.pid)) {
		return identityErr
	}
	o.view.PostTotal = post.TotalProcesses
	o.view.PostActive = post.ActiveProcesses
	if pre.TotalProcesses != post.TotalProcesses || pre.ActiveProcesses != post.ActiveProcesses || !sameOriginalMemberPIDs(list.PIDs, after.PIDs) {
		prePIDs, _ := json.Marshal(list.PIDs)
		postPIDs, _ := json.Marshal(after.PIDs)
		o.view.PreMemberPIDsSHA256 = sidFormatObservationDigest(prePIDs)
		o.view.PostMemberPIDsSHA256 = sidFormatObservationDigest(postPIDs)
		o.departedImageErr = identityErr
		return errOriginalJobMemberSetChanged
	}
	o.view.OriginalCreationSHA256 = sidFormatObservationDigest([]byte(fmt.Sprintf("original-creation-v1|%d|%s", root.original.pid, root.startedAt)))
	o.view.OriginalJobSHA256 = sidFormatObservationDigest([]byte(fmt.Sprintf("original-job-custody-v1|%s|%x", o.view.OriginalCreationSHA256, root.job.handle)))
	raw, _ := json.Marshal(o.view.Rows)
	o.view.MembershipSHA256 = sidFormatObservationDigest(raw)
	return ctx.Err()
}

func sameOriginalMemberPIDs(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func revalidateOriginalJobMemberHandles(ctx context.Context, binding func() (originalMemberRootBinding, error), o *OriginalJobMemberObservation, pid uint32,
	read func(context.Context, originalMemberRootBinding, uint32, windows.Handle) (OriginalJobMemberRowV1, error),
) error {
	root, err := binding()
	if err != nil {
		return err
	}
	before, list, err := originalMemberAccountingAndList(ctx, root)
	if err != nil {
		return err
	}
	if before.TotalProcesses != o.view.PreTotal || before.ActiveProcesses != o.view.PreActive || len(list.PIDs) != len(o.resources) {
		return errors.New("original Job accounting changed")
	}
	matched := pid == 0
	ops := root.job.terminationOperations()
	for i, r := range o.resources {
		if list.PIDs[i] != r.view.PID {
			return errors.New("original Job member set changed")
		}
		held, ok := r.native.(*originalMemberHeld)
		if !ok || held.handle == 0 {
			return errors.New("original held member binding missing")
		}
		row, err := read(ctx, root, r.view.PID, held.handle)
		if err != nil {
			return classifyOriginalJobMemberImageRefusal(ctx, r.view.PID, held, ops.wait, err)
		}
		if row != held.row {
			return errors.New("same held original member identity changed")
		}
		if row.PID == pid {
			matched = true
		}
	}
	post, after, err := originalMemberAccountingAndList(ctx, root)
	if err != nil {
		return err
	}
	if before.TotalProcesses != post.TotalProcesses || before.ActiveProcesses != post.ActiveProcesses || !sameOriginalMemberPIDs(list.PIDs, after.PIDs) {
		return errors.New("original membership changed during revalidation")
	}
	if !matched {
		return errors.New("TCP owner is not a retained live original member")
	}
	return ctx.Err()
}
