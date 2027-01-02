//go:build !windows

package api

import (
	"context"
	"errors"
)

func verifyConnectedTrailDistribution(context.Context, string, string, string) (func(context.Context) error, error) {
	return nil, errors.New("connected Trail distribution verification requires an ordinary Windows Node executable")
}
