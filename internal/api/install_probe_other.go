//go:build !windows

package api

func resolveKiCadMarketplaceInstall(*MarketplaceEntry, string) (kiCadInstallBinding, string) {
	return kiCadInstallBinding{}, "the KiCad Marketplace installation probe requires Windows"
}
