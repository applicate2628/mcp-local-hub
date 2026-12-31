package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
)

func TestRegisterSupervisedDescriptorReleaseSettlementMatrix(t *testing.T) {
	for _, tc := range []struct {
		name        string
		upsertErr   func(error) error
		wantForward bool
		wantUndo    int
		wantPost    int
	}{
		{name: "clean", wantPost: 3},
		{name: "ordinary-pre-apply", upsertErr: func(cause error) error { return cause }, wantUndo: 1},
		{name: "applied-release", upsertErr: func(cause error) error {
			return markAppliedLockReleaseUnconfirmed(errors.Join(ErrLockReleaseUnconfirmed, cause))
		}, wantForward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			canonical := mustCanonical(t, t.TempDir())
			wsKey := WorkspaceKey(canonical)
			manifest := nineLanguageManifest()
			manifest.ClientBindings = nil
			descriptorPresent := false
			undoCalls := 0
			postCalls := 0
			cause := errors.New("injected descriptor upsert failure")
			deps := supervisorPostWriteDeps{
				upsertIntent: func(WorkspaceEntry, string) (compensation, error) {
					descriptorPresent = true
					undo := func() error {
						undoCalls++
						descriptorPresent = false
						return nil
					}
					if tc.upsertErr != nil {
						return undo, tc.upsertErr(cause)
					}
					return undo, nil
				},
				writeRunningIntent: func(string, stopIntentCompensationSink) (string, error) {
					postCalls++
					return "descriptor-matrix-task", nil
				},
				reconcile: func(context.Context, bool) (ReconcileResponse, error) {
					postCalls++
					return ReconcileResponse{}, nil
				},
				readiness: func(int, time.Duration) error {
					postCalls++
					return nil
				},
			}
			tx := newRegistrationTransaction()
			result, err := mustNewAPI(t).registerOneLanguageSupervised(
				manifest, manifest.Languages[2], canonical, wsKey, "go",
				RegisterOpts{SupervisedProxy: true, supervisorPostWriteDeps: deps, Writer: io.Discard},
				NewRegistry(h.regPath), h.fakeSch, testClientFactory(), manifest.ClientBindings, io.Discard, tx,
			)
			var forward *RegisterForwardCommittedError
			if got := errors.As(err, &forward); got != tc.wantForward {
				t.Fatalf("forward=%t err=%v, want %t", got, err, tc.wantForward)
			}
			if tc.wantForward {
				if !errors.Is(err, cause) || forward.Target != "supervisor-intent" || forward.Operation != "descriptor-release" {
					t.Fatalf("forward=%#v err=%v", forward, err)
				}
				if result.Entry.WorkspaceKey != wsKey {
					t.Fatalf("committed result=%+v, want workspace %s", result.Entry, wsKey)
				}
				if outcome := tx.CommitForward(); outcome.State != registrationTransactionCommitted {
					t.Fatalf("CommitForward=%+v", outcome)
				}
			} else if err != nil {
				if outcome := tx.Fail(err); outcome.State != registrationTransactionRolledBack {
					t.Fatalf("rollback=%+v", outcome)
				}
			} else if outcome := tx.Commit(); !outcome.Committed() {
				t.Fatalf("commit=%+v", outcome)
			}
			if descriptorPresent != (tc.wantUndo == 0) {
				t.Fatalf("descriptor present=%t, want %t", descriptorPresent, tc.wantUndo == 0)
			}
			if undoCalls != tc.wantUndo || postCalls != tc.wantPost {
				t.Fatalf("undo/post=%d/%d, want %d/%d", undoCalls, postCalls, tc.wantUndo, tc.wantPost)
			}
		})
	}
}

func TestLSPSupervisorIntentUpsertRollbackRemovesOnlyItsDescriptor(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entryA := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	entryB := WorkspaceEntry{WorkspaceKey: "bbb22222", WorkspacePath: "D:/repo/b", Language: "go", Port: 9202}

	restoreA, err := NewAPI().upsertLSPSupervisorIntent(entryA, "mcphub.exe")
	if err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryB, "mcphub.exe"); err != nil {
		t.Fatalf("upsert B: %v", err)
	}

	restoreA()

	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(LSPIntentTaskNameForWorkspaceLanguage(entryA.WorkspaceKey, entryA.Language)); row != nil {
		t.Fatalf("rollback for A left A descriptor behind: %+v", row)
	}
	if row := intent.FindSupervisorDaemonByTaskName(LSPIntentTaskNameForWorkspaceLanguage(entryB.WorkspaceKey, entryB.Language)); row == nil {
		t.Fatalf("rollback for A clobbered concurrent B descriptor; rows=%+v", intent.Daemons)
	}
}

