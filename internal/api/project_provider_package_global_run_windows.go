//go:build windows

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/process"
)

// One invocation owns its original private files and process result. No raw
// output, environment, or path is included in its formatted representation.
type globalProjectProviderRun struct {
	recorder                       *stateFileReadBuilder
	resolution                     *StateDirResolutionObservation
	resolutionAttempted            bool
	parentPolicy                   *ConfigParentPolicyObservation
	parentPolicyAttempted          bool
	root                           windows.Handle
	id                             string
	args                           []string
	nativeArgs                     []string
	nodeGuard                      *projectProviderNodeGuard
	nodeVerified                   bool
	environment                    []string
	stdout, stderr                 *os.File
	stdoutHandle, stderrHandle     windows.Handle
	stdin                          *os.File
	stdinCloseAttempted            bool
	stdinCloseErr                  error
	result                         process.ForegroundResult
	executeAttempted               bool
	outputAttempted                bool
	stdoutData, stderrData         []byte
	stdoutSHA, stderrSHA           string
	stdoutIdentity, stderrIdentity string
	stdoutErr, stderrErr           error
	outputErr                      error
	runErr                         error
	settlement                     *StateFileReadObservation
	deleteAttempted                bool
	deleteErr                      error
	dispositionVerified            bool
	preserveAttempted              bool
	preserveErr                    error
	preserved                      bool
	// Per-invocation injection seams are nil in production.
	syncFile func(*os.File) error
	readFile func(*os.File, []byte) (int, error)
}

type globalNPMFileBasicInformation struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
}

func (*globalProjectProviderRun) String() string               { return "<private npm invocation>" }
func (r *globalProjectProviderRun) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, r.String()) }

