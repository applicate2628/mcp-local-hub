//go:build windows

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

func TestPidMatchesMcphub_CurrentProcess(t *testing.T) {
	if !pidMatchesMcphub(os.Getpid()) {
		t.Fatalf("current test binary pid %d must match canonical executable path", os.Getpid())
	}
}

func TestPidMatchesMcphub_RejectsForeignPathSameBasename(t *testing.T) {
	helperPath := sharedPIDMatchTestBinary(t)
	cmd := exec.Command(helperPath, "-test.run=TestPidMatchesMcphub_HelperSleep")
	process.NoConsole(cmd)
	cmd.Env = append(os.Environ(), "MCPHUB_PID_MATCH_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mcphub.exe-named helper: %v", err)
	}
	if cmd.Process == nil {
		t.Fatal("helper started without Process")
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !pidMatchesMcphub(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("pid %d for foreign mcphub.exe-named helper matched canonical executable path", pid)
}

func TestLoadSupervisorCurrentRunning_SkipsLiveNonMcphubPID(t *testing.T) {
	tmpHome := apitest.HardenedTempDir(t)
	helperPath := sharedPIDMatchTestBinary(t)
	cmd := exec.Command(helperPath, "-test.run=TestPidMatchesMcphub_HelperSleep")
	process.NoConsole(cmd)
	cmd.Env = append(os.Environ(), "MCPHUB_PID_MATCH_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start foreign mcphub.exe-named helper: %v", err)
	}
	if cmd.Process == nil {
		t.Fatal("helper started without Process")
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	pid := cmd.Process.Pid
	startedAt, ok := process.ProcessStartTime(pid)
	if !ok {
		t.Fatalf("ProcessStartTime(%d) unavailable", pid)
	}
	state := &api.SupervisorStateFile{
		Version: 1,
		Daemons: map[string]api.SupervisorDaemonState{
			reconcileWiringTestTaskName: {
				State:         "running",
				CurrentPID:    pid,
				PIDGeneration: 1,
				StartedAt:     startedAt.UTC().Format(time.RFC3339Nano),
			},
		},
	}
	if err := api.WriteSupervisorState(filepath.Join(tmpHome, "supervisor-state.json"), state); err != nil {
		t.Fatalf("seed supervisor-state.json: %v", err)
	}

	got, gotPIDs, err := loadSupervisorCurrentRunning(tmpHome)
	if err != nil {
		t.Fatalf("loadSupervisorCurrentRunning: %v", err)
	}
	if got[reconcileWiringTestTaskName] {
		t.Fatalf("live non-mcphub pid %d must not suppress startup spawn; currentRunning=%v", pid, got)
	}
	if len(got) != 0 || len(gotPIDs) != 0 {
		t.Fatalf("expected no current-running entries for non-mcphub pid, got currentRunning=%v pids=%v", got, gotPIDs)
	}
}

func TestPidMatchesMcphub_HelperSleep(t *testing.T) {
	if os.Getenv("MCPHUB_PID_MATCH_HELPER") != "1" {
		return
	}
	time.Sleep(60 * time.Second)
}

var pidMatchTestBinary struct {
	once sync.Once
	path string
	err  error
}

// Both identity tests need the same read-only image at a foreign path. The
// package TestMain owns that file until both tests and their child waits finish;
// each test still starts a distinct process and checks its original identity.
func sharedPIDMatchTestBinary(t *testing.T) string {
	t.Helper()

	pidMatchTestBinary.once.Do(func() {
		if cliTestMainArtifactRoot == "" {
			pidMatchTestBinary.err = fmt.Errorf("package test artifact root is unavailable")
			return
		}
		srcPath, err := os.Executable()
		if err != nil {
			pidMatchTestBinary.err = fmt.Errorf("find test binary: %w", err)
			return
		}
		dir := filepath.Join(cliTestMainArtifactRoot, "pid-match-helper")
		if err := os.Mkdir(dir, 0o700); err != nil {
			pidMatchTestBinary.err = fmt.Errorf("create shared helper directory: %w", err)
			return
		}
		src, err := os.Open(srcPath)
		if err != nil {
			pidMatchTestBinary.err = fmt.Errorf("open test binary: %w", err)
			return
		}
		defer src.Close()
		dstPath := filepath.Join(dir, "mcphub.exe")
		dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
		if err != nil {
			pidMatchTestBinary.err = fmt.Errorf("create shared helper binary: %w", err)
			return
		}
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.Close()
			pidMatchTestBinary.err = fmt.Errorf("copy shared helper binary: %w", err)
			return
		}
		if err := dst.Close(); err != nil {
			pidMatchTestBinary.err = fmt.Errorf("close shared helper binary: %w", err)
			return
		}
		pidMatchTestBinary.path = dstPath
	})
	if pidMatchTestBinary.err != nil {
		t.Fatal(pidMatchTestBinary.err)
	}
	return pidMatchTestBinary.path
}

func TestNPMNativeNetstatFixtureDiagnostic(t *testing.T) {
	root := apitest.HardenedTempDir(t)
	for _, assignment := range childStateEnv(root) {
		key, value, _ := strings.Cut(assignment, "=")
		t.Setenv(key, value)
	}
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	resolved, err := exec.LookPath("netstat")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := executableSHA256(resolved)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, resolved, "-ano")
	process.NoConsole(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	t.Logf("resolved=%q sha256=%s argv=[-ano] exit=%d stdout-bytes=%d stderr=%q", resolved, hash, exit, stdout.Len(), stderr.String())
	if err != nil {
		t.Fatalf("fixture netstat direct probe: %v", err)
	}
}
