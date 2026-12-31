package cbuild

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCTestReportsCaptureTruncation(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bindir := t.TempDir()
	copyExe(t, self, filepath.Join(bindir, exeName("ctest")))
	t.Setenv("CMAKE_BIN", filepath.Join(bindir, exeName("cmake")))
	for _, mode := range []string{"small", "large", "missing", "duplicate", "empty"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MCP_CBUILD_FAKE_CTEST", mode)
			value, err := callWithArgs(t, toolNamed(t, "cmake_test"), map[string]any{
				"working_dir": t.TempDir(), "preset": "default",
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var got testResult
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			wantPartial := mode == "large" || mode == "missing" || mode == "duplicate"
			wantTotal := 2
			switch mode {
			case "large", "missing":
				wantTotal = 1
			case "empty":
				wantTotal = 0
			}
			if got.ResultsPartial != wantPartial || got.OutputTruncated != (mode == "large") ||
				got.Total != wantTotal || got.Passed != wantTotal || len(got.Tests) != wantTotal {
				t.Fatalf("mode %s: counts/partial flags = %+v", mode, got)
			}
			if !got.Success || got.ExitCode != 0 {
				t.Fatalf("command success changed by capture metadata: %+v", got)
			}
		})
	}
}

const junitFixture = "<testsuite tests=\"2\"><testcase name=\"first\"/><testcase name=\"last\"/></testsuite>"

func TestCTestPublishesOnlyCurrentJUnit(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bindir := t.TempDir()
	copyExe(t, self, filepath.Join(bindir, exeName("ctest")))
	t.Setenv("CMAKE_BIN", filepath.Join(bindir, exeName("cmake")))
	dir := t.TempDir()
	report := filepath.Join(dir, "report.xml")
	wantReport := "<testsuite name=\"stale\"/>"
	if err := os.WriteFile(report, []byte(wantReport), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"no-junit", "write-junit", "malformed-junit", "no-junit"} {
		t.Setenv("MCP_CBUILD_FAKE_CTEST", mode)
		value, err := callWithArgs(t, toolNamed(t, "cmake_test"), map[string]any{
			"working_dir": dir, "preset": "default", "output_junit": "report.xml",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := value.(testResult)
		switch mode {
		case "write-junit":
			if !got.Success || got.JUnitPath != report || got.JUnitError != "" {
				t.Fatalf("current report was not published: %+v", got)
			}
			wantReport = junitFixture
		case "malformed-junit":
			if !got.Success || got.ExitCode != 0 || got.JUnitPath != "" || got.JUnitError == "" {
				t.Fatalf("malformed JUnit changed the process result or was published: %+v", got)
			}
		default:
			if got.Success || got.ExitCode != 7 || got.JUnitPath != "" || got.JUnitError == "" {
				t.Fatalf("prior report was advertised after an invocation with no report: %+v", got)
			}
		}
		data, err := os.ReadFile(report)
		if err != nil || string(data) != wantReport {
			t.Fatalf("report bytes after %s = %q, %v", mode, data, err)
		}
	}
}
