package api

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestLSPRegistrationLeaseCrossProcess(t *testing.T) {
	const (
		childArg = "lsp-registration-lease-child"
		childOK  = "lsp-lease-ok"
	)
	aGo := LSPRegistrationKey{WorkspaceKey: "a", Language: "go"}
	bGo := LSPRegistrationKey{WorkspaceKey: "b", Language: "go"}
	bRust := LSPRegistrationKey{WorkspaceKey: "b", Language: "rust"}

	acquire := func(reg *Registry, keys ...LSPRegistrationKey) func() {
		t.Helper()
		lease, ok, err := reg.TryLSPRegistrationLease(keys...)
		if lease == nil || !ok || err != nil {
			t.Fatalf("acquire %v: got (%p, %t, %v), want a successful lease", keys, lease, ok, err)
		}
		release := func() {
			t.Helper()
			if err := lease.Release(); err != nil {
				t.Fatalf("release %v: %v", keys, err)
			}
		}
		t.Cleanup(release)
		return release
	}

	if args := flag.Args(); len(args) > 0 && args[0] == childArg {
		if len(args) != 3 || !filepath.IsAbs(args[1]) {
			t.Fatalf("invalid lease child arguments: %q", args)
		}
		reg := NewRegistry(args[1])
		switch args[2] {
		case "contended":
			lease, ok, err := reg.TryLSPRegistrationLease(bGo, aGo)
			if lease != nil || ok || err != nil {
				t.Fatalf("contended acquire: got (%p, %t, %v), want (nil, false, nil)", lease, ok, err)
			}
			releaseA := acquire(reg, aGo)
			releaseRust := acquire(reg, bRust)
			releaseRust()
			releaseA()
		case "available":
			acquire(reg, bGo, aGo)()
		default:
			t.Fatalf("unknown lease child phase: %q", args[2])
		}
		fmt.Println(childOK)
		return
	}

	path, err := filepath.Abs(filepath.Join(t.TempDir(), "workspaces.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	runChild := func(phase string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0],
			"-test.run=^TestLSPRegistrationLeaseCrossProcess$", "--", childArg, path, phase)
		process.NoConsole(cmd)
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		if err != nil || ctx.Err() != nil {
			t.Fatalf("%s child failed: %v (context: %v)\n%s", phase, err, ctx.Err(), out)
		}
		if strings.Count("\n"+string(out), "\n"+childOK+"\n") != 1 {
			t.Fatalf("%s child did not print exactly one success marker:\n%s", phase, out)
		}
	}

	releaseParent := acquire(NewRegistry(path), bGo)
	runChild("contended")
	releaseParent()
	runChild("available")
}
