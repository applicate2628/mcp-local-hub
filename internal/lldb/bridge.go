// Package lldb implements the stdio↔TCP bridge for LLDB's built-in MCP
// server. It is consumed as a library from two entry points:
//   - cmd/lldb-bridge, a standalone binary for users who don't want the hub
//   - internal/lldb.NewCommand, embedded as an mcphub subcommand
//
// Both entry points share the same bridge loop, LLDB spawn logic, and
// platform-specific applyNoWindow helpers via runLldbBridge, so there is
// no behavior drift between shapes.
//
// This file is the Go rewrite of the Python reference script at
// C:\Users\alice\.local\mcp-servers\lldb-bridge\bridge.py. Why this lives
// in mcphub (and as its own standalone binary) rather than as a Python
// script: we ship one exe for the whole stack, so reusing it as the stdio
// MCP command removes an extra install step and keeps upgrade semantics
// uniform with the other hub daemons.
//
// LLDB's built-in MCP server (`protocol-server start MCP listen://host:port`)
// speaks MCP over a raw TCP socket, not stdio — this bridge adapts that to
// the stdio framing every MCP client expects. When paired with the hub's
// stdio-bridge transport it also gains HTTP multiplexing for free: several
// Claude Code sessions can share the single LLDB TCP connection because the
// hub serializes requests on the wire.
//
// Lifecycle:
//  1. Try to connect the existing port. On success, skip straight to bridge.
//  2. Otherwise spawn lldb.exe, pipe the `protocol-server start` command to
//     its stdin, and poll until the port opens (up to spawnTimeout).
//  3. Forward stdin→socket and socket→stdout concurrently; either side
//     closing triggers a full shutdown.
//  4. If we spawned LLDB, terminate it on exit.
package lldb

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mcp-local-hub/internal/toolchain"
)

// Tunables kept explicit so future operators can justify changes without
// digging through the bridge logic.
const (
	lldbConnectTimeout = 500 * time.Millisecond // single-attempt connect budget
	lldbSpawnTimeout   = 10 * time.Second       // max wait for a spawned lldb to open its port
	lldbPollInterval   = 200 * time.Millisecond // between port-probe attempts after spawn
	bridgeCopyBuf      = 64 * 1024              // io.Copy buffer; matches MCP line sizes in practice
)

// spawnedLldb bundles the subprocess handle with the stdin pipe we keep
// open for its lifetime. exec.Cmd does not retain the pipe returned from
// StdinPipe, so without this wrapper the handle could be finalized and
// closed before we actively close it during teardown.
type spawnedLldb struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	done    chan struct{}
	waitErr error // published by closing done
}

// ParseHostPort validates a host:port address EXACTLY as the lldb-bridge
// subcommand does at launch (it is the bridge's own pre-spawn check). Exported
// so install readiness can reject a malformed base_args[1] using the SAME
// validator the bridge enforces, rather than re-deriving and drifting from it
// (Codex #377 r15).
func ParseHostPort(s string) (string, int, error) { return parseHostPort(s) }

// parseHostPort splits "host:port" with IPv4 tolerance. Intentionally
// rejects bare ports ("47000") to keep the CLI argument shape consistent
// with bridge.py's documented usage.
func parseHostPort(s string) (string, int, error) {
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, fmt.Errorf("expected host:port, got %q: %w", s, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("invalid port %q", portStr)
	}
	// Go dials mapped IPv4 loopback as IPv4. Give LLDB the same local
	// listener family instead of requesting an IPv6-only socket. ParseIP
	// leaves scoped IPv6 addresses alone.
	if ip := net.ParseIP(host); ip.Equal(net.IPv4(127, 0, 0, 1)) {
		host = ip.String()
	}
	return host, port, nil
}

// defaultLldbPath resolves the lldb binary via the shared toolchain detector
// (filesystem-probed MSYS2 sub-environments + the MCPHUB_DEBUGGER_TOOLCHAIN_DIR
// override) instead of the previous hardcoded `C:\msys64\ucrt64\bin\lldb.exe`.
// It still returns an absolute path on a standard MSYS2 host (so the spawn does
// not depend on PATH), and falls back to a bare "lldb"/"lldb.exe" only when
// nothing is detected — preserving the prior bare-name behavior on POSIX.
func defaultLldbPath() string {
	return toolchain.DefaultLldbPath()
}

