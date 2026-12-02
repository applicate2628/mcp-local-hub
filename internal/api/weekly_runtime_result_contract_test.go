package api

import (
	"testing"
	"time"
)

func TestWeeklyRefreshRunAcknowledgmentDoesNotProveRestart(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	reg.Put(WorkspaceEntry{WorkspaceKey: "owned-fixture", Language: "python", TaskName: "fixture-task", WeeklyRefresh: true, Port: 9200, Backend: "mcp-language-server"})
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	stops := 0
	previous := killByPortFn
	defer func() { killByPortFn = previous }()
	killByPortFn = func(int, time.Duration) error {
		stops++
		return &OriginalProcessOwnerRequiredError{}
	}
	report, err := NewAPI().WeeklyRefreshAll()
	if err != nil {
		t.Fatal(err)
	}
	if stops != 1 || len(report.Warnings) == 0 {
		t.Fatalf("fixture did not observe one refused stop: stops=%d report=%+v", stops, report)
	}
	// The fake Run can only acknowledge a request. It never replaces any process.
	if len(report.Submitted) != 1 || report.Submitted[0] != "fixture-task" {
		t.Errorf("missing scheduler acknowledgment: %+v", report)
	}
	if len(report.Restarted) != 0 {
		t.Errorf("reported completed restart without a new ready generation: %v", report.Restarted)
	}
}
