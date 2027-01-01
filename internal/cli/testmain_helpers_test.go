package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLITestBinaryRejectsMalformedHelperDispatch(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  []string
	}{
		{name: "exit sentinel without selector", args: []string{"-test.run=^$"}, env: []string{"MCPHUB_TEST_CHILD_EXIT_CODE=42"}},
		{name: "pid sentinel with wrong selector", args: []string{"-test.run=^TestDoesNotExist$"}, env: []string{"MCPHUB_PID_MATCH_HELPER=1"}},
		{name: "selector without sentinel", args: []string{"-test.run=^TestProductionTerminateFn_HelperSleep$"}},
		{name: "conflicting helpers", args: []string{"-test.run=^$"}, env: []string{"MCPHUB_PRODUCTION_TERMINATE_HELPER=1", "MCPHUB_PID_MATCH_HELPER=1"}},
		{name: "unknown overlay sentinel value", args: []string{"-test.run=^$"}, env: []string{overlayMarkerHelperSentinelEnv + "=2"}},
		{name: "codegraph selector without separator", args: []string{codeGraphCompatHelperRunArg}, env: []string{codeGraphCompatHelperEnv + "=1"}},
		{name: "precontrol selector without sentinel", args: []string{cliPrecontrolHelperRunArg}},
		{name: "empty precontrol sentinel", args: []string{cliPrecontrolHelperRunArg}, env: []string{cliPrecontrolHelperEnv + "="}},
		{name: "precontrol sentinel with wrong selector", args: []string{"-test.run=^$"}, env: []string{cliPrecontrolHelperEnv + "=1"}},
		{name: "precontrol with extra argv", args: []string{cliPrecontrolHelperRunArg, "-test.count=1"}, env: []string{cliPrecontrolHelperEnv + "=1"}},
		{name: "precontrol with competing helper", args: []string{cliPrecontrolHelperRunArg}, env: []string{cliPrecontrolHelperEnv + "=1", "MCPHUB_TEST_CHILD_EXIT_CODE=42"}},
		{name: "raw route", args: []string{"route"}},
		{name: "incomplete route", args: []string{"route", "--port"}},
		{name: "raw supervise", args: []string{"supervise"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], tc.args...)
			cmd.Env = append(withoutCLITestHelperEnvironment(os.Environ()), tc.env...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil {
				t.Fatalf("malformed helper dispatch exited 0; stderr=%q", stderr.String())
			}
		})
	}
}

func TestCLITestBinaryOverlayDumpReportsWriteResult(t *testing.T) {
	root := t.TempDir()
	const sample = "MCPHUB_TEST_ENV_DUMP_VALUE=synthetic"
	runDump := func(path string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSpawnEnvDumpHelper$")
		// Simulate an inherited competing role spelled with mixed case.
		cmd.Env = append(withoutCLITestHelperEnvironment([]string{"mCpHuB_TEST_CHILD_EXIT_CODE=42", sample}),
			overlayMarkerHelperSentinelEnv+"=1", overlayMarkerHelperDumpPathEnv+"="+path,
			"TEMP="+root, "TMP="+root, "TMPDIR="+root)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	checkDump := func(path string) {
		t.Helper()
		if out, err := runDump(path); err != nil {
			t.Fatalf("write dump: %v, output %q", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains("\n"+string(data)+"\n", "\n"+sample+"\n") {
			t.Fatal("successful dump did not contain the synthetic value")
		}
	}

	checkDump(filepath.Join(root, "env.txt"))
	missingDir := filepath.Join(root, "missing")
	retryPath := filepath.Join(missingDir, "env.txt")
	out, err := runDump(retryPath)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 || !strings.Contains(out, "write env-dump result:") || strings.Contains(out, sample) {
		t.Fatalf("failed write did not report its own failure: %v, output %q", err, out)
	}
	if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed write left a result: %v", err)
	}
	if err := os.Mkdir(missingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkDump(retryPath)
}

func withoutCLITestHelperEnvironment(env []string) []string {
	keys := []string{
		"MCPHUB_TEST_CHILD_EXIT_CODE",
		staleExitHelperSentinelEnv,
		staleExitHelperReleaseEnv,
		"MCPHUB_PRODUCTION_TERMINATE_HELPER",
		"MCPHUB_PID_MATCH_HELPER",
		overlayMarkerHelperSentinelEnv,
		overlayMarkerHelperDumpPathEnv,
		forensicsSinkChildEnv,
		forensicsSinkChildModeEnv,
		cliProductionArgvHelperEnv,
		codeGraphCompatHelperEnv,
		cliPrecontrolHelperEnv,
	}
	result := make([]string, 0, len(env))
	for _, entry := range env {
		singleEntry := []string{entry}
		keep := true
		for _, key := range keys {
			if _, present := lookupEnvValueCaseFold(singleEntry, key); present {
				keep = false
				break
			}
		}
		if keep {
			result = append(result, entry)
		}
	}
	return result
}

func cliTestStateRoots(t *testing.T, dir string) map[string]struct{} {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "mcphub-cli-test-state-*"))
	if err != nil {
		t.Fatalf("glob CLI test-state roots: %v", err)
	}
	roots := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		roots[path] = struct{}{}
	}
	return roots
}

func TestCLITestBinaryHelpers_BypassPackageStateRoot(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     []string
		kill    bool
		prepare func(*testing.T) []string
	}{
		{
			name: "exit-code",
			args: []string{"-test.run=^TestFormatChildExit_RealProcessShowsExitCode$"},
			env:  []string{"MCPHUB_TEST_CHILD_EXIT_CODE=42"},
		},
		{
			name: "stale-exit-release",
			args: []string{"-test.run=^TestStaleExitReleaseHelper$"},
			prepare: func(t *testing.T) []string {
				releasePath := filepath.Join(t.TempDir(), "release")
				if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
					t.Fatalf("create stale-exit release marker: %v", err)
				}
				return []string{
					staleExitHelperSentinelEnv + "=1",
					staleExitHelperReleaseEnv + "=" + releasePath,
				}
			},
		},
		{
			name: "production-terminate",
			args: []string{"-test.run=^TestProductionTerminateFn_HelperSleep$"},
			env:  []string{"MCPHUB_PRODUCTION_TERMINATE_HELPER=1"},
			kill: true,
		},
		{
			name: "pid-match",
			args: []string{"-test.run=^TestPidMatchesMcphub_HelperSleep$"},
			env:  []string{"MCPHUB_PID_MATCH_HELPER=1"},
			kill: true,
		},
		{
			name: "production-supervisor-argv",
			args: []string{"supervise"},
			env:  []string{cliProductionArgvHelperEnv + "=1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := cliTestStateRoots(t, os.TempDir())
			env := append([]string{}, tc.env...)
			if tc.prepare != nil {
				env = append(env, tc.prepare(t)...)
			}

			cmd := exec.Command(os.Args[0], tc.args...)
			cmd.Env = append(os.Environ(), env...)
			if err := cmd.Start(); err != nil {
				t.Fatalf("start helper child: %v", err)
			}
			if tc.kill {
				time.Sleep(100 * time.Millisecond)
				if err := cmd.Process.Kill(); err != nil {
					t.Fatalf("kill helper child: %v", err)
				}
			}
			_ = cmd.Wait()

			for path := range cliTestStateRoots(t, os.TempDir()) {
				if _, existed := before[path]; !existed {
					t.Errorf("helper child left package test-state root %s", path)
				}
			}
		})
	}
}
