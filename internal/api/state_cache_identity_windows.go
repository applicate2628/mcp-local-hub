//go:build windows

package api

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/winvolume"
)

type stateCacheLeaf struct {
	handle windows.Handle
	info   windows.ByHandleFileInformation
}
type stateCacheID = ConfigParentDirectoryIdentityV1

func stateCacheOpenedStamp(leaf stateCacheLeaf) (stateCacheStamp, error) {
	info := leaf.info
	stamp := stateCacheStamp{size: int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow), modified: time.Unix(0, info.LastWriteTime.Nanoseconds())}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		// Let the anchored reader run its normal audit and refusal.
		stamp.irregular = true
		return stamp, nil
	}
	id, err := queryNativeFileIdentity(leaf.handle)
	if err != nil && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_NOT_SUPPORTED) && !errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		return stateCacheStamp{}, err
	}
	if err == nil && id.FileID != ([16]byte{}) {
		stamp.id = id
	}
	return stamp, nil
}

// FileInfo from a path Stat may defer its ID lookup until SameFile, by
// which time the name can refer to a different file. Capture ID and metadata
// on one attributes-only handle. The ordinary reader still owns policy and data.
func statStateCacheFile(path string) (stamp stateCacheStamp, retErr error) {
	name, err := windows.UTF16PtrFromString(winvolume.Win32Path(path))
	if err != nil {
		return stamp, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return stamp, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(h)) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return stamp, err
	}
	return stateCacheOpenedStamp(stateCacheLeaf{h, info})
}
