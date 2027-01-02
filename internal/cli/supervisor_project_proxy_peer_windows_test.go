//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

const (
	otherProjectProxyRunArg     = "-test.run=^TestOtherProjectProxyCallerFixture$"
	otherProjectProxyTimeoutArg = "-test.timeout=20s"
	otherProjectProxyLocatorEnv = "MCPHUB_TEST_OTHER_PROJECT_PROXY_LOCATOR"
	otherProjectProxyMarkerEnv  = "MCPHUB_TEST_OTHER_PROJECT_PROXY_MARKER"
	otherProjectProxyReceipt    = "other-project-proxy-refused"
	otherProjectProxyProof      = "refused before bind\n"
	otherOrdinaryLSPProbe       = "ordinary-lsp-runtime"
	otherProxyAckReadError      = "project proxy: bootstrap response: read acknowledgement:"
	projectProxyTestPipePrefix  = `\\.\pipe\mcphub-supervisor-test-`
)

func requireOtherProjectProxyCallerRefused(t *testing.T, ctx context.Context, copied api.ProjectProxyLaunchV1) {
	t.Helper()
	requireOtherProxyCallerRefused(t, ctx, copied, "", 0)
}

func requireOtherOrdinaryLSPRuntimeCallerRefused(t *testing.T, ctx context.Context, workspace string, copied api.ProjectProxyLaunchV1, originalPID int) {
	t.Helper()
	if workspace == "" || originalPID <= 0 || originalPID == copied.Supervisor.Owner.PID {
		t.Fatal("the ordinary peer probe requires its exact workspace and retained original process")
	}
	requireOtherProxyCallerRefused(t, ctx, copied, workspace, originalPID)
}

