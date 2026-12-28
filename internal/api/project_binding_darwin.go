package api

import "golang.org/x/sys/unix"

func projectBindingDirectoryBirthTime(_ int, info unix.Stat_t) (int64, int64, error) {
	if info.Btim == (unix.Timespec{}) {
		return 0, 0, errProjectBindingIdentityUnavailable
	}
	return info.Btim.Sec, info.Btim.Nsec, nil
}
