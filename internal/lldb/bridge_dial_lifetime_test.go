package lldb

import (
	"errors"
	"io"
	"net"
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
		c, err := waitForPortWithDial("inert", s, func(string, string, time.Duration) (net.Conn, error) {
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
		s := &spawnedLldb{done: make(chan struct{})}
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		c, err := waitForPortWithDial("inert", s, func(string, string, time.Duration) (net.Conn, error) { return a, nil })
		if c != a || err != nil {
			t.Fatalf("expected original successful dial; conn=%v err=%v", c == a, err)
		}
	})
	t.Run("already exited", func(t *testing.T) {
		s := &spawnedLldb{done: make(chan struct{})}
		close(s.done)
		c, err := waitForPortWithDial("inert", s, func(string, string, time.Duration) (net.Conn, error) {
			t.Fatal("dial attempted after recorded exit")
			return nil, nil
		})
		if c != nil || err == nil || !strings.Contains(err.Error(), "exited before listening") {
			t.Fatalf("conn=%v err=%v", c, err)
		}
	})
}
