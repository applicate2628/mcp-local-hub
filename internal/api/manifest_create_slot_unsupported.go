//go:build !windows && !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd

package api

import (
	"context"
	"errors"
)

func openManifestCreateSlot(context.Context, string) (manifestCreateSlot, error) {
	return nil, errors.New("manifest create: retained slot unsupported on this platform")
}
