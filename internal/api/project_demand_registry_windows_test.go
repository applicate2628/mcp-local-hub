//go:build windows

package api

import "testing"

func TestProjectDemandRegistryRefusesLegacyAliasWindows(t *testing.T) {
	testProjectDemandRegistryRefusesLegacyAlias(t, func(target, alias string) error {
		return createJunctionForTest(alias, target)
	})
}
