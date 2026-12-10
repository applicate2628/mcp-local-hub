package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

// MCP-Reliability smoke harness. These tests build the real `mcphub`
// binary once and exercise it via OS subprocess so regressions in the
// build / launch / cobra wiring / defer chain that DON'T surface in
// in-process tests get caught before merge.
//
// Coverage scope (β-α hybrid; full happy-path bridge is a future
// follow-up — needs a `--manifest-path` hook into the daemon command
// or a PATH-shim fixture and is out of scope for this regression
// gate):
//
//   - Binary builds AND launches AND exits 0 on a known-good cmd
//     (catches go-build regressions, main.go os.Exit chain,
//     SetBuildInfo wiring).
//   - Bad-server daemon command exits non-zero within 5s AND writes
//     the launch-failure diagnostic to the per-daemon log
//     (catches DM-3a defer-wrap regression in real OS context;
//     in-process TestDaemonCmd_RunFailure_AppendsToLog covers the
//     same logic but cannot catch regressions in main()'s exit-code
//     translation, cobra's SilenceUsage interaction, or signal
//     handler installation in the real binary).
//   - Help system reachable on a real subcommand (catches cobra
//     subcommand registration regressions in NewRootCmd).
//
// Qualified Windows runs borrow the supplied state-isolated command Product.
// A local build serves callers without that fixture.

var (
	mcphubBin       string
	mcphubBuildOnce sync.Once
	mcphubBuildErr  error
)

// ensureMcphubBinary returns the qualified command Product or builds cmd/mcphub
// once for the test process. Each qualified caller retains its own fixture.
func ensureMcphubBinary(t *testing.T) string {
	t.Helper()
	if path := qualifiedReliabilityProduct(t); path != "" {
		return path
	}
	mcphubBuildOnce.Do(func() {
		f, err := os.CreateTemp("", "mcphub-reliability-*"+exeSuffix())
		if err != nil {
			mcphubBuildErr = fmt.Errorf("create tempfile: %w", err)
			return
		}
		binPath := f.Name()
		_ = f.Close()
		repoRoot, err := findRepoRootFromCWD()
		if err != nil {
			mcphubBuildErr = fmt.Errorf("locate repo root: %w", err)
			return
		}
		// FLEET-SAFETY (PR #300 r1 P1 + r2 P1): build the reliability binary
		// WITH the test_state_path_env tag so the subprocess honors
		// MCPHUB_STATE_DIR_OVERRIDE in daemonStateDir(). A production build
		// resolves the Windows state dir via KnownFolder(FOLDERID_LocalAppData),
		// which ignores ALL env vars — so without the tag the childStateEnv
		// redirect on cmd.Env below would be inert on Windows, and a
		// state-touching subcommand could reach the real %LOCALAPPDATA%\mcp-local-hub
		// fleet. The tag compiles state_paths_envfallback.go, whose
		// daemonStateDir honors MCPHUB_STATE_DIR_OVERRIDE BEFORE the resolver
		// (Windows AND POSIX); childStateEnv also keeps LOCALAPPDATA/XDG set so
		// the daemon log base dir (logBaseDir, LOCALAPPDATA-based) redirects
		// too. The reliability scenarios (version / help / unknown-server
		// daemon) are all regression-smoke-only and behave identically under
		// the tag.
		cmd := exec.Command("go", "build", "-tags", "test_state_path_env", "-o", binPath, "./cmd/mcphub")
		process.HideToolConsole(cmd)
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			mcphubBuildErr = fmt.Errorf("go build ./cmd/mcphub: %w\n%s", err, out)
			return
		}
		mcphubBin = binPath
	})
	if mcphubBuildErr != nil {
		t.Fatalf("mcphub binary build: %v", mcphubBuildErr)
	}
	return mcphubBin
}