func requireOtherProxyCallerRefused(t *testing.T, ctx context.Context, copied api.ProjectProxyLaunchV1, workspace string, originalPID int) {
	t.Helper()
	if _, nested := os.LookupEnv(otherProjectProxyLocatorEnv); nested {
		t.Fatal("a project proxy probe child cannot create another probe")
	}
	state := copied.Supervisor.StateDir
	physical, physicalErr := api.ResolveProjectOriginDirectory(state)
	rel, relErr := filepath.Rel(os.TempDir(), state)
	if !copied.Valid() || copied.Supervisor.Owner.PID != os.Getpid() || physicalErr != nil || !strings.EqualFold(state, physical) ||
		relErr != nil || rel == "." || !filepath.IsLocal(rel) || os.Getenv("MCPHUB_STATE_DIR_OVERRIDE") != state ||
		!strings.HasPrefix(api.SupervisorIPCAddress(state), projectProxyTestPipePrefix) {
		t.Fatal("the copied selector is outside the original private Supervisor fixture")
	}
	nonce := os.Getenv(cliProjectProxyChildEnv)
	marker, err := api.ReadStateFileInodeAnchored(filepath.Join(state, cliProjectProxyMarker))
	if err != nil || nonce == "" || string(marker) != nonce {
		t.Fatal("the private project proxy fixture marker does not match")
	}
	raw, err := api.EncodeProjectProxyLaunch(copied)
	if err != nil {
		t.Fatal("could not encode the copied fixture selector")
	}
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) || !samePath(exe, copied.Supervisor.Peer.ImagePath) {
		t.Fatal("the sibling must use the original fixture test image")
	}
	dir, err := os.MkdirTemp(state, "proxy-other-peer-")
	if err != nil {
		t.Fatal("could not create the private sibling directory")
	}
	if err := apitest.HardenedDirForTestMain(dir); err != nil {
		t.Fatal("could not harden the private sibling directory")
	}
	cmd := exec.Command(exe, otherProjectProxyRunArg, otherProjectProxyTimeoutArg)
	cmd.Dir = dir
	locator := raw
	// Compose a private environment. The ordinary probe receives only the
	// exact selector explicitly copied for this request.
	cmd.Env = []string{
		"TEMP=" + dir, "TMP=" + dir, "PATH=" + dir,
		"USERPROFILE=" + dir, "HOME=" + dir, "LOCALAPPDATA=" + dir, "APPDATA=" + dir,
	}
	if workspace != "" {
		physical, ok := otherProxyFixtureDirectory(state, workspace)
		if !ok || !strings.EqualFold(workspace, physical) {
			t.Fatal("the copied ordinary launch must use the original private workspace")
		}
		cmd.Dir = workspace
		locator = otherOrdinaryLSPProbe
		cmd.Env = append(cmd.Env, ordinaryLSPRuntimeCreatorEnv+"="+raw)
	}
	cmd.Env = append(cmd.Env, otherProjectProxyLocatorEnv+"="+locator, otherProjectProxyMarkerEnv+"="+nonce)
	for _, key := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR"} {
		if value := os.Getenv(key); value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	process.NoConsole(cmd)
	job, err := process.NewKillOnCloseJob()
	if err != nil {
		t.Fatal("could not create the sibling's private Job")
	}
	var creator *process.ProvisionalProcess
	settled := false
	var waiterDone <-chan struct{}
	defer func() {
		if settled {
			return
		}
		if creator == nil {
			if err := job.Close(); err != nil {
				t.Error("could not close the sibling's unused Job")
			}
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
		defer cancel()
		result, err := creator.TerminateCreatorAndWait(cleanupCtx)
		if err != nil || result == nil || result.Closure() == nil {
			t.Error("could not settle the original sibling creator")
		}
		if waiterDone != nil {
			select {
			case <-waiterDone:
			case <-cleanupCtx.Done():
				t.Error("original sibling waiter did not finish")
			}
		}
	}()
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	creator, err = process.StartProvisionalWithJobContext(runCtx, job, cmd, func(original *process.ProvisionalProcess) error {
		creator = original
		return nil
	})
	if err != nil || creator == nil || cmd.Process == nil || cmd.Process.Pid == copied.Supervisor.Owner.PID || cmd.Process.Pid == originalPID {
		t.Fatal("could not start one distinct retained sibling")
	}
	type childWait struct {
		root process.CreatorRootExitSnapshot
		err  error
	}
	waited, done := make(chan childWait, 1), make(chan struct{})
	waiterDone = done
	go func() {
		defer close(done)
		root, err := creator.WaitCreatorRoot()
		waited <- childWait{root, err}
	}()
	var exit childWait
	select {
	case exit = <-waited:
		<-done
	case <-runCtx.Done():
		t.Fatal("sibling did not exit within its bounded test lifetime")
	}
	closure, err := creator.CompleteCreatorAfterExit(runCtx, true)
	if err != nil || closure == nil || closure.Closure() == nil {
		t.Fatal("sibling did not prove original Job closure")
	}
	settled = true
	if exit.err != nil || !exit.root.Known || exit.root.ExitCode != 0 {
		t.Fatal("sibling failed its copied-selector refusal check")
	}
	receipt, err := api.ReadStateFileInodeAnchored(filepath.Join(dir, otherProjectProxyReceipt))
	if err != nil || string(receipt) != otherProjectProxyProof {
		t.Fatal("sibling exited without the selected test's refusal proof")
	}
}

