package cbuild

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCTest(t *testing.T) {
	out := "Test project C:/proj/build\n" +
		"    Start 1: hello_pass\n" +
		"1/4 Test #1: hello_pass ..................   Passed    0.01 sec\n" +
		"    Start 2: hello_fail\n" +
		"2/4 Test #2: hello_fail ..................***Failed    0.02 sec\n" +
		"    Start 3: slow_one\n" +
		"3/4 Test #3: slow_one ...................***Timeout   1.50 sec\n" +
		"    Start 4: skip_one\n" +
		"4/4 Test #4: skip_one ...................***Skipped    0.00 sec\n" +
		"\n" +
		"50% tests passed, 2 tests failed out of 4\n"

	observed := parseCTest(out)
	tests, complete := observed.tests, observed.complete
	if !complete {
		t.Fatal("complete CTest output was flagged as partial")
	}
	if len(tests) != 4 {
		t.Fatalf("got %d tests, want 4: %+v", len(tests), tests)
	}
	want := []testCase{
		{Name: "hello_pass", Status: "passed", WallMs: 10},
		{Name: "hello_fail", Status: "failed", WallMs: 20},
		{Name: "slow_one", Status: "timeout", WallMs: 1500},
		{Name: "skip_one", Status: "skipped", WallMs: 0},
	}
	for i, w := range want {
		if tests[i] != w {
			t.Errorf("test[%d]\n got: %+v\nwant: %+v", i, tests[i], w)
		}
	}
}

func TestParseCTestReconcilesSummary(t *testing.T) {
	const (
		pass         = "1/5 Test #1: pass .......... Passed 0.01 sec\n"
		skip         = "2/5 Test #2: skip ..........***Skipped 0.00 sec\n"
		disabled     = "3/5 Test #3: disabled .......***Not Run (Disabled) 0.00 sec\n"
		fail         = "4/5 Test #4: fail ..........***Failed 0.02 sec\n"
		missing      = "5/5 Test #5: missing .......***Not Run 0.00 sec\n"
		roundingRows = "1/4 Test #1: pass .......... Passed 0.01 sec\n" +
			"2/4 Test #2: skip ..........***Skipped 0.00 sec\n" +
			"3/4 Test #3: fail ..........***Failed 0.01 sec\n" +
			"4/4 Test #4: disabled ......***Not Run (Disabled) 0.00 sec\n"
	)
	for _, tc := range []struct {
		name, raw string
		complete  bool
		statuses  []string
	}{
		{
			name: "disabled does not enter the denominator",
			raw: strings.ReplaceAll(pass+skip+disabled, "/5 Test", "/3 Test") +
				"100% tests passed out of 2\n",
			complete: true, statuses: []string{"passed", "skipped", "disabled"},
		},
		{
			name:     "ordinary not run enters failures",
			raw:      pass + skip + disabled + fail + missing + "50% tests passed, 2 tests failed out of 4\n",
			complete: true, statuses: []string{"passed", "skipped", "disabled", "failed", "not_run"},
		},
		{
			name: "only disabled tests",
			raw: "1/1 Test #7: disabled .......***Not Run (Disabled) 0.00 sec\n" +
				"No tests were found!!!\n",
			complete: true, statuses: []string{"disabled"},
		},
		{
			name: "only skipped tests",
			raw: "1/1 Test #7: skip ..........***Skipped 0.00 sec\n" +
				"100% tests passed out of 1\n",
			complete: true, statuses: []string{"skipped"},
		},
		{
			name: "missing disabled progress slot",
			raw: strings.ReplaceAll(pass+skip, "/5 Test", "/3 Test") +
				"100% tests passed out of 2\n",
			statuses: []string{"passed", "skipped"},
		},
		{
			name: "duplicate progress slot with distinct IDs",
			raw: strings.ReplaceAll(pass+strings.Replace(skip, "2/5", "1/5", 1), "/5 Test", "/2 Test") +
				"100% tests passed out of 2\n",
			statuses: []string{"passed", "skipped"},
		},
		{
			name: "contradictory failure count",
			raw: "1/1 Test #1: fail ..........***Failed 0.02 sec\n" +
				"100% tests passed, 0 tests failed out of 1\n",
			statuses: []string{"failed"},
		},
		{
			name: "contradictory summaries",
			raw: "1/1 Test #1: pass .......... Passed 0.02 sec\n" +
				"0% tests passed, 1 tests failed out of 1\n" +
				"100% tests passed out of 1\n",
			statuses: []string{"passed"},
		},
		{
			name: "percentage out of range",
			raw: "1/1 Test #1: pass .......... Passed 0.01 sec\n" +
				"101% tests passed, 0 tests failed out of 1\n",
			statuses: []string{"passed"},
		},
		{
			name: "failures cannot report 100 percent",
			raw: "1/1 Test #1: fail ..........***Failed 0.01 sec\n" +
				"100% tests passed, 1 tests failed out of 1\n",
			statuses: []string{"failed"},
		},
		{
			name: "no failures require 100 percent",
			raw: "1/1 Test #1: pass .......... Passed 0.01 sec\n" +
				"99% tests passed, 0 tests failed out of 1\n",
			statuses: []string{"passed"},
		},
		{
			name: "all failures require zero percent",
			raw: "1/1 Test #1: fail ..........***Failed 0.01 sec\n" +
				"1% tests passed, 1 tests failed out of 1\n",
			statuses: []string{"failed"},
		},
		{
			name: "mixed successes and failures require the matching percentage",
			raw: "1/2 Test #1: pass .......... Passed 0.01 sec\n" +
				"2/2 Test #2: fail ..........***Failed 0.01 sec\n" +
				"1% tests passed, 1 tests failed out of 2\n",
			statuses: []string{"passed", "failed"},
		},
		{
			name:     "fractional percentage may round down",
			raw:      roundingRows + "66% tests passed, 1 tests failed out of 3\n",
			complete: true, statuses: []string{"passed", "skipped", "failed", "disabled"},
		},
		{
			name:     "fractional percentage may round up",
			raw:      roundingRows + "67% tests passed, 1 tests failed out of 3\n",
			complete: true, statuses: []string{"passed", "skipped", "failed", "disabled"},
		},
		{
			name: "summary percentages disagree",
			raw: roundingRows +
				"66% tests passed, 1 tests failed out of 3\n" +
				"67% tests passed, 1 tests failed out of 3\n",
			statuses: []string{"passed", "skipped", "failed", "disabled"},
		},
		{
			name: "bare disabled label is an unknown failure",
			raw: "1/1 Test #1: unexpected ....***Disabled 0.01 sec\n" +
				"0% tests passed, 1 tests failed out of 1\n",
			complete: true, statuses: []string{"unknown"},
		},
		{
			name: "no tests marker with an eligible row",
			raw: "1/1 Test #1: pass .......... Passed 0.01 sec\n" +
				"No tests were found!!!\n",
			statuses: []string{"passed"},
		},
		{
			name:     "no summary",
			raw:      "1/1 Test #1: pass .......... Passed 0.01 sec\n",
			statuses: []string{"passed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := parseCTest(tc.raw)
			tests, complete := observed.tests, observed.complete
			if complete != tc.complete || len(tests) != len(tc.statuses) {
				t.Errorf("complete = %t, tests = %+v, want complete = %t, statuses = %v",
					complete, tests, tc.complete, tc.statuses)
			}
			for i, test := range tests {
				if i < len(tc.statuses) && test.Status != tc.statuses[i] {
					t.Errorf("test %s: status = %q, want %q", test.Name, test.Status, tc.statuses[i])
				}
			}
		})
	}
}

