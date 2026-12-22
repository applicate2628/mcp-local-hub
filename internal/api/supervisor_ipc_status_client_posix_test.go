//go:build !windows

package api

import (
	"net"
	"os"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
)

// supervisorIPCFixtureDir keeps the real Unix socket within the path limit
// without changing where the fixture reads or writes supervisor state.
func supervisorIPCFixtureDir(t *testing.T, _ func(*testing.T) string) string {
	t.Helper()
	dir := apitest.ShortHardenedTempDir(t)
	if err := ValidateSupervisorIPCSocketPathLen(SupervisorIPCAddress(dir)); err != nil {
		t.Fatalf("supervisor fixture socket path: %v", err)
	}
	return dir
}

func startFakeSupervisorIPCStatusServer(t *testing.T, stateDir string, hello SupervisorLockOwner, handler func(IPCRequest) IPCResponse) func() {
	return startFakeSupervisorIPCStatusServerWithConnection(t, stateDir, func(conn net.Conn) {
		serveFakeSupervisorIPCStatusConn(t, conn, hello, handler)
	})
}

func startFakeSupervisorIPCStatusServerWithConnection(t *testing.T, stateDir string, serve func(net.Conn)) func() {
	t.Helper()
	addr := SupervisorIPCAddress(stateDir)
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatalf("listen fake supervisor IPC %s: %v", addr, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}()
	return func() {
		_ = ln.Close()
		_ = os.Remove(addr)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("fake supervisor IPC listener did not stop")
		}
	}
}