// findRepoRootFromCWD walks up from the test's working directory
// (which `go test` sets to the package dir) looking for go.mod. The
// 8-level cap is loose insurance against accidental infinite walks
// from a corrupted filesystem layout.
func findRepoRootFromCWD() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("go.mod not found above %s", wd)
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// TestReliability_VersionCommandExitsZero asserts the smallest
// possible end-to-end smoke: built binary launches and prints
// version output. If this fails, every downstream daemon usage is
// also broken, so put it first to fail fast on build/launch
// regressions before more elaborate scenarios run.
func TestReliability_VersionCommandExitsZero(t *testing.T) {
	t.Parallel()
	preparationStarted := time.Now()
	bin := ensureMcphubBinary(t)
	preparationElapsed := time.Since(preparationStarted)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "version")
	process.NoConsole(cmd)
	// Keep CombinedOutput's single shared sink and Start/Wait semantics, but
	// distinguish native process creation from execution after Start returns.
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	versionStarted := time.Now()
	err := cmd.Start()
	startElapsed := time.Since(versionStarted)
	var waitElapsed time.Duration
	if err == nil {
		waitStarted := time.Now()
		err = cmd.Wait()
		waitElapsed = time.Since(waitStarted)
	}
	versionElapsed := time.Since(versionStarted)
	out := output.Bytes()
	if err != nil {
		t.Fatalf("`mcphub version` exit: %v (preparation elapsed: %s; command elapsed: %s; start elapsed: %s; wait elapsed: %s; context error: %v)\nOutput:\n%s", err, preparationElapsed, versionElapsed, startElapsed, waitElapsed, ctx.Err(), out)
	}
	if !strings.Contains(string(out), "mcp-local-hub") {
		t.Errorf("version output missing 'mcp-local-hub' marker; got:\n%s", out)
	}
}

// TestReliability_DaemonCmdUnknownServerExitsNonZeroQuickly covers
// the DM-3a defer-wrap launch-failure path through a real OS
// subprocess. The 5s ContextWithTimeout catches cobra/defer-chain
// hang regressions; the log-file assertion catches defer-wrap
// regressions where the closure stops firing or stops writing.
//
// In-process TestDaemonCmd_RunFailure_AppendsToLog covers the same
// logic via cmd.Execute() but does not exercise main.go's os.Exit
// translation, cobra's SilenceErrors/SilenceUsage in the real launch
// path, or the OS-level exit-code propagation Task Scheduler
// observes. This subprocess version closes that gap.
// NOT gated behind MCPHUB_GUI_SPAWN_TESTS: this spawns the real binary but the
// real binary is launched with NoConsole, and the command deliberately fails at
// manifest load before any daemon child is launched. Gating it would drop the
// only routine coverage of main.go's exit-code
// translation and the launch-failure log write.
func TestReliability_DaemonCmdUnknownServerExitsNonZeroQuickly(t *testing.T) {
	t.Parallel()
	bin := ensureMcphubBinary(t)
	tmpHome := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin,
		"daemon",
		"--server", "definitely-no-such-server",
		"--daemon", "x",
	)
	process.NoConsole(cmd)
	// FLEET-SAFETY (PR #300 r1 P1 + r2 P1): redirect the child's daemon state
	// dir AND log base dir to the test-controlled tempdir so neither the real
	// %LOCALAPPDATA%\mcp-local-hub state nor its logs are touched. childStateEnv
	// sets MCPHUB_STATE_DIR_OVERRIDE (daemon state dir, BEFORE the resolver, on
	// every GOOS), LOCALAPPDATA (Windows GUI pidport + log base dir),
	// XDG_DATA_HOME (Linux state dir), and XDG_STATE_HOME (POSIX log base dir),
	// all rooted at tmpHome. The binary is built with the test_state_path_env
	// tag (ensureMcphubBinary) so MCPHUB_STATE_DIR_OVERRIDE actually redirects
	// daemonStateDir on Windows-production. The launch-failure log below lands
	// under <tmpHome>/mcp-local-hub/logs (logBaseDir, LOCALAPPDATA-based), which
	// stays redirected by the LOCALAPPDATA assignment.
	cmd.Env = append(os.Environ(), childStateEnv(tmpHome)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit, got success. Output:\n%s", out)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("daemon command hung past 5s budget. Output:\n%s", out)
	}
	logPath := filepath.Join(tmpHome, "mcp-local-hub", "logs",
		"definitely-no-such-server-x.log")
	data, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("expected launch-failure log at %s: %v\nsubprocess output:\n%s",
			logPath, readErr, out)
	}
	if !strings.Contains(string(data), "[mcphub-launch-failure") {
		t.Errorf("launch-failure marker missing from log; got:\n%s", data)
	}
}

// TestReliability_HelpDaemonExitsZero asserts the help system reaches
// a real subcommand. cobra auto-wires help when RunE is nil, but a
// regression that breaks subcommand registration in NewRootCmd or
// panics inside a Long-text template would surface here. Cheap
// safety net for binary integrity.
func TestReliability_HelpDaemonExitsZero(t *testing.T) {
	t.Parallel()
	bin := ensureMcphubBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "help", "daemon")
	process.NoConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("`mcphub help daemon` exit: %v\nOutput:\n%s", err, out)
	}
	if !strings.Contains(string(out), "daemon") {
		t.Errorf("help output missing 'daemon' marker; got:\n%s", out)
	}
}
