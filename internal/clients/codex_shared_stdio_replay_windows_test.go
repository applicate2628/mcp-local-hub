//go:build windows

package clients

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

type configuredReplayFixtureRunner struct {
	*configuredFixtureReadRunner
	mutationActive bool
}

func (r *configuredReplayFixtureRunner) RunMutationContext(ctx context.Context, fn func() error) (ProjectConfigLockExecution, error) {
	if err := ctx.Err(); err != nil {
		return ProjectConfigLockExecution{PrimaryError: err}, err
	}
	r.mutationActive = true
	defer func() { r.mutationActive = false }()
	err := fn()
	released := true
	return ProjectConfigLockExecution{BodyEntered: true, ReleaseDefined: true, ReleaseSucceeded: &released, PrimaryError: err}, err
}

func TestCodexSharedStdioReplayChecksRetainedProjectArgs(t *testing.T) {
	target := MCPEntry{Name: "graphify", RelayExePath: "mcphub", RelayURL: "http://127.0.0.1:1/mcp"}
	relayArgs := fmt.Sprintf(`["relay", "--url", %q]`, target.RelayURL)

	for _, tc := range []struct {
		name, args   string
		incompatible bool
	}{
		{name: "explicit-empty", args: "[]", incompatible: true},
		{name: "exact", args: relayArgs},
		{name: "inherits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, readIO, readRunner, globalPath, _ := configuredSourceFixture(t)
			runner := &configuredReplayFixtureRunner{configuredFixtureReadRunner: readRunner}
			project.codexProjectRunner = runner
			projectPath := project.Client.ConfigPath()
			projectBytes := []byte("[mcp_servers.graphify]\nenabled = false\n")
			if tc.args != "" {
				projectBytes = append(projectBytes, "args = "+tc.args+"\n"...)
			}
			if err := os.WriteFile(projectPath, projectBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(globalPath)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()

			// Use the existing source owner with synthetic native getter output.
			native := configuredStdioFixture
			baseRun := readIO.run
			readIO.run = func(ctx context.Context, invocation process.StrictRunInvocation) (process.StrictRunResult, error) {
				result, err := baseRun(ctx, invocation)
				result.Stdout.Prefix = []byte(native)
				result.Stdout.Bytes = len(result.Stdout.Prefix)
				return result, err
			}
			if tc.args != "" {
				native = strings.Replace(native, `"args":[]`, `"args":`+tc.args, 1)
			}
			source, err := project.readConfiguredProjectProfile(ctx, target.Name, readIO)
			if err != nil {
				t.Fatal(err)
			}
			launch, err := source.ConfiguredStdioLaunch()
			if err != nil {
				t.Fatal(err)
			}
			previewErr := source.ValidateSharedStdioContributors(launch, target)
			if tc.incompatible && !errors.Is(previewErr, errCodexSharedStdioProjectArgsIncompatible) || !tc.incompatible && previewErr != nil {
				t.Fatalf("preview error = %v, incompatible = %t", previewErr, tc.incompatible)
			}

			// Populate valid replay data independently of the preview so a direct
			// caller still has to pass the writer's own compatibility check.
			row, err := source.SharedStdioSourceEvidence()
			if err != nil {
				t.Fatal(err)
			}
			location, err := source.SharedStdioGlobalLocationEvidence()
			if err != nil {
				t.Fatal(err)
			}
			before, applied, err := PrepareCodexSharedStdioTransportTokens(original, target.Name, target)
			if err != nil {
				t.Fatal(err)
			}
			digest := codexAttachmentSHA(original)
			evidence := CodexSharedStdioReplayEvidenceV1{
				Schema: CodexSharedStdioReplaySchemaV1, TargetSHA256: digest,
				OriginalGlobal: original, OriginalGlobalSHA256: digest,
				BeforeToken: before, AppliedToken: applied, GlobalLocation: location,
				Sources: []CodexSharedStdioSourceEvidenceV1{row},
			}
			liveGlobal := original
			scopeCalls, publishCalls := 0, 0
			scope := func(apply func(*ConfigWriteSnapshot, func(ConfigWriteRequest) error) (CodexSharedStdioMutationResult, error)) (result CodexSharedStdioMutationResult, retErr error) {
				scopeCalls++
				if !runner.mutationActive {
					t.Error("writer scope entered without the project lock")
				}
				capture, err := CaptureStateFileWriteSnapshotObserved(ctx, location.ReferentPath, int64(len(liveGlobal)), codexAttachmentSHA(liveGlobal))
				if err != nil {
					return result, err
				}
				defer func() {
					_, closeErr := capture.CloseObserved()
					retErr = errors.Join(retErr, closeErr)
				}()
				snapshot := capture.Snapshot()
				return apply(snapshot, func(req ConfigWriteRequest) error {
					publishCalls++
					if req.Path != location.ReferentPath || req.Context != ctx || req.ExpectedSnapshot != snapshot {
						return errors.New("writer lost its captured target")
					}
					return os.WriteFile(req.Path, req.Contents, 0o600)
				})
			}
			capability := newLockingClient(&codexCLI{path: globalPath}).(CodexTransportClient)
			got, err := capability.RelocateSharedStdioEntry(ctx, CodexSharedStdioRelocation{
				SourceEntryName: target.Name, TargetEntryName: target.Name, Target: target,
				Evidence: evidence, CurrentSources: []*CodexConfiguredProjectProfile{source},
			}, scope)
			read := func(path string) []byte {
				t.Helper()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			if tc.incompatible {
				var refusal *codexSharedStdioLockFailure
				if !errors.As(err, &refusal) || !errors.Is(err, errCodexSharedStdioProjectArgsIncompatible) ||
					got != (CodexSharedStdioMutationResult{}) || scopeCalls != 0 || publishCalls != 0 ||
					!bytes.Equal(read(globalPath), original) || !bytes.Equal(read(projectPath), projectBytes) {
					t.Fatalf("incompatible forward reached writer: result=%+v err=%v cause=%v scope=%d publish=%d", got, err, errors.Unwrap(err), scopeCalls, publishCalls)
				}
				if !refusal.global.bodyEntered || !refusal.global.releaseDefined || !refusal.global.releaseConfirmed ||
					len(refusal.projects) != 1 || !refusal.projects[0].BodyEntered || !refusal.projects[0].ReleaseDefined ||
					refusal.projects[0].ReleaseSucceeded == nil || !*refusal.projects[0].ReleaseSucceeded || runner.mutationActive {
					t.Fatal("prewrite refusal did not settle both lock scopes")
				}
			} else {
				if err != nil || got.State != CodexSharedStdioPublished || got.DesiredToken != CodexSharedStdioApplied ||
					scopeCalls != 1 || publishCalls != 1 {
					t.Fatalf("compatible forward: result=%+v err=%v cause=%v scope=%d publish=%d", got, err, errors.Unwrap(err), scopeCalls, publishCalls)
				}
			}

			expectedApplied, changed, err := replaceCodexSharedStdioFrozenToken(original, target.Name, evidence, CodexSharedStdioApplied)
			if err != nil || !changed {
				t.Fatalf("test fixture cannot render applied token: %v", err)
			}
			if tc.incompatible {
				// Simulate the on-disk state left by an earlier permissive writer.
				if err := os.WriteFile(globalPath, expectedApplied, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			liveGlobal = read(globalPath)
			if !bytes.Equal(liveGlobal, expectedApplied) || !bytes.Equal(read(projectPath), projectBytes) {
				t.Fatal("applied global or retained project bytes differ from their expected contents")
			}
			native = strings.Replace(native, `"command":"synthetic-reader"`, `"command":"mcphub"`, 1)
			if tc.args == "" {
				native = strings.Replace(native, `"args":[]`, `"args":`+relayArgs, 1)
			}
			current, err := project.readConfiguredProjectProfile(ctx, target.Name, readIO)
			if err != nil {
				t.Fatal(err)
			}
			scopeCalls, publishCalls = 0, 0
			got, err = capability.RestoreSharedStdioEntryFromProvenance(ctx, CodexSharedStdioInverseRelocation{
				SourceEntryName: target.Name, TargetEntryName: target.Name, Target: target,
				Evidence: evidence, CurrentSources: []*CodexConfiguredProjectProfile{current},
			}, scope)
			if err != nil || got.State != CodexSharedStdioPublished || got.DesiredToken != CodexSharedStdioBefore ||
				scopeCalls != 1 || publishCalls != 1 || !bytes.Equal(read(globalPath), original) ||
				!bytes.Equal(read(projectPath), projectBytes) {
				t.Fatalf("inverse did not restore original bytes: result=%+v err=%v cause=%v scope=%d publish=%d", got, err, errors.Unwrap(err), scopeCalls, publishCalls)
			}
		})
	}
}

func TestCodexSharedStdioChecksRetainedProjectCommand(t *testing.T) {
	target := MCPEntry{Name: "graphify", RelayExePath: "mcphub", RelayURL: "http://127.0.0.1:1/mcp"}
	for _, tc := range []struct {
		name    string
		fields  map[string]any
		wantErr error
	}{
		{name: "absent"},
		{name: "exact", fields: map[string]any{"command": "mcphub"}},
		{name: "different", fields: map[string]any{"command": "other"}, wantErr: errCodexSharedStdioProjectCommandIncompatible},
		{name: "empty", fields: map[string]any{"command": ""}, wantErr: errCodexSharedStdioProjectCommandIncompatible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateCodexSharedStdioProjectTransport(tc.fields, target); !errors.Is(err, tc.wantErr) {
				t.Fatalf("retained command compatibility = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
