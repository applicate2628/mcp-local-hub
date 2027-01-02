//go:build windows

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
)

type projectProviderReleaseAttempt struct {
	release                 *projectProviderRelease
	pack, install           *globalProjectProviderRun
	archive                 *projectProviderArchive
	stage                   projectProviderPackStage
	reuseBefore, reuseAfter *globalProjectProviderRead
}

func (*projectProviderReleaseAttempt) String() string {
	return "<private npm release verification>"
}

func (a *projectProviderReleaseAttempt) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, a.String())
}

func (a *projectProviderReleaseAttempt) packArgs() []string {
	return []string{"pack", a.release.name + "@" + a.release.version, "--json", "--ignore-scripts", "--pack-destination", a.stage.path}
}

func (a *projectProviderReleaseAttempt) installArgs() []string {
	return []string{"install", "--global", "--", a.stage.archivePath}
}

func projectProviderRunTerminal(run *globalProjectProviderRun) bool {
	if run == nil || !run.executeAttempted {
		return true
	}
	p := &run.result
	if p.Original == nil {
		return p.Job == nil || p.Outcome.JobClose.Closed
	}
	return p.Settlement.Complete() && (p.Native.NoChildKnown || p.Root.Known && p.Native.MembersExited)
}

func projectProviderRunExitedSuccessfully(run *globalProjectProviderRun) bool {
	if run == nil || !run.executeAttempted || !projectProviderRunTerminal(run) {
		return false
	}
	p := &run.result
	return p.Original != nil && p.Original.Created() && p.Native.MembersExited &&
		p.Root.Known && p.Root.ExitCode == 0 && p.Root.Error == nil
}

func projectProviderRunSucceeded(run *globalProjectProviderRun) bool {
	return projectProviderRunExitedSuccessfully(run) && run.runErr == nil && run.outputAttempted && run.outputErr == nil
}

func (a *projectProviderReleaseAttempt) matchesInstalled(read *globalProjectProviderRead) bool {
	return a.archive != nil && read != nil && read.err == nil && read.present &&
		read.metadata.version == a.release.version && read.metadata.binPath == a.release.binPath &&
		read.metadata.inspection != nil &&
		a.archive.MatchesInstalled(read.metadata.inspection.manifestBytes, read.metadata.inspection.binSHA)
}

func (r *windowsGlobalProjectProviderRuntime) validateInstalledRelease(read *globalProjectProviderRead) error {
	attempt := r.releaseAttempt
	unqualified := errors.New("PROJECT_SERVICE_INSTALLED_RELEASE_UNQUALIFIED")
	if attempt == nil || attempt.release == nil || !attempt.stage.disposed ||
		!projectProviderRunSucceeded(attempt.pack) || !slices.Equal(attempt.pack.args, attempt.packArgs()) ||
		!attempt.matchesInstalled(read) {
		return unqualified
	}
	if attempt.install != nil {
		if attempt.reuseBefore != nil || !projectProviderRunSucceeded(attempt.install) ||
			!slices.Equal(attempt.install.args, attempt.installArgs()) {
			return unqualified
		}
		return nil
	}
	before := attempt.reuseBefore
	if before == nil || attempt.reuseAfter != read || !sameProjectProviderRead(before, read) {
		return unqualified
	}
	packIndex := before.listRun + 1
	if before.rootRun < 0 || before.listRun != before.rootRun+1 || packIndex >= len(r.runs) ||
		r.runs[packIndex] != attempt.pack || read.rootRun != packIndex+1 {
		return unqualified
	}
	return nil
}

func sameProjectProviderRead(before, after *globalProjectProviderRead) bool {
	return before != nil && after != nil && before.err == nil && after.err == nil &&
		before.present && after.present && before.root == after.root &&
		sameInstalledProjectProviderMetadata(before.metadata, after.metadata)
}

// One original release is selected for either a new install or verification
// of a copy already on disk. Only the install branch may authorize scripts.
func (r *windowsGlobalProjectProviderRuntime) selectRelease(ctx context.Context) (*projectProviderReleaseAttempt, error) {
	if r == nil || r.operation == nil || r.operation.validateFrame(ctx) != nil || r.releaseAttempt != nil {
		return nil, errors.New("PROJECT_PROVIDER_RELEASE_INPUT_UNQUALIFIED")
	}
	if r.releaseClient == nil {
		return nil, errProjectProviderReleaseHeld
	}
	entry := r.operation.entry
	release, err := resolveOfficialProjectProviderRelease(ctx, r.releaseClient, entry)
	if err != nil || release == nil || release.name != entry.Package.Name || release.bin != entry.Package.Bin {
		return nil, errors.Join(err, errProjectProviderReleaseHeld)
	}
	attempt := &projectProviderReleaseAttempt{release: release}
	r.releaseAttempt = attempt
	return attempt, nil
}

