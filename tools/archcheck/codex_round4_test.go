package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/archguard"
)

func TestPathMatchesAnySupportsRecursiveDoubleStar(t *testing.T) {
	pattern := []string{"internal/**/*_test.go"}
	for _, path := range []string{
		"internal/x_test.go",
		"internal/a/b_test.go",
		"internal/a/b/c_test.go",
	} {
		if !pathMatchesAny(pattern, path) {
			t.Errorf("pattern did not match %q", path)
		}
	}
	if pathMatchesAny(pattern, "internal/a/b.go") {
		t.Fatal("test-file pattern matched a non-test Go file")
	}
}

func TestRunBaselineWritesRequestedReports(t *testing.T) {
	root, policy := fixture(t)
	owners := write(t, "owners.yaml", `{"schema_version":1,"rules":[{"globs":["**"],"owner":"architecture","work_package":"WP-11","remove_by":"2027-01-01","reason":"legacy"}]}`)
	reportDir := t.TempDir()
	jsonPath := filepath.Join(reportDir, "report.json")
	markdownPath := filepath.Join(reportDir, "report.md")

	var out, errOut bytes.Buffer
	code := run([]string{
		"baseline",
		"--root", root,
		"--policy", policy,
		"--owners", owners,
		"--generated-from", "abc",
		"--report-json", jsonPath,
		"--report-md", markdownPath,
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errOut.String())
	}
	jsonBody, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	markdownBody, err := os.ReadFile(markdownPath)
	if err != nil {
		t.Fatal(err)
	}
	var inventory archguard.Report
	if err := json.Unmarshal(jsonBody, &inventory); err != nil {
		t.Fatalf("read JSON inventory: %v", err)
	}
	baseline, err := archguard.LoadBaseline(write(t, "generated-baseline.yaml", out.String()))
	if err != nil {
		t.Fatalf("read generated baseline: %v", err)
	}
	if baseline.GeneratedFrom != "abc" || len(baseline.Entries) != 1 || len(inventory.Violations) != 1 {
		t.Fatalf("source=%q baseline entries=%d inventory violations=%d", baseline.GeneratedFrom, len(baseline.Entries), len(inventory.Violations))
	}
	entry := baseline.Entries[0]
	if entry.Violation != inventory.Violations[0] || entry.Kind != archguard.KindMutableGlobal || entry.Location.Path != "internal/x/x.go" {
		t.Fatalf("baseline entry and source inventory disagree: entry=%+v inventory=%+v", entry.Violation, inventory.Violations[0])
	}
	if entry.Owner != "architecture" || entry.WorkPackage != "WP-11" || entry.RemoveBy != "2027-01-01" || entry.Reason != "legacy" {
		t.Fatalf("baseline entry lost its observed owner rule: %+v", entry)
	}
	if !bytes.Contains(markdownBody, []byte("# Architecture Report")) {
		t.Fatalf("markdown report=%s", markdownBody)
	}
}

func TestRunRequiresExplicitPolicyPath(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"scan"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--policy") {
		t.Fatalf("code=%d stderr=%s", code, errOut.String())
	}
}
