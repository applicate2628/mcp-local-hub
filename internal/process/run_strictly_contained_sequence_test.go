package process

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type strictRunSequenceFunc func(context.Context, []byte, bool) ([]byte, bool, error)

func (f strictRunSequenceFunc) Advance(ctx context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
	return f(ctx, chunk, eof)
}

func strictSequenceCommand(mode string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunStrictlyContainedSequence_Helper$")
	cmd.Env = append(os.Environ(), "MCPHUB_STRICT_SEQUENCE_HELPER="+mode)
	return cmd
}

// The existing test-binary fixture pattern exercises the actual inherited pipe
// and Job/process-group owner. No shell or native provider is involved.
func TestRunStrictlyContainedSequence_Helper(t *testing.T) {
	mode := os.Getenv("MCPHUB_STRICT_SEQUENCE_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "gated":
		reader := bufio.NewReader(os.Stdin)
		if line, err := reader.ReadString('\n'); err != nil || line != "initialize\n" {
			os.Exit(21)
		}
		token := strconv.Itoa(os.Getpid())
		_, _ = io.WriteString(os.Stdout, "initialized:"+token+"\n")
		if line, err := reader.ReadString('\n'); err != nil || line != "initialized\n" {
			os.Exit(22)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "read:"+token+"\n" {
			os.Exit(28)
		}
		_, _ = io.WriteString(os.Stdout, "configuration\n")
		if rest, err := io.ReadAll(reader); err != nil || len(rest) != 0 {
			os.Exit(23)
		}
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("o"), 32*1024+17))
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), 24*1024+11))
	case "duplex":
		// Each side first writes more than the platform pipe buffer before
		// reading the other side. A drain blocked on stdin completion deadlocks.
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("o"), 1024*1024))
		if _, err := io.CopyN(io.Discard, os.Stdin, 1024*1024); err != nil {
			os.Exit(24)
		}
		_, _ = io.WriteString(os.Stdout, "response\n")
		if rest, err := io.ReadAll(os.Stdin); err != nil || len(rest) != 0 {
			os.Exit(25)
		}
	case "pending-input":
		_, _ = io.WriteString(os.Stdout, "ready\n")
		time.Sleep(time.Hour)
	case "final-input":
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(27)
		}
		_, _ = os.Stdout.Write(input)
	case "failure":
		_, _ = io.WriteString(os.Stdout, "private-payload\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "missing-response":
		_, _ = io.WriteString(os.Stdout, "partial\n")
	case "stdout-overflow":
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("o"), 128))
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "stderr-overflow":
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), 128))
		_, _ = io.Copy(io.Discard, os.Stdin)
	default:
		os.Exit(26)
	}
	os.Exit(0)
}

func assertStrictSequenceResourcesClosed(t *testing.T, cmd *exec.Cmd, files []*os.File) {
	t.Helper()
	if len(files) != 6 {
		t.Fatalf("owned pipe endpoints = %d, want 6", len(files))
	}
	if cmd.Process == nil || cmd.ProcessState == nil || IsPidAlive(cmd.Process.Pid) {
		t.Fatalf("contained child not joined: process=%v state=%v", cmd.Process, cmd.ProcessState)
	}
	// Reuse the existing second-Close oracle: Windows Stat probes the invalid
	// native handle directly. An open endpoint returns nil here and must fail.
	for _, file := range files {
		if err := file.Close(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("owned pipe endpoint not closed: %v", err)
		}
	}
}

func strictSequencePipeCapture(files *[]*os.File) func() (*os.File, *os.File, error) {
	return func() (*os.File, *os.File, error) {
		left, right, err := os.Pipe()
		if err == nil {
			*files = append(*files, left, right)
		}
		return left, right, err
	}
}

func TestRunStrictlyContainedSequence_ResponseGateAndDrainAfterCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := strictSequenceCommand("gated")
	var files []*os.File
	step := 0
	var pending []byte
	sequence := strictRunSequenceFunc(func(_ context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
		if step == 0 {
			step++
			return []byte("initialize\n"), false, nil
		}
		if step == 3 {
			return nil, false, errors.New("Advance called after completion")
		}
		pending = append(pending, chunk...)
		if bytes.IndexByte(pending, '\n') < 0 {
			return nil, false, nil
		}
		line := string(pending)
		pending = nil
		if step == 1 && strings.HasPrefix(line, "initialized:") {
			step++
			return []byte("initialized\nread:" + strings.TrimPrefix(line, "initialized:")), false, nil
		}
		if step == 2 && line == "configuration\n" {
			step++
			return nil, true, nil
		}
		return nil, false, errors.New("unexpected response")
	})
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, Sequence: sequence, InputLimit: 1024, StdoutLimit: 64 * 1024, StderrLimit: 64 * 1024,
		pipe: strictSequencePipeCapture(&files),
	})
	if err != nil || step != 3 || result.SettledExit == nil || result.SettledExit.ExitCode != 0 || result.SettledExit.TimedOut {
		t.Fatalf("gated exchange: step=%d settled=%+v error=%v", step, result.SettledExit, err)
	}
	want := []byte("initialized:" + strconv.Itoa(cmd.Process.Pid) + "\nconfiguration\n" + strings.Repeat("o", 32*1024+17))
	if !bytes.Equal(result.Stdout.Prefix, want) || result.Stdout.Bytes != len(want) || result.Stdout.Truncated || result.Stderr.Bytes != 24*1024+11 || result.Stderr.Truncated {
		t.Fatalf("completion did not retain full drains: stdout bytes=%d stderr bytes=%d", result.Stdout.Bytes, result.Stderr.Bytes)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}

