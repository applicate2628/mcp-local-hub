//go:build !windows

package cli

import "os"

// Non-Windows os.Stat captures object identity in the returned metadata.
func observeIntentWatchFile(path string) (os.FileInfo, error) {
	return os.Stat(path)
}
