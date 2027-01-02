package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/process"
)

type installedTrailGitRun func(ctx context.Context, root, git string, args ...string) ([]byte, error)

type installedTrailGitPreimage struct {
	root, git      string
	run            installedTrailGitRun
	project, admin fs.FileInfo
	head, config   []byte
	index          installedTrailGitIndex
}

type installedTrailGitIndex struct {
	exists bool
	digest [sha256.Size]byte
}

func captureInstalledTrailGitPreimage(ctx context.Context, root, git string, run installedTrailGitRun) (installedTrailGitPreimage, error) {
	if !trailProjectAbsolute(git) || !strings.EqualFold(filepath.Base(git), "git.exe") ||
		strings.ContainsRune(filepath.Dir(git), os.PathListSeparator) {
		return installedTrailGitPreimage{}, fmt.Errorf("%w: unqualified Git executable", ErrProviderUpdateUnsafe)
	}
	if rel, err := filepath.Rel(root, git); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return installedTrailGitPreimage{}, fmt.Errorf("%w: Git points into the project", ErrProviderUpdateUnsafe)
	}
	before, err := observeInstalledTrailGit(ctx, root, git, run)
	if err != nil {
		return installedTrailGitPreimage{}, err
	}
	entries, err := run(ctx, root, git, "ls-files", "-v", "-z", "--", "AGENTS.md", trailProjectLegacyMap)
	if err != nil {
		return installedTrailGitPreimage{}, err
	}
	if err := checkInstalledTrailGitEntries(entries); err != nil {
		return installedTrailGitPreimage{}, err
	}
	attribute, err := run(ctx, root, git, "check-attr", "-z", "filter", "--", "AGENTS.md")
	if err != nil {
		return installedTrailGitPreimage{}, err
	}
	if string(attribute) != "AGENTS.md\x00filter\x00unspecified\x00" && string(attribute) != "AGENTS.md\x00filter\x00unset\x00" {
		return installedTrailGitPreimage{}, fmt.Errorf("%w: AGENTS.md has a Git filter", ErrProviderUpdateUnsafe)
	}
	status, err := run(ctx, root, git, "status", "--porcelain=v1", "-z", "--untracked-files=no", "--ignore-submodules=all", "--", "AGENTS.md", trailProjectLegacyMap)
	if err != nil {
		return installedTrailGitPreimage{}, err
	}
	if len(status) != 0 {
		return installedTrailGitPreimage{}, fmt.Errorf("%w: AGENTS.md or the legacy Trail map has staged or worktree changes", ErrProviderUpdateUnsafe)
	}
	return before, ctx.Err()
}

func checkInstalledTrailGitEntries(entries []byte) error {
	if len(entries) == 0 {
		return nil
	}
	// ls-files -v reports H for an ordinary cached file, S for a skipped
	// file and lowercase for an assume-unchanged file. The only tracked input
	// allowed here is one ordinary AGENTS.md.
	path, rest, ok := bytes.Cut(entries, []byte{0})
	if !ok || len(rest) != 0 || len(path) < 3 || string(path[:2]) != "H " ||
		!strings.EqualFold(string(path[2:]), "AGENTS.md") {
		return fmt.Errorf("%w: tracked legacy Trail map or masked AGENTS.md state", ErrProviderUpdateUnsafe)
	}
	return nil
}

func observeInstalledTrailGit(ctx context.Context, root, git string, run installedTrailGitRun) (_ installedTrailGitPreimage, retErr error) {
	state := installedTrailGitPreimage{root: root, git: git, run: run}
	project, err := os.OpenRoot(root)
	if err != nil {
		return state, err
	}
	defer func() { retErr = errors.Join(retErr, project.Close()) }()
	state.project, err = project.Stat(".")
	if err != nil {
		return state, err
	}
	state.admin, err = trailProjectPath(project, ".git", true)
	if err != nil || state.admin == nil {
		return state, errors.Join(fmt.Errorf("%w: Trail needs the ordinary checkout's Git directory", ErrProviderUpdateUnsafe), err)
	}
	for _, path := range []string{".git/commondir", ".git/index.lock", "git.exe", "git.com"} {
		if info, err := trailProjectPath(project, path, false); err != nil || info != nil {
			return state, errors.Join(fmt.Errorf("%w: alternate Git layout, Git writer, or executable present", ErrProviderUpdateUnsafe), err)
		}
	}
	if _, err := trailProjectPath(project, ".git/info/exclude", false); err != nil {
		return state, err
	}
	if state.index, err = installedTrailReadGitIndex(ctx, project); err != nil {
		return state, err
	}
	location, err := run(ctx, root, git, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return state, err
	}
	lines := strings.Split(strings.TrimSuffix(string(location), "\n"), "\n")
	if len(lines) != 2 || !installedTrailGitPathEqual(lines[0], root) ||
		!installedTrailGitPathEqual(lines[1], filepath.Join(root, ".git")) {
		return state, fmt.Errorf("%w: Git project or administrative directory differs", ErrProviderUpdateUnsafe)
	}
	state.head, err = run(ctx, root, git, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return state, err
	}
	state.config, err = run(ctx, root, git, "config", "--null", "--list")
	return state, err
}

