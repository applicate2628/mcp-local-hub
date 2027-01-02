//go:build windows

package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The operation retains each invocation before its first acquisition.
type windowsGlobalProjectProviderRuntime struct {
	operation         *projectProviderPackageOperation
	executable        string
	nodeInvocation    *projectProviderNodeInvocation
	nodeGuard         *projectProviderNodeGuard
	nodeSettlementErr error
	workingDir        string
	environment       []string
	runs              []*globalProjectProviderRun
	reads             []*globalProjectProviderRead
	failed            bool
	diagnosticID      string
	prepareRun        func(context.Context, *globalProjectProviderRun) error
	releaseClient     *http.Client
	approveLifecycle  func(context.Context, projectProviderRelease) error
	releaseAttempt    *projectProviderReleaseAttempt
	failedInstallRun  *globalProjectProviderRun
}

func (r *windowsGlobalProjectProviderRuntime) retainPackageRead(read *globalProjectProviderRead) {
	if r != nil {
		if len(r.runs) >= 2 {
			rootIndex, listIndex := len(r.runs)-2, len(r.runs)-1
			if len(r.runs[rootIndex].args) > 0 && r.runs[rootIndex].args[0] == "root" && len(r.runs[listIndex].args) > 0 && r.runs[listIndex].args[0] == "list" {
				read.rootRun, read.listRun = rootIndex, listIndex
			}
		}
		r.reads = append(r.reads, read)
	}
}

