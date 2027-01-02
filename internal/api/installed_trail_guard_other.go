//go:build !windows

package api

import (
	"context"
	"errors"
)

func (*ConnectedTrailPackage) WithInputsHeld(context.Context, func(context.Context) error) error {
	return errors.Join(ErrConnectedTrailPackageUnverified, errors.New("holding verified Trail inputs requires Windows"))
}

func (*API) WithConnectedTrailInitCustody(context.Context, string, *ConnectedTrailPackage, func(context.Context) error) error {
	return ErrConnectedTrailPackageUnverified
}

func HeldTrailModulePaths(context.Context, string) ([]string, error) {
	return nil, errors.Join(ErrConnectedTrailPackageUnverified, errors.New("holding verified Trail inputs requires Windows"))
}
