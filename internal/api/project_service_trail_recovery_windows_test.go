package api

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPendingTrailManifestRecognizesInterruptedStage(t *testing.T) {
	root := isolateAdoptPortAllocatorForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const name = "project-service-trail-deadbeef"
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "manifest.yaml")
	interrupted := errors.New("fixture interrupted before temporary cleanup")
	var leftover string
	storage := manifestCreateStorage{
		write: func(file *os.File, raw []byte) (int, error) {
			count, err := file.Write(raw[:3])
			return count, errors.Join(err, interrupted)
		},
		publish: func(string, string) (bool, error) {
			t.Fatal("interrupted stage reached publication")
			return false, nil
		},
		remove: func(path string) error {
			leftover = path
			return interrupted
		},
	}
	if err := storage.create(target, []byte("incomplete original write")); !errors.Is(err, interrupted) || leftover == "" {
		t.Fatalf("fixture did not leave a producer stage: %v", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("fixture unexpectedly published the manifest: %v", err)
	}
	observed, absent, err := NewAPI().inspectPendingTrailManifest(ctx, name)
	if err != nil || observed != nil || absent == nil {
		t.Fatalf("pending manifest did not receive preserved abandoned stage: %v", err)
	}
	definition := renderInstalledTrailStoppedManifest(name, filepath.Join(root, "node.exe"), filepath.Join(root, "cli.js"), root, adoptPortStart, "")
	if err := absent.createManifest(manifestCreateStorage{write: (*os.File).Write}, target, definition); err != nil {
		t.Fatalf("retry did not create a fresh manifest: %v", err)
	}
	if raw, err := os.ReadFile(target); err != nil || !bytes.Equal(raw, definition) {
		t.Fatalf("published manifest differs: %v", err)
	}
	if raw, err := os.ReadFile(leftover); err != nil || string(raw) != "inc" {
		t.Fatalf("abandoned stage changed, size=%d, error=%v", len(raw), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("retry did not settle only its own stage: %v, %v", entries, err)
	}
}

func TestPendingTrailManifestCreatesMissingSlotInBoundParent(t *testing.T) {
	root := isolateAdoptPortAllocatorForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const name = "project-service-trail-deadbeef"
	_, absent, err := NewAPI().inspectPendingTrailManifest(ctx, name)
	if err != nil || absent == nil || absent.identity != "" {
		t.Fatalf("missing slot preimage: %v", err)
	}
	target := filepath.Join(root, name, "manifest.yaml")
	definition := renderInstalledTrailStoppedManifest(name, filepath.Join(root, "node.exe"), filepath.Join(root, "cli.js"), root, adoptPortStart, "")
	if err := absent.createManifest(manifestCreateStorage{write: (*os.File).Write}, target, definition); err != nil {
		t.Fatalf("create missing slot and manifest: %v", err)
	}
	if raw, err := os.ReadFile(target); err != nil || !bytes.Equal(raw, definition) {
		t.Fatalf("published manifest differs: %v", err)
	}
}

func TestPendingTrailManifestRefusesSameSizeStageReplacement(t *testing.T) {
	root := isolateAdoptPortAllocatorForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const name = "project-service-trail-deadbeef"
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "manifest.yaml")
	stage := filepath.Join(dir, newManifestCreateStageName())
	if err := os.WriteFile(stage, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	_, absent, err := NewAPI().inspectPendingTrailManifest(ctx, name)
	if err != nil || absent == nil {
		t.Fatalf("original stage preimage: %v", err)
	}
	if err := os.Rename(stage, filepath.Join(root, "saved-stage")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := absent.createManifest(manifestCreateStorage{write: (*os.File).Write}, target, []byte(createFixture)); err == nil {
		t.Fatal("retry accepted a same-size replacement of an abandoned stage")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("refusal published the manifest: %v", err)
	}
	if raw, err := os.ReadFile(stage); err != nil || string(raw) != "new" {
		t.Fatalf("refusal changed the replacement stage: %v", err)
	}
}

type pendingTrailPublishTestSlot struct {
	manifestCreateSlot
	publish func(context.Context, manifestCreateSlotEntry, string) (bool, error)
}

func (slot pendingTrailPublishTestSlot) PublishStageNoReplace(ctx context.Context, stage manifestCreateSlotEntry, name string) (bool, error) {
	return slot.publish(ctx, stage, name)
}

func TestPendingTrailBoundStoragePublication(t *testing.T) {
	for _, tc := range []struct {
		name      string
		collision bool
	}{
		{name: "concurrent final name", collision: true},
		{name: "post-publication failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := hardenedTempDir(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			slot, err := openManifestCreateSlot(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := slot.Close(); err != nil {
					t.Error(err)
				}
			})
			target := filepath.Join(dir, "manifest.yaml")
			raw := []byte(createFixture)
			failure := errors.New("fixture publication result interrupted")
			wrapped := pendingTrailPublishTestSlot{manifestCreateSlot: slot, publish: func(ctx context.Context, stage manifestCreateSlotEntry, leaf string) (bool, error) {
				if tc.collision {
					if err := os.WriteFile(target, []byte("concurrent winner"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				consumed, err := slot.PublishStageNoReplace(ctx, stage, leaf)
				if err != nil {
					return consumed, err
				}
				if !consumed {
					t.Fatal("Windows publication did not consume the staged name")
				}
				return consumed, failure
			}}
			storage := manifestCreateStorage{write: (*os.File).Write}
			err = storage.createInBoundSlot(ctx, wrapped, nil, target, raw)
			var published *ManifestCreatedError
			if tc.collision {
				if !errors.Is(err, ErrManifestNameExists) || errors.As(err, &published) {
					t.Fatalf("collision classification: %v", err)
				}
				raw = []byte("concurrent winner")
			} else if !errors.As(err, &published) || !errors.Is(err, failure) {
				t.Fatalf("lost committed publication result: %v", err)
			}
			actual, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(actual, raw) {
				t.Fatalf("final bytes changed: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("temporary file settlement: %v, %v", entries, err)
			}
		})
	}
}

func TestPendingTrailExactManifestRejectsPortClaims(t *testing.T) {
	root := isolateAdoptPortAllocatorForTest(t)
	stateRoot := isolateStateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := NewAPI()
	inventory, err := collectUsedAdoptPortsObserved()
	if err != nil {
		t.Fatal(err)
	}
	record := installedTrailProjectServiceTestRecord(t)
	record.Port = nextBindableAdoptPortForTest(t, inventory.used)
	record.OperationState = AdoptOperationStateAdopting
	workspace := record.ProjectService.WorkspacePath
	bin := filepath.Join(workspace, "cli.js")
	exact := renderInstalledTrailStoppedManifest(record.ManifestName, filepath.Join(workspace, "node.exe"), bin, workspace, record.Port, "")
	record.AdoptManifestHash = ManifestHashContent(exact)
	record.ExpectedManifestHash = record.AdoptManifestHash
	subject := projectServiceSubject{workspace: workspace, service: ProjectServiceTrail}
	if err := projectServicePublishRecord(nil, record, subject, inventory); err != nil {
		t.Fatal(err)
	}
	writeManifest := func(t *testing.T, name string, raw []byte) string {
		t.Helper()
		path := filepath.Join(root, name, "manifest.yaml")
		if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manifest := writeManifest(t, record.ManifestName, exact)
	observed, _, err := a.inspectPendingTrailManifest(ctx, record.ManifestName)
	if err != nil || observed == nil {
		t.Fatalf("pending manifest observation = %v, error = %v", observed, err)
	}
	plan := &projectServicePlan{ctx: ctx, record: &record, manifestRead: observed}
	if err := a.verifyPendingTrailManifest(plan); err != nil {
		t.Fatalf("matching manifest and its own reservation blocked recovery: %v", err)
	}
	_, recordBytes, err := readProjectServiceAssociation(subject)
	if err != nil {
		t.Fatal(err)
	}
	assertPreimages := func(t *testing.T) {
		t.Helper()
		_, currentRecordBytes, err := readProjectServiceAssociation(subject)
		if err != nil || !bytes.Equal(recordBytes, currentRecordBytes) {
			t.Fatalf("port refusal changed provenance: %v", err)
		}
		currentManifest, err := os.ReadFile(manifest)
		if err != nil || !bytes.Equal(exact, currentManifest) {
			t.Fatalf("port refusal changed manifest: %v", err)
		}
	}
	assertClaimRefused := func(t *testing.T) {
		t.Helper()
		err := a.verifyPendingTrailManifest(plan)
		if err == nil || !strings.Contains(err.Error(), "PROJECT_SERVICE_PORT_CONFLICT") {
			t.Fatalf("present pending manifest accepted a conflicting port claim: %v", err)
		}
		assertPreimages(t)
	}
	t.Run("other disk manifest", func(t *testing.T) {
		const foreignName = "foreign-fixture"
		foreign := writeManifest(t, foreignName, renderInstalledTrailStoppedManifest(foreignName, filepath.Join(workspace, "node.exe"), bin, workspace, record.Port, ""))
		t.Cleanup(func() {
			if err := os.Remove(foreign); err != nil {
				t.Error(err)
			}
			if err := os.Remove(filepath.Dir(foreign)); err != nil {
				t.Error(err)
			}
		})
		assertClaimRefused(t)
	})
	t.Run("GUI configuration", func(t *testing.T) {
		previous, err := a.SettingsGet("gui_server.port")
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SettingsSet("gui_server.port", strconv.Itoa(record.Port)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := a.SettingsSet("gui_server.port", previous); err != nil {
				t.Error(err)
			}
		})
		assertClaimRefused(t)
	})
	t.Run("supervisor intent", func(t *testing.T) {
		path := filepath.Join(stateRoot, supervisorIntentFileLeaf)
		intent := &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
			TaskName: supervisorTaskNameForManifestDaemon("fixture", "default"),
			Server:   "fixture", Daemon: "default", Port: record.Port,
		}}}
		if err := WriteSupervisorIntent(path, intent); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		})
		assertClaimRefused(t)
	})
	t.Run("live occupancy", func(t *testing.T) {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(record.Port)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		})
		var failure *adoptPortProbeFailure
		if err := a.verifyPendingTrailManifest(plan); !errors.As(err, &failure) {
			t.Fatalf("present pending manifest accepted its occupied port: %v", err)
		}
		assertPreimages(t)
	})
}

