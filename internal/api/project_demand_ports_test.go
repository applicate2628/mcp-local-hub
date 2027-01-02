package api

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-local-hub/internal/config"
)

func TestProjectDemandReservationsSharedByAllocators(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	pool := config.PortPool{Start: 55000, End: 55002}
	reg.Put(WorkspaceEntry{WorkspaceKey: "ordinary", Language: "go", Port: pool.Start})
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	oldRegistryPath := defaultRegistryPathFn
	oldManifest := loadLSPRegisterManifestFn
	t.Cleanup(func() {
		defaultRegistryPathFn = oldRegistryPath
		loadLSPRegisterManifestFn = oldManifest
	})
	defaultRegistryPathFn = func() (string, error) { return h.regPath, nil }
	manifest := nineLanguageManifest()
	manifest.PortPool = &pool
	loadLSPRegisterManifestFn = func(language string) (*config.ServerManifest, config.LanguageSpec, error) {
		return manifest, config.LanguageSpec{Name: language, Backend: "gopls-mcp"}, nil
	}
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	selector := projectBindingFixtureSelector(t, root)
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	reservation, err := reg.reserveProjectDemand(t.Context(), root, selector, "go")
	if err != nil {
		t.Fatal(err)
	}
	if reservation.Port != pool.Start+1 {
		t.Fatalf("reserved port = %d, want %d after ordinary assignment", reservation.Port, pool.Start+1)
	}

	checkConsumers := func(wantPort int, wantTaken map[int]bool) {
		t.Helper()
		if port, err := AllocatePort(reg, pool); err != nil || port != wantPort {
			t.Errorf("workspace allocation = (%d, %v), want %d", port, err, wantPort)
		}
		if port, err := reg.AllocateSerenaPort(pool); err != nil || port != wantPort {
			t.Errorf("Serena allocation = (%d, %v), want %d", port, err, wantPort)
		}
		if got, err := loadRegistryAllocatedPorts(); err != nil || !maps.Equal(got, wantTaken) {
			t.Errorf("admission allocation view = (%v, %v), want %v", got, err, wantTaken)
		}
	}
	ordinaryPorts := map[int]bool{pool.Start: true}
	checkConsumers(pool.End, map[int]bool{pool.Start: true, reservation.Port: true})
	if got := reg.AllocatedPorts(); !maps.Equal(got, ordinaryPorts) {
		t.Errorf("ordinary row view = %v, want %v", got, ordinaryPorts)
	}
	if err := reg.settleProjectDemand(t.Context(), reservation, projectDemandSettlement{
		AttemptID: reservation.AttemptID,
		Kind:      projectDemandAbandonReserved,
	}); err != nil {
		t.Fatal(err)
	}
	checkConsumers(reservation.Port, ordinaryPorts)
}

func TestProjectDemandPortReadFailureBlocksAllocation(t *testing.T) {
	setupAdmissionParityTest(t)
	stubOSExcludedTCPPortRanges(t, nil, nil)
	dir := hardenedTempDir(t)
	t.Cleanup(SetDaemonStateRootForTest(dir))
	reg := NewRegistry(filepath.Join(dir, "workspaces.yaml"))
	defaultRegistryPathFn = func() (string, error) { return reg.path, nil }
	pool := config.PortPool{Start: 55000, End: 55000}
	if err := WriteStateFileBytesAtomic(reg.path+projectDemandRegistrySuffix, []byte("projects: [")); err != nil {
		t.Fatal(err)
	}
	if port, err := AllocatePort(reg, pool); port != 0 || !errors.Is(err, errReadProjectDemandPorts) {
		t.Errorf("workspace allocation from unreadable state = (%d, %v)", port, err)
	}
	if port, err := reg.AllocateSerenaPort(pool); port != 0 || !errors.Is(err, errReadProjectDemandPorts) {
		t.Errorf("Serena allocation from unreadable state = (%d, %v)", port, err)
	}
	if ports, err := loadRegistryAllocatedPorts(); ports != nil || !errors.Is(err, errReadProjectDemandPorts) {
		t.Errorf("admission allocation view from unreadable state = (%v, %v)", ports, err)
	}
	manifest := &config.ServerManifest{
		Name:      "project-demand-port-read-fixture",
		Kind:      config.KindWorkspaceScoped,
		Transport: config.TransportNativeHTTP,
		Command:   "go",
		DaemonTemplate: &config.DaemonTemplate{
			Context:  "workspace",
			PortPool: &pool,
		},
	}
	finding, ok := admissionFindingByID(admissionPortPoolFindings(manifest), "port-pool-registry")
	if !ok || finding.Optional || !strings.Contains(finding.Reason, "project demand port reservations") || strings.Contains(finding.Fix, "workspaces.yaml") {
		t.Fatalf("want a blocking project-reservation diagnostic without ordinary registry removal advice, got %+v", finding)
	}
	report := CheckServerReadiness(manifest)
	if report.Ready || !slices.ContainsFunc(report.Requirements, func(req ReadinessRequirement) bool {
		return !req.OK && !req.Optional && req.Name == finding.Name && req.Reason == finding.Reason && req.Fix == finding.Fix
	}) {
		t.Errorf("readiness did not report the same blocking project-reservation diagnostic: %+v", report.Requirements)
	}
}

func TestProjectDemandPortAllocationWithPathlessRegistry(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	dir := hardenedTempDir(t)
	t.Chdir(dir)
	if err := WriteStateFileBytesAtomic(filepath.Join(dir, projectDemandRegistrySuffix), []byte("projects: [")); err != nil {
		t.Fatal(err)
	}
	pool := config.PortPool{Start: 55000, End: 55001}
	reg := &Registry{Workspaces: []WorkspaceEntry{{Port: pool.Start}}}
	if port, err := AllocatePort(reg, pool); port != pool.End || err != nil {
		t.Errorf("pathless workspace allocation = (%d, %v), want %d", port, err, pool.End)
	}
	if port, err := reg.AllocateSerenaPort(pool); port != pool.End || err != nil {
		t.Errorf("pathless Serena allocation = (%d, %v), want %d", port, err, pool.End)
	}
	if port, err := AllocatePort(nil, pool); port != 0 || err == nil {
		t.Errorf("nil workspace registry allocation = (%d, %v), want refusal", port, err)
	}
}
