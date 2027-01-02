package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func installedTrailProjectServiceTestRecord(t *testing.T) AdoptProvenanceRecord {
	t.Helper()
	record := sampleGraphifyServiceRecord(t)
	workspace := record.ProjectService.WorkspacePath
	record.SourceClient, record.SourceEntryName = "", ""
	record.ManifestName = projectServiceSlot(projectServiceSubject{workspace: workspace, service: ProjectServiceTrail})
	provenance, err := json.Marshal(map[string]any{
		"schema":         "project-service-created-v1",
		"service":        "trail",
		"workspace_path": workspace,
		"workspace_key":  WorkspaceKey(workspace),
		"profile_sha256": record.ProjectService.ProfileSHA256,
		"created_origin": map[string]string{
			"schema":                     "installed-npm-origin-v1",
			"logical_entry_name":         "trail",
			"declared_manifest_path":     "",
			"declared_manifest_sha256":   "",
			"provider_package_json_path": filepath.Join(workspace, "installed", "package.json"),
			"definition_sha256":          strings.Repeat("c", 64),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(provenance, record.ProjectService); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestInstalledTrailProjectServiceRecord(t *testing.T) {
	record := installedTrailProjectServiceTestRecord(t)
	version, err := adoptedEntriesVersionForRecords([]AdoptProvenanceRecord{record})
	if err != nil || version != adoptedEntriesSchemaV4 {
		t.Fatalf("stopped installed Trail definition rejected: version=%d, error=%v", version, err)
	}
}

func TestInstalledTrailProjectServiceRecordValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*AdoptProvenanceRecord)
	}{
		{"unrelated name", func(r *AdoptProvenanceRecord) { r.ManifestName = "trail-unrelated" }},
		{"wrong workspace key", func(r *AdoptProvenanceRecord) { r.ProjectService.WorkspaceKey = "bad" }},
		{"wrong schema service pair", func(r *AdoptProvenanceRecord) { r.ProjectService.Service = ProjectServiceGraft }},
		{"missing origin", func(r *AdoptProvenanceRecord) { r.ProjectService.CreatedOrigin = nil }},
		{"source client", func(r *AdoptProvenanceRecord) { r.SourceClient = "codex-cli" }},
		{"source entry", func(r *AdoptProvenanceRecord) { r.SourceEntryName = "trail" }},
		{"provider source", func(r *AdoptProvenanceRecord) { r.ProviderSource = &ProviderSourceProvenanceV1{} }},
		{"attachment target", func(r *AdoptProvenanceRecord) { r.Clients = []AdoptClientProvenance{{Client: "codex-cli"}} }},
		{"legacy adopt target", func(r *AdoptProvenanceRecord) { r.AdoptClients = []string{"codex-cli"} }},
		{"routed secret", func(r *AdoptProvenanceRecord) { r.RoutedSecretKeys = []string{"FIXTURE_KEY"} }},
		{"adopted state", func(r *AdoptProvenanceRecord) { r.OperationState = AdoptOperationStateAdopted }},
		{"changed generation", func(r *AdoptProvenanceRecord) { r.ExpectedManifestHash = strings.Repeat("d", 64) }},
		{"other logical entry", func(r *AdoptProvenanceRecord) { r.ProjectService.CreatedOrigin.LogicalEntryName = "codex-alias" }},
		{"declared path", func(r *AdoptProvenanceRecord) {
			r.ProjectService.CreatedOrigin.DeclaredManifestPath = r.ProjectService.WorkspacePath
		}},
		{"relative package path", func(r *AdoptProvenanceRecord) {
			r.ProjectService.CreatedOrigin.ProviderPackageJSONPath = "package.json"
		}},
		{"invalid definition digest", func(r *AdoptProvenanceRecord) {
			r.ProjectService.CreatedOrigin.DefinitionSHA256 = strings.Repeat("C", 64)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := installedTrailProjectServiceTestRecord(t)
			tc.change(&record)
			if err := validateProjectServiceRecord(record); err == nil {
				t.Fatal("unsupported record passed write validation")
			}
			raw, err := json.Marshal(AdoptedEntries{Version: adoptedEntriesSchemaV4, Records: []AdoptProvenanceRecord{record}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeAdoptedEntriesWithMaxVersion(raw, adoptedEntriesSchemaV4); err == nil {
				t.Fatal("unsupported record passed persisted read validation")
			}
		})
	}
}

func TestInstalledTrailProjectServiceExactWire(t *testing.T) {
	record := installedTrailProjectServiceTestRecord(t)
	raw, err := json.Marshal(record.ProjectService)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"duplicate origin", `"created_origin":{`, `"created_origin":null,"created_origin":{`},
		{"origin alias", `"created_origin":{`, `"CREATED_ORIGIN":{`},
		{"unsupported service field", `"created_origin":{`, `"trail_mode":"workspace-only","created_origin":{`},
		{"missing origin member", `"declared_manifest_sha256":"",`, ""},
		{"null origin member", `"declared_manifest_sha256":"",`, `"declared_manifest_sha256":null,`},
		{"duplicate origin member", `"declared_manifest_sha256":"",`, `"declared_manifest_sha256":null,"declared_manifest_sha256":"",`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(string(raw), tc.from, tc.to, 1)
			if changed == string(raw) {
				t.Fatal("fixture did not exercise the requested wire change")
			}
			var provenance ProjectServiceProvenanceV1
			if err := json.Unmarshal([]byte(changed), &provenance); err == nil {
				t.Fatal("unsupported provenance wire decoded")
			}
		})
	}
	var legacy ProjectServiceProvenanceV1
	if err := json.Unmarshal([]byte(`{"schema":"project-service-v1","service":"graft","created_origin":null}`), &legacy); err == nil {
		t.Fatal("legacy wire accepted an explicitly supplied created origin")
	}
}