// runLldbBridge is the main bridge loop. It owns the spawned subprocess (if
// any) and guarantees it is cleaned up on every exit path including signals.
func runLldbBridge(host string, port int, lldbPath string) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	// Best-effort connect to an existing server.
	sock, err := net.DialTimeout("tcp", addr, lldbConnectTimeout)
	if err != nil {
		// Nothing listening → spawn our own LLDB and wait for it to bind.
		// Resolve lldbPath the way exec.Command will at spawn (spawnLldb below):
		// an absolute path is checked directly, a BARE name (DefaultLldbPath's
		// POSIX fallback) is resolved against PATH and checked executable. A plain
		// os.Stat on a bare name would check the CURRENT DIRECTORY and reject a
		// perfectly-good PATH lldb — diverging from install readiness's LookPath
		// check, which then green-lights an install this spawn would refuse
		// (Codex #377 r18).
		if _, lookErr := exec.LookPath(lldbPath); lookErr != nil {
			return fmt.Errorf("lldb not found (%q must be on PATH or an absolute path; pass --lldb-path): %w", lldbPath, lookErr)
		}
	}

	// Subscribe after the attach attempt, but before an owned child can exist.
	// The subscription stays active until the owned cleanup has finished.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var spawned *spawnedLldb
	if err != nil {
		if stop := pendingInterrupt(sigCh); stop != nil {
			return stop
		}
		var spawnErr error
		spawned, spawnErr = spawnLldb(lldbPath, addr)
		if spawnErr != nil {
			if stop := pendingInterrupt(sigCh); stop != nil {
				spawnErr = errors.Join(spawnErr, stop)
			}
			return fmt.Errorf("spawn lldb: %w", spawnErr)
		}
		defer terminateSpawned(spawned)

		sock, err = waitForPort(addr, spawned, sigCh)
		if err != nil {
			return err
		}
	}
	defer sock.Close()

	return spawned.bridgeResultBeforeCleanup(bridge(sock, os.Stdin, os.Stdout, sigCh))
}

// Only use an already-recorded owned exit before teardown can cause one.
func (s *spawnedLldb) bridgeResultBeforeCleanup(relayErr error) error {
	if relayErr != nil || s == nil {
		return relayErr
	}
	select {
	case <-s.done:
		if s.waitErr != nil {
			return fmt.Errorf("lldb exited after readiness: %w", s.waitErr)
		}
	default:
	}
	return nil
}

func lldbStartCommand(addr string) string {
	// LLDB's command reader is line-buffered.
	return "protocol-server start MCP listen://" + addr + "\n"
}

// spawnLldb starts LLDB with the MCP protocol-server command piped to its
// stdin. Returns both the running subprocess and the stdin pipe; the caller
// must keep both alive for the bridge lifetime and close the stdin handle
// during teardown (see terminateSpawned).
//
// stdout/stderr are discarded because LLDB's interactive prompts would
// otherwise interleave with the MCP wire protocol going through our stdio.
func spawnLldb(lldbPath, addr string) (*spawnedLldb, error) {
	cmd := exec.Command(lldbPath)
	applyNoWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Nil stdout and stderr use the null device without copy goroutines.
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	s := &spawnedLldb{cmd: cmd, stdin: stdin, done: make(chan struct{})}
	go func() {
		s.waitErr = cmd.Wait()
		close(s.done)
	}()

	if _, writeErr := io.WriteString(stdin, lldbStartCommand(addr)); writeErr != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		<-s.done
		return nil, fmt.Errorf("write protocol-server command: %w", errors.Join(writeErr, s.waitErr))
	}
	return s, nil
}

// waitForPort polls the target address until either the port accepts a
// connection (returns the live socket) or the deadline elapses. The
// spawned subprocess is watched in parallel — if LLDB dies before opening
// its port, we fail fast instead of blocking the full timeout.
func waitForPort(addr string, s *spawnedLldb, sigCh <-chan os.Signal) (net.Conn, error) {
	return waitForPortWithDial(addr, s, sigCh, time.Now, net.DialTimeout)
}