func (run *globalProjectProviderRun) prepare(ctx context.Context) (retErr error) {
	if run == nil {
		return errors.New("PROJECT_PROVIDER_PROCESS_OWNER_UNAVAILABLE")
	}
	defer func() { run.runErr = retErr }()
	if ctx == nil || ctx.Err() != nil {
		return errors.New("PROJECT_PROVIDER_CONTEXT_UNAVAILABLE")
	}
	run.resolutionAttempted = true
	root, resolution, err := ResolveDaemonStateDirObserved(ctx)
	run.resolution = resolution
	if err != nil || resolution == nil {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_STATE_ROOT_UNAVAILABLE"))
	}
	if err = resolution.Validate(ctx, root); err != nil {
		return err
	}
	run.parentPolicyAttempted = true
	exists, policy, err := SecureConfigLockParentPolicyObserved(ctx, root, true)
	run.parentPolicy = policy
	if err != nil || policy == nil || !exists {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_TEMP_ROOT_UNAVAILABLE"))
	}
	if err = policy.Validate(ctx, root, true); err != nil {
		return err
	}
	// Resource settlement survives request cancellation; forward acquisitions
	// still check the original operation context at each step below.
	if err = run.openCaptureRoot(ctx, root); err != nil {
		return err
	}
	identity, err := serenaTreeHandleIdentity(run.root, nil)
	if err != nil || !namespaceIdentityMatches(identity, policy.Snapshot().FinalIdentity) {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_TEMP_ROOT_CHANGED"))
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return run.createFiles(ctx, root)
}

func (run *globalProjectProviderRun) openCaptureRoot(ctx context.Context, root string) error {
	const slot = "npm-temp-root"
	run.recorder = newStateFileReadBuilder(context.WithoutCancel(ctx), root, 0)
	run.recorder.prearmResource(slot)
	handle, err := ntOpenStateReadRootMode(root, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_DATA|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return err
	}
	run.root = handle
	run.recorder.acquire(slot, func() error { return windows.CloseHandle(handle) })
	return nil
}

// createFiles operates only below the already-retained original root. The
// production caller has qualified that root; native fixtures may supply an
// actual isolated root handle without touching the live state directory.
func (run *globalProjectProviderRun) createFiles(ctx context.Context, root string) (retErr error) {
	if run == nil || ctx == nil || run.root == 0 || run.recorder == nil || !filepath.IsAbs(root) {
		return errors.New("PROJECT_PROVIDER_TEMP_ROOT_UNAVAILABLE")
	}
	sd, release, err := buildAllowlistSDObserved(run.recorder, "npm-temp-descriptor")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, release()) }()
	id, err := generateHexToken()
	if err != nil {
		return err
	}
	run.id = id
	create := func(role string) (*os.File, windows.Handle, error) {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		slot := "npm-temp-" + role
		name := ".mcphub-npm-" + id + "-" + role
		h, createErr := ntCreateRelativeWithShareAccessObserved(run.root, name, windows.FILE_READ_DATA|windows.FILE_WRITE_DATA|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.DELETE|windows.SYNCHRONIZE, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, sd, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, run.recorder, slot)
		if createErr != nil {
			return nil, 0, createErr
		}
		file := os.NewFile(uintptr(h), filepath.Join(root, name))
		if file == nil {
			return nil, h, errors.New("PROJECT_PROVIDER_TEMP_HANDLE_UNAVAILABLE")
		}
		run.recorder.resource(slot).close = file.Close
		identity, identityErr := serenaTreeHandleIdentity(h, nil)
		if identityErr != nil || identity.Directory || identity.Links != 1 {
			return file, h, errors.Join(identityErr, errors.New("PROJECT_PROVIDER_TEMP_FILE_INVALID"))
		}
		if err := verifyWindowsDACLFromHandleMaskedObserved(h, windowsDACLSignificantBits, run.recorder, slot+"-dacl"); err != nil {
			return file, h, err
		}
		return file, h, nil
	}
	run.stdout, run.stdoutHandle, err = create("stdout")
	if err != nil {
		return err
	}
	run.stderr, run.stderrHandle, err = create("stderr")
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (r *globalProjectProviderRun) execute(ctx context.Context, executable, cwd string, args ...string) error {
	if r == nil {
		return errors.New("PROJECT_PROVIDER_PROCESS_INPUT_INVALID")
	}
	defer func() { r.environment = nil }()
	if r.nodeGuard != nil {
		if executable != "" {
			r.runErr = errProjectProviderNodeInput
			return r.runErr
		}
		if r.runErr = r.nodeGuard.verify(ctx); r.runErr != nil {
			return r.runErr
		}
		executable = r.nodeGuard.invocation.node.physical.path
		args = r.nodeGuard.invocation.commandArgs(args)
	}
	if r.stdout == nil || r.stderr == nil || !filepath.IsAbs(executable) || !filepath.IsAbs(cwd) {
		return errors.New("PROJECT_PROVIDER_PROCESS_INPUT_INVALID")
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	r.stdin = stdin
	cmd := exec.Command(executable, args...)
	r.nativeArgs = append([]string(nil), cmd.Args...)
	cmd.Dir = cwd
	if r.environment != nil {
		cmd.Env = append([]string(nil), r.environment...)
	}
	process.NoConsole(cmd)
	r.executeAttempted = true
	if r.nodeGuard == nil {
		r.result, err = process.RunForeground(ctx, cmd, stdin, r.stdout, r.stderr)
	} else {
		admission := &projectProviderNodeCreateAdmission{ctx: ctx, guard: r.nodeGuard}
		r.result, err = process.RunForegroundAdmitted(ctx, cmd, stdin, r.stdout, r.stderr, admission)
		if err == nil && !admission.verified {
			err = errProjectProviderNodeInput
		}
		if r.result.Settlement.Complete() {
			err = errors.Join(err, r.nodeGuard.verify(ctx))
		}
		r.nodeVerified = admission.verified && err == nil
	}
	r.stdinCloseAttempted = true
	r.stdinCloseErr = stdin.Close()
	if r.stdinCloseErr == nil {
		r.stdin = nil
	}
	r.runErr = errors.Join(err, r.stdinCloseErr)
	return r.runErr
}

// Read each same original handle only after its writers are settled. Keep each
// acquired outcome even if the sibling read fails; no output is formatted.
func (r *globalProjectProviderRun) receiveOutputs(ctx context.Context) error {
	if r == nil || ctx == nil || (r.executeAttempted && r.result.Original != nil && !r.result.Settlement.Complete() && !r.result.Native.NoChildKnown && !(r.result.Root.Known && r.result.Native.MembersExited)) {
		return errors.New("PROJECT_PROVIDER_STREAMS_UNSETTLED")
	}
	if r.preserveAttempted || r.deleteAttempted {
		return r.outputErr
	}
	read := func(file *os.File, handle windows.Handle) ([]byte, string, error) {
		if file == nil || handle == 0 {
			return nil, "", errors.New("PROJECT_PROVIDER_STREAM_UNAVAILABLE")
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		syncFile := r.syncFile
		if syncFile == nil {
			syncFile = (*os.File).Sync
		}
		if err := syncFile(file); err != nil {
			return nil, "", err
		}
		before, err := serenaTreeHandleIdentity(handle, nil)
		if err != nil || before.Directory {
			return nil, "", errors.Join(err, errors.New("PROJECT_PROVIDER_STREAM_IDENTITY_INVALID"))
		}
		var basicBefore globalNPMFileBasicInformation
		if err = windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basicBefore)), uint32(unsafe.Sizeof(basicBefore))); err != nil {
			return nil, "", err
		}
		if _, err = file.Seek(0, io.SeekStart); err != nil {
			return nil, "", err
		}
		var collected bytes.Buffer
		buffer := make([]byte, 32*1024)
		for err == nil {
			if err = ctx.Err(); err != nil {
				break
			}
			readFile := r.readFile
			if readFile == nil {
				readFile = (*os.File).Read
			}
			n, readErr := readFile(file, buffer)
			if n > 0 {
				_, _ = collected.Write(buffer[:n])
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			if n == 0 && readErr == nil {
				err = io.ErrNoProgress
				break
			}
			err = readErr
		}
		data := collected.Bytes()
		after, identityErr := serenaTreeHandleIdentity(handle, nil)
		var basicAfter globalNPMFileBasicInformation
		basicErr := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basicAfter)), uint32(unsafe.Sizeof(basicAfter)))
		stable := identityErr == nil && basicErr == nil && sameSerenaTreeObject(before, after) &&
			basicBefore.LastWriteTime == basicAfter.LastWriteTime && basicBefore.ChangeTime == basicAfter.ChangeTime &&
			basicBefore.FileAttributes == basicAfter.FileAttributes
		if stable && projectProviderReadInterrupted(err) {
			return data, "", err
		}
		if !stable || err != nil || int64(len(data)) != before.Bytes {
			return data, "", errors.Join(err, identityErr, basicErr, errors.New("PROJECT_PROVIDER_STREAM_CHANGED"))
		}
		sum := sha256.Sum256(data)
		return data, hex.EncodeToString(sum[:]), nil
	}
	receive := func(file *os.File, handle windows.Handle, data *[]byte, digest, identity *string, streamErr *error) {
		if r.outputAttempted && !projectProviderReadInterrupted(*streamErr) {
			return
		}
		raw, sha, err := read(file, handle)
		common := min(len(*data), len(raw))
		if !bytes.Equal((*data)[:common], raw[:common]) ||
			err == nil && len(raw) < len(*data) {
			*streamErr = errors.Join(err, errors.New("PROJECT_PROVIDER_STREAM_CHANGED"))
			return
		}
		if len(raw) >= len(*data) {
			*data = raw
		}
		*digest, *streamErr = sha, err
		if err == nil {
			*identity, *streamErr = stateReadBeneathNativeIdentity(handle)
		}
	}
	receive(r.stdout, r.stdoutHandle, &r.stdoutData, &r.stdoutSHA, &r.stdoutIdentity, &r.stdoutErr)
	receive(r.stderr, r.stderrHandle, &r.stderrData, &r.stderrSHA, &r.stderrIdentity, &r.stderrErr)
	r.outputAttempted = true
	r.outputErr = errors.Join(r.stdoutErr, r.stderrErr)
	return r.outputErr
}

