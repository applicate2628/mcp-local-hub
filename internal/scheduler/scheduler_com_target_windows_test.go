//go:build windows

package scheduler

import (
	"context"
	"crypto/rand"
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

// TestSchedulerCOMTargetLifecycle is deliberately opt-in: it creates a
// uniquely named task on the executing Windows host, then proves the COM
// bridge's typed lifecycle and cleans up after a successful Create.
// The random suffix is only a collision-avoidance token; test assertions do
// not depend on its value.
func TestSchedulerCOMTargetLifecycle(t *testing.T) {
	if os.Getenv("MCPHUB_TARGET_SCHEDULER_QA") != "1" {
		t.Skip("set MCPHUB_TARGET_SCHEDULER_QA=1 to run the target Scheduler COM smoke")
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("random task suffix: %v", err)
	}
	name := fmt.Sprintf(`\mcp-local-hub-qa-scheduler-%d-%x`, time.Now().UTC().UnixNano(), suffix)
	prefix := `mcp-local-hub-qa-scheduler-`

	// The QA owner builds this exact package with -H=windowsgui in private
	// TEMP and pins the resulting image. The action has no console or UI.
	command := filepath.Join(os.TempDir(), "process.test.exe")
	if !filepath.IsAbs(command) {
		t.Fatal("the Scheduler fixture requires an absolute private TEMP")
	}
	if err := binaryadmission.AdmitWindowsGUI(command); err != nil {
		t.Fatal(err)
	}
	info, err := buildinfo.ReadFile(command)
	if err != nil || info.Path != "mcp-local-hub/internal/process.test" {
		t.Fatalf("unexpected Scheduler fixture package at %q: %v", command, err)
	}
	raw, err := os.ReadFile(command)
	if err != nil || binaryadmission.RuntimeDigest(raw) != os.Getenv("MCPHUB_TARGET_SCHEDULER_QA_ACTION_SHA256") {
		t.Fatalf("Scheduler action differs from the supplied build at %q: %v", command, err)
	}
	marker := filepath.Join(os.TempDir(), fmt.Sprintf("scheduler-%x.started", suffix))
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Scheduler marker must be absent at %q: %v", marker, err)
	}
	t.Logf("QA task %q, marker %q", name, marker)

	s, err := New()
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}

	if _, err := s.Status(name); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("status absent err=%v, want ErrTaskNotFound", err)
	}
	if _, err := s.ExportXML(name); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("export absent err=%v, want ErrTaskNotFound", err)
	}
	if err := s.Delete(name); err != nil {
		t.Fatalf("delete absent: %v", err)
	}
	if err := s.Delete(name); err != nil {
		t.Fatalf("delete absent twice: %v", err)
	}

	args := []string{"-test.run=^TestProvisionalNoSpawnReviewHelper$", "--", marker}
	if err := s.Create(TaskSpec{
		Name:         name,
		Description:  "QA-only Scheduler COM target smoke",
		Command:      command,
		Args:         args,
		LogonTrigger: true,
	}); err != nil {
		t.Fatalf("create %q: %v", name, err)
	}
	// An absence check cannot rule out a conflict at creation. Once this
	// test submits Delete, cleanup observes the result without retrying.
	var action process.HeldPIDObservation
	cleanupPending := true
	t.Cleanup(func() {
		if action != nil {
			defer checkSchedulerActionExit(t, action) // Stop must precede the wait.
		}
		if cleanupPending {
			if err := s.Stop(name); err != nil {
				t.Errorf("cleanup stop %q: %v", name, err)
			} else if err := s.Delete(name); err != nil {
				t.Errorf("cleanup delete %q: %v", name, err)
			}
		}
		if _, err := s.Status(name); !errors.Is(err, ErrTaskNotFound) {
			t.Errorf("cleanup status %q err=%v, want ErrTaskNotFound", name, err)
		}
	})

	st, err := s.Status(name)
	if err != nil {
		t.Fatalf("status created: %v", err)
	}
	if st.Name != name || st.RuntimeState == TaskRuntimeUnknown || st.RuntimeState == TaskRuntimeRunning {
		t.Fatalf("status created=%#v, want exact name and stopped numeric state", st)
	}
	xml, err := s.ExportXML(name)
	if err != nil || len(xml) == 0 || !strings.Contains(string(xml), "QA-only Scheduler COM target smoke") {
		t.Fatalf("export err=%v bytes=%d contains marker=%t", err, len(xml), strings.Contains(string(xml), "QA-only Scheduler COM target smoke"))
	}
	listed, err := s.List(prefix)
	if err != nil {
		t.Fatalf("list %q: %v", prefix, err)
	}
	found := false
	for _, item := range listed {
		if item.Name == name {
			found = item.RuntimeState != TaskRuntimeUnknown
		}
	}
	if !found {
		t.Fatalf("list %q omitted %q with a numeric state: %#v", prefix, name, listed)
	}
	if err := s.Stop(name); err != nil {
		t.Fatalf("stop stopped task: %v", err)
	}
	if err := s.Stop(name); err != nil {
		t.Fatalf("stop stopped task twice: %v", err)
	}

	notBefore := time.Now()
	if err := s.Run(name); err != nil {
		t.Fatalf("run: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err = s.Status(name)
		if err != nil {
			t.Fatalf("status after run: %v", err)
		}
		data, readErr := os.ReadFile(marker)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			t.Fatal(readErr)
		}
		if st.RuntimeState == TaskRuntimeRunning && string(data) == "spawned" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status after run=%#v, never observed running with the action marker", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	action, err = holdSchedulerAction(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	checkSchedulerAction(t, ctx, action, command, args, notBefore)
	if err := s.Stop(name); err != nil {
		t.Fatalf("stop running task: %v", err)
	}
	if err := s.Stop(name); err != nil {
		t.Fatalf("stop running task twice: %v", err)
	}
	cleanupPending = false
	if err := s.Delete(name); err != nil {
		t.Fatalf("delete created task: %v", err)
	}
	if err := s.Delete(name); err != nil {
		t.Fatalf("delete created task twice: %v", err)
	}
}

