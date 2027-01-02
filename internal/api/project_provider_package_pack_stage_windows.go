//go:build windows

package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const projectProviderPackStageSlot = "npm-pack-stage"

type projectProviderPackStage struct {
	name, path, archivePath string
	handle                  windows.Handle
	directory, leaf         SerenaTreeObject
	leafName                string
	qualificationErr        error
	dispositionAttempted    bool
	disposed                bool
	dispositionErr          error
}

func (s *projectProviderPackStage) create(ctx context.Context, run *globalProjectProviderRun) (retErr error) {
	if run.root == 0 || run.recorder == nil || run.stdout == nil || run.id == "" {
		return errors.New("PROJECT_PROVIDER_TEMP_ROOT_UNAVAILABLE")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	parent := filepath.Dir(run.stdout.Name())
	if !filepath.IsAbs(parent) || len(filepath.VolumeName(parent)) != 2 {
		return errors.New("PROJECT_PROVIDER_TEMP_ROOT_INVALID")
	}
	s.name = ".mcphub-npm-" + run.id + "-pack"
	s.path = filepath.Join(parent, s.name)
	sd, release, err := buildAllowlistSDObserved(run.recorder, projectProviderPackStageSlot+"-descriptor")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, release()) }()
	h, err := ntCreateRelativeWithShareAccessObserved(run.root, s.name,
		windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.SYNCHRONIZE,
		windows.FILE_CREATE, windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT,
		sd, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, run.recorder, projectProviderPackStageSlot)
	if err != nil {
		return err
	}
	s.handle = h
	s.directory, err = serenaTreeHandleIdentity(h, nil)
	if err != nil || !s.directory.Directory {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_PACK_STAGE_INVALID"))
	}
	return verifyWindowsDACLFromHandleMaskedObserved(h, windowsDACLSignificantBits, run.recorder, projectProviderPackStageSlot+"-dacl")
}

func (s *projectProviderPackStage) retainLeaf(run *globalProjectProviderRun, path string) error {
	name := filepath.Base(path)
	if s.handle == 0 || filepath.Clean(path) != path || filepath.Dir(path) != s.path ||
		!serenaTreeName(name) || !strings.HasSuffix(name, ".tgz") {
		return errors.New("PROJECT_PROVIDER_PACK_ARCHIVE_PATH_INVALID")
	}
	const slot = "npm-pack-archive-readback"
	const access = windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	const options = windows.FILE_NON_DIRECTORY_FILE | windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT
	h, err := ntCreateRelativeWithShareAccessObserved(s.handle, name, access, windows.FILE_OPEN, options, nil, windows.FILE_SHARE_READ, run.recorder, slot)
	if err != nil {
		return err
	}
	identity, identityErr := serenaTreeHandleIdentity(h, nil)
	closeErr := run.recorder.closeResource(slot)
	if identityErr != nil || closeErr != nil || identity.Directory || identity.Links != 1 {
		return errors.Join(identityErr, closeErr, errors.New("PROJECT_PROVIDER_PACK_ARCHIVE_PATH_INVALID"))
	}
	s.archivePath, s.leafName, s.leaf = path, name, identity
	return nil
}

func (a *projectProviderReleaseAttempt) qualifyPackArchive(ctx context.Context) error {
	s := &a.stage
	if s.leafName != "" || s.qualificationErr != nil {
		return s.qualificationErr
	}
	pack := a.pack
	// Native settlement may prove a zero exit after the caller's wait was
	// canceled. That evidence can qualify the archive for disposition while
	// the original run error still denies forward progress.
	canceledWait := pack.result.Cancelled && pack.stdin == nil && pack.stdinCloseAttempted && pack.stdinCloseErr == nil &&
		(errors.Is(pack.runErr, context.Canceled) || errors.Is(pack.runErr, context.DeadlineExceeded))
	if err := pack.receiveOutputs(ctx); err != nil || !pack.outputAttempted || !projectProviderRunExitedSuccessfully(pack) ||
		pack.runErr != nil && !canceledWait {
		failure := errors.Join(err, errors.New("PROJECT_PROVIDER_PACK_UNVERIFIED"))
		if !projectProviderReadInterrupted(err) {
			s.qualificationErr = failure
		}
		return failure
	}
	if a.archive == nil {
		archive, err := openProjectProviderArchive(ctx, s.path, a.pack.stdoutData, a.release)
		if err != nil {
			failure := errors.Join(err, errors.New("PROJECT_PROVIDER_PACK_ARCHIVE_UNVERIFIED"))
			if !projectProviderReadInterrupted(err) {
				s.qualificationErr = failure
			}
			return failure
		}
		a.archive = archive
	}
	if err := s.retainLeaf(a.pack, a.archive.Path()); err != nil {
		s.qualificationErr = errors.Join(err, a.archive.Close())
	}
	return s.qualificationErr
}