func TestLSPSupervisorIntentUpsertRollbackRestoresPriorDescriptorOnReplace(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	prior := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	replacement := prior
	replacement.Port = 9301

	if _, err := NewAPI().upsertLSPSupervisorIntent(prior, "old-mcphub.exe"); err != nil {
		t.Fatalf("upsert prior: %v", err)
	}
	restoreReplacement, err := NewAPI().upsertLSPSupervisorIntent(replacement, "new-mcphub.exe")
	if err != nil {
		t.Fatalf("upsert replacement: %v", err)
	}

	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	taskName := LSPIntentTaskNameForWorkspaceLanguage(prior.WorkspaceKey, prior.Language)
	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent before rollback: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskName); row == nil || row.Port != replacement.Port {
		t.Fatalf("replacement precondition row = %+v, want port %d", row, replacement.Port)
	}

	restoreReplacement()

	intent, err = ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after rollback: %v", err)
	}
	row := intent.FindSupervisorDaemonByTaskName(taskName)
	if row == nil {
		t.Fatalf("replace rollback deleted prior descriptor %s", taskName)
	}
	if row.Port != prior.Port || row.Command != "old-mcphub.exe" {
		t.Fatalf("replace rollback row = %+v, want prior port %d and old command", row, prior.Port)
	}
}

func TestLSPSupervisorIntentRemoveRollbackPreservesConcurrentDescriptors(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entryA := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	entryB := WorkspaceEntry{WorkspaceKey: "bbb22222", WorkspacePath: "D:/repo/b", Language: "go", Port: 9202}
	entryC := WorkspaceEntry{WorkspaceKey: "ccc33333", WorkspacePath: "D:/repo/c", Language: "rust", Port: 9203}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryA, "mcphub.exe"); err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryB, "mcphub.exe"); err != nil {
		t.Fatalf("upsert B: %v", err)
	}

	restoreA, removed, err := NewAPI().removeSupervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(entryA.WorkspaceKey, entryA.Language), entryA.WorkspacePath, entryA.Language, entryA.Port)
	if err != nil {
		t.Fatalf("remove A: %v", err)
	}
	if !removed {
		t.Fatal("remove A reported removed=false")
	}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryC, "mcphub.exe"); err != nil {
		t.Fatalf("upsert concurrent C: %v", err)
	}

	restoreA()

	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent: %v", err)
	}
	for _, entry := range []WorkspaceEntry{entryA, entryB, entryC} {
		taskName := LSPIntentTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
		if row := intent.FindSupervisorDaemonByTaskName(taskName); row == nil {
			t.Fatalf("intent missing %s after remove rollback; rows=%+v", taskName, intent.Daemons)
		}
	}
}

func TestLSPSupervisorIntentRemoveRollbackRestoresStopAndPreservesSiblingWatermark(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entryA := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	entryB := WorkspaceEntry{WorkspaceKey: "bbb22222", WorkspacePath: "D:/repo/b", Language: "go", Port: 9202}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryA, "mcphub.exe"); err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	if _, err := NewAPI().upsertLSPSupervisorIntent(entryB, "mcphub.exe"); err != nil {
		t.Fatalf("upsert B: %v", err)
	}

	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	taskA := LSPIntentTaskNameForWorkspaceLanguage(entryA.WorkspaceKey, entryA.Language)
	taskB := LSPIntentTaskNameForWorkspaceLanguage(entryB.WorkspaceKey, entryB.Language)
	now := time.Unix(1700000000, 0).UTC()
	stopA := DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: now}
	stopB := DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserDisabled, UpdatedAt: now.Add(time.Minute)}
	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent before seed: %v", err)
	}
	intent.Stops = map[string]DaemonIntent{taskA: stopA}
	intent.LegacyStopWatermarks = map[string]DaemonIntent{taskB: stopB}
	if err := WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatalf("seed stop artifacts: %v", err)
	}

	restoreA, removed, err := NewAPI().removeSupervisorIntentDescriptorForTask(LSPIntentTaskNameForWorkspaceLanguage(entryA.WorkspaceKey, entryA.Language), entryA.WorkspacePath, entryA.Language, entryA.Port)
	if err != nil {
		t.Fatalf("remove A: %v", err)
	}
	if !removed {
		t.Fatal("remove A reported removed=false")
	}
	intent, err = ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after remove: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskA); row != nil {
		t.Fatalf("remove left A descriptor behind: %+v", row)
	}
	if _, ok := intent.Stops[taskA]; ok {
		t.Fatalf("remove left A stop behind: %+v", intent.Stops)
	}
	if _, ok := intent.LegacyStopWatermarks[taskA]; ok {
		t.Fatalf("remove left A legacy-stop watermark behind: %+v", intent.LegacyStopWatermarks)
	}
	assertDaemonIntentEqual(t, intent.LegacyStopWatermarks[taskB], stopB)

	restoreA()

	intent, err = ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after rollback: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskA); row == nil {
		t.Fatalf("rollback did not restore A descriptor; rows=%+v", intent.Daemons)
	}
	assertDaemonIntentEqual(t, intent.Stops[taskA], stopA)
	if _, ok := intent.LegacyStopWatermarks[taskA]; ok {
		t.Fatalf("rollback restored redundant A watermark beside present stop: %+v", intent.LegacyStopWatermarks)
	}
	assertDaemonIntentEqual(t, intent.LegacyStopWatermarks[taskB], stopB)
}