func installedTrailGitPathEqual(fromGit, expected string) bool {
	path := filepath.FromSlash(strings.TrimSuffix(fromGit, "\r"))
	return filepath.IsAbs(path) && clients.CanonicalProjectKey(path) == clients.CanonicalProjectKey(expected)
}

func installedTrailReadGitIndex(ctx context.Context, project *os.Root) (installedTrailGitIndex, error) {
	index, err := trailProjectPath(project, ".git/index", false)
	if err != nil || index == nil {
		return installedTrailGitIndex{}, err
	}
	file, err := project.Open(filepath.FromSlash(".git/index"))
	if err != nil {
		return installedTrailGitIndex{}, err
	}
	current, statErr := file.Stat()
	if statErr != nil || !os.SameFile(index, current) {
		return installedTrailGitIndex{}, errors.Join(ErrProviderUpdateStale, statErr, file.Close())
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	if err := errors.Join(err, file.Close(), ctx.Err()); err != nil {
		return installedTrailGitIndex{}, err
	}
	return installedTrailGitIndex{exists: true, digest: [sha256.Size]byte(hash.Sum(nil))}, nil
}

func (before installedTrailGitPreimage) verify(ctx context.Context) error {
	current, err := observeInstalledTrailGit(ctx, before.root, before.git, before.run)
	if err != nil {
		return err
	}
	if !os.SameFile(before.project, current.project) || !os.SameFile(before.admin, current.admin) ||
		before.index != current.index || !bytes.Equal(before.head, current.head) || !bytes.Equal(before.config, current.config) {
		return fmt.Errorf("%w: Trail operation changed the Git index, HEAD or configuration", ErrProviderUpdateStale)
	}
	return ctx.Err()
}

func installedTrailGitEnvironment(git string) []string {
	env := []string{
		"PATH=" + filepath.Dir(git),
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.fsmonitor",
		"GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=core.hooksPath",
		"GIT_CONFIG_VALUE_1=" + os.DevNull,
	}
	for _, key := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP"} {
		if value, present := os.LookupEnv(key); present {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func runInstalledTrailGit(ctx context.Context, root, git string, args ...string) ([]byte, error) {
	argv := []string{"--no-pager", "--no-optional-locks", "--no-replace-objects"}
	// check-ignore rejects the literal pathspec mode. Its fixture caller
	// supplies a fixed pathname after --, with no pathspec metacharacters.
	if args[0] != "check-ignore" {
		argv = append(argv, "--literal-pathspecs")
	}
	cmd := exec.Command(git, append(argv, args...)...)
	cmd.Dir = root
	cmd.Env = installedTrailGitEnvironment(git)
	process.NoConsole(cmd)
	// The representation limit keeps the complete Git evidence or fails.
	maxBytes := int(^uint(0) >> 1)
	result, err := process.RunStrictlyContained(ctx, process.StrictRunInvocation{
		Command: cmd, InputLimit: 1, StdoutLimit: maxBytes, StderrLimit: maxBytes,
	})
	if result.SettledExit == nil || result.SettledExit.TimedOut || result.Stdout.Truncated || result.Stderr.Truncated {
		return nil, errors.Join(fmt.Errorf("%w: Git %s did not settle", ErrProviderUpdateEvidence, args[0]), ctx.Err())
	}
	if result.SettledExit.ExitCode != 0 {
		// An unborn HEAD is valid. Git reports it as exit 1 with empty streams
		// for this exact quiet verification request.
		if strings.Join(args, " ") != "rev-parse --verify --quiet HEAD" ||
			result.SettledExit.ExitCode != 1 || result.Stdout.Bytes != 0 || result.Stderr.Bytes != 0 {
			return nil, fmt.Errorf("%w: Git %s could not verify the checkout", ErrProviderUpdateUnsafe, args[0])
		}
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			return nil, fmt.Errorf("%w: Git HEAD exit unverified", ErrProviderUpdateEvidence)
		}
	} else if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: Git %s evidence incomplete", ErrProviderUpdateEvidence, args[0]), ctx.Err())
	}
	return result.Stdout.Prefix, ctx.Err()
}
