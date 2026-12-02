package cli

import (
	"bytes"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

func TestWriteRestartResultsReportsSubmissionWithoutClaimingRestart(t *testing.T) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := writeRestartResults(cmd, []api.RestartResult{
		{TaskName: "scheduler", StartRequested: true},
		{TaskName: "unmarked"},
		{TaskName: "failed", Err: "scheduler refused"},
	})
	if err == nil {
		t.Fatal("partial failure must still return an error")
	}
	for _, want := range []string{
		"Start request submitted: scheduler",
		"startup not verified: unmarked",
		"failed: scheduler refused",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\u2713 Restarted ") {
		t.Errorf("no row establishes observed startup: %s", out.String())
	}
}