func TestCTestSummaryPercentageWithLargeCounts(t *testing.T) {
	summary := ctestSummary{eligible: math.MaxInt, failed: 1, percent: 99}
	if !summary.validPercentage() {
		t.Fatal("near-100 percent with one failure was rejected")
	}
	summary.percent = 98
	if summary.validPercentage() {
		t.Fatal("98 percent with one failure was accepted")
	}
}

func TestParseCTestIgnoresNestedProgress(t *testing.T) {
	out := "1/2 Test #1: outer_first .......... Passed 0.01 sec\n" +
		"2:    2/2 Test #2: nested_last .......... Passed 0.01 sec\n" +
		"100% tests passed, 0 tests failed out of 2\n"
	observed := parseCTest(out)
	tests, complete := observed.tests, observed.complete
	if complete || len(tests) != 1 || tests[0].Name != "outer_first" {
		t.Fatalf("nested progress filled a missing outer result: complete=%t, tests=%+v", complete, tests)
	}
}

func TestParseCTestEmpty(t *testing.T) {
	observed := parseCTest("no tests were found!!!\n")
	if got := observed.tests; got == nil || len(got) != 0 || !observed.complete {
		t.Errorf("want non-nil empty slice, got %+v", got)
	}
}

func TestParseVcpkgList(t *testing.T) {
	out := "fmt:x64-windows          10.1.1#1     Formatting library for C++\n" +
		"zlib:x64-windows         1.3.1        A compression library\n" +
		"random noise line\n"
	pkgs := parseVcpkgList(out)
	if len(pkgs) != 2 {
		t.Fatalf("got %d packages, want 2: %+v", len(pkgs), pkgs)
	}
	if pkgs[0] != (installedPackage{Name: "fmt", Triplet: "x64-windows", Version: "10.1.1#1"}) {
		t.Errorf("pkg[0] = %+v", pkgs[0])
	}
	if pkgs[1] != (installedPackage{Name: "zlib", Triplet: "x64-windows", Version: "1.3.1"}) {
		t.Errorf("pkg[1] = %+v", pkgs[1])
	}
}