func TestRunStrictlyContainedSequence_FullDuplexInputDoesNotBlockDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := strictSequenceCommand("duplex")
	var files []*os.File
	started, observed := false, 0
	sequence := strictRunSequenceFunc(func(_ context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
		if !started {
			started = true
			return bytes.Repeat([]byte("i"), 1024*1024), false, nil
		}
		observed += len(chunk)
		return nil, observed == 1024*1024+len("response\n"), nil
	})
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, Sequence: sequence, InputLimit: 1024 * 1024, StdoutLimit: 2 * 1024 * 1024, StderrLimit: 1024,
		pipe: strictSequencePipeCapture(&files),
	})
	if err != nil || result.SettledExit == nil || result.SettledExit.ExitCode != 0 || result.Stdout.Bytes != 1024*1024+len("response\n") {
		t.Fatalf("full duplex exchange: bytes=%d settled=%+v error=%v", result.Stdout.Bytes, result.SettledExit, err)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}

func TestRunStrictlyContainedSequence_CancellationWithPendingInput(t *testing.T) {
	budget, finish := context.WithTimeout(context.Background(), 10*time.Second)
	defer finish()
	ctx, cancel := context.WithCancel(budget)
	defer cancel()
	cmd := strictSequenceCommand("pending-input")
	var files []*os.File
	started := false
	sequence := strictRunSequenceFunc(func(_ context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
		if !started {
			started = true
			return bytes.Repeat([]byte("i"), 1024*1024), false, nil
		}
		if len(chunk) != 0 {
			cancel()
		}
		return nil, false, nil
	})
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, Sequence: sequence, InputLimit: 1024 * 1024, StdoutLimit: 1024, StderrLimit: 1024,
		pipe: strictSequencePipeCapture(&files),
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || string(result.Stdout.Prefix) != "ready\n" {
		t.Fatalf("cancellation lost cause or acquired output: stdout bytes=%d error=%v", result.Stdout.Bytes, err)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}

func TestRunStrictlyContainedSequence_CompletionFlushesQueuedFinalInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := strictSequenceCommand("final-input")
	var files []*os.File
	calls := 0
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, InputLimit: len("final input"), StdoutLimit: 1024, StderrLimit: 1024,
		Sequence: strictRunSequenceFunc(func(context.Context, []byte, bool) ([]byte, bool, error) {
			calls++
			return []byte("final input"), true, nil
		}),
		pipe: strictSequencePipeCapture(&files),
	})
	if err != nil || calls != 1 || string(result.Stdout.Prefix) != "final input" || result.SettledExit == nil || result.SettledExit.ExitCode != 0 {
		t.Fatalf("final queued input not flushed before EOF: calls=%d stdout bytes=%d settled=%+v error=%v", calls, result.Stdout.Bytes, result.SettledExit, err)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}

