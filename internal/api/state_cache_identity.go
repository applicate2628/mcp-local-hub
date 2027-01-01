package api

import (
	"errors"
	"time"
)

// Identity detects atomic replacement. The established 32-lookup cadence
// bounds stale classifications for an in-place edit that restores metadata.
const stateCacheCompareEvery = 32

type stateCacheStamp struct {
	id        stateCacheID
	size      int64
	modified  time.Time
	irregular bool
}

func (a stateCacheStamp) matches(b stateCacheStamp) bool {
	return a.id != (stateCacheID{}) && a.id == b.id && a.consistent(b)
}

// An unavailable ID may never justify a cache hit. Still allow the caller
// to receive freshly admitted bytes when all available evidence agrees.
func (a stateCacheStamp) consistent(b stateCacheStamp) bool {
	return !a.irregular && !b.irregular && (a.id == (stateCacheID{}) || b.id == (stateCacheID{}) || a.id == b.id) && a.size == b.size && a.modified.Equal(b.modified)
}

type stateCacheReadFunc func(string, func(string, string, map[string]any) error) ([]byte, stateCacheStamp, error)

func readStateCacheFile(path string, sink func(string, string, map[string]any) error) ([]byte, stateCacheStamp, error) {
	var opened stateCacheStamp
	raw, err := readStateWithAudit(path, sink, func(leaf stateCacheLeaf) error {
		stamp, err := stateCacheOpenedStamp(leaf)
		opened = stamp
		return err
	})
	return raw, opened, err
}

var errStateCacheChanged = errors.New("state file changed during anchored read")

// Never associate the bytes of a temporary replacement with the original
// file, even when the name has reverted by the second metadata query.
func (before *stateCacheStamp) read(path string, sink func(string, string, map[string]any) error, read stateCacheReadFunc) ([]byte, error) {
	if read == nil {
		read = readStateCacheFile
	}
	// Share the registry observer's existing churn budget. A successful
	// post-probe is also the pre-probe for the next attempt. Never retry
	// an I/O, policy, or decoding error.
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		raw, opened, err := read(path, sink)
		if err != nil {
			return nil, err
		}
		after, err := statStateCacheFile(path)
		if err != nil {
			return nil, err
		}
		if !before.consistent(opened) || !before.consistent(after) || !opened.consistent(after) || int64(len(raw)) != before.size {
			*before = after
			continue
		}
		if opened.id == (stateCacheID{}) || after.id == (stateCacheID{}) {
			before.id = stateCacheID{}
		}
		return raw, nil
	}
	return nil, errStateCacheChanged
}
