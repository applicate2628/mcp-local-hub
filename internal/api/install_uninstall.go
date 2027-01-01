package api

import (
	"fmt"

	"mcp-local-hub/internal/clients"
)

// A legacy marker records the client/server pair only. A registration receipt
// also pins the member itself across retries. Read the marker before taking the
// client lock, without holding the state-file mutex during config mutation.
func removeUninstallEntry(client clients.Client, server string, owns func(*clients.MCPEntry) bool) (bool, error) {
	managedEntriesMu.Lock()
	state, err := readManagedEntries()
	managedEntriesMu.Unlock()
	if err != nil {
		return false, fmt.Errorf("inspect managed registration: %w", err)
	}
	var receipt *clients.ManagedRegistrationEntrySnapshot
	for _, row := range state.Entries {
		if row.Client != client.Name() || row.Server != server || managedRegistrationEntryIsLegacy(row) {
			continue
		}
		if receipt != nil || !row.Exists || row.EntrySHA256.String() == "" {
			return false, clients.ErrEntryMutationPreconditionConflict
		}
		receipt = &clients.ManagedRegistrationEntrySnapshot{
			ClientID: row.Client, Exists: row.Exists, EntrySHA256: row.EntrySHA256,
			ConfigPathSHA256: row.ConfigPathSHA256, EntryKeySHA256: row.EntryKeySHA256,
		}
	}
	return clients.RemoveUnchangedEntry(client, server, receipt, owns)
}