func TestLSPSupervisorIntentUpsertRollbackRestoresPreExistingStop(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entry := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	taskName := LSPIntentTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
	stop := DaemonIntent{
		Desired:   IntentDesiredStopped,
		Reason:    IntentReasonUserStop,
		UpdatedAt: time.Unix(1700000000, 0).UTC(),
	}
	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{
		Version: 1,
		Stops:   map[string]DaemonIntent{taskName: stop},
	}); err != nil {
		t.Fatalf("seed supervisor-intent: %v", err)
	}

	restore, err := NewAPI().upsertLSPSupervisorIntent(entry, "mcphub.exe")
	if err != nil {
		t.Fatalf("upsert descriptor: %v", err)
	}
	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after upsert: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskName); row == nil {
		t.Fatalf("descriptor precondition not met after upsert; rows=%+v", intent.Daemons)
	}

	restore()

	intent, err = ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after rollback: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskName); row != nil {
		t.Fatalf("upsert rollback left descriptor behind: %+v", row)
	}
	assertDaemonIntentEqual(t, intent.Stops[taskName], stop)
	if _, ok := intent.LegacyStopWatermarks[taskName]; ok {
		t.Fatalf("upsert rollback restored redundant watermark beside present stop: %+v", intent.LegacyStopWatermarks)
	}
}

func TestLSPSupervisorIntentUpsertRollbackRestoresWatermarkOnlyPriorArtifact(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entry := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	taskName := LSPIntentTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
	watermark := DaemonIntent{
		Desired:   IntentDesiredStopped,
		Reason:    IntentReasonUserStop,
		UpdatedAt: time.Unix(1700000000, 0).UTC(),
	}
	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{
		Version:              1,
		LegacyStopWatermarks: map[string]DaemonIntent{taskName: watermark},
	}); err != nil {
		t.Fatalf("seed supervisor-intent watermark: %v", err)
	}

	restore, err := NewAPI().upsertLSPSupervisorIntent(entry, "mcphub.exe")
	if err != nil {
		t.Fatalf("upsert descriptor: %v", err)
	}
	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatalf("simulate descriptor and watermark removed before rollback: %v", err)
	}

	restore()

	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after rollback: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskName); row != nil {
		t.Fatalf("upsert rollback left descriptor behind: %+v", row)
	}
	if _, ok := intent.Stops[taskName]; ok {
		t.Fatalf("watermark-only rollback restored a stop: %+v", intent.Stops)
	}
	assertDaemonIntentEqual(t, intent.LegacyStopWatermarks[taskName], watermark)
}

