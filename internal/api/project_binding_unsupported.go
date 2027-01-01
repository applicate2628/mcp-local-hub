//go:build !windows && !linux && !darwin

package api

import "golang.org/x/sys/unix"

func projectBindingDirectoryBirthTime(int, unix.Stat_t) (int64, int64, error) {
	return 0, 0, errProjectBindingIdentityUnavailable
}
