package api

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLSPRuntimeWriterMatchedRegistration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.yaml")
	entry := lspRuntimeWriterTestEntry(t)
	saveLSPRuntimeWriterTestRegistry(t, path, entry)
	writer := NewLSPRuntimeWriter(path, lspRuntimeWriterTestOwner(entry))

	materializedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.FixedZone("UTC+02", 2*60*60))
	firstToolsAt := materializedAt.Add(time.Minute)
	nextToolsAt := firstToolsAt.Add(time.Minute)
	const diagnostic = "language server stopped"

	steps := []struct {
		name      string
		write     func() error
		lifecycle string
		lastError string
		toolsAt   time.Time
	}{
		{
			name: "activate",
			write: func() error {
				return writer.PutLifecycleWithTimestamps("active", "", materializedAt, firstToolsAt)
			},
			lifecycle: "active",
			toolsAt:   firstToolsAt,
		},
		{
			name: "record diagnostic",
			write: func() error {
				return writer.PutLifecycle("failed", diagnostic)
			},
			lifecycle: "failed",
			lastError: diagnostic,
			toolsAt:   firstToolsAt,
		},
		{
			name: "record tools call only",
			write: func() error {
				return writer.PutLastToolsCallAt(nextToolsAt)
			},
			lifecycle: "failed",
			lastError: diagnostic,
			toolsAt:   nextToolsAt,
		},
	}

	for _, step := range steps {
		if err := step.write(); err != nil {
			t.Fatalf("%s: write: %v", step.name, err)
		}
		r := NewRegistry(path)
		if err := r.Load(); err != nil {
			t.Fatalf("%s: load: %v", step.name, err)
		}
		got, ok := r.Get(entry.WorkspaceKey, entry.Language)
		if !ok {
			t.Fatalf("%s: registry entry missing", step.name)
		}
		if got.Lifecycle != step.lifecycle || got.LastError != step.lastError {
			t.Errorf("%s: lifecycle and diagnostic = (%q, %q), want (%q, %q)",
				step.name, got.Lifecycle, got.LastError, step.lifecycle, step.lastError)
		}
		if _, offset := got.LastMaterializedAt.Zone(); !got.LastMaterializedAt.Equal(materializedAt.UTC()) || offset != 0 {
			t.Errorf("%s: materialized time = %v, want %v", step.name, got.LastMaterializedAt, materializedAt.UTC())
		}
		if _, offset := got.LastToolsCallAt.Zone(); !got.LastToolsCallAt.Equal(step.toolsAt.UTC()) || offset != 0 {
			t.Errorf("%s: tools-call time = %v, want %v", step.name, got.LastToolsCallAt, step.toolsAt.UTC())
		}
	}
}

func TestLSPRuntimeWriterStaleRegistration(t *testing.T) {
	cases := []struct {
		name        string
		ownerID     string
		currentID   string
		portDelta   int
		deleted     bool
		missingFile bool
	}{
		{name: "empty owner ID versus successor", currentID: "registration-b"},
		{name: "nonempty owner ID versus empty successor ID", ownerID: "registration-a"},
		{name: "different nonempty IDs", ownerID: "registration-a", currentID: "registration-b"},
		{name: "same ID but different port", ownerID: "registration-a", currentID: "registration-a", portDelta: 1},
		{name: "deleted entry", ownerID: "registration-a", deleted: true},
		{name: "missing registry file", ownerID: "registration-a", missingFile: true},
	}
	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	writes := []struct {
		name string
		run  func(LSPRuntimeWriter) error
	}{
		{"PutLifecycle", func(w LSPRuntimeWriter) error {
			return w.PutLifecycle("active", "stale lifecycle")
		}},
		{"PutLifecycleWithTimestamps", func(w LSPRuntimeWriter) error {
			return w.PutLifecycleWithTimestamps("active", "stale timestamps", at, at.Add(time.Minute))
		}},
		{"PutLastToolsCallAt", func(w LSPRuntimeWriter) error {
			return w.PutLastToolsCallAt(at)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.yaml")
			entry := lspRuntimeWriterTestEntry(t)
			entry.LSPRegistrationID = tc.ownerID

			if !tc.missingFile {
				saveLSPRuntimeWriterTestRegistry(t, path, entry)
			}
			writer := NewLSPRuntimeWriter(path, lspRuntimeWriterTestOwner(entry))

			var before []byte
			if !tc.missingFile {
				current := entry
				current.LSPRegistrationID = tc.currentID
				current.Port += tc.portDelta
				if tc.deleted {
					current.WorkspaceKey = "other-workspace"
					current.WorkspacePath = t.TempDir()
				}
				saveLSPRuntimeWriterTestRegistry(t, path, current)

				fixture, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read registry fixture: %v", err)
				}
				before = append([]byte("# Keep this comment on a no-op write.\n"), fixture...)
				if err := os.WriteFile(path, before, 0o600); err != nil {
					t.Fatalf("annotate registry fixture: %v", err)
				}

				r := NewRegistry(path)
				if err := r.Load(); err != nil {
					t.Fatalf("load registry fixture: %v", err)
				}
				got, ok := r.Get(entry.WorkspaceKey, entry.Language)
				if tc.deleted {
					if ok {
						t.Fatal("entry still exists after saving a fresh registry")
					}
				} else if !ok || got.LSPRegistrationID != current.LSPRegistrationID || got.Port != current.Port {
					t.Fatalf("replacement fixture: found=%t ID=%q port=%d, want ID=%q port=%d",
						ok, got.LSPRegistrationID, got.Port, current.LSPRegistrationID, current.Port)
				}
			}

			for _, write := range writes {
				if err := write.run(writer); err != nil {
					t.Fatalf("%s: got error %v, want nil", write.name, err)
				}
				after, err := os.ReadFile(path)
				if tc.missingFile {
					if !os.IsNotExist(err) {
						t.Fatalf("%s: read missing registry: got %v, want not exist", write.name, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s: read registry: %v", write.name, err)
				}
				if !bytes.Equal(after, before) {
					t.Fatalf("%s: changed registry file bytes", write.name)
				}
			}
		})
	}
}

func lspRuntimeWriterTestEntry(t *testing.T) WorkspaceEntry {
	t.Helper()
	return WorkspaceEntry{
		WorkspaceKey:      "test-workspace",
		Language:          "go",
		TaskName:          "lsp-go",
		Port:              30123,
		LSPRegistrationID: "registration-a",
		Backend:           "lsp",
		Lifecycle:         "failed",
		LastError:         "previous diagnostic",
		WorkspacePath:     t.TempDir(),
	}
}

func lspRuntimeWriterTestOwner(entry WorkspaceEntry) LSPRuntimeRegistration {
	return LSPRuntimeRegistration{
		WorkspaceKey:   entry.WorkspaceKey,
		Language:       entry.Language,
		RegistrationID: entry.LSPRegistrationID,
		Port:           entry.Port,
	}
}

func saveLSPRuntimeWriterTestRegistry(t *testing.T, path string, entry WorkspaceEntry) {
	t.Helper()
	reg := NewRegistry(path)
	reg.Put(entry)
	if err := reg.Save(); err != nil {
		t.Fatalf("save registry fixture: %v", err)
	}
}
