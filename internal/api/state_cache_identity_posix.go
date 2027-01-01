//go:build !windows

package api

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type stateCacheLeaf = unix.Stat_t
type stateCacheID struct{ device, inode uint64 }

func posixCacheID(device, inode uint64) stateCacheID {
	if inode == 0 {
		return stateCacheID{}
	}
	return stateCacheID{device, inode}
}

func stateCacheOpenedStamp(st unix.Stat_t) (stateCacheStamp, error) {
	return stateCacheStamp{id: posixCacheID(uint64(st.Dev), uint64(st.Ino)), size: st.Size, modified: time.Unix(st.Mtim.Unix())}, nil
}

func statStateCacheFile(path string) (stateCacheStamp, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return stateCacheStamp{}, err
	}
	stamp := stateCacheStamp{size: info.Size(), modified: info.ModTime(), irregular: !info.Mode().IsRegular()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil && !stamp.irregular {
		stamp.id = posixCacheID(uint64(st.Dev), uint64(st.Ino))
	}
	return stamp, nil
}