func (r *windowsGlobalProjectProviderRuntime) validateInstalledOriginal(ctx context.Context, observation *projectProviderInstalledObservation) error {
	if r == nil || observation == nil || r.operation == nil || observation.operation != r.operation || r.operation.settler != r || observation.source != r || len(r.reads) == 0 || r.reads[len(r.reads)-1] != observation.read || observation.read.err != nil || !observation.read.present {
		return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_UNISSUED")
	}
	read := observation.read
	if err := r.validateInstalledRelease(read); err != nil {
		return err
	}
	if read.rootRun < 0 || read.listRun != read.rootRun+1 || read.listRun >= len(r.runs) {
		return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_SOURCE_UNQUALIFIED")
	}
	for _, run := range r.runs {
		if run == nil || !run.executeAttempted || run.runErr != nil || run.outputErr != nil || !run.outputAttempted || !run.result.Root.Known || !run.result.Settlement.Complete() || !run.dispositionVerified || run.settlement == nil || !run.settlement.view.OwnedResourcesComplete || !run.settlement.view.BorrowedResourcesComplete || run.stdin != nil || !run.stdinCloseAttempted || run.stdinCloseErr != nil {
			return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_SETTLEMENT_UNQUALIFIED")
		}
		if r.nodeInvocation != nil && (!run.nodeVerified || !slices.Equal(run.nativeArgs, append([]string{r.nodeInvocation.node.physical.path}, r.nodeInvocation.commandArgs(run.args)...))) {
			return errProjectProviderNodeInput
		}
	}
	rootRun, listRun := r.runs[read.rootRun], r.runs[read.listRun]
	if !slices.Equal(rootRun.args, []string{"root", "--global", "--loglevel=silent"}) || !slices.Equal(listRun.args, []string{"list", "--global", r.operation.entry.Package.Name, "--depth=0", "--json", "--loglevel=silent"}) || rootRun.result.Root.ExitCode != 0 || listRun.result.Root.ExitCode != read.exit || !bytes.Equal(read.list, listRun.stdoutData) {
		return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_SOURCE_UNQUALIFIED")
	}
	root, err := parseGlobalNPMDirectory(rootRun.stdoutData)
	if err != nil || root != read.root {
		return errors.Join(err, errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_SOURCE_UNQUALIFIED"))
	}
	version, present, err := parseGlobalProjectProviderList(read.list, read.exit, r.operation.entry.Package.Name)
	if err != nil || !present || version != read.metadata.version {
		return errors.Join(err, errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_SOURCE_UNQUALIFIED"))
	}
	inspection := read.metadata.inspection
	if inspection == nil || inspection.self != inspection || inspection.err != nil || inspection.root != read.root || inspection.packageName != r.operation.entry.Package.Name || inspection.binName != r.operation.entry.Package.Bin || inspection.rootInfo == nil || inspection.packageInfo == nil || inspection.manifestInfo == nil || inspection.binInfo == nil || !preparedSerenaDigest(inspection.binSHA) || inspection.binBytes != inspection.binInfo.Size() || !inspection.rootCloseAttempted || !inspection.packageCloseAttempted || !inspection.manifestCloseAttempted || !inspection.binCloseAttempted || errors.Join(inspection.rootCloseErr, inspection.packageCloseErr, inspection.manifestCloseErr, inspection.binCloseErr) != nil {
		return errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_INSPECTION_UNQUALIFIED")
	}
	metadata, err := parseGlobalProjectProviderMetadata(inspection.manifestBytes, inspection.packageName, inspection.binName)
	if err != nil || metadata.version != read.metadata.version || metadata.binPath != read.metadata.binPath {
		return errors.Join(err, errors.New("PROJECT_SERVICE_INSTALLED_PACKAGE_INSPECTION_UNQUALIFIED"))
	}
	return ctx.Err()
}

// Settle only original retained capabilities; an entered native terminal
// action is cached by its existing process owner and is not re-issued here.
func (r *windowsGlobalProjectProviderRuntime) settleOriginal(ctx context.Context) (bool, error) {
	if r == nil || ctx == nil {
		return false, errors.New("PROJECT_PROVIDER_PROCESS_OWNER_UNAVAILABLE")
	}
	complete := true
	var failures []error
	// The install, if present, settles before the pack run releases the archive
	// and capture-root handles that guard its input.
	for i := len(r.runs) - 1; i >= 0; i-- {
		run := r.runs[i]
		settled, err := func() (bool, error) {
			if run == nil {
				return false, errors.New("PROJECT_PROVIDER_PROCESS_OWNER_UNAVAILABLE")
			}
			if run.resolutionAttempted && (run.resolution == nil || !run.resolution.finalized || run.resolution.cleanupErr != nil || run.resolution.view.AllocationAcquired && (!run.resolution.view.FreeCalled || !run.resolution.view.FreeReturned)) {
				return false, errors.New("PROJECT_PROVIDER_STATE_ROOT_SETTLEMENT_INCOMPLETE")
			}
			if run.parentPolicyAttempted && (run.parentPolicy == nil || !run.parentPolicy.finalized || !run.parentPolicy.view.ResourcesComplete || run.parentPolicy.cleanupErr != nil) {
				return false, errors.New("PROJECT_PROVIDER_TEMP_POLICY_SETTLEMENT_INCOMPLETE")
			}
			var deferredErr error
			if run.executeAttempted {
				p := &run.result
				if p.Original == nil {
					if p.Job != nil {
						deferredErr = errors.Join(deferredErr, p.Job.Close())
					}
				} else if !p.Settlement.Complete() {
					native, err := p.Original.ObserveOriginal(ctx, false)
					p.Native = native
					deferredErr = errors.Join(deferredErr, err)
					if p.Original.Created() && !p.Root.Known {
						p.Root = p.Original.WaitOriginalContext(ctx)
						if !p.Root.Known {
							return false, errors.Join(deferredErr, p.Root.Error, errors.New("PROJECT_PROVIDER_PROCESS_WAIT_INCOMPLETE"))
						}
						deferredErr = errors.Join(deferredErr, p.Root.Error)
					}
					if !native.NoChildKnown && (!p.Root.Known || !native.MembersExited) {
						return false, errors.Join(deferredErr, errors.New("PROJECT_PROVIDER_PROCESS_SETTLEMENT_INCOMPLETE"))
					}
					p.Settlement, err = p.Original.ReleaseOriginal()
					if err != nil || !p.Settlement.Complete() {
						deferredErr = errors.Join(deferredErr, err, errors.New("PROJECT_PROVIDER_PROCESS_SETTLEMENT_INCOMPLETE"))
					} else {
						p.Native = p.Settlement.Snapshot()
					}
				}
			}
			if run.stdin != nil && (!run.stdinCloseAttempted || run.stdinCloseErr != nil) {
				deferredErr = errors.Join(deferredErr, run.stdinCloseErr, errors.New("PROJECT_PROVIDER_STDIN_SETTLEMENT_INCOMPLETE"))
			}
			if attempt := r.releaseAttempt; attempt != nil && attempt.pack == run {
				stageErr := attempt.settleStage(ctx)
				if stageErr != nil && !attempt.stage.dispositionAttempted && attempt.stage.qualificationErr == nil {
					return false, errors.Join(deferredErr, stageErr)
				}
				deferredErr = errors.Join(deferredErr, stageErr)
			}
			if run.recorder == nil {
				if deferredErr != nil {
					return false, deferredErr
				}
				return true, nil
			}
			if run.executeAttempted && !run.outputAttempted {
				// The private stream error remains on run. It does not prevent
				// the original files from being retained and closed below.
				_ = run.receiveOutputs(ctx)
			}
			primaryFailureRun := r.failedInstallRun == run || r.failedInstallRun == nil && i == len(r.runs)-1
			if (r.failed && primaryFailureRun || deferredErr != nil || run.outputErr != nil) && run.executeAttempted {
				if err := run.preserveCapturedOutputs(ctx); err != nil {
					return false, errors.Join(deferredErr, err)
				}
				if r.failedInstallRun == nil || r.failedInstallRun == run {
					r.diagnosticID = run.id
				}
			} else if err := run.disposeCapturedOutputs(); err != nil {
				return false, err
			}
			if deferredErr != nil {
				return false, deferredErr
			}
			return true, nil
		}()
		if !settled || err != nil {
			complete = false
			failures = append(failures, err)
		}
	}
	if complete && r.nodeGuard != nil {
		if !r.nodeGuard.closeAttempted && r.nodeGuard.node.leaf != 0 && r.nodeGuard.cli.leaf != 0 {
			// Drift is an operation failure, not unfinished native custody.
			r.nodeSettlementErr = r.nodeGuard.verify(ctx)
		}
		if err := r.nodeGuard.close(); err != nil {
			complete = false
			failures = append(failures, err)
		}
	}
	if complete {
		r.environment = nil
		for _, run := range r.runs {
			if run != nil {
				run.environment = nil
			}
		}
	}
	return complete, errors.Join(failures...)
}

func (r *windowsGlobalProjectProviderRuntime) outputErrors() error {
	if r == nil {
		return nil
	}
	result := r.nodeSettlementErr
	for _, run := range r.runs {
		if run != nil {
			result = errors.Join(result, run.outputErr)
		}
	}
	return result
}

func (r *windowsGlobalProjectProviderRuntime) command(ctx context.Context, args ...string) (*globalProjectProviderRun, error) {
	run, err := r.prepareCommand(ctx, args...)
	if err != nil {
		return run, err
	}
	return run, r.executeCommand(ctx, run, args...)
}

func (r *windowsGlobalProjectProviderRuntime) prepareCommand(ctx context.Context, args ...string) (*globalProjectProviderRun, error) {
	if r == nil || r.prepareRun == nil {
		return nil, errProjectProviderNativeHeld
	}
	run := &globalProjectProviderRun{args: slices.Clone(args), environment: r.environment}
	r.runs = append(r.runs, run)
	if run.runErr = r.prepareRun(ctx, run); run.runErr != nil {
		return run, run.runErr
	}
	if (r.executable == "" && r.nodeInvocation == nil) || r.workingDir == "" {
		run.runErr = errProjectProviderNativeHeld
		return run, run.runErr
	}
	return run, nil
}

func (r *windowsGlobalProjectProviderRuntime) executeCommand(ctx context.Context, run *globalProjectProviderRun, args ...string) error {
	run.args = slices.Clone(args)
	if r.nodeInvocation != nil {
		if r.nodeGuard == nil {
			r.nodeGuard = &projectProviderNodeGuard{invocation: r.nodeInvocation}
			if run.runErr = r.nodeGuard.acquire(ctx); run.runErr != nil {
				return run.runErr
			}
		}
		run.nodeGuard = r.nodeGuard
	}
	err := run.execute(ctx, r.executable, r.workingDir, args...)
	if run.result.Original != nil && !run.result.Settlement.Complete() {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_PROCESS_SETTLEMENT_INCOMPLETE"))
	}
	if ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return errors.Join(err, run.receiveOutputs(ctx))
}

func (r *windowsGlobalProjectProviderRuntime) root(ctx context.Context) (string, error) {
	run, err := r.command(ctx, "root", "--global", "--loglevel=silent")
	if err != nil || run == nil || !run.result.Root.Known || run.result.Root.ExitCode != 0 {
		return "", errors.Join(err, errors.New("PROJECT_PROVIDER_NPM_ROOT_UNAVAILABLE"))
	}
	root, err := parseGlobalNPMDirectory(run.stdoutData)
	if err == nil && r.nodeInvocation != nil && !strings.EqualFold(root, r.nodeInvocation.root) {
		return "", errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_CONFLICT")
	}
	return root, err
}

func (r *windowsGlobalProjectProviderRuntime) prefix(ctx context.Context) (string, error) {
	run, err := r.command(ctx, "prefix", "--global", "--loglevel=silent")
	if err != nil || run == nil || !run.result.Root.Known || run.result.Root.ExitCode != 0 {
		return "", errors.Join(err, errors.New("PROJECT_PROVIDER_NPM_PREFIX_UNAVAILABLE"))
	}
	prefix, err := parseGlobalNPMDirectory(run.stdoutData)
	if err == nil && r.nodeInvocation != nil && !strings.EqualFold(prefix, r.nodeInvocation.prefix) {
		return "", errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CONFLICT")
	}
	return prefix, err
}

func parseGlobalNPMDirectory(raw []byte) (string, error) {
	value := string(raw)
	if strings.HasSuffix(value, "\r\n") {
		value = strings.TrimSuffix(value, "\r\n")
	} else if strings.HasSuffix(value, "\n") {
		value = strings.TrimSuffix(value, "\n")
	} else {
		return "", errors.New("PROJECT_PROVIDER_NPM_ROOT_INVALID")
	}
	if !filepath.IsAbs(value) || strings.ContainsAny(value, "\x00\r\n") {
		return "", errors.New("PROJECT_PROVIDER_NPM_ROOT_INVALID")
	}
	return filepath.Clean(value), nil
}

func (r *windowsGlobalProjectProviderRuntime) list(ctx context.Context, name string) ([]byte, int, error) {
	run, err := r.command(ctx, "list", "--global", name, "--depth=0", "--json", "--loglevel=silent")
	if err != nil || run == nil || !run.result.Root.Known {
		return nil, 0, errors.Join(err, errors.New("PROJECT_PROVIDER_NPM_LIST_UNAVAILABLE"))
	}
	return append([]byte(nil), run.stdoutData...), run.result.Root.ExitCode, nil
}

func (*windowsGlobalProjectProviderRuntime) inspect(ctx context.Context, root, name, bin string) (globalProjectProviderMetadata, bool, error) {
	return inspectGlobalProjectProvider(ctx, root, name, bin)
}

func (*windowsGlobalProjectProviderRuntime) shimsAbsent(ctx context.Context, prefix, bin string) (absent bool, retErr error) {
	if ctx == nil || ctx.Err() != nil || !filepath.IsAbs(prefix) || filepath.Clean(prefix) != prefix || !projectProviderNPMBinName.MatchString(bin) {
		return false, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_INVALID")
	}
	root, err := os.OpenRoot(prefix)
	if errors.Is(err, os.ErrNotExist) {
		if _, checkErr := os.Lstat(prefix); !errors.Is(checkErr, os.ErrNotExist) {
			return false, errors.Join(checkErr, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CHANGED"))
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	before, err := root.Stat(".")
	if err != nil || !before.IsDir() {
		return false, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_INVALID"))
	}
	for _, name := range []string{bin, bin + ".cmd", bin + ".ps1"} {
		if err = ctx.Err(); err != nil {
			return false, err
		}
		_, statErr := root.Lstat(name)
		if statErr == nil {
			return false, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return false, statErr
		}
	}
	current, err := os.Stat(prefix)
	if err != nil || !os.SameFile(before, current) {
		return false, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CHANGED"))
	}
	return true, nil
}
