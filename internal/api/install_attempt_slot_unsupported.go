//go:build !windows && !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd

package api

import (
	"context"
	"errors"
)

func openInstallAttemptBoundSlot(context.Context, string) (installAttemptBoundSlot, error) {
	return nil, errors.New("install attempt: native state slot unsupported")
}
