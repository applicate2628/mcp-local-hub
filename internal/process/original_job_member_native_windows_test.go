//go:build windows

package process

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	nativeJobMemberImageOptIn = "MCPHUB_TEST_NATIVE_JOB_IMAGE"
	nativeJobMemberImageChild = "--original-job-member-native-image"
	nativeJobMemberImageReady = "native-job-member-entered.json"
	nativeJobMemberImageWait  = 5 * time.Second
)

type nativeJobImageEntered struct {
	PID int `json:"pid"`
}

func TestOriginalJobMemberNativeImageHelper(t *testing.T) {
	if os.Getenv(nativeJobMemberImageOptIn) != "1" || !slices.Equal(os.Args[1:], []string{"-test.run=^TestOriginalJobMemberNativeImageHelper$", "--", nativeJobMemberImageChild}) {
		return
	}
	if err := publishJobFixtureJSON(nativeJobMemberImageReady, nativeJobImageEntered{PID: os.Getpid()}, false); err != nil {
		t.Fatal("could not publish native member entry")
	}
	var b [1]byte
	if count, err := os.Stdin.Read(b[:]); count != 0 || err != io.EOF {
		t.Fatal("the native member exit gate did not deliver EOF")
	}
}

func TestOriginalJobMemberNativeImageAfterExit(t *testing.T) {
	if os.Getenv(nativeJobMemberImageOptIn) != "1" {
		t.Skip("set MCPHUB_TEST_NATIVE_JOB_IMAGE=1 for a private Windows Job with two test children")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("test executable is unavailable")
	}
	job, err := NewKillOnCloseJob()
	if err != nil {
		t.Fatal("private native Job creation failed")
	}
	t.Cleanup(func() {
		if err := job.Close(); err != nil {
			t.Error("private native Job close failed")
		}
	})
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal("private native fixture output is unavailable")
	}
	t.Cleanup(func() { _ = output.Close() })
	rootDir, memberDir := t.TempDir(), t.TempDir()
	command := func(workspace string) *exec.Cmd {
		cmd := exec.Command(exe, "-test.run=^TestOriginalJobMemberNativeImageHelper$", "--", nativeJobMemberImageChild)
		cmd.Dir = workspace
		return cmd
	}

	rootInput, exitRoot := nativeJobMemberImageGate(t)
	rootOwner, startErr := StartWithJobFilesOriginal(job, command(rootDir), rootInput, output, output)
	if rootOwner == nil {
		t.Fatal("private native root creation lost its owner")
	}
	settleRoot := sync.OnceValue(func() error { return settleNativeJobImageRoot(job, rootOwner, exitRoot) })
	t.Cleanup(func() {
		if err := settleRoot(); err != nil {
			t.Error("original native root or Job settlement failed")
		}
	})
	if startErr != nil || !rootOwner.Created() {
		t.Fatal("private native root did not start in its original Job")
	}
	root, err := rootOwner.Identity()
	if err != nil || !root.Known {
		t.Fatal("private native root identity is unavailable")
	}
	member, exitMember, closeMember := startNativeJobImageMember(t, job, command(memberDir), output)
	if member.pid == uint32(root.PID) {
		t.Fatal("independently gated member is the original root")
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(member.handle, &created, &exited, &kernel, &user); err != nil || created == (windows.Filetime{}) {
		t.Fatal("native member birth could not be read from its creation handle")
	}
	memberBirth := uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
	enteredDeadline := time.Now().Add(nativeJobMemberImageWait)
	requireNativeJobImageEntered(t, "root", rootDir, root.PID, rootOwner.child.(*windowsContainedChild).process, enteredDeadline)
	requireNativeJobImageEntered(t, "member", memberDir, int(member.pid), member.handle, enteredDeadline)

	ctx, cancel := context.WithTimeout(t.Context(), nativeJobMemberImageWait)
	defer cancel()
	source, err := rootOwner.OriginalMemberSource(ctx)
	if err != nil {
		t.Fatal("original native member source is unavailable")
	}
	members, err := source.ObserveOriginalMembers(ctx)
	closeObservation := sync.OnceValue(func() bool {
		if members == nil {
			return false
		}
		proof, err := members.CloseObserved()
		return err == nil && proof != nil && proof.Validate(source) == nil
	})
	if members != nil {
		t.Cleanup(func() {
			if !closeObservation() {
				t.Error("original member query handles did not settle")
			}
		})
	}
	if err != nil || members == nil || !members.Snapshot().Complete {
		stage, code, hasCode := PIDHandleObservationFailure(err)
		view := members.Snapshot()
		primaryErr := err
		if members != nil && members.primaryErr != nil {
			primaryErr = members.primaryErr
		}
		var win32 windows.Errno
		win32Known := errors.As(primaryErr, &win32)
		t.Fatalf("live original Job member capture failed (category=%s native stage=%q code known=%t code=%d Win32 known=%t Win32 code=%d observation=%t active=%d/%d total=%d/%d rows=%d cleanup errors=%d)",
			nativeJobImageCaptureCategory(primaryErr), stage, hasCode, code, win32Known, win32, members != nil,
			view.PreActive, view.PostActive, view.PreTotal, view.PostTotal, len(view.Rows), len(view.CleanupErrors))
	}
	probeExitedNativeJobMember(t, ctx, rootOwner, root, member.pid, memberBirth, exe, exitMember, members)
	if !closeObservation() {
		t.Fatal("original member observation did not prove its exact query handles closed")
	}
	if err := closeMember(); err != nil {
		t.Fatal("native member original handles did not close")
	}
	if err := settleRoot(); err != nil || job.Handle() != 0 {
		t.Fatal("original native Job did not settle and close")
	}
}