// Scheduler creates the action outside the test's Job. Discover just its
// candidate PID, then keep the original process handle through Stop.
func holdSchedulerAction(ctx context.Context, command string) (process.HeldPIDObservation, error) {
	const query = `$ErrorActionPreference='Stop'
$exe=[Console]::In.ReadToEnd()
Get-CimInstance Win32_Process -Filter "Name='process.test.exe'" |
    Where-Object { $_.ExecutablePath -eq $exe } | ForEach-Object { $_.ProcessId }`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", schedulerCOMUTF8Preamble+query)
	result, err := runSchedulerCommand(ctx, cmd, []byte(command))
	if err != nil {
		return nil, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(result.Stdout.Prefix)))
	if err != nil {
		return nil, fmt.Errorf("expected one Scheduler action PID: %w", err)
	}
	return process.HoldPIDForObservation(pid)
}

func checkSchedulerAction(t *testing.T, ctx context.Context, action process.HeldPIDObservation, command string, args []string, notBefore time.Time) {
	t.Helper()
	id, err := action.Identity()
	if err != nil || !strings.EqualFold(id.ExecutablePath, command) || id.StartedAt.Before(notBefore) || id.StartedAt.After(time.Now()) {
		t.Fatalf("unexpected Scheduler action identity %+v: %v", id, err)
	}
	proof := process.PIDIdentityProof{PID: id.PID, ExecutablePath: command, StartedAt: id.StartedAt.Format(time.RFC3339Nano)}
	if err := action.VerifyIdentity(proof); err != nil {
		t.Fatal(err)
	}
	info, err := process.LookupProcessIdentityContext(ctx, id.PID)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := windows.DecomposeCommandLine(info.CommandLine)
	if err != nil || len(argv) == 0 || !strings.EqualFold(argv[0], command) || !slices.Equal(argv[1:], args) {
		t.Fatalf("unexpected Scheduler action arguments: %v", err)
	}
	if wait, err := action.Wait(); err != nil || wait.Result != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("action not live before Stop: wait=%d err=%v", wait.Result, err)
	}
	t.Logf("running Scheduler action %+v argv=%q", id, argv)
}

func checkSchedulerActionExit(t *testing.T, action process.HeldPIDObservation) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		wait, err := action.Wait()
		if err == nil && wait.Result == windows.WAIT_OBJECT_0 {
			t.Log("observed original Scheduler action exit after Stop")
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Errorf("action exit unconfirmed after Stop: wait=%d err=%v", wait.Result, err)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := action.Close(); err != nil {
		t.Errorf("close Scheduler action observation: %v", err)
	}
}