func (a *projectProviderReleaseAttempt) settleStage(ctx context.Context) error {
	s := &a.stage
	if s.handle == 0 || s.disposed {
		return nil
	}
	if s.dispositionAttempted {
		return s.dispositionErr
	}
	if ctx.Err() != nil || !projectProviderRunTerminal(a.pack) || !projectProviderRunTerminal(a.install) {
		return errors.Join(ctx.Err(), errors.New("PROJECT_PROVIDER_PACK_STAGE_PROCESS_PENDING"))
	}
	// A successful pack can leave a verified archive candidate even when the
	// forward context stopped before receipt. Keep the stage and capture
	// handles available until the original release and output qualify the leaf.
	p := &a.pack.result
	if s.leafName == "" && p.Original != nil && p.Original.Created() && p.Root.Known && p.Root.ExitCode == 0 {
		if err := a.qualifyPackArchive(ctx); err != nil {
			if s.qualificationErr != nil {
				// The archive remains unqualified. Release the known handle
				// without attempting disposition of any staged bytes.
				return errors.Join(err, a.pack.recorder.closeResource(projectProviderPackStageSlot))
			}
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.dispositionAttempted = true
	if a.archive != nil {
		s.dispositionErr = a.archive.Close()
	}
	if s.dispositionErr == nil {
		s.dispositionErr = s.dispose(a.pack)
	}
	s.disposed = s.dispositionErr == nil
	return s.dispositionErr
}

func (s *projectProviderPackStage) dispose(run *globalProjectProviderRun) error {
	var leafErr error
	if s.leafName != "" {
		leafErr = disposeProjectProviderStageObject(run, s.handle, s.leafName, s.leaf, "npm-pack-archive-delete")
	}
	if closeErr := run.recorder.closeResource(projectProviderPackStageSlot); leafErr != nil || closeErr != nil {
		return errors.Join(leafErr, closeErr)
	}
	return disposeProjectProviderStageObject(run, run.root, s.name, s.directory, "npm-pack-stage-delete")
}

// Delete only a verified archive and its original, now empty directory. An
// unexpected entry prevents cleanup and remains in the original owned stage.
func disposeProjectProviderStageObject(run *globalProjectProviderRun, parent windows.Handle, name string, expected SerenaTreeObject, slot string) error {
	options := uint32(windows.FILE_NON_DIRECTORY_FILE)
	if expected.Directory {
		options = windows.FILE_DIRECTORY_FILE
	}
	options |= windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT
	const access = windows.FILE_READ_ATTRIBUTES | windows.DELETE | windows.SYNCHRONIZE
	h, err := ntCreateRelativeWithShareAccessObserved(parent, name, access, windows.FILE_OPEN, options, nil, windows.FILE_SHARE_READ, run.recorder, slot)
	if err != nil {
		return err
	}
	identity, identityErr := serenaTreeHandleIdentity(h, nil)
	same := identity.Directory == expected.Directory && identity.Device == expected.Device && identity.FileID == expected.FileID
	if !expected.Directory {
		same = same && sameSerenaTreeObject(identity, expected)
	}
	if identityErr != nil || !same {
		return errors.Join(identityErr, run.recorder.closeResource(slot), errors.New("PROJECT_PROVIDER_PACK_STAGE_IDENTITY_CHANGED"))
	}
	disposeErr := setFileDeleteOnClose(h)
	closeErr := run.recorder.closeResource(slot)
	if disposeErr != nil || closeErr != nil {
		return errors.Join(disposeErr, closeErr, errors.New("PROJECT_PROVIDER_PACK_STAGE_DISPOSITION_PENDING"))
	}
	probe, err := ntOpenStateReadRelative(parent, name, windows.FILE_READ_ATTRIBUTES, expected.Directory)
	if err == nil {
		return errors.Join(windows.CloseHandle(probe), errors.New("PROJECT_PROVIDER_PACK_STAGE_DISPOSITION_PENDING"))
	}
	if !stateReadOpenCauseIsNotExist(err) {
		return errors.Join(err, errors.New("PROJECT_PROVIDER_PACK_STAGE_DISPOSITION_PENDING"))
	}
	return nil
}