func TestLSPSupervisorIntentUpsertRollbackSkipsWatermarkRestoreWhenConcurrentStopExists(t *testing.T) {
	restoreState := SetDaemonStateRootForTest(apitest.HardenedTempDir(t))
	defer restoreState()

	entry := WorkspaceEntry{WorkspaceKey: "aaa11111", WorkspacePath: "D:/repo/a", Language: "python", Port: 9201}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatalf("DefaultSupervisorIntentPath: %v", err)
	}
	taskName := LSPIntentTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
	now := time.Now().UTC().Add(-time.Minute)
	watermark := DaemonIntent{
		Desired:   IntentDesiredStopped,
		Reason:    IntentReasonUserStop,
		UpdatedAt: now,
	}
	freshStop := DaemonIntent{
		Desired:   IntentDesiredStopped,
		Reason:    IntentReasonUserDisabled,
		UpdatedAt: now.Add(time.Minute),
	}
	if err := WriteSupervisorIntent(intentPath, &SupervisorIntentFile{
		Version:              1,
		LegacyStopWatermarks: map[string]DaemonIntent{taskName: watermark},
	}); err != nil {
		t.Fatalf("seed supervisor-intent watermark: %v", err)
	}

	restore, err := NewAPI().upsertLSPSupervisorIntent(entry, "mcphub.exe")
	if err != nil {
		t.Fatalf("upsert descriptor: %v", err)
	}
	if err := NewAPI().WriteStopIntent(taskName, freshStop, "tester"); err != nil {
		t.Fatalf("concurrent WriteStopIntent: %v", err)
	}

	restore()

	intent, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatalf("ReadSupervisorIntent after rollback: %v", err)
	}
	if row := intent.FindSupervisorDaemonByTaskName(taskName); row != nil {
		t.Fatalf("upsert rollback left descriptor behind: %+v", row)
	}
	assertDaemonIntentEqual(t, intent.Stops[taskName], freshStop)
	if _, ok := intent.LegacyStopWatermarks[taskName]; ok {
		t.Fatalf("upsert rollback restored stale watermark beside concurrent stop: %+v", intent.LegacyStopWatermarks)
	}
}

