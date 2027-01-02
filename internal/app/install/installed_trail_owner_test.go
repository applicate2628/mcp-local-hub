package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInstalledTrailAdmissionRetainsUnsettledAttempt(t *testing.T) {
	lateFailure := errors.New("input guard could not settle after project readback")
	for _, test := range []struct {
		name        string
		changeIndex bool
		runErr      error
		guardErr    error
	}{
		{name: "ambiguous launch", runErr: ErrTrailProjectWiringPending},
		{name: "index changed", changeIndex: true},
		{name: "input guard fails after successful readback", guardErr: lateFailure},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a := testInstalledTrailAdmission(t)
			a.withInputsHeld = func(ctx context.Context, apply func(context.Context) error) error {
				if err := apply(ctx); err != nil {
					return err
				}
				return test.guardErr
			}
			err := a.withAdmission(ctx, true, func(context.Context) error {
				if test.changeIndex {
					if err := os.WriteFile(filepath.Join(a.root, ".git", "index"), []byte("changed"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return test.runErr
			})
			if !errors.Is(err, ErrTrailProjectWiringPending) {
				t.Fatalf("apply error = %v, want pending", err)
			}
			if test.guardErr != nil && !errors.Is(err, test.guardErr) {
				t.Fatalf("apply error = %v, want late guard failure %v", err, test.guardErr)
			}
			next := installedTrailAdmission{
				root: a.root, version: "0.36.0", stateDir: a.stateDir,
				verify: a.verify, gitPreimage: a.gitPreimage,
			}
			for _, apply := range []bool{false, true} {
				err := next.withAdmission(ctx, apply, func(context.Context) error {
					t.Fatal("a new owner entered an unsettled project")
					return nil
				})
				if !errors.Is(err, ErrTrailProjectWiringPending) {
					t.Fatalf("retry apply=%v error = %v, want pending", apply, err)
				}
			}
		})
	}
}

func TestInstalledTrailAdmissionReleasesVerifiedAndUnchangedAttempts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := testInstalledTrailAdmission(t)
	a.withInputsHeld = func(ctx context.Context, apply func(context.Context) error) error {
		return apply(ctx)
	}
	refused := errors.New("component rejected input before launch")
	for _, want := range []error{refused, nil, nil} {
		calls := 0
		err := a.withAdmission(ctx, true, func(context.Context) error {
			calls++
			return want
		})
		if !errors.Is(err, want) || calls != 1 {
			t.Fatalf("calls = %d, error = %v, want one call and %v", calls, err, want)
		}
	}
}

func TestInstalledTrailGitEntriesRejectMaskedOrTrackedLegacyState(t *testing.T) {
	for _, test := range []struct {
		entries string
		safe    bool
	}{
		{entries: "", safe: true},
		{entries: "H AGENTS.md\x00", safe: true},
		{entries: "S AGENTS.md\x00"},
		{entries: "h AGENTS.md\x00"},
		{entries: "H graft/INDEX.md\x00"},
		{entries: "H AGENTS.md\x00H graft/.graph/a\x00"},
		{entries: "H AGENTS.md"},
	} {
		err := checkInstalledTrailGitEntries([]byte(test.entries))
		if (err == nil) != test.safe {
			t.Errorf("entries %q: error = %v, safe = %v", test.entries, err, test.safe)
		}
	}
}

func testInstalledTrailAdmission(t *testing.T) installedTrailAdmission {
	t.Helper()
	project, state := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(t.TempDir(), "git.exe")
	run := func(_ context.Context, root, _ string, args ...string) ([]byte, error) {
		switch {
		case args[0] == "rev-parse" && args[1] == "--show-toplevel":
			return []byte(root + "\n" + filepath.Join(root, ".git") + "\n"), nil
		case args[0] == "rev-parse" && args[1] == "--verify":
			return []byte("HEAD fixture\n"), nil
		case args[0] == "config":
			return []byte("core.repositoryformatversion\n0\x00"), nil
		case args[0] == "ls-files", args[0] == "status":
			return nil, nil
		case args[0] == "check-attr":
			return []byte("AGENTS.md\x00filter\x00unspecified\x00"), nil
		default:
			t.Fatalf("unexpected Git arguments %q", args)
			return nil, nil
		}
	}
	return installedTrailAdmission{
		root: project, version: "0.35.3",
		stateDir: func() (string, error) { return state, nil },
		verify:   func(ctx context.Context) error { return ctx.Err() },
		gitPreimage: func(ctx context.Context) (installedTrailGitPreimage, error) {
			return captureInstalledTrailGitPreimage(ctx, project, git, run)
		},
	}
}
