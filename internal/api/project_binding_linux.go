package api

import (
	"errors"

	"golang.org/x/sys/unix"
)

func projectBindingDirectoryBirthTime(fd int, _ unix.Stat_t) (int64, int64, error) {
	var stat unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &stat); err != nil {
		return 0, 0, errors.Join(errProjectBindingIdentityUnavailable, err)
	}
	if stat.Mask&unix.STATX_BTIME == 0 {
		return 0, 0, errProjectBindingIdentityUnavailable
	}
	return stat.Btime.Sec, int64(stat.Btime.Nsec), nil
}
