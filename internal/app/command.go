package app

import (
	"sync"

	"github.com/spf13/cobra"
	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/app/workspace"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/cli"
)

// NewRootCommand composes the executable command tree. The Hub read service
// is scoped to this tree and initialized only when a workspace command uses it.
func NewRootCommand(binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, bindingErr error) *cobra.Command {
	profile := sync.OnceValue(func() cli.WorkspaceProfileReads {
		return workspace.NewReader(api.NewAPI(), api.DialSupervisorIPCStatusReadOnly)
	})
	return cli.NewRootCmdWithDependencies(binding, bindingErr, cli.RootDependencies{
		WorkspaceProfile: profile,
	})
}