func TestInstalledTrailProjectServiceColdSubjectKeepsConfiguredWire(t *testing.T) {
	isolateStateDir(t)
	trail := installedTrailProjectServiceTestRecord(t)
	subject := projectServiceSubject{workspace: trail.ProjectService.WorkspacePath, service: ProjectServiceTrail}
	graphify := sampleGraphifyServiceRecord(t)
	graphify.ProjectService.WorkspacePath = subject.workspace
	graphify.ProjectService.WorkspaceKey = WorkspaceKey(subject.workspace)
	graphify.Port = trail.Port + 1
	graft := graphify
	graft.ManifestName = "graft-fixture"
	graft.Port = trail.Port + 2
	graftService := *graphify.ProjectService
	graftService.Schema, graftService.Service = "project-service-v1", ProjectServiceGraft
	graft.ProjectService = &graftService
	if err := writeAdoptedEntries(&AdoptedEntries{Records: []AdoptProvenanceRecord{graphify, graft}}); err != nil {
		t.Fatal(err)
	}
	configuredBefore := map[string][]byte{
		graphify.ManifestName: graphifySiblingWireBytes(t, graphify.ManifestName),
		graft.ManifestName:    graphifySiblingWireBytes(t, graft.ManifestName),
	}
	for name, before := range configuredBefore {
		if bytes.Contains(before, []byte(`"created_origin"`)) {
			t.Fatalf("optional created origin entered configured wire for %q", name)
		}
	}
	if current, _, err := readProjectServiceAssociation(subject); err != nil || current != nil {
		t.Fatalf("Trail selected a configured sibling: current=%v, error=%v", current != nil, err)
	}
	pending := trail
	pending.OperationState = AdoptOperationStateAdopting
	if err := projectServicePublishRecord(nil, pending, subject, &adoptPortInventoryObservation{used: map[int]bool{}}); err != nil {
		t.Fatal(err)
	}
	if err := projectServicePublishRecord(&pending, trail, subject, nil); err != nil {
		t.Fatal(err)
	}
	cold, _, err := readProjectServiceAssociation(subject)
	if err != nil || cold == nil {
		t.Fatalf("stopped Trail definition could not be read cold: %v", err)
	}
	if same, err := sameProjectServiceRecord(cold, &trail); err != nil || !same {
		t.Fatalf("cold Trail metadata differs from the published definition: %v", err)
	}
	for name, before := range configuredBefore {
		if after := graphifySiblingWireBytes(t, name); !bytes.Equal(before, after) {
			t.Fatalf("Trail publication changed the configured service %q", name)
		}
	}
}
