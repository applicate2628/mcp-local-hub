package daemon

import (
	"context"
	"errors"
	"sync/atomic"
)

var errProjectOperationRefused = errors.New("automatic project operation was refused before delivery")

type projectOperationGuardsKey struct{}

type projectOperationGuards struct {
	checkCreate func(context.Context) error
	admitSend   func(context.Context) error
	sendEntered atomic.Bool
}

// The create check belongs to the proxy generation and survives detached
// materialization. Only the original request uses send admission.
func withProjectOperationGuards(ctx context.Context, checkCreate, admitSend func(context.Context) error) context.Context {
	return context.WithValue(ctx, projectOperationGuardsKey{}, &projectOperationGuards{checkCreate: checkCreate, admitSend: admitSend})
}

func projectOperationGuardsFrom(ctx context.Context) *projectOperationGuards {
	if ctx == nil {
		return nil
	}
	guards, _ := ctx.Value(projectOperationGuardsKey{}).(*projectOperationGuards)
	return guards
}

func checkProjectOperationCreate(ctx context.Context) error {
	guards := projectOperationGuardsFrom(ctx)
	if guards == nil {
		return errProjectOperationRefused
	}
	return checkProjectOperationGuard(ctx, guards.checkCreate)
}

func (g *projectOperationGuards) admit(ctx context.Context) error {
	if g == nil || !g.sendEntered.CompareAndSwap(false, true) {
		return errProjectOperationRefused
	}
	return checkProjectOperationGuard(ctx, g.admitSend)
}

func checkProjectOperationGuard(ctx context.Context, check func(context.Context) error) error {
	if ctx == nil || check == nil {
		return errProjectOperationRefused
	}
	if err := ctx.Err(); err != nil {
		return &projectOperationRefusal{cause: err}
	}
	if err := errors.Join(check(ctx), ctx.Err()); err != nil {
		return &projectOperationRefusal{cause: err}
	}
	return nil
}

// A guard's cause remains inspectable without printing private request data.
type projectOperationRefusal struct{ cause error }

func (e *projectOperationRefusal) Error() string { return errProjectOperationRefused.Error() }
func (e *projectOperationRefusal) Unwrap() []error {
	return []error{errProjectOperationRefused, e.cause}
}
