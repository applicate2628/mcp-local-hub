package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	boundaryFixtureRoot = "MCPHUB_TESTSHARDS_BOUNDARY_FIXTURE_ROOT"
	boundaryFakeGo      = "testshards-boundary-go"
	boundaryFirstRoot   = "TestFixtureFirst"
	boundarySecondRoot  = "TestFixtureSecond"
	boundaryLocalGo     = "go version fixture-local"
)

var boundaryOriginalHead = strings.Repeat("1", 40)

type boundaryGoInvocation struct {
	Command string
	Dir     string
	Env     map[string]string
}

// The fixture commands are copies of this test binary. They never invoke Go or Git.
func TestMain(m *testing.M) {
	if root := os.Getenv(boundaryFixtureRoot); root != "" {
		name := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
		var run func(string, []string) error
		switch name {
		case "git":
			run = runBoundaryFixtureGit
		case boundaryFakeGo:
			run = runBoundaryFixtureGo
		}
		if run != nil {
			if err := run(root, os.Args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func runBoundaryFixtureGit(root string, args []string) error {
	if len(args) < 4 || args[0] != "-C" || args[1] != filepath.Join(root, "repo") {
		return fmt.Errorf("unexpected fixture Git args: %q", args)
	}
	switch {
	case args[2] == "rev-parse" && args[3] == "HEAD":
		head := boundaryOriginalHead
		if _, err := os.Stat(filepath.Join(root, "source-changed")); err == nil {
			head = strings.Repeat("2", 40)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_, err := fmt.Fprintln(os.Stdout, head)
		return err
	case args[2] == "status":
		return nil
	default:
		return fmt.Errorf("unexpected fixture Git args: %q", args)
	}
}

func runBoundaryFixtureGo(root string, args []string) error {
	var command, testName string
	switch {
	case len(args) == 1 && args[0] == "version":
		command = "version"
	case len(args) > 1 && args[0] == "test" && args[1] == "-list":
		command = "inventory"
	case len(args) > 1 && args[0] == "test" && args[1] == "-json":
		command = "shard"
		for i, arg := range args[:len(args)-1] {
			if arg == "-run" {
				for _, name := range []string{boundaryFirstRoot, boundarySecondRoot} {
					if args[i+1] == "^("+name+")$" {
						testName = name
					}
				}
			}
		}
		if testName == "" {
			return fmt.Errorf("unexpected fixture shard selector: %q", args)
		}
	default:
		return fmt.Errorf("unexpected fixture Go args: %q", args)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	inv := boundaryGoInvocation{Command: command, Dir: cwd, Env: map[string]string{}}
	for _, key := range []string{"GOENV", "GOPROXY", "GOTOOLCHAIN", "GOFLAGS", "HOME", "TMPDIR", "MCPHUB_E2E_SCHEDULER"} {
		inv.Env[key] = os.Getenv(key)
	}
	log, err := os.OpenFile(filepath.Join(root, "go-commands.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(log).Encode(inv), log.Close()); err != nil {
		return err
	}

	switch command {
	case "inventory":
		_, err = fmt.Fprintln(os.Stdout, boundaryFirstRoot+"\n"+boundarySecondRoot)
	case "version":
		version := boundaryLocalGo
		if inv.Env["GOTOOLCHAIN"] != "local" || inv.Env["GOPROXY"] != "off" {
			version = "go version fixture-inherited"
		}
		_, err = fmt.Fprintln(os.Stdout, version)
	case "shard":
		if testName == boundarySecondRoot {
			// The fake Git service reports a different clean revision after this shard.
			// Snapshot the first verified receipt so the test can check it is preserved.
			before, readErr := os.ReadFile(filepath.Join(root, "evidence", "results.json"))
			if readErr != nil {
				return readErr
			}
			if err := os.WriteFile(filepath.Join(root, "first-receipt.json"), before, 0600); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(root, "source-changed"), nil, 0600); err != nil {
				return err
			}
		}
		_, err = fmt.Fprint(os.Stdout, boundarySuccessLog(testName))
	}
	return err
}

func boundarySuccessLog(root string) string {
	return eventLine("run", root) + eventLine("pass", root) + eventLine("pass", "")
}

func boundaryRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runBoundaryFixture(t *testing.T, runShards bool) (string, string, error) {
	t.Helper()
	root, err := resolveExistingDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, repo := filepath.Join(root, "bin"), filepath.Join(root, "repo")
	for _, path := range []string{bin, repo} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	pkg := filepath.Join(repo, "internal", "api")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	const fixtureTestMain = "package api\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { m.Run() }\n"
	if err := os.WriteFile(filepath.Join(pkg, "fixture_test.go"), []byte(fixtureTestMain), 0600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ext := ""
	if strings.HasSuffix(strings.ToLower(self), ".exe") {
		ext = ".exe"
	}
	for _, tool := range []string{"git", boundaryFakeGo} {
		path := filepath.Join(bin, tool+ext)
		if err := os.Link(self, path); err != nil {
			if err := os.WriteFile(path, boundaryRead(t, self), 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Chdir(root) // Intentionally not the checkout.
	t.Setenv("PATH", bin)
	t.Setenv(boundaryFixtureRoot, root)
	t.Setenv("GOTOOLCHAIN", "auto")
	t.Setenv("GOPROXY", "direct")
	for _, key := range []string{"GOROOT", "GOCACHE", "GOMODCACHE"} {
		t.Setenv(key, filepath.Join(root, strings.ToLower(key)))
	}
	args := []string{"testshards", "-repo", repo, "-evidence", filepath.Join(root, "evidence"),
		"-go", filepath.Join(bin, boundaryFakeGo+ext), "-max-roots", "1"}
	if runShards {
		args = append(args, "-execute")
	}

	// execute owns process-global flags and stdout. Keep these fixture tests serial.
	output, err := os.CreateTemp(root, "stdout-")
	if err != nil {
		t.Fatal(err)
	}
	oldArgs, oldFlags, oldStdout := os.Args, flag.CommandLine, os.Stdout
	runErr := func() error {
		defer func() { os.Args, flag.CommandLine, os.Stdout = oldArgs, oldFlags, oldStdout }()
		os.Args, flag.CommandLine, os.Stdout = args, flag.NewFlagSet("testshards", flag.ContinueOnError), output
		return execute()
	}()
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return root, string(boundaryRead(t, output.Name())), runErr
}

func TestSourceChangePreservesOnlyPreviouslyVerifiedShard(t *testing.T) {
	root, stdout, err := runBoundaryFixture(t, true)
	if err == nil || err.Error() != "source changed during verification" {
		t.Fatalf("source change must refuse the second shard, got %v", err)
	}
	out := filepath.Join(root, "evidence")
	before := boundaryRead(t, filepath.Join(root, "first-receipt.json"))
	var verified []outcome
	if err := json.Unmarshal(before, &verified); err != nil || len(verified) != 1 || verified[0].Index != 0 || !verified[0].Valid {
		t.Fatalf("fixture did not first publish a verified shard: %s (%v)", before, err)
	}
	if after := boundaryRead(t, filepath.Join(out, "results.json")); !bytes.Equal(after, before) {
		t.Error("unverified shard replaced the first verified results receipt")
	}
	if !strings.Contains(stdout, "SHARD=0 PASS=true") || strings.Contains(stdout, "SHARD=1 PASS=true") {
		t.Errorf("unexpected verified shard announcements: %q", stdout)
	}
	if raw := boundaryRead(t, filepath.Join(out, "shard-001", "go-test.jsonl")); !bytes.Equal(raw, []byte(boundarySuccessLog(boundarySecondRoot))) {
		t.Errorf("raw log not preserved after source change: %q", raw)
	}
}

func TestPlanVersionUsesInventoryProjectContext(t *testing.T) {
	root, _, err := runBoundaryFixture(t, false)
	if err != nil {
		t.Fatal(err)
	}
	raw := boundaryRead(t, filepath.Join(root, "go-commands.jsonl"))
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("plan must invoke inventory and then version exactly once each: %s", raw)
	}
	var commands [2]boundaryGoInvocation
	for i := range lines {
		if err := json.Unmarshal(lines[i], &commands[i]); err != nil {
			t.Fatal(err)
		}
	}
	inventory, version := commands[0], commands[1]
	if inventory.Command != "inventory" || version.Command != "version" {
		t.Fatalf("unexpected project Go invocation order: %s", raw)
	}
	if inventory.Dir != filepath.Join(root, "repo") || version.Dir != inventory.Dir {
		t.Errorf("version cwd differs from project inventory: %q versus %q", version.Dir, inventory.Dir)
	}
	if !reflect.DeepEqual(version.Env, inventory.Env) {
		t.Errorf("version environment differs from pinned inventory: %+v versus %+v", version.Env, inventory.Env)
	}
	var plan manifest
	if err := json.Unmarshal(boundaryRead(t, filepath.Join(root, "evidence", "plan.json")), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.GoVersion != boundaryLocalGo {
		t.Errorf("plan attributed a different toolchain: %q", plan.GoVersion)
	}
}
