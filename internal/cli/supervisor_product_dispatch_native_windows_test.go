package cli

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

const dispatchNativeFixtureMarker = "private-dispatch-native-fixture"

func TestSupervisorProductDispatchNativeChild(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-3] != dispatchNativeFixtureMarker {
		return
	}
	role, ready := args[len(args)-2], args[len(args)-1]
	switch role {
	case "launcher":
		writer, err := process.TakeInheritedProductDispatchWriter()
		if err != nil || writer == nil {
			t.Fatalf("take dispatch endpoint: %v", err)
		}
		defer writer.Close()
		image, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := dispatchNativeFixtureCommand(image, "listener", ready)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		birth, err := dispatchNativeBirthForPID(cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := process.SendProductDispatchFrame(ctx, writer, process.ContainedRootIdentity{
			Known: true, PID: cmd.Process.Pid, NativeBirthFILETIME: birth,
		}); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	case "listener":
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		if err := l.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := publishDispatchNativeFixturePort(ctx, ready, l.Addr().(*net.TCPAddr).Port); err != nil {
			t.Fatal(err)
		}
		conn, err := l.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var stop [1]byte
		if _, err := io.ReadFull(conn, stop[:]); err != nil || stop[0] != 'q' {
			t.Fatalf("invalid fixture stop: %v", err)
		}
	default:
		t.Fatalf("unknown native fixture role %q", role)
	}
}

func dispatchNativeFixtureCommand(image, role, ready string) *exec.Cmd {
	return exec.Command(image, "-test.run=^TestSupervisorProductDispatchNativeChild$", "--", dispatchNativeFixtureMarker, role, ready)
}

func dispatchNativeBirthForPID(pid int) (uint64, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	create, err := dispatchNativeBirth(h)
	return uint64(create.HighDateTime)<<32 | uint64(create.LowDateTime), err
}

func dispatchNativeBirth(h windows.Handle) (windows.Filetime, error) {
	var create, exit, kernel, user windows.Filetime
	err := windows.GetProcessTimes(h, &create, &exit, &kernel, &user)
	return create, err
}