func (r *windowsGlobalProjectProviderRuntime) packSelectedRelease(ctx context.Context, attempt *projectProviderReleaseAttempt) error {
	if attempt == nil || attempt != r.releaseAttempt || attempt.pack != nil {
		return errors.New("PROJECT_PROVIDER_PACK_INPUT_UNQUALIFIED")
	}
	var err error
	attempt.pack, err = r.prepareCommand(ctx, "pack")
	if err != nil {
		return err
	}
	if err := attempt.stage.create(ctx, attempt.pack); err != nil {
		return err
	}
	if err := r.executeCommand(ctx, attempt.pack, attempt.packArgs()...); err != nil || !projectProviderRunSucceeded(attempt.pack) {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_PACK_UNVERIFIED"))
	}
	return attempt.qualifyPackArchive(ctx)
}

var errProjectProviderInstalledReleaseMismatch = errors.New("PROJECT_PROVIDER_INSTALLED_RELEASE_MISMATCH")

func (r *windowsGlobalProjectProviderRuntime) verifyPrepared(ctx context.Context, before *globalProjectProviderRead) (string, error) {
	if before == nil || before.err != nil || !before.present {
		return "unknown", errors.New("PROJECT_PROVIDER_LATEST_INPUT_UNQUALIFIED")
	}
	attempt, err := r.selectRelease(ctx)
	if err != nil {
		return "unknown", err
	}
	attempt.reuseBefore = before
	eligible := before.metadata.version == attempt.release.version
	if eligible {
		if err := r.packSelectedRelease(ctx, attempt); err != nil {
			return "unknown", err
		}
	}
	attempt.reuseAfter, err = observeGlobalProjectProvider(ctx, attempt.release.name, attempt.release.bin, r)
	if err != nil || !sameProjectProviderRead(before, attempt.reuseAfter) {
		return "unknown", errors.Join(err, errors.New("PROJECT_PROVIDER_LATEST_INSTALLED_DRIFT"))
	}
	if !eligible {
		return "update-pending", errors.New("PROJECT_PROVIDER_UPDATE_PENDING")
	}
	if !attempt.matchesInstalled(attempt.reuseAfter) {
		return "unknown", errProjectProviderInstalledReleaseMismatch
	}
	return "current", ctx.Err()
}

func (r *windowsGlobalProjectProviderRuntime) install(ctx context.Context, initial *globalProjectProviderRead, prefix string) (outcome globalProjectProviderInstallOutcome, retErr error) {
	outcome.settled = true
	if r == nil || r.operation == nil || r.operation.intent != projectProviderPrepareMissing ||
		r.operation.validateFrame(ctx) != nil || initial == nil || initial.err != nil || initial.present || r.releaseAttempt != nil {
		return outcome, errors.New("PROJECT_PROVIDER_INSTALL_INTENT_REQUIRED")
	}
	if r.releaseClient == nil {
		return outcome, errProjectProviderReleaseHeld
	}
	if r.approveLifecycle == nil {
		return outcome, errors.New("PROJECT_PROVIDER_LIFECYCLE_APPROVAL_REQUIRED")
	}
	target, err := readProjectProviderInstallTarget(ctx, prefix, initial.root, r.operation.entry.Package.Name)
	if err != nil {
		return outcome, err
	}
	attempt, err := r.selectRelease(ctx)
	if err != nil {
		return outcome, err
	}
	if err := r.approveLifecycle(ctx, *attempt.release); err != nil {
		return outcome, errors.Join(err, errors.New("PROJECT_PROVIDER_LIFECYCLE_APPROVAL_REQUIRED"))
	}
	defer func() {
		outcome.settled = projectProviderRunTerminal(attempt.pack) && projectProviderRunTerminal(attempt.install)
		if attempt.install != nil {
			p := &attempt.install.result
			outcome.started = p.Original != nil && p.Original.Created()
			outcome.exited, outcome.exitCode = p.Root.Known, p.Root.ExitCode
		}
	}()
	if err := r.packSelectedRelease(ctx, attempt); err != nil {
		return outcome, err
	}
	attempt.install, err = r.prepareCommand(ctx, attempt.installArgs()...)
	if err != nil {
		return outcome, err
	}
	if err := r.recheckFirstInstall(ctx, initial, prefix, target); err != nil {
		return outcome, err
	}
	if err := r.executeCommand(ctx, attempt.install, attempt.installArgs()...); err != nil || !projectProviderRunSucceeded(attempt.install) {
		if attempt.install.executeAttempted {
			r.failedInstallRun = attempt.install
		}
		if exit := attempt.install.result.Root; exit.Known && exit.ExitCode != 0 {
			err = errors.Join(err, fmt.Errorf("npm install exited with code %d", exit.ExitCode))
		}
		return outcome, errors.Join(err, errors.New("PROJECT_PROVIDER_INSTALL_PROCESS_UNVERIFIED"))
	}
	if err := target.validate(ctx, true); err != nil {
		return outcome, err
	}
	outcome.version, outcome.binPath = attempt.release.version, attempt.release.binPath
	outcome.matchesInstalled = attempt.archive.MatchesInstalled
	return outcome, nil
}

