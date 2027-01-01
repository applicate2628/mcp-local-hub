//go:build windows

package scheduler

import (
	"context"
	"fmt"
	"os/user"
	"path/filepath"
	"strings"
)

// OwnedRunner is an optional native capability. It never falls back to Run.
// Recovery callers retain their existing cooperative transaction lease.
type OwnedRunner interface {
	RunOwned(context.Context, OwnedRunRequest) error
}

type OwnedRunRequest struct {
	Name            string
	ExpectedCommand string
	ExpectedRole    string
	ExpectedOwner   string
	// Nil permits either strict-mode flag state for legacy recovery callers.
	ExpectedStrictMode *bool
	// StartUnlessActive requires exact GUI arguments and starts only a Ready task.
	// ErrTaskAlreadyStarting reports an already queued or running task.
	StartUnlessActive bool
}

func (s *windowsScheduler) RunOwned(ctx context.Context, request OwnedRunRequest) error {
	if ctx == nil {
		return fmt.Errorf("%w: guarded run requires context", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if request.Name == "" || !strings.HasPrefix(request.Name, `\`) || strings.Contains(request.Name[1:], `\`) ||
		request.ExpectedOwner == "" || (request.ExpectedRole != "gui" && request.ExpectedRole != "supervise") || !filepath.IsAbs(request.ExpectedCommand) || filepath.Clean(request.ExpectedCommand) != request.ExpectedCommand {
		return fmt.Errorf("%w: incomplete guarded run expectation", ErrTaskCorrupt)
	}
	if request.StartUnlessActive && (request.ExpectedRole != "gui" || request.ExpectedStrictMode == nil) {
		return fmt.Errorf("%w: active-safe run requires exact GUI expectation", ErrTaskCorrupt)
	}
	response, err := schedulerCOM(ctx, schedulerCOMRequest{
		Operation: "run_owned", Name: request.Name, ExpectedCommand: request.ExpectedCommand,
		ExpectedRole: request.ExpectedRole, ExpectedOwner: request.ExpectedOwner,
		ExpectedStrictMode: request.ExpectedStrictMode, StartUnlessActive: request.StartUnlessActive,
	})
	if err != nil {
		return err
	}
	if request.StartUnlessActive && response.AlreadyStarting && !response.Started {
		return ErrTaskAlreadyStarting
	}
	if !response.Started || response.AlreadyStarting {
		return fmt.Errorf("%w: guarded run did not confirm start", ErrUnavailable)
	}
	return nil
}

func (*noopScheduler) observeEntrypointTask(context.Context, string, bool) (ownedTaskSnapshot, error) {
	return ownedTaskSnapshot{}, ErrTaskNotFound
}

// Strict named reads reject case aliases. A visible-only read can confirm a
// listed definition but must never be used to infer absence.
func (s *windowsScheduler) observeEntrypointTask(ctx context.Context, name string, visibleOnly bool) (ownedTaskSnapshot, error) {
	response, err := schedulerCOM(ctx, schedulerCOMRequest{Operation: "observe_entrypoint_task", Name: name, VisibleOnly: visibleOnly})
	if err != nil {
		return ownedTaskSnapshot{}, err
	}
	if response.Task == nil || response.Task.XML == "" {
		return ownedTaskSnapshot{}, fmt.Errorf("%w: missing entrypoint task XML", ErrTaskCorrupt)
	}
	status, err := taskStatusFromCOM(*response.Task)
	if err != nil {
		return ownedTaskSnapshot{}, err
	}
	return ownedTaskSnapshot{status: status, xml: response.Task.XML}, nil
}

// deleteOwnedGUI uses the same native identity guard as an owned GUI launch.
// Its caller supplies the original verified definition under the task lease.
func (s *windowsScheduler) deleteOwnedGUI(ctx context.Context, name, product string, expected []byte) error {
	return receiveOwnedGUIAction(ctx, "delete_owned_gui", name, product, expected)
}

func (s *windowsScheduler) verifyOwnedGUI(ctx context.Context, name, product string, expected []byte) error {
	return receiveOwnedGUIAction(ctx, "verify_owned_gui", name, product, expected)
}

func receiveOwnedGUIAction(ctx context.Context, operation, name, product string, expected []byte) error {
	current, err := user.Current()
	if err != nil {
		return fmt.Errorf("resolve GUI autorun task owner: %w", err)
	}
	if len(expected) == 0 || current.Uid == "" {
		return fmt.Errorf("%w: guarded GUI task operation requires exact XML and owner", ErrTaskCorrupt)
	}
	_, err = schedulerCOM(ctx, schedulerCOMRequest{
		Operation: operation, Name: name, ExpectedRole: "gui",
		ExpectedCommand: product, ExpectedOwner: current.Uid, ExpectedXML: string(expected),
	})
	return err
}
