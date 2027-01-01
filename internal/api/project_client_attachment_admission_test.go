package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

func newProjectAttachmentAdmissionFixture(t *testing.T) (*projectClientAttachmentPlan, clients.Client, string) {
	t.Helper()
	stateRoot := isolateStateDir(t)
	const logical = "fixture"
	globalRoot := hardenedTempDir(t)
	t.Setenv("CODEX_HOME", globalRoot)
	global, err := clients.NewCodexCLI()
	if err != nil {
		t.Fatal(err)
	}
	globalBytes := []byte("[mcp_servers.fixture]\ncommand = 'synthetic-unused'\n")
	if err := os.WriteFile(global.ConfigPath(), globalBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	root := hardenedTempDir(t)
	dotCodex := filepath.Join(root, ".codex")
	if err := os.Mkdir(dotCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	projectBytes := []byte("[mcp_servers.fixture]\nenabled = true\n")
	if err := os.WriteFile(filepath.Join(dotCodex, "config.toml"), projectBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	project, identity, err := clients.NewCodexCLIForProject(root, logical, NewCodexProjectConfigMutationOwner)
	if err != nil {
		t.Fatal(err)
	}
	preparation, err := project.(clients.ProjectHTTPAttachmentClient).PrepareProjectHTTPAttachment(
		logical, clients.MCPEntry{Name: logical + "-mcphub", URL: "http://127.0.0.1:9300/mcp"}, "inherited-global", globalBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	return &projectClientAttachmentPlan{project: project, identity: identity, preparation: preparation}, global, stateRoot
}

func TestProjectAttachmentChecksOriginalConfigBeforeBackend(t *testing.T) {
	for _, layer := range []string{"original", "global drift", "project drift"} {
		t.Run(layer, func(t *testing.T) {
			attachment, global, _ := newProjectAttachmentAdmissionFixture(t)
			globalPath, projectPath := global.ConfigPath(), attachment.project.ConfigPath()
			read := func(path string) []byte {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			expectedGlobal, expectedProject := read(globalPath), read(projectPath)
			if layer == "global drift" {
				expectedGlobal = append(expectedGlobal, []byte("# drift\n")...)
				if err := os.WriteFile(globalPath, expectedGlobal, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if layer == "project drift" {
				expectedProject = append(expectedProject, []byte("# drift\n")...)
				if err := os.WriteFile(projectPath, expectedProject, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			policyReader := global.(interface{ ReadProjectAttachmentPolicySnapshot() ([]byte, error) })
			// This pre-existing backend admission refusal keeps the fixture
			// from reaching backend effects after checking the ordering.
			backend := &Plan{serenaPreparedInvocation: &PreparedSerenaConsumerInvocation{}}
			err := (&API{}).applyProjectClientAttachment(context.Background(), &config.ServerManifest{}, backend, InstallOpts{}, attachment, policyReader, nil, nil)
			if layer == "original" {
				if err == nil || err.Error() != "SERENA_PREPARED_PRECOMMIT_PLAN_EFFECTS_REFUSED" {
					t.Fatalf("original config should reach backend admission: %v", err)
				}
			} else if !errors.Is(err, clients.ErrProjectClientPlanStale) {
				t.Fatalf("stale %s should be refused before backend admission: %v", layer, err)
			}
			if !bytes.Equal(read(globalPath), expectedGlobal) || !bytes.Equal(read(projectPath), expectedProject) {
				t.Fatal("attachment admission wrote either configuration")
			}
		})
	}
}

func TestManagedBackendRetryRequiresOriginalReceipt(t *testing.T) {
	ctx := context.Background()
	attachment, _, root := newProjectAttachmentAdmissionFixture(t)
	const server, daemon = "fixture", "default"
	attachment.public.PlanSHA256 = strings.Repeat("a", 64)
	intentPath := filepath.Join(root, supervisorIntentFileLeaf)
	original := &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
		Server: server, Daemon: daemon, TaskName: supervisorTaskNameForManifestDaemon(server, daemon),
	}}}
	if err := WriteSupervisorIntent(intentPath, original); err != nil {
		t.Fatal(err)
	}
	prior, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	originalRef := filepath.Join(root, "backend-"+attachment.public.PlanSHA256+".json")
	originalReceipt := []byte("unresolved original operation")
	if created, err := SecureCreateOwnerOnlyFile(originalRef, originalReceipt); err != nil || !created {
		t.Fatalf("create original receipt fixture: %v", err)
	}
	createCalls := 0
	unexpectedCreate := errors.New("retry tried to create a new backup")
	op := &managedBackendInstallOperation{
		root: root, path: intentPath, attachment: attachment, public: attachment.public,
		captureControl: func(context.Context, string) (SupervisorLockOwner, error) {
			return SupervisorLockOwner{PID: 1, StartedAt: time.Unix(0, 0).UTC().Format(time.RFC3339Nano)}, nil
		},
		owner: managedRegistrationBackupIO{createOwnerOnly: func(string, []byte) (bool, error) {
			createCalls++
			return false, unexpectedCreate
		}},
	}
	readBackup := ReadClientConfigBackupBeneathRootNoFollow
	begin := func() error {
		t.Helper()
		release, err := lockSupervisorIntent(intentPath)
		if err != nil {
			t.Fatal(err)
		}
		beginErr := op.beginLocked(ctx, prior, cloneSupervisorIntentFile(prior), true, server, daemon, readBackup)
		if err := release(); err != nil {
			t.Fatal(err)
		}
		return beginErr
	}
	if err := begin(); !errors.Is(err, errManagedBackendOriginalReceiptRequired) || createCalls != 0 || op.receipt != nil {
		t.Fatalf("retry should require original receipt recovery: err=%v createCalls=%d newReceipt=%t", err, createCalls, op.receipt != nil)
	}
	attachment.public.PlanSHA256 = strings.Repeat("b", 64)
	op.public = attachment.public
	uncertain := errors.New("unconfirmed original receipt close")
	readBackup = func(ctx context.Context, root string, parts []string, digest string) ([]byte, error) {
		data, missing := ReadClientConfigBackupBeneathRootNoFollow(ctx, root, parts, digest)
		if !stateReadBeneathRootAbsent(missing) {
			t.Errorf("expected clean absence, got %v", missing)
		}
		return data, errors.Join(missing, uncertain)
	}
	if err := begin(); !errors.Is(err, errManagedBackendOriginalReceiptRequired) || !errors.Is(err, uncertain) || createCalls != 0 || op.receipt != nil {
		t.Fatalf("unconfirmed original receipt allowed backup creation: err=%v creates=%d", err, createCalls)
	}
	readBackup = ReadClientConfigBackupBeneathRootNoFollow
	if err := begin(); !errors.Is(err, unexpectedCreate) || createCalls != 1 {
		t.Fatalf("distinct plan with no original receipt should reach backup creation: err=%v createCalls=%d", err, createCalls)
	}
	got, err := os.ReadFile(originalRef)
	if err != nil || !bytes.Equal(got, originalReceipt) {
		t.Fatalf("retry changed the original receipt: %v", err)
	}
}
