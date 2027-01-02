//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"mcp-local-hub/internal/process"
)

// The stand-in requires the selected CLI as argv[1] and uses the original
// environment for the unpinned prefix. It never runs npm or writes packages.
const projectProviderNodeFixtureProgram = `package main
import ("fmt"; "os"; "path/filepath")
func main() {
	args := os.Args[1:]
	if len(args) < 2 {
		os.Exit(39)
	}
	cli, err := os.ReadFile(args[0])
	if err != nil || string(cli) != "selected CLI" {
		os.Exit(40)
	}
	prefix := os.Getenv("HUB_FIXTURE_NPM_PREFIX")
	switch args[1] {
	case "root":
		fmt.Println(filepath.Join(prefix, "node_modules"))
	case "prefix":
		fmt.Println(prefix)
	case "list", "install":
		if len(args) < 5 || args[2] != "--prefix" || args[3] != prefix || args[4] != "--global" {
			os.Exit(41)
		}
	case "pack", "view":
		if len(args) < 3 || args[2] == "--prefix" {
			os.Exit(42)
		}
	default:
		os.Exit(43)
	}
}
`

func projectProviderNodeTestImage(t *testing.T, ctx context.Context, root string) string {
	t.Helper()
	source, image := filepath.Join(root, "fixture.go"), filepath.Join(root, "fixture.exe")
	if err := os.WriteFile(source, []byte(projectProviderNodeFixtureProgram), 0600); err != nil {
		t.Fatal(err)
	}
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(goExe, "build", "-o", image, source)
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off", "GOSUMDB=off")
	const streamBudget = 8 * 1024 * 1024
	result, err := process.RunStrictlyContained(ctx, process.StrictRunInvocation{
		Command: build, Input: []byte{}, InputLimit: streamBudget,
		StdoutLimit: streamBudget, StderrLimit: streamBudget,
	})
	if err != nil || result.SettledExit == nil || result.SettledExit.ExitCode != 0 ||
		result.SettledExit.TimedOut || result.Stdout.Truncated || result.Stderr.Truncated {
		t.Fatalf("offline fixture build: %v, exit=%+v, stderr=%s", err, result.SettledExit, result.Stderr.Prefix)
	}
	return image
}

func newProjectProviderNodeTestInvocation(t *testing.T, ctx context.Context, root string, nodeImage []byte) *projectProviderNodeInvocation {
	t.Helper()
	nodePath := filepath.Join(root, "node.exe")
	cliPath := filepath.Join(root, "npm-cli.js")
	digestAssetWrite(t, nodePath, nodeImage)
	digestAssetWrite(t, cliPath, []byte("selected CLI"))
	node, err := readStateFileDigestInodeAnchoredObserved(ctx, nodePath)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := readStateFileDigestInodeAnchoredObserved(ctx, cliPath)
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := newProjectProviderNodeInvocation(ctx, node, cli, root, filepath.Join(root, "node_modules"))
	if err != nil {
		t.Fatal(err)
	}
	return invocation
}

func newProjectProviderNodeTestRuntime(t *testing.T, invocation *projectProviderNodeInvocation) *windowsGlobalProjectProviderRuntime {
	t.Helper()
	capture := hardenedTempDir(t)
	r := &windowsGlobalProjectProviderRuntime{
		nodeInvocation: invocation, workingDir: invocation.prefix, environment: os.Environ(),
		prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
			if err := run.openCaptureRoot(ctx, capture); err != nil {
				return err
			}
			return run.createFiles(ctx, capture)
		},
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), process.RetainedTerminationAllowance())
		defer cancel()
		if settled, err := r.settleOriginal(ctx); !settled || err != nil {
			t.Errorf("fixture settlement: settled=%v, err=%v", settled, err)
		}
	})
	return r
}

func TestProjectProviderNodeInvocationUsesQualifiedImageAndKeepsBothArgv(t *testing.T) {
	ctx, root := digestAssetFixture(t)
	image := projectProviderNodeTestImage(t, ctx, root)
	bytes, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	invocation := newProjectProviderNodeTestInvocation(t, ctx, root, bytes)
	other := hardenedTempDir(t)
	for _, name := range []string{"node.exe", "npm.exe", "npm.cmd"} {
		digestAssetWrite(t, filepath.Join(other, name), []byte("competing PATH"))
	}
	t.Setenv("PATH", other)
	t.Setenv("HUB_FIXTURE_NPM_PREFIX", root)
	r := newProjectProviderNodeTestRuntime(t, invocation)
	if got, err := r.root(ctx); err != nil || !sameInstallPath(got, invocation.root) {
		t.Fatalf("ordinary root: %q %v", got, err)
	}
	if got, err := r.prefix(ctx); err != nil || !sameInstallPath(got, invocation.prefix) {
		t.Fatalf("ordinary prefix: %q %v", got, err)
	}
	for _, args := range [][]string{
		{"list", "--global", "@trailhq/trail-code", "--json"},
		{"pack", "@trailhq/trail-code@1.2.3"},
		{"install", "--global", "--", filepath.Join(root, "release fixture.tgz")},
		{"view", "@trailhq/trail-code@latest"},
	} {
		run, err := r.command(ctx, args...)
		if err != nil || run == nil || !run.result.Root.Known || run.result.Root.ExitCode != 0 || !run.nodeVerified {
			t.Fatalf("qualified %s: run=%v err=%v", args[0], run, err)
		}
		want := append([]string{invocation.node.physical.path}, invocation.commandArgs(args)...)
		if !slices.Equal(run.args, args) || !slices.Equal(run.nativeArgs, want) {
			t.Fatalf("wrong invocation attestation for %s", args[0])
		}
	}
	if file, err := os.OpenFile(invocation.cli.physical.path, os.O_WRONLY, 0); err == nil {
		_ = file.Close()
		t.Fatal("CLI writer entered the live invocation guard")
	}
	t.Run("host prefix drift", func(t *testing.T) {
		t.Setenv("HUB_FIXTURE_NPM_PREFIX", other)
		r := newProjectProviderNodeTestRuntime(t, invocation)
		if _, err := r.prefix(ctx); err == nil {
			t.Fatal("ordinary prefix drift accepted")
		}
		if _, err := r.root(ctx); err == nil {
			t.Fatal("ordinary root drift accepted")
		}
	})
}

func TestProjectProviderNodeInvocationRejectsChangedAssetBeforeCreation(t *testing.T) {
	ctx, root := digestAssetFixture(t)
	invocation := newProjectProviderNodeTestInvocation(t, ctx, root, []byte("physical fixture"))
	if err := os.WriteFile(invocation.cli.physical.path, []byte("changed CLI"), 0600); err != nil {
		t.Fatal(err)
	}
	r := newProjectProviderNodeTestRuntime(t, invocation)
	run, err := r.command(ctx, "root", "--global", "--loglevel=silent")
	if !errors.Is(err, errProjectProviderNodeChanged) || run == nil || run.executeAttempted || len(run.nativeArgs) != 0 {
		t.Fatalf("input drift reached launch: run=%v, err=%v", run, err)
	}
}
