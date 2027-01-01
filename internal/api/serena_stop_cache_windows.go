//go:build windows

package api

import "os"

const serenaStopCacheChecksIdentity = false

// Do not obtain identity from a Windows path FileInfo: SameFile can reopen
// that path. Keep the legacy cache contract until the ordinary anchored owner
// can provide a qualified identity without a second path open.
func serenaStopCacheStatID(os.FileInfo) serenaStopFileID {
	return serenaStopFileID{}
}

func readSerenaStopCacheFile(path string, sink func(level, event string, fields map[string]any) error) ([]byte, serenaStopFileID, error) {
	raw, err := ReadStateFileInodeAnchoredWithAuditSink(path, sink)
	return raw, serenaStopFileID{}, err
}
