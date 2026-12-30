package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
)

type installAttemptCLIReadiness struct{}

func (installAttemptCLIReadiness) Await(context.Context, api.ReceivingReadinessRequestV1) (api.CommandSettlementV1, error) {
	return api.CommandSettlementV1{CommitState: "settled", Snapshot: api.ReadinessSnapshotV1{Settled: true}}, nil
}

func TestInstallAttemptCLIReadsAndAcknowledgesOriginalReceiptHeadlessly(t *testing.T) {
	adoptTestHome(t)
	fixture := installAdoptTestFixture(t)
	t.Cleanup(api.SetDaemonStateRootForTest(apitest.ShortHardenedTempDir(t)))
	t.Cleanup(api.SetFrozenStdioBridgeAdmissionForTest(func(context.Context, []api.FrozenStdioBridgeAdmissionRequest) error { return nil }))
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", cliAdoptDefaultManifestDir(t))

	testExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.SetTestCanonicalMcphubPath(testExecutable))
	const name = "install-attempt-cli"
	const key = "23fe6fb35e61495bb6a866604cc754de"
	a := api.NewAPI()
	ctx := context.Background()
	revision, err := a.ManifestCreateWithHash(name,
		fmt.Sprintf("name: %s\nkind: global\ntransport: stdio-bridge\ncommand: %q\ndaemons:\n  - name: default\n    port: 23279\n", name, testExecutable))
	if err != nil {
		t.Fatalf("create synthetic manifest: %v", err)
	}

	run := func(stdin string, args ...string) (string, string, error) {
		t.Helper()
		command := newInstallCmdReal()
		command.SilenceErrors = true
		command.SilenceUsage = true
		var stdout, stderr bytes.Buffer
		command.SetOut(&stdout)
		command.SetErr(&stderr)
		command.SetIn(strings.NewReader(stdin))
		command.SetArgs(args)
		err := command.ExecuteContext(ctx)
		return stdout.String(), stderr.String(), err
	}
	read := func() api.InstallAttemptState {
		t.Helper()
		stdout, stderr, err := run("", "attempt", "status", "--server", name)
		var state api.InstallAttemptState
		if err != nil || stderr != "" || strings.Contains(stdout, "token") || json.Unmarshal([]byte(stdout), &state) != nil {
			t.Fatalf("status failed or exposed an unsafe field: %v", err)
		}
		return state
	}
	initial := read()
	if initial.Status != api.InstallAttemptFree || initial.Generation != api.InstallAttemptInitialGeneration {
		t.Fatalf("unexpected initial state: %+v", initial)
	}

	// Use the real attempt owner, with the ordinary synthetic fixture for
	// autostart and readiness, so this test needs no GUI or running supervisor.
	coordinator := api.NewCommandCoordinator(a)
	coordinator.Receiver = installAttemptCLIReadiness{}
	_, state, receipt, err := coordinator.InstallWithAttempt(ctx, api.InstallOpts{
		Server: name, ExpectedManifestHash: revision, Writer: io.Discard,
	}, &api.InstallAttemptRequest{Generation: initial.Generation, Key: key})
	if err != nil || receipt == nil || receipt.Token == "" || fixture.startOwnerCalls != 1 {
		t.Fatalf("synthetic producer did not verify exactly one install: %v", err)
	}
	if read() != state {
		t.Fatal("headless read did not retrieve the verified producer state")
	}

	wrong := *receipt
	wrong.Result = api.InstallAttemptResultUnknown
	wrongJSON, _ := json.Marshal(wrong)
	out, errOut, err := run(string(wrongJSON), "attempt", "ack", "--server", name)
	if !errors.Is(err, api.ErrInstallAttemptStale) || strings.Contains(out+errOut+err.Error(), receipt.Token) || read() != state {
		t.Fatal("stale acknowledgment changed state or exposed a receipt")
	}
	receiptJSON, _ := json.Marshal(receipt)
	out, errOut, err = run(string(receiptJSON), "attempt", "ack", "--server", name)
	expected := state
	expected.Status, expected.Reviewable = api.InstallAttemptFree, false
	var acknowledged api.InstallAttemptState
	if err != nil || errOut != "" || strings.Contains(out, "token") || json.Unmarshal([]byte(out), &acknowledged) != nil ||
		acknowledged != expected || read() != expected || fixture.startOwnerCalls != 1 {
		t.Fatal("headless ACK did not release the exact attempt without a second effect")
	}
}

func TestInstallAttemptCLIPreservesVerifiedReadinessOnFinishError(t *testing.T) {
	settlement := api.CommandSettlementV1{
		CommitState: "settled",
		Snapshot:    api.ReadinessSnapshotV1{Settled: true},
	}
	const private = "synthetic owner diagnostic"
	failure := errors.Join(api.ErrAppliedLockReleaseUnconfirmed, errors.New(private))
	original := &api.InstallAttemptReceipt{Token: private}
	for _, direct := range []*api.InstallAttemptReceipt{nil, original} {
		receipt, err := cliInstallAttemptReceipt(settlement, direct, failure)
		if receipt != nil || err == nil || !strings.Contains(err.Error(), "Installation and readiness were verified") ||
			!strings.Contains(err.Error(), "could not be finalized") || strings.Contains(err.Error(), private) {
			t.Fatal("verified readiness with failed finalization lost its distinction or exposed a receipt")
		}
	}
	if receipt, err := cliInstallAttemptReceipt(settlement, original, nil); err != nil || receipt != original {
		t.Fatal("verified original success did not retain its receipt")
	}
}

func TestInstallAttemptCLIRequiresExplicitJSONBeforeMutation(t *testing.T) {
	command := newInstallCmdReal()
	command.SilenceErrors = true
	command.SilenceUsage = true
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--server", "attempt", "--attempt-generation", "0",
		"--attempt-key", strings.Repeat("a", 32), "--expected-hash", strings.Repeat("b", 64)})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "requires --json") || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatal("keyed CLI without explicit structured output crossed the command gate")
	}
}