func waitForPortWithDial(addr string, s *spawnedLldb, sigCh <-chan os.Signal, now func() time.Time, dial func(string, string, time.Duration) (net.Conn, error)) (net.Conn, error) {
	// An already-published child result wins at each readiness decision.
	stopped := func(interrupt error) error {
		select {
		case <-s.done:
			return s.startupExit(addr)
		default:
			return interrupt
		}
	}
	deadline := now().Add(lldbSpawnTimeout)
	for remaining := deadline.Sub(now()); remaining > 0; remaining = deadline.Sub(now()) {
		if stop := stopped(pendingInterrupt(sigCh)); stop != nil {
			return nil, stop
		}
		sock, err := dial("tcp", addr, min(lldbConnectTimeout, remaining))
		remaining = deadline.Sub(now())
		if remaining <= 0 {
			if err == nil {
				_ = sock.Close()
			}
			break
		}
		if err == nil {
			if stop := stopped(pendingInterrupt(sigCh)); stop != nil {
				_ = sock.Close()
				return nil, stop
			}
			return sock, nil
		}
		select {
		case <-s.done:
			return nil, s.startupExit(addr)
		case sig := <-sigCh:
			return nil, stopped(interruptedBy(sig))
		case <-time.After(min(lldbPollInterval, remaining)):
		}
	}
	if stop := stopped(pendingInterrupt(sigCh)); stop != nil {
		return nil, stop
	}
	return nil, fmt.Errorf("lldb did not open %s within %s: timeout", addr, lldbSpawnTimeout)
}

func pendingInterrupt(sigCh <-chan os.Signal) error {
	select {
	case sig := <-sigCh:
		return interruptedBy(sig)
	default:
		return nil
	}
}

func interruptedBy(sig os.Signal) error { return fmt.Errorf("interrupted by %s", sig) }

func (s *spawnedLldb) startupExit(addr string) error {
	if s.waitErr != nil {
		return fmt.Errorf("lldb exited before listening on %s: %w", addr, s.waitErr)
	}
	return fmt.Errorf("lldb exited before listening on %s", addr)
}

// bridge runs two concurrent io.Copy loops between the TCP socket and the
// local stdio. Exits when the socket→stdout direction reports EOF (LLDB
// closed its send half) or when a termination signal arrives.
//
// Why not "either direction finishes": stdin→socket finishing means the
// parent (hub or an interactive shell) closed our stdin — but LLDB may
// still be about to send its response bytes over the socket. If we treat
// stdin EOF as "done" we race the socket teardown against LLDB's response
// and truncate it. The socket→stdout loop is the authoritative completion
// signal because LLDB only closes the socket after it has flushed its
// last response and observed our CloseWrite.
func bridge(sock net.Conn, stdin io.Reader, stdout io.Writer, sigCh <-chan os.Signal) error {
	stdinDone := make(chan error, 1)
	stdoutDone := make(chan error, 1)

	// stdin → socket. CloseWrite (not Close) on EOF so the read half of
	// the socket stays open for LLDB's final response.
	go func() {
		_, err := copyBuf(sock, stdin)
		if tcpSock, ok := sock.(*net.TCPConn); ok {
			_ = tcpSock.CloseWrite()
		}
		stdinDone <- err
	}()

	// socket → stdout. Returns when LLDB closes its send half.
	go func() {
		_, err := copyBuf(stdout, sock)
		stdoutDone <- err
	}()

	select {
	case err := <-stdoutDone:
		_ = sock.Close()
		<-stdinDone // drain; may have already finished
		if err != nil && !isClosedConnErr(err) {
			return err
		}
		return nil
	case sig := <-sigCh:
		_ = sock.Close()
		// Do not block on stdinDone here: if stdin is open but idle, the
		// stdin→socket goroutine can remain blocked on Read forever.
		select {
		case <-stdinDone:
		default:
		}
		select {
		case <-stdoutDone:
		default:
		}
		return interruptedBy(sig)
	}
}

// copyBuf allocates a dedicated buffer so neither direction steals from a
// shared pool under load.
func copyBuf(dst io.Writer, src io.Reader) (int64, error) {
	return io.CopyBuffer(dst, src, make([]byte, bridgeCopyBuf))
}

// isClosedConnErr recognizes the several error strings Go emits when a
// socket is closed out from under an in-flight Read/Write. net.ErrClosed
// covers most cases but stdio EOF and "file already closed" slip through.
func isClosedConnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "file already closed") ||
		strings.Contains(msg, "EOF")
}

// terminateSpawned tries graceful shutdown first (close stdin triggers
// LLDB's REPL EOF path), then kills hard after a short grace period.
func terminateSpawned(s *spawnedLldb) {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	// Closing stdin lets LLDB exit on its own when it notices no more input.
	_ = s.stdin.Close()

	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}
