package gdb

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type heldTimingWriter struct {
	entered, release chan struct{}
	once             sync.Once
}

func (w *heldTimingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func TestCommandReplyDoesNotWaitForOptInTimingSink(t *testing.T) {
	for _, timingOn := range []bool{false, true} {
		label := "disabled"
		if timingOn {
			label = "held"
		}
		t.Run(label, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			input, peerInput := net.Pipe()
			defer input.Close()
			defer peerInput.Close()
			output, peerOutput := net.Pipe()
			defer output.Close()
			defer peerOutput.Close()
			_ = peerInput.SetDeadline(time.Now().Add(4 * time.Second))
			_ = peerOutput.SetDeadline(time.Now().Add(4 * time.Second))
			gs := newServer()
			gs.sessions["owned-fixture"] = newSession(input, output, func() error { return errors.New("unexpected force") })
			sink := &heldTimingWriter{entered: make(chan struct{}), release: make(chan struct{})}
			var release sync.Once
			releaseSink := func() { release.Do(func() { close(sink.release) }) }
			defer releaseSink()
			if timingOn {
				gs.commandTimings = startCommandTimingReporter(ctx, sink)
			}
			gs.server = mcp.NewServer(&mcp.Implementation{Name: "fixture"}, nil)
			registerTools(gs, ctx)
			server, client := mcp.NewInMemoryTransports()
			serverDone := make(chan error, 1)
			serverFinished := false
			go func() { serverDone <- gs.server.Run(ctx, server) }()
			defer func() {
				releaseSink()
				cancel()
				if serverFinished {
					return
				}
				select {
				case <-serverDone:
				case <-time.After(time.Second):
					t.Error("fake server did not return")
				}
			}()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture-client"}, nil).Connect(ctx, client, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { releaseSink(); _ = cs.Close() }()
			reader := bufio.NewReader(peerInput)
			for attempt := 0; attempt < 4; attempt++ {
				done := make(chan error, 1)
				go func() {
					res, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "gdb_command", Arguments: map[string]any{"session_id": "owned-fixture", "command": "info inferiors"}})
					if e == nil && (res == nil || res.IsError) {
						e = errors.New("expected successful command result")
					}
					done <- e
				}()
				got, err := reader.ReadString('\n')
				if err != nil || got != "info inferiors\n" {
					t.Fatalf("fake command %q: %v", got, err)
				}
				if _, err := io.WriteString(peerOutput, "~\"metadata fixture\\n\"\n^done\n"); err != nil {
					t.Fatal(err)
				}
				if timingOn && attempt == 0 {
					select {
					case <-sink.entered:
					case <-ctx.Done():
						t.Fatal("fake diagnostic writer was never entered")
					}
				}
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(700 * time.Millisecond):
					t.Fatal("MI reply complete but client waits on opt-in timing sink")
				}
			}
			cancel()
			select {
			case <-serverDone:
				serverFinished = true
			case <-time.After(time.Second):
				t.Fatal("MCP shutdown waited for timing sink")
			}
		})
	}
}