func otherProxyFixtureDirectory(state, path string) (string, bool) {
	physical, err := api.ResolveProjectOriginDirectory(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(state, physical)
	return physical, err == nil && rel != "." && filepath.IsLocal(rel)
}

func TestOtherProjectProxyCallerFixture(t *testing.T) {
	raw, supplied := os.LookupEnv(otherProjectProxyLocatorEnv)
	if !supplied {
		t.Skip("only the original proxy fixture starts this sibling")
	}
	if len(os.Args) != 3 || os.Args[1] != otherProjectProxyRunArg || os.Args[2] != otherProjectProxyTimeoutArg {
		t.Fatal("sibling fixture requires the exact bounded test selector")
	}
	for _, key := range []string{cliProjectProxyChildEnv, api.ProjectProxyLaunchEnv, routeAggregateFixtureChild, routeAggregateLaunchEnv} {
		if _, present := os.LookupEnv(key); present {
			t.Fatal("sibling inherited another child dispatch sentinel")
		}
	}
	ordinary := raw == otherOrdinaryLSPProbe
	var copied api.ProjectProxyLaunchV1
	if ordinary {
		loaded, err := takeOrdinaryLSPRuntimeLaunch()
		if err != nil || loaded == nil {
			t.Fatal("ordinary sibling did not load the original copied selector")
		}
		copied = *loaded
	} else {
		var err error
		copied, err = api.DecodeProjectProxyLaunch(raw)
		if err != nil {
			t.Fatal("automatic sibling did not load the original copied selector")
		}
	}
	assertOrdinaryLSPRuntimeHintAbsent(t, (&exec.Cmd{}).Environ())
	if os.Getpid() == copied.Supervisor.Owner.PID {
		t.Fatal("sibling requires a distinct process and the copied fixture selector")
	}
	state := copied.Supervisor.StateDir
	physical, physicalErr := api.ResolveProjectOriginDirectory(state)
	dir, dirErr := os.Getwd()
	working, workingOK := otherProxyFixtureDirectory(state, dir)
	disposable, disposableOK := otherProxyFixtureDirectory(state, os.TempDir())
	if physicalErr != nil || !strings.EqualFold(state, physical) || dirErr != nil || !workingOK || !disposableOK ||
		strings.EqualFold(disposable, working) == ordinary {
		t.Fatal("sibling fixture state and disposable working directory are not isolated")
	}
	nonce := os.Getenv(otherProjectProxyMarkerEnv)
	marker, err := api.ReadStateFileInodeAnchored(filepath.Join(state, cliProjectProxyMarker))
	if err != nil || nonce == "" || string(marker) != nonce {
		t.Fatal("sibling could not confirm the private Supervisor fixture marker")
	}
	if err := os.Unsetenv(otherProjectProxyLocatorEnv); err != nil {
		t.Fatal("could not discard the copied fixture selector")
	}
	if err := os.Unsetenv(otherProjectProxyMarkerEnv); err != nil {
		t.Fatal("could not discard the fixture marker value")
	}
	// TestMain has its own sandbox. Select the parent's proven private pipe
	// only for this exchange, after all fixture guards have passed.
	t.Setenv("MCPHUB_STATE_DIR_OVERRIDE", state)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	if !strings.HasPrefix(api.SupervisorIPCAddress(state), projectProxyTestPipePrefix) {
		t.Fatal("sibling did not resolve an isolated Supervisor pipe")
	}
	ctx, cancel := context.WithTimeout(t.Context(), api.SupervisorAggregateStatusTimeout)
	defer cancel()
	if ordinary {
		proof, err := api.ConfirmOrdinaryLSPProxyLaunch(ctx, copied)
		if err == nil || ctx.Err() != nil || !api.IsRouteAggregatePeerClosed(err) ||
			!strings.HasPrefix(err.Error(), otherProxyAckReadError) || proof != (api.OrdinaryLSPProxyProofV1{}) {
			t.Fatal("ordinary sibling did not receive the private pipe's creator proof refusal")
		}
	} else {
		bindCalled := false
		err := api.BootstrapProjectProxy(ctx, copied, func(api.ProjectProxyBootstrapV1) error {
			bindCalled = true
			return errors.New("the sibling must never receive bind authority")
		})
		// The automatic handoff writes a request before reading this reply.
		if err == nil || ctx.Err() != nil || bindCalled || !api.IsRouteAggregatePeerClosed(err) ||
			!strings.HasPrefix(err.Error(), otherProxyAckReadError) {
			t.Fatal("sibling did not receive the private pipe's bootstrap refusal")
		}
	}
	receipt := filepath.Join(disposable, otherProjectProxyReceipt)
	if _, err := os.Lstat(receipt); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the sibling refusal marker is already present or unreadable")
	}
	if err := api.WriteStateFileBytesAtomic(receipt, []byte(otherProjectProxyProof)); err != nil {
		t.Fatal("could not publish the sibling refusal proof")
	}
}
