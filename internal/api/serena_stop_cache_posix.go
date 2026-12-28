//go:build !windows

package api

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const serenaStopCacheChecksIdentity = true

func serenaStopCacheStatID(info os.FileInfo) serenaStopFileID {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return serenaStopFileID{}
	}
	return serenaStopFileID{device: uint64(st.Dev), inode: uint64(st.Ino)}
}

func readSerenaStopCacheFile(path string, sink func(level, event string, fields map[string]any) error) ([]byte, serenaStopFileID, error) {
	var opened serenaStopFileID
	// Same policy/audit route as ReadStateFileInodeAnchoredWithAuditSink with
	// the classifier's non-nil sink. The existing qualifier sees the fstat of
	// the admitted leaf whose descriptor then supplies the bytes.
	raw, err := readStateFileInodeAnchoredWithObservation(path, operatorRequiresSingleUserHome,
		stateFileReadCapBytes(path), true, false, sink, nil, nil, nil, func(st unix.Stat_t) error {
			opened = serenaStopFileID{device: uint64(st.Dev), inode: uint64(st.Ino)}
			return nil
		})
	return raw, opened, err
}
