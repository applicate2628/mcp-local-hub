//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestProcessRelayInputExpiredSessionSettles(t *testing.T) {
	if os.Getenv("MCPHUB_RX03_MAIN_NATIVE") != "1" {
		t.Skip("opt-in owned process-bootstrap test")
	}
	const childURL = "MCPHUB_RX03_MAIN_EXPIRY_URL"
	if url := os.Getenv(childURL); url != "" {
		os.Args = []string{os.Args[0], "relay", "--url", url}
		main()
		t.Fatal("expired session unexpectedly returned successful main")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var initialized, gets, deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodPost:
			initialized.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "expiring")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
		case http.MethodGet:
			gets.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case http.MethodDelete:
			deletes.Add(1)
			fmt.Fprint(w, "deleted")
		}
	}))
	defer server.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestProcessRelayInputExpiredSessionSettles$", "-test.timeout=6s")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Env = append(os.Environ(), childURL+"="+server.URL)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	if _, err := io.WriteString(stdin, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n"); err != nil {
		t.Fatal(err)
	}
	// The parent deliberately leaves its input writer open until child exit.
	err = cmd.Wait()
	if err == nil || ctx.Err() != nil || cmd.ProcessState.ExitCode() != 1 ||
		!strings.Contains(stderr.String(), "HTTP session expired") || initialized.Load() != 1 || gets.Load() != 1 || deletes.Load() != 1 {
		t.Fatalf("process error=%v deadline=%v POST/GET/DELETE=%d/%d/%d stdout=%q stderr=%q",
			err, ctx.Err(), initialized.Load(), gets.Load(), deletes.Load(), stdout.String(), stderr.String())
	}
}
