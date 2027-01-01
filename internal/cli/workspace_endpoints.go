package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/app/workspace"
)

// WorkspaceProfileReads is the read service shared by both workspace commands.
type WorkspaceProfileReads interface {
	ReadEndpoints(context.Context, workspace.Query) (workspace.Endpoints, error)
	PlanCodexEndpoints(context.Context, workspace.Query, int, int) (workspace.Endpoints, error)
}

func newWorkspaceEndpointsCmd(read func() WorkspaceProfileReads) *cobra.Command {
	var query workspace.Query
	cmd := &cobra.Command{
		Use:   "endpoints",
		Short: "Print ready project-scoped MCP endpoints as JSON",
		Long:  "Print project-scoped MCP URLs as JSON using a ready Hub LSP router and CBuild listener.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateWorkspaceSelection(cmd, query); err != nil {
				return err
			}
			if read == nil {
				return errors.New("workspace endpoint read service is not configured")
			}
			service := read()
			if service == nil {
				return errors.New("workspace endpoint read service is not configured")
			}
			endpoints, err := service.ReadEndpoints(cmd.Context(), query)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(endpoints)
		},
	}
	bindWorkspaceSelection(cmd, &query)
	return cmd
}

func bindWorkspaceSelection(cmd *cobra.Command, query *workspace.Query) {
	cmd.Flags().StringVar(&query.ProjectRoot, "project-root", "", "Registered project root (default: discover from the current directory)")
	cmd.Flags().StringArrayVar(&query.Languages, "language", nil, "Registered language server (repeatable, default: all)")
}

func validateWorkspaceSelection(cmd *cobra.Command, query workspace.Query) error {
	if cmd.Flags().Changed("project-root") && query.ProjectRoot == "" {
		return errors.New("--project-root must name the registered project directory")
	}
	for _, language := range query.Languages {
		if !workspace.ValidLanguage(language) {
			return fmt.Errorf("invalid --language %q", language)
		}
	}
	return nil
}
