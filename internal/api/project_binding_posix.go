//go:build !windows

package api

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

func projectBindingDirectoryIdentity(path string) (identity string, retErr error) {
	fd, err := openExistingRealDirAt(unix.AT_FDCWD, path)
	if err != nil {
		return "", err
	}
	defer func() {
		retErr = errors.Join(retErr, unix.Close(fd))
	}()
	return projectBindingDirectoryIdentityFromFD(fd)
}

// projectBindingDirectoryIdentityFromFD borrows the caller's open directory
// descriptor. Birth time distinguishes objects that reuse an inode number.
func projectBindingDirectoryIdentityFromFD(fd int) (string, error) {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return "", err
	}
	if info.Ino == 0 || info.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errProjectBindingRoot
	}
	sec, nsec, err := projectBindingDirectoryBirthTime(fd, info)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%d", codexProjectLayerIdentityPOSIX(observedStateReadPOSIXIdentity(info)), sec, nsec), nil
}