func TestPendingTrailManifestLocatorPreimages(t *testing.T) {
	root := hardenedTempDir(t)
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", root)
	originalManifestDir := adoptManifestDirFn
	adoptManifestDirFn = func() (string, error) { return root, nil }
	t.Cleanup(func() { adoptManifestDirFn = originalManifestDir })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := NewAPI()
	const name = "project-service-trail-deadbeef"
	slot := filepath.Join(root, name)
	manifest := filepath.Join(slot, "manifest.yaml")

	observed, absent, err := a.inspectPendingTrailManifest(ctx, name)
	if err != nil || observed != nil || absent == nil || absent.identity != "" {
		t.Fatalf("missing slot: selected=%v absence=%v error=%v", observed, absent, err)
	}
	if err := os.Mkdir(slot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := absent.recheck(); err == nil {
		t.Fatal("missing-slot preimage accepted a newly created directory")
	}
	if err := absent.createManifest(manifestCreateStorage{write: (*os.File).Write}, manifest, []byte(createFixture)); err == nil {
		t.Fatal("the write borrowed a directory which appeared after the absent preimage")
	}

	observed, absent, err = a.inspectPendingTrailManifest(ctx, name)
	if err != nil || observed != nil || absent == nil || absent.identity == "" {
		t.Fatalf("empty slot: selected=%v absence=%v error=%v", observed, absent, err)
	}
	if _, err := collectUsedAdoptPortsObservedWithPendingManifest(absent, nil); err != nil {
		t.Fatalf("exact vacant slot failed port inventory: %v", err)
	}
	if _, err := collectUsedAdoptPortsObserved(); err == nil {
		t.Fatal("ordinary inventory accepted an unqualified empty slot")
	}
	foreign := filepath.Join(slot, "other")
	if err := os.WriteFile(foreign, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := collectUsedAdoptPortsObservedWithPendingManifest(absent, nil); err == nil {
		t.Fatal("port inventory skipped a nonempty slot")
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}

	exact := renderInstalledTrailStoppedManifest(name, filepath.Join(root, "node.exe"), filepath.Join(root, "cli.js"), root, adoptPortStart, "")
	if err := os.WriteFile(manifest, exact, 0600); err != nil {
		t.Fatal(err)
	}
	observed, absent, err = a.inspectPendingTrailManifest(ctx, name)
	if err != nil || observed == nil || absent != nil {
		t.Fatalf("present slot: selected=%v absence=%v error=%v", observed, absent, err)
	}
	plan := &projectServicePlan{ctx: ctx, record: &AdoptProvenanceRecord{ManifestName: name}, manifestRead: observed}
	if _, _, err := a.readPendingTrailManifestPreimage(plan); err != nil {
		t.Fatalf("exact manifest was refused: %v", err)
	}
	if err := os.WriteFile(manifest, append(exact, []byte("# changed\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.readPendingTrailManifestPreimage(plan); err == nil {
		t.Fatal("changed manifest was accepted")
	}
}
