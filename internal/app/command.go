package app

import (
	"sync"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/cli"
)

// NewRootCommand composes the executable command tree. The Hub read service
// is scoped to this tree and initialized only if codex-profile uses it.
func NewRootCommand(binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, bindingErr error) *cobra.Command {
	profile := sync.OnceValue(func() cli.WorkspaceProfileReads { return api.NewAPI() })
	return cli.NewRootCmdWithDependencies(binding, bindingErr, cli.RootDependencies{
		WorkspaceProfile: profile,
	})
}
