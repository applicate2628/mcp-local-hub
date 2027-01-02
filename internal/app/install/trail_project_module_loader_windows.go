//go:build windows

package install

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

//go:embed trail_project_module_loader.mjs
var trailProjectModuleLoader string

type trailInitModuleManifest struct {
	Installation string   `json:"installation"`
	Files        []string `json:"files"`
}

func encodeTrailInitModuleManifest(installation, entrypoint string, files []string) ([]byte, error) {
	const entry = "dist/bin/trail.js"
	if !trailProjectAbsolute(installation) || entrypoint != filepath.Join(installation, filepath.FromSlash(entry)) ||
		!slices.IsSorted(files) || !slices.Contains(files, entry) {
		return nil, fmt.Errorf("%w: Trail init has no exact held entrypoint", ErrProviderUpdateEvidence)
	}
	for i, path := range files {
		if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\\:\x00") ||
			!filepath.IsLocal(filepath.FromSlash(path)) || i != 0 && path == files[i-1] {
			return nil, fmt.Errorf("%w: Trail init module manifest has an invalid relative name", ErrProviderUpdateEvidence)
		}
	}
	return json.Marshal(trailInitModuleManifest{Installation: installation, Files: files})
}

type trailInitModuleFence struct {
	root       *os.Root
	manifest   *os.File
	receipt    *os.File
	manifestID [sha256.Size]byte
}

const trailInitBlankReceipt = "00000"

func openTrailInitModuleFence(ctx context.Context, data []byte) (*trailInitModuleFence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rootPath, resolution, err := api.ResolveDaemonStateDirObserved(ctx)
	if err != nil || resolution == nil {
		return nil, errors.Join(ErrProviderUpdateEvidence, err)
	}
	if err := resolution.Validate(ctx, rootPath); err != nil {
		return nil, err
	}
	return openTrailInitModuleFenceAt(ctx, rootPath, data)
}

// The caller has selected the Hub-owned state root. The native acceptance
// test passes its private state root through this same fence implementation.
func openTrailInitModuleFenceAt(ctx context.Context, rootPath string, data []byte) (*trailInitModuleFence, error) {
	exists, policy, err := api.SecureConfigLockParentPolicyObserved(ctx, rootPath, false)
	if err != nil || !exists || policy == nil {
		return nil, errors.Join(ErrProviderUpdateEvidence, err)
	}
	if err := policy.Validate(ctx, rootPath, false); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	fence := &trailInitModuleFence{root: root, manifestID: sha256.Sum256(data)}
	return fence, fence.create(ctx, policy.Snapshot().FinalIdentity, data)
}

func (f *trailInitModuleFence) create(ctx context.Context, expected *api.ConfigParentDirectoryIdentityV1, data []byte) (retErr error) {
	parent, err := f.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	handle := windows.Handle(parent.Fd())
	var actual api.ConfigParentDirectoryIdentityV1
	if expected == nil || expected.FileID == ([16]byte{}) || unsafe.Sizeof(actual) != 24 {
		return ErrProviderUpdateEvidence
	}
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, (*byte)(unsafe.Pointer(&actual)), 24); err != nil {
		return err
	}
	if actual != *expected {
		return ErrProviderUpdateStale
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := fmt.Sprintf(".mcphub-trail-init-%x", nonce)
	f.manifest, err = createTrailInitFenceFile(f.root.Name(), handle, prefix+"-modules", windows.FILE_SHARE_READ)
	if err != nil {
		return err
	}
	if _, err := f.manifest.Write(data); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.receipt, err = createTrailInitFenceFile(f.root.Name(), handle, prefix+"-receipt", windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return err
	}
	if _, err := f.receipt.Write([]byte(trailInitBlankReceipt)); err != nil {
		return err
	}
	return ctx.Err()
}

