//go:build !windows

package api

import "os"

// A hard link publishes the complete file and leaves the temporary name to settle.
func publishManifestNoReplace(source, target string) (bool, error) {
	return false, os.Link(source, target)
}
