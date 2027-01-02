//go:build windows

package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

// TrailProjectInitProcessError retains the original Windows process owner's
// observation, including any unsettled original resources, for reconciliation.
type TrailProjectInitProcessError struct {
	Result       process.ForegroundResult
	Finalization TrailProjectInitFinalization
	Cause        error
	// Retained with the exact original when the custody owner refused transfer.
	untransferredLoader *trailInitModuleFence
}

// TrailProjectInitFinalization records only observations acquired after the
// foreground returned. The initial outcome remains on TrailProjectInitProcessError.
type TrailProjectInitFinalization struct {
	Native           *process.ContainedNativeSnapshot
	Root             *process.OriginalRootWait
	ReleaseAttempted bool
	Settlement       *process.ContainedProcessSettlement
}

func (e *TrailProjectInitProcessError) Error() string {
	return "Trail project init: " + e.Cause.Error()
}
func (e *TrailProjectInitProcessError) Unwrap() error { return e.Cause }

func runTrailProjectInit(ctx context.Context, admission TrailProjectAdmission) (bool, error) {
	if err := api.RequireTrailInitCustody(ctx, admission.Installation); err != nil {
		return false, errors.Join(ErrProviderUpdateEvidence, err)
	}
	return runTrailProjectInitBound(ctx, admission, api.HeldTrailModulePaths, openTrailInitModuleFence)
}

func runTrailProjectInitBound(ctx context.Context, admission TrailProjectAdmission,
	heldModules func(context.Context, string) ([]string, error),
	openFence func(context.Context, []byte) (*trailInitModuleFence, error),
) (effectsPossible bool, retErr error) {
	gitDir := filepath.Dir(admission.GitExecutable)
	if !strings.EqualFold(filepath.Base(admission.GitExecutable), "git.exe") || strings.ContainsRune(gitDir, os.PathListSeparator) {
		return false, fmt.Errorf("%w: Git must have an unambiguous executable directory", ErrProviderUpdateEvidence)
	}
	if !strings.EqualFold(filepath.Base(admission.NodeExecutable), "node.exe") ||
		filepath.Base(admission.PackageEntrypoint) != "trail.js" {
		return false, fmt.Errorf("%w: native Node and Trail CLI required", ErrProviderUpdateEvidence)
	}
	modules, err := heldModules(ctx, admission.Installation)
	if err != nil {
		return false, errors.Join(ErrProviderUpdateEvidence, err)
	}
	data, err := encodeTrailInitModuleManifest(admission.Installation, admission.PackageEntrypoint, modules)
	if err != nil {
		return false, err
	}
	fence, err := openFence(ctx, data)
	closeFence := true
	if fence != nil {
		defer func() {
			if !closeFence {
				return
			}
			if err := fence.close(); err != nil {
				effectsPossible = true
				retErr = errors.Join(retErr, err)
			}
		}()
	}
	if err != nil || fence == nil {
		return false, errors.Join(ErrProviderUpdateEvidence, err)
	}
	standard, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer func() {
		if err := standard.Close(); err != nil {
			effectsPossible = true
			retErr = errors.Join(retErr, err)
		}
	}()
	cmd := exec.Command(admission.NodeExecutable, admission.PackageEntrypoint,
		"init", ".", "--no-build", "--no-global", "--just-me", "--no-mcp", "--agents", "agents", "--plain", "--yes")
	cmd.Dir = admission.ProjectRoot
	// Start with the controlled environment. Node inherits only this loader
	// and its held inputs in Trail's existing branch refresh subprocess.
	cmd.Env = append(installedTrailGitEnvironment(admission.GitExecutable),
		"TRAIL_HOME="+admission.TrailHome,
		"TRAIL_INVOKED_AS=trail",
		"TRAIL_NO_FETCH=1",
		"DO_NOT_TRACK=1",
	)
	cmd.Env = append(cmd.Env, fence.environment()...)
	process.NoConsole(cmd)
	guard := trailProjectCreateGuard{ctx: ctx, node: admission.NodeExecutable}
	result, err := process.RunForegroundAdmitted(ctx, cmd, standard, standard, standard, guard)
	if err == nil && (!result.Settlement.Complete() || len(result.Outcome.Pending) != 0 || !result.Root.Known || result.Root.Error != nil) {
		err = errors.New("Trail init process settlement is incomplete")
	}
	if err == nil && result.Root.ExitCode != 0 {
		err = fmt.Errorf("Trail init exited with status %d", result.Root.ExitCode)
	}
	if result.Root.Known && result.Settlement.Complete() {
		err = errors.Join(err, fence.verify())
	}
	if err != nil {
		failure := &TrailProjectInitProcessError{Result: result, Cause: err}
		if result.Original != nil {
			var finalizeErr error
			failure.Finalization, finalizeErr = receiveTrailProjectInitOriginal(ctx, result.Original, result)
			failure.Cause = errors.Join(failure.Cause, finalizeErr)
			if final := failure.Finalization.Settlement; final.Complete() && final.Snapshot().RootWaitKnown {
				failure.Cause = errors.Join(failure.Cause, fence.verify())
			}
			if !result.Settlement.Complete() && !failure.Finalization.Settlement.Complete() {
				retained, retainErr := api.RetainTrailInitOriginal(ctx, result, failure.Finalization.Native,
					failure.Finalization.Root, failure.Finalization.Settlement, fence.receiveAndClose)
				closeFence = false
				if !retained {
					failure.untransferredLoader = fence
					retainErr = errors.Join(ErrProviderUpdateEvidence, retainErr)
				}
				failure.Cause = errors.Join(failure.Cause, retainErr)
			}
		}
		// Proof received during finalization does not clear the initial failure
		// or its durable pending marker.
		return result.Outcome.AcquisitionEntered && (!result.Native.NoChildKnown || len(result.Outcome.Pending) != 0), failure
	}
	return true, nil
}