// The state-root owner has already verified the inherited DACL. Creating the
// exact new leaf against its original directory handle avoids a path reopen.
func createTrailInitFenceFile(root string, parent windows.Handle, leaf string, share uint32) (*os.File, error) {
	name, err := windows.NewNTUnicodeString(leaf)
	if err != nil {
		return nil, err
	}
	object := windows.OBJECT_ATTRIBUTES{
		RootDirectory: parent, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE,
	}
	object.Length = uint32(unsafe.Sizeof(object))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	access := uint32(windows.GENERIC_READ | windows.GENERIC_WRITE | windows.DELETE | windows.SYNCHRONIZE)
	options := uint32(windows.FILE_NON_DIRECTORY_FILE | windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT)
	if err := windows.NtCreateFile(&handle, access, &object, &status, nil, windows.FILE_ATTRIBUTE_NORMAL,
		share, windows.FILE_CREATE, options, 0, 0); err != nil {
		return nil, err
	}
	if handle == 0 || handle == windows.InvalidHandle {
		return nil, ErrProviderUpdateEvidence
	}
	return os.NewFile(uintptr(handle), filepath.Join(root, leaf)), nil
}

func (f *trailInitModuleFence) environment() []string {
	return []string{
		"NODE_OPTIONS=--import=data:text/javascript;base64," + base64.StdEncoding.EncodeToString([]byte(trailProjectModuleLoader)),
		"DOTENV_CONFIG_PATH=" + os.DevNull,
		"MCPHUB_TRAIL_INIT_MODULES=" + f.manifest.Name(),
		"MCPHUB_TRAIL_INIT_MODULES_SHA256=" + fmt.Sprintf("%x", f.manifestID),
		"MCPHUB_TRAIL_INIT_RECEIPT=" + f.receipt.Name(),
	}
}

func (f *trailInitModuleFence) verify() error {
	var receipt [len(trailInitBlankReceipt)]byte
	if _, err := f.receipt.ReadAt(receipt[:], 0); err != nil {
		return errors.Join(errors.New("Trail init loader observation unavailable"), err)
	}
	info, err := f.receipt.Stat()
	if err != nil || info.Size() != int64(len(receipt)) {
		return errors.Join(errors.New("Trail init loader observation incomplete"), err)
	}
	return checkTrailInitLoaderReceipt(receipt[:])
}

func checkTrailInitLoaderReceipt(receipt []byte) error {
	if len(receipt) != len(trailInitBlankReceipt) {
		return errors.New("Trail init loader observation incomplete")
	}
	if receipt[4] == 'D' {
		return errors.New("Trail init Node loader refused an unqualified module or input")
	}
	switch string(receipt) {
	case "R0000", "RLCS0":
		return nil
	case "RLCF0", "RL0F0":
		return errors.New("Trail init branch worker failed")
	default:
		return errors.New("Trail init loader or branch completion unverified")
	}
}

// Called by original custody only after its receipt proves every child has
// exited or none was created. Loader evidence and cleanup are independent.
func (f *trailInitModuleFence) receiveAndClose(settled process.ContainedNativeSnapshot) (receiptErr, closeErr error) {
	if settled.RootWaitKnown {
		receiptErr = f.verify()
	}
	return receiptErr, f.close()
}

func (f *trailInitModuleFence) close() error {
	var cleanup error
	for _, file := range []*os.File{f.receipt, f.manifest} {
		if file == nil {
			continue
		}
		deleteOnClose := byte(1)
		var status windows.IO_STATUS_BLOCK
		err := windows.NtSetInformationFile(windows.Handle(file.Fd()), &status, &deleteOnClose, 1, windows.FileDispositionInformation)
		if err = errors.Join(err, file.Close()); err != nil {
			cleanup = errors.Join(cleanup, err)
			continue
		}
		if _, err := f.root.Lstat(filepath.Base(file.Name())); !errors.Is(err, fs.ErrNotExist) {
			cleanup = errors.Join(cleanup, errors.New("Trail init loader temporary file is not proved absent"), err)
		}
	}
	return errors.Join(cleanup, f.root.Close())
}
