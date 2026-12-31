//go:build !windows

package cli

// HandleUpgradeSupervisorProbe reserves no arguments outside Windows.
func HandleUpgradeSupervisorProbe([]string) (bool, int) { return false, 0 }