func requireNativeJobImageEntered(t *testing.T, role, directory string, pid int, handle windows.Handle, deadline time.Time) {
	t.Helper()
	var entered nativeJobImageEntered
	if _, err := awaitJobFixtureJSON(filepath.Join(directory, nativeJobMemberImageReady), &entered, deadline); err != nil {
		t.Fatalf("native %s helper did not publish its entry receipt (timed out=%t)", role, errors.Is(err, context.DeadlineExceeded))
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if entered.PID != pid || err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("native %s entry did not bind to a live creator (matches=%t wait succeeded=%t live=%t)",
			role, entered.PID == pid, err == nil, err == nil && state == uint32(windows.WAIT_TIMEOUT))
	}
}

func nativeJobImageCaptureCategory(err error) string {
	switch {
	case err == nil:
		return "missing or incomplete observation"
	case errors.Is(err, errOriginalJobMemberSetChanged):
		return "cohort changed"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, ErrOriginalMemberObservationBusy):
		return "custody busy"
	}
	switch err.Error() {
	case "original live Job membership is incomplete or empty":
		return "incomplete or empty census"
	case "original Job membership has zero/duplicate PID":
		return "invalid census"
	case "held original member is not live in its original Job":
		return "held member not live in original Job"
	case "borrowed original creator birth differs":
		return "creator birth mismatch"
	default:
		return "other capture failure"
	}
}

func startNativeJobImageMember(t *testing.T, job *Job, cmd *exec.Cmd, output *os.File) (containedJobOriginal, func() error, func() error) {
	t.Helper()
	input, exitMember := nativeJobMemberImageGate(t)
	member := containedJobOriginal{job: job, atCreate: true}
	closeMember := sync.OnceValue(func() error {
		gateErr := exitMember()
		var waitErr, handleErr, wrapperErr error
		if member.handle != 0 {
			waitErr = waitNativeJobImageExit(member.handle)
			if waitErr != nil {
				waitErr = errors.Join(waitErr, job.Close(), waitNativeJobImageExit(member.handle))
			}
			handleErr = windows.CloseHandle(member.handle)
		}
		if cmd.Process != nil {
			wrapperErr = cmd.Process.Release()
		}
		return errors.Join(gateErr, waitErr, handleErr, wrapperErr)
	})
	t.Cleanup(func() {
		if err := closeMember(); err != nil {
			t.Error("native member exit or handle close failed")
		}
	})
	_, err := startWithJobFilesObserved(job, cmd, input, output, output, &startWithJobObserverOptions{
		retainOriginal: func(handle windows.Handle, pid uint32) error {
			member.handle, member.pid = handle, pid
			return nil
		},
	})
	if err != nil || member.handle == 0 || member.pid == 0 {
		t.Fatal("independently gated native member did not retain its exact creation handle")
	}
	return member, exitMember, closeMember
}

