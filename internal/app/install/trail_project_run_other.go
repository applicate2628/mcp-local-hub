//go:build !windows

package install

import (
	"context"
	"fmt"
	"io/fs"
	"os"
)

func runTrailProjectInit(context.Context, TrailProjectAdmission) (bool, error) {
	return false, fmt.Errorf("%w: Windows Trail init process owner unavailable", ErrProviderUpdateEvidence)
}

// Non-Windows builds never invoke the external CLI for mutation.
func checkTrailProjectWriteFile(*os.Root, string, fs.FileInfo) error { return nil }
