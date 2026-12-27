package lldb

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const bridgeExitFixture = "MCPHUB_LLDB_COMMAND_TEST_CHILD"

func TestMain(m *testing.M) {
	// The bridge starts its executable without arguments and writes one line.
	// This copy of the test binary is not a debugger and never opens a port.
	if len(os.Args) == 1 && os.Getenv(bridgeExitFixture) == "exit-after-input" {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			os.Exit(98)
		}
		if line != "protocol-server start MCP listen://not a host.invalid:1\n" {
			os.Exit(99)
		}
		os.Exit(7)
	}
	os.Exit(m.Run())
}

func TestBridgeCommandPreservesOwnedExit(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(bridgeExitFixture, "exit-after-input")

	// This serial test uses a hostname that cannot be resolved. Do not let
	// the resolver contact the network even if address validation changes.
	previous := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("in-memory DNS refusal")
		},
	}
	t.Cleanup(func() { net.DefaultResolver = previous })

	c := NewCommand()
	c.SilenceUsage, c.SilenceErrors = true, true
	c.SetArgs([]string{"--lldb-path", executable, "not a host.invalid:1"})
	err = c.Execute()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("command lost the original exit: %v", err)
	}
	if !strings.Contains(err.Error(), "exited before listening") || strings.Contains(err.Error(), "within") {
		t.Fatalf("command reported an exit as a deadline: %v", err)
	}
}

func TestBridgeResultBeforeCleanupUsesOnlyPublishedOwnedExit(t *testing.T) {
	childErr := errors.New("owned fixture exit")
	relayErr := errors.New("relay fixture failure")
	published := make(chan struct{})
	close(published)
	failed := &spawnedLldb{done: published, waitErr: childErr}
	clean := &spawnedLldb{done: published}
	pending := &spawnedLldb{done: make(chan struct{})}

	if got := failed.bridgeResultBeforeCleanup(nil); !errors.Is(got, childErr) || got.Error() != "lldb exited after readiness: "+childErr.Error() {
		t.Fatalf("relay success lost the published owned failure: %v", got)
	}
	if got := failed.bridgeResultBeforeCleanup(relayErr); got != relayErr {
		t.Fatalf("relay failure changed: got %v, want the original %v", got, relayErr)
	}
	for _, tc := range []struct {
		name  string
		child *spawnedLldb
	}{
		{name: "already settled cleanly", child: clean},
		{name: "no exit published", child: pending},
		{name: "not owned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.child.bridgeResultBeforeCleanup(nil); got != nil {
				t.Fatalf("relay success became failure: %v", got)
			}
		})
	}
}