type trailProjectInitOriginal interface {
	Created() bool
	ObserveOriginal(context.Context, bool) (process.ContainedNativeSnapshot, error)
	WaitOriginalContext(context.Context) process.OriginalRootWait
	ReleaseOriginal() (*process.ContainedProcessSettlement, error)
}

func receiveTrailProjectInitOriginal(ctx context.Context, original trailProjectInitOriginal, initial process.ForegroundResult) (out TrailProjectInitFinalization, err error) {
	native, root := initial.Native, initial.Root
	// The foreground already attempted release when it had this proof.
	if initial.Settlement != nil || native.NoChildKnown || root.Known && native.MembersExited {
		return out, nil
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !native.MembersExited {
		// The original owner reuses a terminal observation once its native
		// action has been entered, including on failure.
		native, err = original.ObserveOriginal(ctx, false)
		out.Native = &native
	}
	if !native.NoChildKnown && !root.Known && original.Created() && ctx.Err() == nil {
		root = original.WaitOriginalContext(ctx)
		out.Root = &root
		err = errors.Join(err, root.Error)
	}
	if !native.NoChildKnown && (!root.Known || !native.MembersExited) {
		return out, errors.Join(err, ctx.Err(), errors.New("Trail init original release proof unavailable"))
	}
	out.ReleaseAttempted = true
	var releaseErr error
	out.Settlement, releaseErr = original.ReleaseOriginal()
	if !out.Settlement.Complete() {
		releaseErr = errors.Join(releaseErr, errors.New("Trail init original release remains unsettled"))
	}
	return out, errors.Join(err, releaseErr)
}

type trailProjectCreateGuard struct {
	ctx  context.Context
	node string
}

func (g trailProjectCreateGuard) AfterCreateBeforeResume(original *process.AtCreateJobProcess) error {
	return original.BorrowOriginalProcessHandle(func(raw uintptr) error {
		buffer := make([]uint16, 32768) // Windows maximum extended path in UTF-16 code units.
		size := uint32(len(buffer))
		if err := windows.QueryFullProcessImageName(windows.Handle(raw), 0, &buffer[0], &size); err != nil {
			return err
		}
		image, err := process.CanonicalizePathStrict(windows.UTF16ToString(buffer[:size]))
		if err != nil || !strings.EqualFold(image, g.node) {
			return errors.Join(ErrProviderUpdateStale, err)
		}
		return g.ctx.Err()
	})
}

// The operation-level admission owns the input guards and borrowed files.
func (trailProjectCreateGuard) Close() error { return nil }

func checkTrailProjectWriteFile(root *os.Root, path string, expected fs.FileInfo) (retErr error) {
	file, err := root.Open(filepath.FromSlash(path))
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	current, err := file.Stat()
	if err != nil || !os.SameFile(expected, current) {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: linked Trail project write target %s", ErrProviderUpdateUnsafe, path)
	}
	return nil
}
