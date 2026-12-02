package api

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWeeklyRefreshAllOnlySubmitsWithAdmittedStopOutcome(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	cases := []struct {
		name    string
		port    int
		outcome portKillOutcome
		err     error
		submit  bool
	}{
		{"absent", 9201, portKillNoListener, nil, true},
		{"released-port", 9202, portKillKilled, nil, true},
		{"no-port", 0, portKillNoPort, nil, true},
		{"live-unowned", 9203, portKillProbeUnknown, &OriginalProcessOwnerRequiredError{}, false},
		{"probe-error", 9204, portKillProbeUnknown, errors.New("fixture port probe failed"), false},
		{"unavailable", 9205, portKillLookupUnavailable, nil, false},
		{"timeout", 9206, portKillNoListener, errors.New("fixture port stayed bound"), false},
	}
	reg := NewRegistry(h.regPath)
	for _, c := range cases {
		reg.Put(WorkspaceEntry{WorkspaceKey: c.name, Language: "python", TaskName: c.name, WeeklyRefresh: true, Port: c.port, Backend: "mcp-language-server"})
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	calls := map[int]int{}
	oldLegacy, oldOutcome := killByPortFn, forceKillByPortFn
	defer func() { killByPortFn, forceKillByPortFn = oldLegacy, oldOutcome }()
	forceKillByPortFn = func(port int, _ time.Duration) (portKillOutcome, error) {
		calls[port]++
		for _, c := range cases {
			if c.port == port {
				return c.outcome, c.err
			}
		}
		return portKillProbeUnknown, errors.New("unexpected fixture port")
	}
	killByPortFn = func(int, time.Duration) error {
		t.Error("weekly refresh discarded the explicit port outcome")
		return errors.New("legacy adapter called")
	}
	report, err := NewAPI().WeeklyRefreshAll()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range cases {
		if c.submit {
			want = append(want, c.name)
		} else if !strings.Contains(strings.Join(report.Warnings, "\n"), "task "+c.name+")") {
			t.Errorf("skip reason missing for %s", c.name)
		}
		if c.port != 0 && calls[c.port] != 1 {
			t.Errorf("port %d inspected %d times", c.port, calls[c.port])
		}
	}
	if calls[0] != 0 {
		t.Fatal("task-only launch unexpectedly probed a port")
	}
	got := slices.Clone(h.fakeSch.runNames)
	slices.Sort(got)
	slices.Sort(want)
	slices.Sort(report.Submitted)
	if !slices.Equal(got, want) || !slices.Equal(report.Submitted, want) || len(report.Restarted) != 0 {
		t.Fatalf("weekly submitted an unproven replacement: calls=%v report=%+v want=%v", got, report, want)
	}
}
