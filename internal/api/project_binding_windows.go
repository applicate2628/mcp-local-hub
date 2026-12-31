package api

import (
	"errors"

	"golang.org/x/sys/windows"
)

func projectBindingDirectoryIdentity(path string) (identity string, retErr error) {
	h, err := openTraverseOnlyDirHandleNoReparse(path)
	if err != nil {
		return "", err
	}
	defer func() {
		retErr = errors.Join(retErr, windows.CloseHandle(h))
	}()
	return projectBindingDirectoryIdentityFromHandle(h)
}

// projectBindingDirectoryIdentityFromHandle borrows the caller's open
// directory handle and captures the ID and creation time of that object.
func projectBindingDirectoryIdentityFromHandle(h windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", errProjectBindingRoot
	}
	if info.CreationTime == (windows.Filetime{}) {
		return "", errProjectBindingIdentityUnavailable
	}
	id, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return "", errors.Join(errProjectBindingIdentityUnavailable, err)
	}
	return windowsCodexProjectObjectDigest(id) + ":" + observedStateReadWindowsIdentity(info), nil
}
