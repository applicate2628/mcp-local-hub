package gdb

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// nopWriteCloser is a discard io.WriteCloser for the session's stdin: the MI
// parser tests don't care what gets written to gdb, only what is read back.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error                     { return nil }
func (nopWriteCloser) SetWriteDeadline(time.Time) error { return nil }

// newFakeSession builds a session whose MI output is the canned miOutput string
// and whose stdin is discarded. No real gdb is spawned, so Command
// can be exercised purely against the parser. The canned output must terminate
// every command (a `^`-result line) or readResult would block until the 30s
// deadline.
func newFakeSession(t *testing.T, miOutput string) *session {
	t.Helper()
	s := newSession(nopWriteCloser{io.Discard}, testReadCloser{Reader: strings.NewReader(miOutput)}, nil)
	go s.reap(func() (*os.ProcessState, error) {
		<-s.closing
		return new(os.ProcessState), nil
	})
	t.Cleanup(func() {
		s.beginClosing()
		<-s.done
	})
	return s
}

func TestUnescapeMIString(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain quoted", `"hello"`, "hello"},
		{"newline", `"hello\n"`, "hello\n"},
		{"tab", `"a\tb"`, "a\tb"},
		{"escaped quote", `"say \"hi\""`, `say "hi"`},
		{"backslash", `"a\\b"`, `a\b`},
		{"esc octal", `"\033[0m"`, "\x1b[0m"},
		{"carriage return", `"x\r\n"`, "x\r\n"},
		{"unknown escape passes byte", `"\q"`, "q"},
		{"no surrounding quotes", `bare`, "bare"},
		{"missing closing quote", `"partial`, "partial"},
		{"empty quotes", `""`, ""},
		{"bell+backspace", `"a\ab\b"`, "a\ab\b"},
		// Regression: miFieldValue passes the whole rest of an MI record, so the
		// value must terminate at THIS field's closing quote, not the record's
		// last quote (the old LastIndexByte scan spliced trailing fields in).
		{"stops at field boundary in record", `"add",file="x.cpp",line="2"`, "add"},
		{"escaped quote then field boundary", `"a\"b",next="y"`, `a"b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unescapeMIString(tc.in); got != tc.want {
				t.Errorf("unescapeMIString(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCommand_ConsoleThenDone: console-stream payloads are C-unescaped and
// accumulated, and reading stops at the `^done` result record.
func TestCommand_ConsoleThenDone(t *testing.T) {
	mi := "~\"hello\\n\"\n" +
		"~\"world\\n\"\n" +
		"^done\n" +
		"(gdb) \n"
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "print x")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "hello\nworld\n" {
		t.Errorf("Command output = %q, want %q", out, "hello\nworld\n")
	}

	for _, tc := range []struct {
		name              string
		cause, cleanupErr error
	}{
		{name: "caller deadline", cause: context.DeadlineExceeded},
		{name: "custom caller cause and cleanup refusal", cause: errors.New("fixture receiving budget ended"), cleanupErr: errors.New("fixture read deadline cleanup failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			parts := []string{"~\"metadata\\n\"\n", "^done\n", "~\"next metadata\\n\"\n^done\n"}
			readDeadlines := 0
			reader := interruptedRead{
				testReadCloser: testReadCloser{Reader: testReaderFunc(func(p []byte) (int, error) {
					if len(parts) == 0 {
						return 0, io.EOF
					}
					if len(parts) == 2 {
						// A complete record still arrives on the already-admitted read.
						cancel(tc.cause)
					}
					n := copy(p, parts[0])
					parts = parts[1:]
					return n, nil
				})},
				setDeadline: func(time.Time) error {
					readDeadlines++
					if readDeadlines == 2 { // cancellation advances the first read deadline
						return tc.cleanupErr
					}
					return nil
				},
			}
			var writes strings.Builder
			s := newSession(nopWriteCloser{&writes}, reader, nil)

			got, err := s.Command(ctx, "fixture request")
			missingCleanup := tc.cleanupErr != nil && !errors.Is(err, tc.cleanupErr)
			if !errors.Is(err, tc.cause) || missingCleanup || errors.Is(err, context.Canceled) || got != "metadata\n" ||
				s.isClosing() || writes.String() != "fixture request\n" {
				t.Fatalf("canceled request: output=%q err=%v closing=%t input=%q", got, err, s.isClosing(), writes.String())
			}
			got, err = s.Command(t.Context(), "next fixture request")
			if err != nil || got != "next metadata\n" {
				t.Fatalf("next request on settled stream: output=%q err=%v", got, err)
			}
		})
	}

	t.Run("local write abort is not caller cancellation", func(t *testing.T) {
		readErr := errors.New("fixture interrupted read")
		for _, tc := range []struct {
			name, line, output string
			err                error
		}{
			{name: "interrupted read reports its own error", err: readErr},
			{name: "no new read after wakeup", line: "~\"partial metadata\\n\"\n", output: "partial metadata\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				writeErr := errors.New("fixture write failed")
				readStarted, readInterrupted := make(chan struct{}), make(chan struct{})
				reads := 0
				reader := interruptedRead{
					testReadCloser: testReadCloser{Reader: testReaderFunc(func(p []byte) (int, error) {
						reads++
						if reads != 1 {
							return 0, errors.New("fixture performed another read after the sibling stopped")
						}
						close(readStarted)
						select {
						case <-readInterrupted:
							return copy(p, tc.line), tc.err
						case <-ctx.Done():
							return 0, context.Cause(ctx)
						}
					})},
					setDeadline: wakeOnExpiredDeadline(func() { close(readInterrupted) }),
				}
				writer := nopWriteCloser{testWriterFunc(func([]byte) (int, error) {
					select {
					case <-readStarted:
						return 0, writeErr
					case <-ctx.Done():
						return 0, context.Cause(ctx)
					}
				})}
				s := newSession(writer, reader, nil)
				if err := s.acquireReader(ctx); err != nil {
					t.Fatal(err)
				}
				defer s.releaseReader()
				reply, err := s.runCommand(ctx, "fixture request", nil, nil)
				if missingReadErr := tc.err != nil && !errors.Is(err, tc.err); missingReadErr || !errors.Is(err, writeErr) ||
					errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "gdb command sibling I/O stopped") || ctx.Err() != nil ||
					reply.class != "" || reply.output != tc.output || reads != 1 || !s.isClosing() {
					t.Fatalf("local abort: reply=%+v err=%v caller=%v reads=%d closing=%t", reply, err, ctx.Err(), reads, s.isClosing())
				}
			})
		}
	})
}

// TestCommand_TargetStreamIncluded: @-target-stream records are surfaced too;
// &-log-stream records are NOT.
func TestCommand_StreamKinds(t *testing.T) {
	mi := "&\"break main\\n\"\n" + // log stream: must be dropped
		"@\"target says hi\\n\"\n" + // target stream: surfaced
		"~\"console line\\n\"\n" + // console stream: surfaced
		"^done\n" +
		"(gdb) \n"
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "anything")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "target says hi\nconsole line\n"
	if out != want {
		t.Errorf("Command output = %q, want %q", out, want)
	}
}

// TestCommand_Error: a `^error,msg="..."` result record is returned as an error
// with the unescaped message.
func TestCommand_Error(t *testing.T) {
	mi := "^error,msg=\"No symbol \\\"foo\\\" in current context.\"\n" +
		"(gdb) \n"
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "print foo")
	if err == nil {
		t.Fatalf("expected an error, got output %q", out)
	}
	if !strings.Contains(err.Error(), "No symbol") {
		t.Errorf("error = %q, want it to contain the gdb message", err.Error())
	}
}

// TestCommand_RunningThenStopped: a `^running` result keeps the reader going
// until the next `*stopped` async record, and the stop summary is included.
func TestCommand_RunningThenStopped(t *testing.T) {
	mi := "^running\n" +
		"*running,thread-id=\"all\"\n" +
		"~\"some program output\\n\"\n" +
		"*stopped,reason=\"breakpoint-hit\",disp=\"keep\",bkptno=\"1\",frame={func=\"main\",file=\"a.c\",line=\"10\"}\n" +
		"(gdb) \n"
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "-exec-continue")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "some program output") {
		t.Errorf("output missing pre-stop console text: %q", out)
	}
	if !strings.Contains(out, "breakpoint-hit") {
		t.Errorf("output missing stop reason: %q", out)
	}
	if !strings.Contains(out, "func=main") {
		t.Errorf("output missing stop frame func: %q", out)
	}
	if !strings.Contains(out, "line=10") {
		t.Errorf("output missing stop line: %q", out)
	}
}

// TestCommand_RunningThenExit: a `^running` followed by `^exit` (the inferior
// ran to completion and gdb is exiting) returns without error rather than
// waiting forever for a *stopped that never comes.
func TestCommand_RunningThenExit(t *testing.T) {
	mi := "^running\n" +
		"~\"[Inferior 1 exited normally]\\n\"\n" +
		"^exit\n"
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "-exec-run")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "exited normally") {
		t.Errorf("output missing inferior-exit console text: %q", out)
	}
}

// TestReadUntilPrompt drains the startup banner up to the first prompt, keeping
// only the console/target stream text.
func TestReadUntilPrompt(t *testing.T) {
	mi := "=thread-group-added,id=\"i1\"\n" +
		"~\"GNU gdb (GDB) 14.2\\n\"\n" +
		"(gdb) \n"
	s := newFakeSession(t, mi)

	banner, err := s.startupBanner(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(banner, "GNU gdb") {
		t.Errorf("banner missing version text: %q", banner)
	}
	if v := firstNonEmptyLine(banner); v != "GNU gdb (GDB) 14.2" {
		t.Errorf("firstNonEmptyLine = %q, want the version line", v)
	}
}

// TestCommand_EOFBeforeResult: if gdb closes its output before producing a
// result record, Command surfaces an explicit stream closure error rather than
// hanging.
func TestCommand_EOFBeforeResult(t *testing.T) {
	mi := "~\"partial output\\n\"\n" // no ^result, then EOF
	s := newFakeSession(t, mi)

	out, err := s.Command(context.Background(), "info registers")
	if !errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "gdb command sibling I/O stopped") {
		t.Fatalf("expected the stream EOF, not a request cancellation: %v", err)
	}
	if !strings.Contains(err.Error(), "closed its output stream") || out != "partial output\n" {
		t.Errorf("stream closure: output=%q err=%v", out, err)
	}
}

// TestAsyncSummary covers the stop-record summarizer directly, including the
// bare *stopped (no fields) and *running paths.
func TestAsyncSummary(t *testing.T) {
	// Exact-match (not Contains): each field value must be clean, with no
	// trailing junk spliced in from later fields. Under the pre-fix LastIndexByte
	// termination, reason would have been "end-stepping-range\",frame={func=...42"
	// and this exact assertion would fail — that is the regression guard.
	got := asyncSummary(`*stopped,reason="end-stepping-range",frame={func="foo",file="x.c",line="42"}`)
	if want := "[stopped: reason=end-stepping-range func=foo file=x.c line=42]\n"; got != want {
		t.Errorf("asyncSummary = %q, want %q", got, want)
	}
	if bare := asyncSummary("*stopped"); !strings.Contains(bare, "stopped") {
		t.Errorf("bare *stopped summary = %q, want it to mention stopped", bare)
	}
}

func TestGdbStartArgs_ProgramUsesArgsTerminator(t *testing.T) {
	got := gdbStartArgs(`-ex=shell touch /tmp/pwned`)
	want := []string{
		"--interpreter=mi3",
		"--nx",
		"-q",
		"--args",
		`-ex=shell touch /tmp/pwned`,
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("gdbStartArgs = %#v, want %#v", got, want)
	}
}

func TestGdbStartArgs_NoProgramKeepsOriginalStartupArgs(t *testing.T) {
	got := gdbStartArgs("")
	want := []string{"--interpreter=mi3", "--nx", "-q"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("gdbStartArgs = %#v, want %#v", got, want)
	}
}