func TestParseVcpkgInstalled(t *testing.T) {
	out := "The following packages will be built and installed:\n" +
		"    fmt:x64-windows -> 10.1.1\n" +
		"  * vcpkg-cmake:x64-windows -> 2024-04-23\n" +
		"    spdlog[core]:x64-windows -> 1.14.1\n" +
		"    fmt:x64-windows -> 10.1.1\n" + // duplicate is collapsed
		"Elapsed time to handle install: 2 s\n"
	pkgs := parseVcpkgInstalled(out)
	if len(pkgs) != 3 {
		t.Fatalf("got %d packages, want 3: %+v", len(pkgs), pkgs)
	}
	want := []installedPackage{
		{Name: "fmt", Triplet: "x64-windows", Version: "10.1.1"},
		{Name: "vcpkg-cmake", Triplet: "x64-windows", Version: "2024-04-23"},
		{Name: "spdlog", Triplet: "x64-windows", Version: "1.14.1"},
	}
	for i, w := range want {
		if pkgs[i] != w {
			t.Errorf("pkg[%d]\n got: %+v\nwant: %+v", i, pkgs[i], w)
		}
	}
}

func TestParseVcpkgSearch(t *testing.T) {
	out := "fmt                  10.1.1#1         {Formatting library for C++}\n" +
		"fmt[core]                             The core feature\n" +
		"zlib                 1.3.1            A compression library\n"
	pkgs := parseVcpkgSearch(out)
	if len(pkgs) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(pkgs), pkgs)
	}
	if pkgs[0].Name != "fmt" || pkgs[0].Version != "10.1.1#1" || pkgs[0].Description != "{Formatting library for C++}" {
		t.Errorf("row[0] = %+v", pkgs[0])
	}
	// A feature row has no version column; the whole tail is the description.
	if pkgs[1].Name != "fmt[core]" || pkgs[1].Version != "" || pkgs[1].Description != "The core feature" {
		t.Errorf("row[1] = %+v", pkgs[1])
	}
	if pkgs[2].Name != "zlib" || pkgs[2].Version != "1.3.1" {
		t.Errorf("row[2] = %+v", pkgs[2])
	}
}

// TestParseVcpkgSearchGarbageSafe proves that error/status output never
// fabricates a package result. "error:  failed to fetch" has the 2-space column
// gap the row regex keys on, but its first token ("error:") is not a valid port
// name, so it must be skipped rather than surfaced as a package named "error:".
func TestParseVcpkgSearchGarbageSafe(t *testing.T) {
	garbage := "error:  failed to fetch baseline\n" +
		"warning:  something  happened\n" +
		"note:  unrelated  text\n" +
		"could not connect to the registry\n"
	pkgs := parseVcpkgSearch(garbage)
	if pkgs == nil {
		t.Fatal("want non-nil empty slice")
	}
	if len(pkgs) != 0 {
		t.Errorf("garbage output fabricated %d package(s): %+v", len(pkgs), pkgs)
	}

	// A real row mixed in with garbage is still parsed; the garbage is dropped.
	mixed := "error:  failed to fetch\n" +
		"fmt                  10.1.1#1         {Formatting library for C++}\n"
	pkgs = parseVcpkgSearch(mixed)
	if len(pkgs) != 1 || pkgs[0].Name != "fmt" {
		t.Errorf("mixed input: want exactly the fmt row, got %+v", pkgs)
	}
}

func TestValidateConfiguredCacheRejectsBinaryDirOnly(t *testing.T) {
	source := t.TempDir()
	buildDir := filepath.Join(source, "build")
	if err := os.Mkdir(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := fmt.Sprintf("CMAKE_BINARY_DIR:INTERNAL=%s\nCMAKE_HOME_DIRECTORY:INTERNAL=%s\n", buildDir, source)
	if err := os.WriteFile(filepath.Join(buildDir, "CMakeCache.txt"), []byte(cache), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validateConfiguredCache(source, buildDir); err == nil {
		t.Fatal("cache with CMAKE_BINARY_DIR but no CMAKE_CACHEFILE_DIR was accepted")
	}
}