func TestSupervisorProductDispatchNativeHeldListener(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	deadline, _ := ctx.Deadline()
	if err := ready.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	job, err := process.NewJob(process.JobOptions{KillOnClose: true})
	if err != nil {
		t.Fatal(err)
	}
	var retained *process.ProvisionalProcess
	settled := false
	defer func() {
		if retained == nil {
			_ = job.Close()
		} else if !settled {
			cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
			defer done()
			_, _ = retained.TerminateCreatorAndWait(cleanup)
		}
	}()
	var admittedBirth windows.Filetime
	var admittedPID uint32
	owner, startErr := process.StartProvisionalWithProductDispatch(ctx, job, dispatchNativeFixtureCommand(image, "launcher", ready.Addr().String()), writer,
		func(_ context.Context, h uintptr) error {
			var err error
			admittedPID, err = windows.GetProcessId(windows.Handle(h))
			if err != nil {
				return err
			}
			admittedBirth, err = dispatchNativeBirth(windows.Handle(h))
			return err
		}, func(value *process.ProvisionalProcess) error { retained = value; return nil })
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if startErr != nil || owner == nil || owner != retained {
		t.Fatalf("creator was not admitted and retained: %v", startErr)
	}
	dispatched, err := process.ReceiveProductDispatchFrame(ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	port := waitDispatchNativeFixturePort(t, ctx, ready)
	candidate := int(dispatched.PID)
	if candidate == int(admittedPID) || dispatched.NativeBirthFILETIME == 0 {
		t.Fatalf("not a distinct native listener identity: %+v", dispatched)
	}
	nativeBirth, err := dispatchNativeBirthForPID(candidate)
	if err != nil || nativeBirth != dispatched.NativeBirthFILETIME {
		t.Fatalf("listener birth mismatch: %d != %d: %v", nativeBirth, dispatched.NativeBirthFILETIME, err)
	}
	const task = "private-dispatch-fixture"
	since := time.Unix(0, admittedBirth.Nanoseconds()).UTC()
	entry := DaemonRuntimeEntry{PIDGeneration: 1, CurrentPID: int(admittedPID), StartedAt: since, State: daemonRuntimeStateRunning}
	op := &daemonCreatorOperation{task: task, generation: entry.PIDGeneration, pid: entry.CurrentPID, startedAt: entry.StartedAt, owner: owner}
	creators := &daemonCreatorRecords{operations: []*daemonCreatorOperation{op}}
	creators.recordProductDispatch(op, entry.PIDGeneration, entry.CurrentPID, dispatched)
	pid, found, err := api.LoopbackPortOwnerPIDContext(ctx, port)
	if err != nil || !found || pid != candidate {
		t.Fatalf("kernel listener owner: %d %t %v", pid, found, err)
	}
	d := api.SupervisorDaemon{TaskName: task, Port: port}
	base := supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortOwnerMismatch, ObservedPortOwnerPID: pid}
	success := observeAdmittedProductListener(ctx, d, entry, base, creators.matchOriginalProductDispatch, api.LoopbackPortOwnerPIDContext)
	if !success.Live || !success.PortBound || success.OwnershipProof != supervisorLivenessProofAdmittedProductListener || success.TargetReady() {
		t.Fatalf("held listener did not establish readiness-only evidence: %+v", success)
	}
	freshCalled := false
	freshSame := false
	revoked := observeAdmittedProductListener(ctx, d, entry, base, creators.matchOriginalProductDispatch,
		func(c context.Context, p int) (int, bool, error) {
			freshCalled = true
			// Keep the socket and numeric PID unchanged. Invalidate the exact
			// creator record while the observation is still holding native handles.
			creators.mu.Lock()
			op.forceStopRequested = true
			creators.mu.Unlock()
			freshPID, ok, err := api.LoopbackPortOwnerPIDContext(c, p)
			freshSame = err == nil && ok && freshPID == pid
			return freshPID, ok, err
		})
	if !freshCalled || !freshSame || revoked != base {
		t.Fatalf("revoked creator supplied readiness: called=%t result=%+v", freshCalled, revoked)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetWriteDeadline(deadline)
	n, sendErr := conn.Write([]byte{'q'})
	closeErr := conn.Close()
	if n != 1 || sendErr != nil || closeErr != nil {
		t.Fatalf("stop fixture: %d %v %v", n, sendErr, closeErr)
	}
	type rootExit struct {
		code int
		err  error
	}
	done := make(chan rootExit, 1)
	go func() { r, e := owner.WaitCreatorRoot(); done <- rootExit{int(r.ExitCode), e} }()
	select {
	case r := <-done:
		if r.err != nil || r.code != 0 {
			t.Fatalf("fixture root exit: %d %v", r.code, r.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	proof, err := owner.CompleteCreatorAfterExit(ctx, true)
	if err != nil || proof == nil || proof.Closure() == nil {
		t.Fatalf("private fixture closure: %+v %v", proof, err)
	}
	settled = true
}

// This test-only loopback announcement replaces the shared ready file. The
// kernel owner query, not this port number, establishes listener identity.
func publishDispatchNativeFixturePort(ctx context.Context, addr string, port int) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	var data [2]byte
	binary.BigEndian.PutUint16(data[:], uint16(port))
	n, err := conn.Write(data[:])
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func waitDispatchNativeFixturePort(t *testing.T, ctx context.Context, ready *net.TCPListener) int {
	t.Helper()
	conn, err := ready.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var data [2]byte
	if _, err := io.ReadFull(conn, data[:]); err != nil {
		t.Fatal(err)
	}
	port := int(binary.BigEndian.Uint16(data[:]))
	if port == 0 {
		t.Fatal("invalid fixture port")
	}
	return port
}
