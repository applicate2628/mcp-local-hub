package api

import (
	"bytes"
	"errors"
	"testing"
)

func readLSPRuntimeOwnerFixture(t *testing.T, f lspCapacityFixture, reg *Registry) WorkspaceEntry {
	t.Helper()
	if err := reg.Load(); err != nil {
		t.Fatalf("load ordinary fixture registration: %v", err)
	}
	entry, ok := reg.Get(f.ordinary.owner.WorkspaceKey, f.ordinary.owner.Language)
	if !ok {
		t.Fatal("ordinary fixture registration disappeared")
	}
	return entry
}

func admitLSPRuntimeOwnerFixture(t *testing.T, f lspCapacityFixture) (WorkspaceEntry, error) {
	t.Helper()
	reg := NewRegistry(f.registry.path)
	unlock, err := reg.Lock()
	if err != nil {
		t.Fatalf("lock ordinary fixture registration: %v", err)
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Errorf("unlock ordinary fixture registration: %v", err)
		}
	}()
	return reg.AdmitLSPProxyStartupLocked(readLSPRuntimeOwnerFixture(t, f, reg))
}

func TestLSPRuntimeOwnerBlocksRestartAndPortMoveWhileCharged(t *testing.T) {
	for _, test := range []struct {
		name, lifecycle, unsettled string
		managed                    bool
	}{
		{name: "managed starting", lifecycle: LifecycleStarting, managed: true},
		{name: "managed active", lifecycle: LifecycleActive, managed: true},
		{name: "managed failed", lifecycle: LifecycleFailed, unsettled: LifecycleActive, managed: true},
		{name: "unsettled failed", lifecycle: LifecycleFailed, unsettled: LifecycleActive},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newLSPCapacityFixture(t)
			reserveLSPCapacityFixtureSlot(t, f.ordinary, 1, 1, nil)
			entry := readLSPRuntimeOwnerFixture(t, f, f.registry)
			entry.Lifecycle = test.lifecycle
			entry.LSPUnsettledCharge = test.unsettled
			if test.managed {
				selector := projectBindingFixtureSelector(t, entry.WorkspacePath)
				entry.ProjectSelector = selector
				entry.LSPRuntimeProxyOwner = &LSPRuntimeProxyOwner{
					PID: 12346, StartedAt: "2026-01-01T00:00:01Z", Selector: selector,
				}
			}
			writeOrdinaryDemandRegistryFixture(t, f.registry, entry)
			descriptor := BuildSupervisorDaemonForLSP(entry, testCanonicalMcphubPathOverride)
			seedReallocIntent(t, f.intentPath, descriptor)
			before := f.snapshot(t)

			if _, err := admitLSPRuntimeOwnerFixture(t, f); !errors.Is(err, ErrLSPRuntimeAdmissionBlocked) {
				t.Fatalf("startup with a retained runtime = %v, want admission refusal", err)
			}
			f.checkStoreMutation(t, before, -1)

			port, err := ReallocateDynamicPoolPort(f.registry.path, f.intentPath, descriptor)
			if port != 0 || !errors.Is(err, ErrLSPRuntimeAdmissionBlocked) {
				t.Fatalf("port move with a retained runtime = (%d, %v), want admission refusal", port, err)
			}
			f.checkStoreMutation(t, before, -1)

			requireLSPCapacityHardLimit(t, f.automatic, nil, func(int) bool { return false })
			f.checkStoreMutation(t, before, -1)
		})
	}
}

func TestLSPRuntimeOwnerPreservesLegacyAdmissionWithVacantPort(t *testing.T) {
	t.Run("startup", func(t *testing.T) {
		f := newLSPCapacityFixture(t)
		entry := readLSPRuntimeOwnerFixture(t, f, f.registry)
		entry.Lifecycle = LifecycleActive
		writeOrdinaryDemandRegistryFixture(t, f.registry, entry)
		before := f.snapshot(t)

		admitted, err := admitLSPRuntimeOwnerFixture(t, f)
		if err != nil || admitted.Lifecycle != LifecycleConfigured {
			t.Fatalf("startup for a vacant legacy port = (%q, %v), want Configured", admitted.Lifecycle, err)
		}
		f.checkStoreMutation(t, before, lspCapacityOrdinary)
		persisted := readLSPRuntimeOwnerFixture(t, f, f.registry)
		if persisted.Lifecycle != LifecycleConfigured || persisted.Port != entry.Port || persisted.LSPRegistrationID != entry.LSPRegistrationID || persisted.LSPRuntimeProxyOwner != nil || persisted.LSPRuntimeEpoch != "" || persisted.LSPUnsettledCharge != "" {
			t.Fatalf("startup changed the legacy registration or added a managed runtime: %+v", persisted)
		}
	})

	t.Run("port move", func(t *testing.T) {
		f := newLSPCapacityFixture(t)
		entry := readLSPRuntimeOwnerFixture(t, f, f.registry)
		entry.Lifecycle = LifecycleActive
		writeOrdinaryDemandRegistryFixture(t, f.registry, entry)
		descriptor := BuildSupervisorDaemonForLSP(entry, testCanonicalMcphubPathOverride)
		seedReallocIntent(t, f.intentPath, descriptor)
		before := f.snapshot(t)

		port, err := ReallocateDynamicPoolPort(f.registry.path, f.intentPath, descriptor)
		if err != nil || port <= 0 || port == entry.Port {
			t.Fatalf("port move for a vacant legacy row = (%d, %v), want a fresh port", port, err)
		}
		persisted := readLSPRuntimeOwnerFixture(t, f, f.registry)
		if persisted.Port != port || persisted.LSPRegistrationID != entry.LSPRegistrationID || persisted.LSPRuntimeProxyOwner != nil || persisted.LSPRuntimeEpoch != "" || persisted.LSPUnsettledCharge != "" {
			t.Fatalf("port move changed the legacy registration or added a managed runtime: %+v", persisted)
		}
		intent, err := ReadSupervisorIntent(f.intentPath)
		if err != nil {
			t.Fatalf("read moved legacy intent: %v", err)
		}
		if _, err := checkLSPReallocationIntent(intent, BuildSupervisorDaemonForLSP(persisted, descriptor.Command)); err != nil {
			t.Fatalf("moved legacy intent does not match the registration: %v", err)
		}
		after := f.snapshot(t)
		if !bytes.Equal(before[lspCapacityAutomatic], after[lspCapacityAutomatic]) {
			t.Fatal("moving the legacy port changed the automatic registry")
		}
	})
}
