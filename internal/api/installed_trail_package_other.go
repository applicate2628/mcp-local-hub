//go:build !windows

package api

import (
	"context"
	"errors"
)

func (s *ConnectedTrailPackageSession) Observe(ctx context.Context, a *API, root string) (*ConnectedTrailPackage, error) {
	return nil, errors.Join(ErrConnectedTrailPackageUnverified, errors.New("installed Trail package qualification requires Windows"))
}
