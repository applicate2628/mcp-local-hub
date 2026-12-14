//go:build windows

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/process"
)

type preparedDiagnosticTicket struct {
	release  string
	terminal HTTPHostTerminalReceipt
}

func (p *preparedDiagnosticTicket) BeforeCreate(context.Context, HTTPHostPreparedInput) (HTTPHostPreparedTicket, error) {
	return p, nil
}

func (*preparedDiagnosticTicket) Started(context.Context, HTTPHostStartReceipt) error { return nil }
func (p *preparedDiagnosticTicket) Terminal(_ context.Context, terminal HTTPHostTerminalReceipt) error {
	p.terminal = terminal
	return nil
}

func (p *preparedDiagnosticTicket) ObserveOriginalListener(_ context.Context, _ *HTTPHost, start *HTTPHostStartReceipt) (MCPOriginalHostEndpointEvidence, error) {
	if !start.OriginalStart.Complete() {
		return nil, errors.New("fixture lost its original start")
	}
	// Let the original child exit only after its live start was observed.
	if err := os.WriteFile(p.release, nil, 0600); err != nil {
		return nil, err
	}
	return nil, p
}

func (*preparedDiagnosticTicket) Error() string { return "fixture child has no listener" }
func (*preparedDiagnosticTicket) ValidateOriginalNotListening(ctx context.Context, _ *HTTPHost, _ *HTTPHostStartReceipt) error {
	return ctx.Err()
}

func TestPreparedHTTPHostEarlyExitDiagnostic(t *testing.T) {
	root := t.TempDir()
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	const line = "private-stdout-012345678901234567890123456789012345678901234567890123456789"
	const stderrLine = "private-stderr-marker"
	script := "@echo off\r\nfor /L %%I in (1,1,100000) do if exist release.marker goto ready\r\nexit /b 91\r\n:ready\r\n" +
		"for /L %%I in (1,1,384) do echo " + line + "\r\n" +
		">&2 echo " + stderrLine + "\r\nexit /b 17\r\n"
	if err := os.WriteFile(filepath.Join(root, "fixture.cmd"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	end, err := PreparedHTTPHostStartupCleanupDeadline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ticket := &preparedDiagnosticTicket{release: filepath.Join(root, "release.marker")}
	host, err := NewHTTPHost(HTTPHostConfig{
		Command: filepath.Join(system, "cmd.exe"), Args: []string{"/d", "/q", "/e:on", "/c", "fixture.cmd"}, WorkingDir: root,
		UpstreamPort: 1, LogPath: filepath.Join(root, "private.log"), PreparedAdmission: ticket, PreparedStartupCleanupDeadline: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	start, err := host.StartObserved(ctx)
	var cause *HTTPHostPreparedEarlyExitError
	if start.Ready || !errors.As(err, &cause) || !errors.Is(err, ticket) {
		t.Fatalf("prepared start lost early-exit or original not-listening cause: %v", err)
	}
	wait, out, stderr, closed := cause.OriginalDiagnostic()
	if !wait.Known || wait.ExitCode != 17 || !closed || !ticket.terminal.NativeSettlement.Complete() || !ticket.terminal.IOSettlement.Complete() {
		t.Fatalf("original wait or streams were not settled: exit=%d known=%t closed=%t", wait.ExitCode, wait.Known, closed)
	}
	want := bytes.Repeat([]byte(line+"\r\n"), 384)
	if out.Bytes != int64(len(want)) || !out.Truncated() || !bytes.Equal(out.Prefix, want[:preparedHostDiagnosticPrefixLimit]) ||
		stderr.Bytes != int64(len(stderrLine)+2) || stderr.Truncated() || string(stderr.Prefix) != stderrLine+"\r\n" {
		t.Fatalf("original stream separation or bounds changed: stdout=%d/%d stderr=%d/%d", len(out.Prefix), out.Bytes, len(stderr.Prefix), stderr.Bytes)
	}
	if ticket.terminal.Complete() || !strings.Contains(err.Error(), "exit code 17") || strings.Contains(err.Error(), line) || strings.Contains(err.Error(), stderrLine) {
		t.Errorf("private diagnostics changed endpoint qualification or leaked into the ordinary error")
	}
	encoded, err := json.Marshal(cause)
	if err != nil || string(encoded) != "{}" || fmt.Sprintf("%#v", cause) != cause.Error() {
		t.Errorf("ordinary JSON or Go formatting exposed private diagnostic data")
	}
	out.Prefix[0], stderr.Prefix[0] = 0, 0
	_, nextOut, nextErr, _ := cause.OriginalDiagnostic()
	if nextOut.Prefix[0] != want[0] || nextErr.Prefix[0] != stderrLine[0] {
		t.Error("a caller could change the retained original diagnostic")
	}

	for _, control := range []struct {
		name   string
		change func(*HTTPHostTerminalReceipt)
	}{
		{"stdout-without-eof", func(r *HTTPHostTerminalReceipt) { r.IOSettlement.Stdout.EOF = false }},
		{"stderr-never-started", func(r *HTTPHostTerminalReceipt) { r.IOSettlement.Stderr.WorkerStarted = false }},
		{"unclosed-log", func(r *HTTPHostTerminalReceipt) { r.LogClosed = false }},
		{"native-unsettled", func(r *HTTPHostTerminalReceipt) { r.NativeSettlement = nil }},
	} {
		t.Run(control.name, func(t *testing.T) {
			terminal := ticket.terminal
			control.change(&terminal)
			wait, stdout, stderr, closed := host.prepared.earlyExitDiagnostic(terminal).OriginalDiagnostic()
			if !wait.Known || wait.ExitCode != 17 || closed || stdout.Prefix != nil || stderr.Prefix != nil {
				t.Fatal("a partial terminal exposed private output or discarded the known original wait")
			}
		})
	}
}

func TestPreparedHTTPHostEarlyExitIncompleteStreams(t *testing.T) {
	p := &httpHostPreparedState{rootWait: process.OriginalRootWait{Error: errors.New("private wait detail")}}
	p.out.prefix = []byte("unsettled stdout")
	p.stderr.prefix = []byte("unsettled stderr")
	cause := p.earlyExitDiagnostic(HTTPHostTerminalReceipt{})
	wait, out, stderr, ok := cause.OriginalDiagnostic()
	if wait.Known || wait.Error != p.rootWait.Error || ok || out.Prefix != nil || stderr.Prefix != nil {
		t.Fatal("unknown wait or unjoined output was synthesized")
	}
	if !strings.Contains(cause.Error(), "exit code unavailable") || strings.Contains(cause.Error(), wait.Error.Error()) {
		t.Fatal("ordinary error disclosed private wait text or inferred an exit code")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.endpointDone = make(chan struct{})
	host := &HTTPHost{cfg: HTTPHostConfig{HealthTimeout: time.Second}}
	err := host.waitForPreparedOriginalListener(ctx, p, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errPreparedChildExitedBeforeListener) {
		t.Fatal("a canceled admission was classified as an original early exit")
	}
}
