//go:build !windows

package api

import (
	"context"
	"errors"
)

func ObserveOriginalIPv4LoopbackListenerPID(context.Context, uint16) (uint32, error) {
	return 0, errors.New("original Windows TCP listener observation unavailable")
}