// A joined cleanup or verification error remains terminal when one of its
// causes carries cancellation. Retry only when every cause is an interruption.
func projectProviderReadInterrupted(err error) bool {
	if err == nil {
		return false
	}
	if err == context.Canceled || err == context.DeadlineExceeded {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !projectProviderReadInterrupted(cause) {
				return false
			}
		}
		return true
	}
	return projectProviderReadInterrupted(errors.Unwrap(err))
}

// Preserve a failed invocation's original private files under the opaque ID.
// Their content is never included in a public result or event.
func (r *globalProjectProviderRun) preserveCapturedOutputs(ctx context.Context) error {
	if r == nil || ctx == nil || r.recorder == nil || !r.outputAttempted || r.id == "" || r.deleteAttempted {
		return errors.New("PROJECT_PROVIDER_STREAM_RETENTION_UNQUALIFIED")
	}
	if r.settlement != nil {
		return r.preserveErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.preserveAttempted {
		// Qualify and close both original handles once. Only the independent
		// readback can be interrupted after this phase starts.
		r.preserveAttempted = true
		for i, handle := range []windows.Handle{r.stdoutHandle, r.stderrHandle} {
			name := []string{"stdout", "stderr"}[i]
			identity, identityErr := stateReadBeneathNativeIdentity(handle)
			if i == 0 && r.stdoutIdentity == "" {
				r.stdoutIdentity = identity
			} else if i == 1 && r.stderrIdentity == "" {
				r.stderrIdentity = identity
			}
			r.preserveErr = errors.Join(r.preserveErr, identityErr)
			r.preserveErr = errors.Join(r.preserveErr, verifyWindowsDACLFromHandleMaskedObserved(handle, windowsDACLSignificantBits, r.recorder, "npm-temp-"+name+"-final-dacl"))
		}
		// Receive both original close outcomes even when a stream's read or
		// interpretation failed. No unverified digest is manufactured.
		for _, role := range []string{"stdout", "stderr"} {
			r.preserveErr = errors.Join(r.preserveErr, r.recorder.closeResource("npm-temp-"+role))
		}
	}
	var interrupted error
	if r.preserveErr == nil {
		for i, role := range []string{"stdout", "stderr"} {
			if interrupted = ctx.Err(); interrupted != nil {
				break
			}
			slot := fmt.Sprintf("npm-temp-%s-readback-%d", role, len(r.recorder.resources))
			r.recorder.prearmResource(slot)
			h, err := ntOpenStateReadRelative(r.root, ".mcphub-npm-"+r.id+"-"+role, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, false)
			if err != nil {
				r.preserveErr = errors.Join(r.preserveErr, err)
				continue
			}
			r.recorder.acquire(slot, func() error { return windows.CloseHandle(h) })
			identity, identityErr := stateReadBeneathNativeIdentity(h)
			object, objectErr := serenaTreeHandleIdentity(h, nil)
			var digest string
			var digestErr error
			wantDigest := r.stdoutSHA
			if i == 1 {
				wantDigest = r.stderrSHA
			}
			if objectErr == nil && !object.Directory && wantDigest != "" {
				digest, digestErr = serenaTreeContentHash(ctx, h, object)
				if cause := ctx.Err(); cause != nil && digestErr == cause {
					interrupted, digestErr = cause, nil
				}
			}
			aclErr := verifyWindowsDACLFromHandleMaskedObserved(h, windowsDACLSignificantBits, r.recorder, slot+"-dacl")
			wantIdentity, wantBytes := r.stdoutIdentity, int64(len(r.stdoutData))
			if i == 1 {
				wantIdentity, wantBytes = r.stderrIdentity, int64(len(r.stderrData))
			}
			if identity != wantIdentity || object.Directory ||
				wantDigest != "" && (object.Bytes != wantBytes || interrupted == nil && digest != wantDigest) {
				r.preserveErr = errors.Join(r.preserveErr, errors.New("PROJECT_PROVIDER_STREAM_READBACK_MISMATCH"))
			}
			r.preserveErr = errors.Join(r.preserveErr, identityErr, objectErr, digestErr, aclErr, r.recorder.closeResource(slot))
			if interrupted != nil {
				break
			}
		}
	}
	if interrupted != nil && r.preserveErr == nil {
		// The readback handle is closed. Keep the original root for a fresh
		// readback and retain every recorded handle outcome.
		return interrupted
	}
	_, r.settlement, _ = r.recorder.finish(nil, errors.Join(r.runErr, r.outputErr, r.preserveErr, interrupted))
	if r.settlement == nil || !r.settlement.view.OwnedResourcesComplete || !r.settlement.view.BorrowedResourcesComplete {
		for _, resource := range r.recorder.resources {
			r.preserveErr = errors.Join(r.preserveErr, resource.closeErr)
		}
		r.preserveErr = errors.Join(r.preserveErr, errors.New("PROJECT_PROVIDER_STREAM_CLOSE_INCOMPLETE"))
	} else if r.preserveErr == nil {
		r.preserved = true
	}
	if interrupted != nil {
		return errors.Join(r.preserveErr, interrupted)
	}
	return r.preserveErr
}

// Dispose only the two original files after their actual outputs were received.
// A failed native disposition is retained and never blindly retried.
func (r *globalProjectProviderRun) disposeCapturedOutputs() error {
	if r == nil || r.recorder == nil || r.preserveAttempted || (r.executeAttempted && (!r.outputAttempted || r.outputErr != nil)) {
		return errors.New("PROJECT_PROVIDER_STREAM_DISPOSITION_UNQUALIFIED")
	}
	if r.settlement != nil {
		if r.dispositionVerified && r.settlement.view.OwnedResourcesComplete && r.settlement.view.BorrowedResourcesComplete {
			return nil
		}
		return errors.New("PROJECT_PROVIDER_STREAM_CLOSE_INCOMPLETE")
	}
	if !r.deleteAttempted {
		r.deleteAttempted = true
		if r.stdoutHandle != 0 {
			r.deleteErr = errors.Join(r.deleteErr, setFileDeleteOnClose(r.stdoutHandle))
		}
		if r.stderrHandle != 0 {
			r.deleteErr = errors.Join(r.deleteErr, setFileDeleteOnClose(r.stderrHandle))
		}
	}
	if r.deleteErr != nil {
		return r.deleteErr
	}
	var closeErr error
	for _, role := range []string{"stdout", "stderr"} {
		slot := "npm-temp-" + role
		if resource := r.recorder.resource(slot); resource != nil && resource.view.Acquired {
			closeErr = errors.Join(closeErr, r.recorder.closeResource(slot))
		}
	}
	if closeErr != nil {
		return closeErr
	}
	// Verify the exact names through the still-held original root. A pending
	// delete or replacement is not credited as physical disappearance.
	for _, role := range []string{"stdout", "stderr"} {
		slot := "npm-temp-" + role
		if resource := r.recorder.resource(slot); resource == nil || !resource.view.Acquired {
			continue
		}
		h, err := ntOpenStateReadRelative(r.root, ".mcphub-npm-"+r.id+"-"+role, windows.FILE_READ_ATTRIBUTES, false)
		if err == nil {
			return errors.Join(windows.CloseHandle(h), errors.New("PROJECT_PROVIDER_STREAM_DISPOSITION_INCOMPLETE"))
		}
		if !stateReadOpenCauseIsNotExist(err) {
			return errors.Join(err, errors.New("PROJECT_PROVIDER_STREAM_DISPOSITION_INCOMPLETE"))
		}
	}
	r.dispositionVerified = true
	if r.settlement == nil {
		_, r.settlement, _ = r.recorder.finish(nil, r.runErr)
	}
	if r.settlement == nil || !r.settlement.view.OwnedResourcesComplete || !r.settlement.view.BorrowedResourcesComplete {
		return errors.New("PROJECT_PROVIDER_STREAM_CLOSE_INCOMPLETE")
	}
	return nil
}

// Use the SAME original native identity representation as the shared physical
// state recorder, not a path reopen or a cross-domain token conversion.
func stateReadBeneathNativeIdentity(handle windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	return observedStateReadWindowsIdentity(info), nil
}
