//go:build windows

package cli

import "mcp-local-hub/internal/process"

// Quiesce can count a transient as drained only on positive exit evidence.
func pidAliveImpl(pid int) bool {
	state, err := process.QueryPIDState(pid)
	return err != nil || state != process.PIDStateDead
}