func (r *windowsGlobalProjectProviderRuntime) recheckFirstInstall(ctx context.Context, initial *globalProjectProviderRead, prefix string, target projectProviderInstallTarget) error {
	if err := r.operation.validateFrame(ctx); err != nil {
		return err
	}
	currentPrefix, err := r.prefix(ctx)
	if err != nil || currentPrefix != prefix {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CONFLICT"))
	}
	pkg := r.operation.entry.Package
	current, err := observeGlobalProjectProvider(ctx, pkg.Name, pkg.Bin, r)
	if err != nil || current.root != initial.root || current.present {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_OBSERVATION_CONFLICT"))
	}
	absent, err := r.shimsAbsent(ctx, prefix, pkg.Bin)
	if err != nil || !absent {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_SHIM_CONFLICT"))
	}
	return target.validate(ctx, false)
}

// Observe the ordinary prefix and the directories through which npm will
// reach the selected package. Missing intermediate directories can be created
// by npm, but an existing directory's native identity must remain stable.
type projectProviderInstallDirectory struct {
	path, device, fileID string
}

type projectProviderInstallTarget []projectProviderInstallDirectory

func readProjectProviderInstallTarget(ctx context.Context, prefix, root, name string) (projectProviderInstallTarget, error) {
	if !globalProjectProviderRootMatchesPrefix(root, prefix) || len(filepath.VolumeName(prefix)) != 2 ||
		filepath.Dir(prefix) == prefix {
		return nil, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_INVALID")
	}
	paths := []string{filepath.Dir(prefix), prefix, root}
	if scope, _, scoped := strings.Cut(name, "/"); scoped {
		paths = append(paths, filepath.Join(root, scope))
	}
	target := make(projectProviderInstallTarget, 0, len(paths))
	for i, path := range paths {
		identity, err := observeProjectProviderInstallDirectory(ctx, path)
		if err != nil || i == 0 && identity.fileID == "" {
			return nil, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_INVALID"))
		}
		target = append(target, identity)
	}
	return target, nil
}

func observeProjectProviderInstallDirectory(ctx context.Context, path string) (projectProviderInstallDirectory, error) {
	result := projectProviderInstallDirectory{path: path}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	const access = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := ntOpenStateReadRootMode(path, access, share)
	if stateReadOpenCauseIsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	identity, identityErr := serenaTreeHandleIdentity(h, nil)
	closeErr := windows.CloseHandle(h)
	if identityErr != nil || closeErr != nil || !identity.Directory {
		return result, errors.Join(identityErr, closeErr, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_INVALID"))
	}
	result.device, result.fileID = identity.Device, identity.FileID
	return result, nil
}

func (target projectProviderInstallTarget) validate(ctx context.Context, installed bool) error {
	for _, original := range target {
		actual, err := observeProjectProviderInstallDirectory(ctx, original.path)
		expectSame := !installed || original.fileID != ""
		if err != nil || expectSame && actual != original || installed && actual.fileID == "" {
			return errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_CHANGED"))
		}
	}
	return ctx.Err()
}
