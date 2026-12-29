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
	response, err := schedulerCOM(ctx, schedulerCOMRequest{Operation: "run_owned", Name: request.Name, ExpectedCommand: request.ExpectedCommand, ExpectedRole: request.ExpectedRole, ExpectedOwner: request.ExpectedOwner, ExpectedStrictMode: request.ExpectedStrictMode})
	if err != nil {
		return err
	}
	if !response.Started {
		return fmt.Errorf("%w: guarded run did not confirm start", ErrUnavailable)
	}
	return nil
}

func (s *windowsScheduler) observeOwnedGUI(ctx context.Context, name string) ([]byte, error) {
	response, err := schedulerCOM(ctx, schedulerCOMRequest{Operation: "observe_gui_task", Name: name})
	if err != nil {
		return nil, err
	}
	if response.Task == nil || response.Task.XML == "" {
		return nil, fmt.Errorf("%w: missing GUI autorun task XML", ErrTaskCorrupt)
	}
	return []byte(response.Task.XML), nil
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