func TestRegisterSupervisedBorrowsLiveListenerAndKeepsRegistration(t *testing.T) {
	for _, mode := range []string{"readiness-failure", "successful-client-update", "ambiguous-owner"} {
		t.Run(mode, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			for client := range h.fakeClients.exists {
				h.fakeClients.exists[client] = false
			}
			workspace := mustCanonical(t, t.TempDir())
			key, lang := WorkspaceKey(workspace), "go"
			task := LSPTaskNameForWorkspaceLanguage(key, lang)
			intentTask := LSPIntentTaskNameForWorkspaceLanguage(key, lang)
			intentPath, err := DefaultSupervisorIntentPath()
			if err != nil {
				t.Fatal(err)
			}
			manifest, api := nineLanguageManifest(), mustNewAPI(t)
			register := func(deps supervisorPostWriteDeps) (*RegisterReport, error) {
				return api.registerWithManifest(manifest, workspace, []string{lang}, RegisterOpts{
					SupervisedProxy: true, WeeklyRefreshExplicit: true, Writer: io.Discard, supervisorPostWriteDeps: deps,
				})
			}
			initial, err := register(supervisorPostWriteDeps{
				reconcile: func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil },
			})
			if err != nil || initial == nil || len(initial.Entries) != 1 || initial.Entries[0].LSPRegistrationID == "" {
				t.Fatalf("seed supervised registration: %v", err)
			}
			prior := initial.Entries[0]
			oldIntent, err := os.ReadFile(intentPath)
			if err != nil {
				t.Fatal(err)
			}
			intent, err := ReadSupervisorIntent(intentPath)
			if err != nil {
				t.Fatal(err)
			}
			descriptor := intent.FindSupervisorDaemonByTaskName(intentTask)
			if descriptor == nil {
				t.Fatal("seed registration did not publish its descriptor")
			}
			server, client := net.Pipe()
			defer client.Close()
			defer server.Close()
			assertEndpoint := func() {
				t.Helper()
				deadline := time.Now().Add(2 * time.Second)
				if err := client.SetReadDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				if err := server.SetWriteDeadline(deadline); err != nil {
					t.Fatal(err)
				}
				wrote := make(chan error, 1)
				go func() { _, err := server.Write([]byte("x")); wrote <- err }()
				var got [1]byte
				_, readErr := io.ReadFull(client, got[:])
				if writeErr := <-wrote; writeErr != nil || readErr != nil || got != [1]byte{'x'} {
					t.Fatalf("borrowed endpoint reply %q, read %v, write %v", got, readErr, writeErr)
				}
			}
			assertEndpoint()
			const pid = 8182
			oldPortProbe, oldStatus, oldOwner := stopPortPIDProbe, supervisorIPCStatusFn, installSupervisorRunningProbeFn
			defer func() {
				stopPortPIDProbe, supervisorIPCStatusFn, installSupervisorRunningProbeFn = oldPortProbe, oldStatus, oldOwner
			}()
			stopPortPIDProbe = func(port int) (int, bool, error) {
				if port != prior.Port {
					t.Fatalf("unexpected port probe: %d", port)
				}
				return pid, true, nil
			}
			supervisorIPCStatusFn = func(ctx context.Context) ([]DaemonStatus, error) {
				if _, bounded := ctx.Deadline(); !bounded {
					t.Fatal("supervisor status exchange has no deadline")
				}
				reportedPID := pid
				if mode == "ambiguous-owner" {
					reportedPID++
				}
				return []DaemonStatus{{
					TaskName: intentTask, Port: prior.Port, PID: reportedPID, Server: descriptor.Server, Daemon: descriptor.Daemon, State: "Running",
					CommandInternal: descriptor.Command, ArgsInternal: descriptor.Args, StartedAtInternal: "2026-01-02T03:04:05Z",
				}}, nil
			}
			installSupervisorRunningProbeFn = func(string) (bool, int, error) { return true, 8171, nil }
			var stopCalls int
			defer setSupervisorStopBatchHookForTest(func(context.Context, StopBatchCommandV1) (StopBatchResultV1, error) {
				stopCalls++
				server.Close()
				return StopBatchResultV1{}, errors.New("unexpected stop against the existing listener")
			})()
			h.fakeSch.tasks[task] = true
			h.fakeSch.xml[task] = []byte("prior task definition")
			priorDeletes, priorRestores, priorRuns := len(h.fakeSch.deleteNames), len(h.fakeSch.importNames), h.fakeSch.runCount
			h.fakeClients.exists["claude-code"] = true
			injected := errors.New("injected borrowed listener readiness failure")
			var readinessCalls int
			result, err := register(supervisorPostWriteDeps{
				upsertIntent: func(WorkspaceEntry, string) (compensation, error) {
					t.Fatal("borrowed registration rewrote the descriptor")
					return nil, nil
				},
				writeRunningIntent: func(string, stopIntentCompensationSink) (string, error) {
					t.Fatal("borrowed registration changed desired state")
					return "", nil
				},
				reconcile: func(context.Context, bool) (ReconcileResponse, error) {
					t.Fatal("borrowed registration requested reconcile")
					return ReconcileResponse{}, nil
				},
				readiness: func(port int, _ time.Duration) error {
					readinessCalls++
					if port != prior.Port {
						t.Fatalf("borrowed readiness used port %d", port)
					}
					assertEndpoint()
					if mode == "readiness-failure" {
						return injected
					}
					return nil
				},
			})
			reg := NewRegistry(h.regPath)
			if loadErr := reg.Load(); loadErr != nil {
				t.Fatal(loadErr)
			}
			current, present := reg.Get(key, lang)
			if !present || current.LSPRegistrationID != prior.LSPRegistrationID || current.ProjectSelector != prior.ProjectSelector || current.Port != prior.Port {
				t.Fatal("existing listener registration identity changed")
			}
			switch mode {
			case "readiness-failure":
				if !errors.Is(err, injected) || readinessCalls != 1 || h.fakeClients.addEntryCount != 1 || !registrationRegistryRowsMatch(current, prior) || len(h.fakeClients.entries["claude-code"]) != 0 {
					t.Fatalf("readiness failure did not restore the registration and client: %v", err)
				}
			case "successful-client-update":
				if err != nil || result == nil || len(result.Entries) != 1 || readinessCalls != 1 || current.ClientEntries["claude-code"] == "" || h.fakeClients.addEntryCount != 1 {
					t.Fatalf("borrowed listener did not retain its committed client: %v", err)
				}
			case "ambiguous-owner":
				if !errors.Is(err, errBorrowedLSPListenerUnverified) || readinessCalls != 0 || h.fakeClients.addEntryCount != 0 || !registrationRegistryRowsMatch(current, prior) {
					t.Fatalf("uncertain ownership admitted a registration effect: %v", err)
				}
			}
			intentAfter, err := os.ReadFile(intentPath)
			if err != nil || !bytes.Equal(intentAfter, oldIntent) || stopCalls != 0 || len(h.fakeSch.deleteNames) != priorDeletes || len(h.fakeSch.importNames) != priorRestores || h.fakeSch.runCount != priorRuns {
				t.Fatalf("borrowed listener incurred intent or scheduler changes or stops: %v", err)
			}
			assertEndpoint()
		})
	}
}
