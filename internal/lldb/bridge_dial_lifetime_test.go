package lldb

import (
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWaitForOriginalPort(t *testing.T) {
	t.Run("exit during successful dial", func(t *testing.T) {
		sentinel := errors.New("inert original exited")
		s := &spawnedLldb{done: make(chan struct{})}
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		c, err := waitForPortWithDial("inert", s, nil, time.Now, func(string, string, time.Duration) (net.Conn, error) {
			s.waitErr = sentinel
			close(s.done)
			return a, nil
		})
		if c != nil || !errors.Is(err, sentinel) {
			t.Fatalf("readiness got conn=%v err=%v; want original exit", c != nil, err)
		}
		_ = b.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := b.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("refused dial did not close peer: %v", err)
		}
	})
	t.Run("still running", func(t *testing.T) {
		for _, tc := range []struct{ name, input, want string }{
			{"localhost", "localhost:47000", "localhost:47000"},
			{"ipv6-loopback", "[::1]:47001", "[::1]:47001"},
			{"scoped-ipv6", "[fe80::1%fixture0]:47001", "[fe80::1%fixture0]:47001"},
			{"mapped-loopback", "[::ffff:127.0.0.1]:47001", "127.0.0.1:47001"},
			{"other-mapped-address", "[::ffff:192.0.2.1]:47001", "[::ffff:192.0.2.1]:47001"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				host, port, err := ParseHostPort(tc.input)
				if err != nil {
					t.Fatal(err)
				}
				addr := net.JoinHostPort(host, strconv.Itoa(port))
				if got := lldbStartCommand(addr); got != "protocol-server start MCP listen://"+tc.want+"\n" {
					t.Fatalf("LLDB startup command for %q must use %q, got %q", tc.input, tc.want, got)
				}
				s := &spawnedLldb{done: make(chan struct{})}
				a, b := net.Pipe()
				defer a.Close()
				defer b.Close()
				c, err := waitForPortWithDial(addr, s, nil, time.Now, func(network, target string, _ time.Duration) (net.Conn, error) {
					if network != "tcp" || target != tc.want {
						t.Fatalf("polling dial = %s %q, want tcp %q", network, target, tc.want)
					}
					return a, nil
				})
				if c != a || err != nil {
					t.Fatalf("expected original successful dial; conn=%v err=%v", c == a, err)
				}
			})
		}
	})
	t.Run("already exited", func(t *testing.T) {
		s := &spawnedLldb{done: make(chan struct{})}
		close(s.done)
		c, err := waitForPortWithDial("inert", s, nil, time.Now, func(string, string, time.Duration) (net.Conn, error) {
			t.Fatal("dial attempted after recorded exit")
			return nil, nil
		})
		if c != nil || err == nil || !strings.Contains(err.Error(), "exited before listening") {
			t.Fatalf("conn=%v err=%v", c, err)
		}
	})
}
