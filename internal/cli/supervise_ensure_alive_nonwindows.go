//go:build !windows

package cli

import "context"

func newEnsureAliveOwnerTaskPrepare(context.Context, windowsCanonicalEntryCommandInput) ensureAliveOwnerTaskPrepare {
	return prepareEnsureAliveLegacyOwnerTask
}