func TestRunStrictlyContainedSequence_FailurePathsPreserveCauseAndCapture(t *testing.T) {
	for _, mode := range []string{"failure", "panic", "missing-response", "input-overflow", "stdout-overflow", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			helperMode := mode
			if mode == "panic" || mode == "input-overflow" {
				helperMode = "failure"
			}
			cmd := strictSequenceCommand(helperMode)
			var files []*os.File
			cause := errors.New("synthetic secret must stay out of error text")
			sequence := strictRunSequenceFunc(func(_ context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
				if mode == "input-overflow" {
					if len(chunk) == 0 {
						return bytes.Repeat([]byte("i"), 32), false, nil
					}
					return bytes.Repeat([]byte("i"), 33), false, nil
				}
				if len(chunk) != 0 && mode == "failure" {
					return nil, false, cause
				}
				if len(chunk) != 0 && mode == "panic" {
					panic(cause)
				}
				return nil, false, nil
			})
			result, err := RunStrictlyContained(ctx, StrictRunInvocation{
				Command: cmd, Sequence: sequence, InputLimit: 64, StdoutLimit: 64, StderrLimit: 64,
				pipe: strictSequencePipeCapture(&files),
			})
			var strict *StrictRunError
			if !errors.As(err, &strict) || strict.Kind != StrictRunExecutionFailed || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("failure classification/redaction: %v", err)
			}
			switch mode {
			case "failure", "panic":
				if !errors.Is(err, cause) || string(result.Stdout.Prefix) != "private-payload\n" {
					t.Fatalf("sequence cause/acquired capture lost: stdout bytes=%d error=%v", result.Stdout.Bytes, err)
				}
			case "missing-response":
				if !errors.Is(err, io.ErrUnexpectedEOF) || string(result.Stdout.Prefix) != "partial\n" {
					t.Fatalf("premature EOF not explicit: stdout bytes=%d error=%v", result.Stdout.Bytes, err)
				}
			case "input-overflow":
				var failure *strictRunSequenceError
				if !errors.As(err, &failure) || failure.cause.Error() != "strict cumulative sequence input exceeds limit" {
					t.Fatalf("cumulative input overflow not preserved: %v", err)
				}
			case "stdout-overflow":
				if !result.Stdout.Truncated || len(result.Stdout.Prefix) != 64 || result.Stdout.Bytes < 128 {
					t.Fatalf("stdout overflow observation lost: %+v", result.Stdout)
				}
			case "stderr-overflow":
				if !result.Stderr.Truncated || len(result.Stderr.Prefix) != 64 || result.Stderr.Bytes < 128 {
					t.Fatalf("stderr overflow observation lost: %+v", result.Stderr)
				}
			}
			assertStrictSequenceResourcesClosed(t, cmd, files)
		})
	}
}

func TestRunStrictlyContainedSequence_RefusesEvenEmptyFiniteInputBeforeLaunch(t *testing.T) {
	cmd := strictSequenceCommand("failure")
	pipes := 0
	_, err := RunStrictlyContained(context.Background(), StrictRunInvocation{
		Command: cmd, Input: []byte{}, InputLimit: 1, StdoutLimit: 1, StderrLimit: 1,
		Sequence: strictRunSequenceFunc(func(context.Context, []byte, bool) ([]byte, bool, error) { return nil, true, nil }),
		pipe:     func() (*os.File, *os.File, error) { pipes++; return os.Pipe() },
	})
	var strict *StrictRunError
	if !errors.As(err, &strict) || strict.Kind != StrictRunInvalidInvocation || pipes != 0 || cmd.Process != nil {
		t.Fatalf("conflicting input modes admitted: pipes=%d process=%v error=%v", pipes, cmd.Process, err)
	}
}

func TestRunStrictlyContained_FiniteInputEndsAfterInitialize(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := strictSequenceCommand("gated")
	var files []*os.File
	input := []byte("initialize\n")
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, Input: input, InputLimit: len(input), StdoutLimit: 1024, StderrLimit: 1024,
		pipe: strictSequencePipeCapture(&files),
	})
	var exit *exec.ExitError
	if cmd.Process == nil {
		t.Fatalf("fixture failed to start: %v", err)
	}
	wantAck := []byte("initialized:" + strconv.Itoa(cmd.Process.Pid) + "\n")
	if !errors.As(err, &exit) || exit.ExitCode() != 22 || !bytes.Equal(result.Stdout.Prefix, wantAck) ||
		result.SettledExit == nil || result.SettledExit.ExitCode != 22 || result.SettledExit.TimedOut {
		t.Fatalf("finite mode should capture the acknowledgement then end at stdin EOF: stdout=%q settled=%+v error=%v", result.Stdout.Prefix, result.SettledExit, err)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}

func TestRunStrictlyContainedSequence_DeadlineWhenStdoutStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := strictSequenceCommand("pending-input")
	var files []*os.File
	result, err := RunStrictlyContained(ctx, StrictRunInvocation{
		Command: cmd, InputLimit: 32, StdoutLimit: 1024, StderrLimit: 1024,
		Sequence: strictRunSequenceFunc(func(context.Context, []byte, bool) ([]byte, bool, error) {
			return nil, false, nil
		}),
		pipe: strictSequencePipeCapture(&files),
	})
	var strict *StrictRunError
	if !errors.As(err, &strict) || strict.Kind != StrictRunTimeout || !errors.Is(err, context.DeadlineExceeded) ||
		string(result.Stdout.Prefix) != "ready\n" || result.Stdout.Truncated {
		t.Fatalf("stalled stdout: capture=%+v error=%v", result.Stdout, err)
	}
	if runtime.GOOS == "windows" && (result.SettledExit == nil || !result.SettledExit.TimedOut) {
		t.Fatalf("stalled child lacks Windows Job settlement: %+v", result.SettledExit)
	}
	assertStrictSequenceResourcesClosed(t, cmd, files)
}