func probeExitedNativeJobMember(t *testing.T, ctx context.Context, owner *AtCreateJobProcess, root ContainedRootIdentity, pid uint32, birth uint64, exe string, exitMember func() error, members *OriginalJobMemberObservation) {
	t.Helper()
	leave, err := members.source.gate.enterQuery(members)
	if err != nil {
		t.Fatal("original member query custody is unavailable")
	}
	defer leave()
	var held *originalMemberHeld
	var rootLive bool
	for _, resource := range members.resources {
		row := resource.native.(*originalMemberHeld)
		live := row.row.LiveDefined && row.row.Live && row.row.MembershipDefined && row.row.IsMember
		if resource.view.PID == uint32(root.PID) {
			rootLive = row.borrowed && live && row.row.NativeBirthFILETIME == root.NativeBirthFILETIME
		}
		if resource.view.PID == pid && !row.borrowed && live && row.row.NativeBirthFILETIME == birth && row.row.ImagePathSHA256 != "" {
			held = row
		}
	}
	if !rootLive || held == nil || held.handle == 0 {
		t.Fatal("normal capture did not prove the live original root and exact live member")
	}
	if err := exitMember(); err != nil || waitNativeJobImageExit(held.handle) != nil {
		t.Fatal("the exact member did not exit before the single post-exit image observation")
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(held.handle, &exitCode); err != nil || exitCode != 0 {
		t.Fatal("the exact member did not report a clean gated exit")
	}
	identity, imageErr := identityFromHandle(int(pid), held.handle)
	stage, code, hasCode := PIDHandleObservationFailure(imageErr)
	child := owner.child.(*windowsContainedChild)
	job := child.job
	var refusal *originalJobMemberImageRefusal
	classified := classifyOriginalJobMemberImageRefusal(ctx, pid, held, job.terminationOperations().wait, imageErr)
	if stage == string(pidObservationImage) && hasCode && code == uint32(windows.ERROR_ACCESS_DENIED) {
		if !errors.As(classified, &refusal) || refusal.state != originalJobMemberImageExited || !errors.Is(classified, imageErr) {
			t.Fatal("native image denial lost its exact exited classification or original cause")
		}
	} else if classified != imageErr {
		t.Fatal("native image classifier changed a result outside its exact refusal case")
	}
	if imageErr == nil {
		filetime := windows.Filetime{HighDateTime: uint32(birth >> 32), LowDateTime: uint32(birth)}
		if !identity.CreationTime.Equal(time.Unix(0, filetime.Nanoseconds())) || !executablePathMatches(identity.ExecutablePath, exe) {
			t.Fatal("post-exit image success did not return the exact original member identity")
		}
	}
	binding := originalMemberRootBinding{job: job, original: child.original, startedAt: root.StartedAt}
	_, after, sampleErr := originalMemberAccountingAndList(ctx, binding)
	t.Logf("native image after confirmed exit (success=%t stage=%q code known=%t code=%d exited denial=%t Job sample complete=%t root present=%t member present=%t)",
		imageErr == nil, stage, hasCode, code, refusal != nil, sampleErr == nil,
		sampleErr == nil && slices.Contains(after.PIDs, uint32(root.PID)), sampleErr == nil && slices.Contains(after.PIDs, pid))
}

func settleNativeJobImageRoot(job *Job, owner *AtCreateJobProcess, exitRoot func() error) error {
	gateErr := exitRoot()
	child := owner.child.(*windowsContainedChild)
	if child.process != 0 {
		if waitErr := waitNativeJobImageExit(child.process); waitErr != nil {
			gateErr = errors.Join(gateErr, waitErr, job.Close())
			if err := waitNativeJobImageExit(child.process); err != nil {
				return errors.Join(gateErr, err)
			}
		}
		root := owner.WaitOriginal()
		if !root.Known || root.ExitCode != 0 || root.Error != nil {
			gateErr = errors.Join(gateErr, errors.New("fixture root did not report its clean exit"))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeJobMemberImageWait)
	defer cancel()
	_, observeErr := owner.ObserveOriginal(ctx, true)
	settlement, closeErr := owner.ReleaseOriginal()
	if !settlement.Complete() {
		return errors.Join(gateErr, observeErr, closeErr, errors.New("original Job settlement incomplete"))
	}
	return gateErr
}

func nativeJobMemberImageGate(t *testing.T) (*os.File, func() error) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal("could not create an independent native exit gate")
	}
	closeGate := sync.OnceValue(write.Close)
	t.Cleanup(func() { _ = read.Close(); _ = closeGate() })
	return read, closeGate
}

func waitNativeJobImageExit(handle windows.Handle) error {
	result, err := windows.WaitForSingleObject(handle, uint32(nativeJobMemberImageWait.Milliseconds()))
	if err != nil || result != uint32(windows.WAIT_OBJECT_0) {
		return errors.New("the exact native process did not signal within the fixture deadline")
	}
	return nil
}
