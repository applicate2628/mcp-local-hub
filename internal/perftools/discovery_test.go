package perftools

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestVersionProbeCancellationAttribution(t *testing.T) {
	waitErr := errors.New("version command failed")
	tests := []struct {
		name        string
		request     bool
		cancelErr   error
		wantContext bool
	}{
		{name: "late context without cancel"},
		{name: "cancel found command settled", request: true, cancelErr: os.ErrProcessDone},
		{name: "acknowledged cancel", request: true, wantContext: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cancels := 0
			cmd := &exec.Cmd{Cancel: func() error {
				cancels++
				return tt.cancelErr
			}}
			out, err := runVersionProbe(ctx, cmd, func() error {
				// The fake's wait result remains the same even if its parent
				// context becomes done before that result is returned.
				completed := waitErr
				stop()
				if tt.request {
					if got := cmd.Cancel(); got != tt.cancelErr {
						t.Fatalf("Cancel returned %v, want %v", got, tt.cancelErr)
					}
				}
				return completed
			})
			if (cancels == 1) != tt.request || cancels > 1 {
				t.Fatalf("Cancel called %d times; requested = %t", cancels, tt.request)
			}
			if out != nil || !errors.Is(err, waitErr) || errors.Is(err, context.Canceled) != tt.wantContext {
				t.Fatalf("result = %q, %v; want wait cause and context cause = %t", out, err, tt.wantContext)
			}
			if !tt.wantContext && err != waitErr {
				t.Fatalf("wait error changed without acknowledgement: %v", err)
			}
		})
	}
}

func TestVersionProbeSharedOutputLimit(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
	}{
		{name: "exact limit succeeds", stderr: "y"},
		{name: "overflow outranks cancel and wait error", stderr: "yz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cmd := &exec.Cmd{Cancel: func() error { return nil }}
			stdout := bytes.Repeat([]byte("x"), versionProbeOutputLimit-1)
			overflow := len(tt.stderr) > 1
			out, err := runVersionProbe(ctx, cmd, func() error {
				if _, err := cmd.Stdout.Write(stdout); err != nil {
					t.Fatal(err)
				}
				_, writeErr := cmd.Stderr.Write([]byte(tt.stderr))
				if overflow {
					if writeErr != errOutputLimitExceeded {
						t.Fatalf("overflow write returned %v", writeErr)
					}
					stop()
					if err := cmd.Cancel(); err != nil {
						t.Fatal(err)
					}
					return errors.New("version command failed")
				}
				return writeErr
			})
			if overflow {
				if out != nil || err != errOutputLimitExceeded {
					t.Fatalf("overflow returned %d bytes, %v", len(out), err)
				}
				return
			}
			if err != nil || !bytes.Equal(out, append(stdout, 'y')) {
				t.Fatalf("exact limit returned %d bytes, %v", len(out), err)
			}
		})
	}
}

func TestVersionProbeCommandWiring(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	ctx, cancel, cmd := newVersionProbeCommand(path)
	configured := time.Now()
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(started.Add(5*time.Second)) || deadline.After(configured.Add(5*time.Second)) {
		t.Fatalf("probe deadline = %v (set = %t), want five seconds from command setup", deadline, ok)
	}
	if cmd.Path != path || len(cmd.Args) != 2 || cmd.Args[0] != path || cmd.Args[1] != "--version" {
		t.Fatalf("probe path = %q, argv = %q; want %q with only --version", cmd.Path, cmd.Args, path)
	}
	if cmd.Cancel == nil || cmd.WaitDelay != time.Second {
		t.Fatalf("probe cancellable = %t, wait delay = %v; want cancellable and one second", cmd.Cancel != nil, cmd.WaitDelay)
	}
}

func TestVersionProbeRunsOwnedFixture(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the owned /bin/sh fixture is qualified on Linux")
	}
	const name = "mcphub-owned-version-fixture"
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	const script = `#!/bin/sh
case "$#:$1" in
	1:--version) printf '\n%s\n%s\n' 'owned-fixture 1.0' 'ignore this line' ;;
	*) exit 2 ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	got := probe(name, firstLine)
	if !got.Installed || got.Path != path || got.Version != "owned-fixture 1.0" || got.Error != "" {
		t.Fatalf("owned version probe = %+v, want installed with path %q and version %q", got, path, "owned-fixture 1.0")
	}
}

func TestVersionProbeCancelsOwnedChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("owned probe helper uses a Linux inherited pipe")
	}
	const (
		childEnv     = "MCPHUB_TEST_OWNED_VERSION_PROBE_CHILD"
		childRun     = "-test.run=^TestVersionProbeCancelsOwnedChild$"
		childTimeout = "-test.timeout=10s"
	)
	if os.Getenv(childEnv) == "1" && len(os.Args) == 3 && os.Args[1] == childRun && os.Args[2] == childTimeout {
		ready := os.NewFile(3, "owned-probe-ready")
		if ready == nil {
			t.Fatal("missing readiness pipe")
		}
		defer ready.Close()
		if info, err := ready.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("readiness pipe required: %v", err)
		}
		if _, err := os.Stdout.WriteString("owned probe child\n"); err != nil {
			t.Fatal(err)
		}
		if n, err := ready.Write([]byte{'R'}); n != 1 || err != nil {
			t.Fatalf("ready write = %d, %v", n, err)
		}
		var input [1]byte
		if _, err := io.ReadFull(os.Stdin, input[:]); err != io.EOF {
			t.Fatalf("owned stdin read: %v", err)
		}
		return
	}

	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyR.Close()
	defer readyW.Close()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinR.Close()
	defer stdinW.Close()

	ctx, cancel, cmd := newVersionProbeCommand(path)
	defer cancel()
	cmd.Args = []string{cmd.Args[0], childRun, childTimeout}
	cmd.Env = append(cmd.Environ(), childEnv+"=1")
	cmd.ExtraFiles = []*os.File{readyW}
	cmd.Stdin = stdinR

	readyBy := time.Now().Add(2 * time.Second)
	if err := readyR.SetReadDeadline(readyBy); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	type outcome struct {
		output []byte
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		out, err := runVersionProbe(ctx, cmd, func() error {
			err := cmd.Start()
			_ = readyW.Close()
			_ = stdinR.Close()
			started <- err
			if err != nil {
				return err
			}
			return cmd.Wait()
		})
		done <- outcome{out, err}
	}()
	var own *os.Process
	settled := false
	defer func() {
		cancel()
		_ = stdinW.Close()
		_ = readyR.Close()
		if settled {
			return
		}
		if own != nil {
			_ = own.Kill()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("owned probe child did not settle during cleanup")
		}
	}()

	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
		own = cmd.Process
	case <-time.After(time.Until(readyBy)):
		t.Fatal("owned probe child did not start before readiness deadline")
	}
	var mark [1]byte
	if _, err := io.ReadFull(readyR, mark[:]); err != nil || mark[0] != 'R' {
		t.Fatalf("owned probe readiness = %q, %v", mark, err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("probe context ended before explicit cancellation: %v", err)
	}
	cancel()

	select {
	case got := <-done:
		settled = true
		if !errors.Is(got.err, context.Canceled) || got.output != nil || cmd.ProcessState == nil {
			t.Fatalf("owned probe wait = %v, output = %q, reaped = %t", got.err, got.output, cmd.ProcessState != nil)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owned probe child did not settle after context cancellation")
	}
}
