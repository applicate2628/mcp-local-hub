//go:build !linux

package api

import "testing"

// The Windows outer reader resolves the real Known Folder state policy. This
// synthetic receiving test must never invoke it. The lower scope is tested
// separately on Windows with an explicitly owned fixture.
func newW10NativeColdObservationFixture(t *testing.T) w10InstallCompositionFixture {
	t.Helper()
	return newW10InstallCompositionFixture(t)
}

func checkW10NativeColdObservation(*testing.T, w10InstallCompositionFixture, ClientUpdatePlan, managedRegistrationReleaseIdentity, []byte, []byte, managedRegistrationJournalStore, managedRegistrationJournalFile) {
}
