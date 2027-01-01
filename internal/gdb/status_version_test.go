package gdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-local-hub/internal/toolchain"
)

const statusVersionFixture = "MCPHUB_TEST_GDB_STATUS_VERSION_FIXTURE"

func TestMain(m *testing.M) {
	address := os.Getenv(statusVersionFixture)
	if address != "" && slices.Equal(os.Args[1:], []string{"--nx", "--version"}) {
		conn, err := net.DialTimeout("tcp", address, 5*time.Second)
		if err == nil {
			err = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if err == nil {
				// Keep stdout open while the parent holds the private connection.
				_, err = io.Copy(io.Discard, conn)
			}
			_ = conn.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("GNU gdb (version fixture) 1.0")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRunCancellationInterruptsStatusVersionProbe(t *testing.T) {
	dir := t.TempDir()
	name := "gdb"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(testExe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, exe, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(toolchain.OverrideEnvVar, dir)
	if resolved := toolchain.DefaultGdbPath(); resolved != path {
		t.Fatalf("gdb discovery resolved outside the fixture: %q", resolved)
	}

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	t.Setenv(statusVersionFixture, listener.Addr().String())

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverCtx, cancelServer := context.WithCancel(t.Context())
	defer cancelServer()
	runDone := make(chan error, 1)
	go func() { runDone <- newServer().run(serverCtx, serverTransport) }()
	clientCtx, cancelClient := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelClient()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "gdb-status-fixture", Version: "1"}, nil).Connect(clientCtx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		result *mcp.CallToolResult
		err    error
	}
	callDone := make(chan outcome, 1)
	go func() {
		res, err := client.CallTool(clientCtx, &mcp.CallToolParams{Name: "debugger_status"})
		callDone <- outcome{res, err}
	}()
	fixture, err := listener.AcceptTCP()
	if err != nil {
		cancelServer()
		<-runDone
		<-callDone
		t.Fatalf("waiting for the fake version command: %v", err)
	}
	defer fixture.Close()

	cancelServer()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run returned %v, want context.Canceled", err)
		}
		if err := fixture.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		var buf [1]byte
		// A terminated peer yields EOF or a reset, depending on the OS.
		if n, err := fixture.Read(buf[:]); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("version fixture connection stayed open after Run: read %d bytes, %v", n, err)
		}
	case <-time.After(4 * time.Second):
		t.Error("MCP shutdown stayed blocked by the running version command after cancellation")
		_ = fixture.Close()
		<-runDone
	}

	if got := <-callDone; got.result != nil {
		var status struct {
			Available bool   `json:"available"`
			Path      string `json:"gdb_path"`
			Version   string `json:"version"`
		}
		if err := json.Unmarshal([]byte(contentText(t, got.result)), &status); err != nil {
			t.Fatal(err)
		}
		if got.result.IsError || status.Available || status.Path != path || status.Version != "" {
			t.Errorf("interrupted probe result: %+v, tool error = %t", status, got.result.IsError)
		}
	} else if !errors.Is(got.err, mcp.ErrConnectionClosed) && !errors.Is(got.err, io.EOF) {
		t.Errorf("interrupted MCP call: %v", got.err)
	}
	if err := client.Close(); err != nil {
		t.Error(err)
	}
}
