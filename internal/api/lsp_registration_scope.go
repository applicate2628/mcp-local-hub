package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ErrLSPRegistrationBusy indicates contention during a nonblocking claim.
var ErrLSPRegistrationBusy = errors.New("LSP registration busy")

var errLSPWorkspaceAbsent = errors.New("LSP workspace absent")

func (r *Registry) claimLSPRegistration(ctx context.Context, workspace, alias string, languages []string) (*LSPRegistrationLease, error) {
	keys := make([]LSPRegistrationKey, 0, len(languages))
	includeAlias := alias != "" && alias != workspace
	for _, lang := range languages {
		keys = append(keys, LSPRegistrationKey{WorkspaceKey: workspace, Language: lang})
		if includeAlias {
			keys = append(keys, LSPRegistrationKey{WorkspaceKey: alias, Language: lang})
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("LSP registration requires at least one language")
	}

	var lease *LSPRegistrationLease
	var err error
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		lease, err = r.AcquireLSPRegistrationLease(ctx, keys...)
	} else {
		var ok bool
		lease, ok, err = r.TryLSPRegistrationLease(keys...)
		if err == nil && !ok {
			return nil, ErrLSPRegistrationBusy
		}
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, lease.Release())
	}
	return lease, nil
}

// unregisterLSPTargets must be called with the registry lock held.
func (r *Registry) unregisterLSPTargets(workspace, alias string, languages []string) (active string, targets []string, err error) {
	canonical := r.ListByWorkspaceLSP(workspace)
	var legacy []WorkspaceEntry
	if alias != "" && alias != workspace {
		legacy = r.ListByWorkspaceLSP(alias)
	}

	active = workspace
	if len(canonical) == 0 {
		if len(legacy) == 0 {
			return "", nil, errLSPWorkspaceAbsent
		}
		active = alias
	}
	if len(languages) != 0 {
		return active, languages, nil
	}

	for _, entries := range [][]WorkspaceEntry{canonical, legacy} {
		for _, entry := range entries {
			targets = appendUniqueUnregisterLanguage(targets, entry.Language)
		}
	}
	return active, targets, nil
}

func sameLSPRegistrationTargets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	ac, bc := slices.Clone(a), slices.Clone(b)
	slices.Sort(ac)
	slices.Sort(bc)
	return slices.Equal(ac, bc)
}

func (r *Registry) lockLSPUnregistration(wsKey, legacyWSKey, canonical string, selection *WorkspacePruneCandidate, languages []string) (_ string, _ []string, _ func() error, _ func() error, err error) {
	keys := [2]string{wsKey, legacyWSKey}
	initialKey, initialTargets, err := func() (_ string, _ []string, err error) {
		unlock, err := r.Lock()
		if err != nil {
			return "", nil, err
		}
		defer ReleaseAndJoin(&err, unlock, "release registry lock")
		if err := r.Load(); err != nil {
			return "", nil, err
		}
		if selection != nil {
			if err := selection.validate(r, keys); err != nil {
				return "", nil, err
			}
		}
		key, targets, err := r.unregisterLSPTargets(wsKey, legacyWSKey, languages)
		if errors.Is(err, errLSPWorkspaceAbsent) {
			return "", nil, fmt.Errorf("workspace %s (key %s) is not registered", canonical, wsKey)
		}
		return key, slices.Clone(targets), err
	}()
	if err != nil {
		return "", nil, nil, nil, err
	}

	lease, err := r.claimLSPRegistration(context.Background(), wsKey, legacyWSKey, initialTargets)
	if err != nil {
		return "", nil, nil, nil, err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			releaseAndJoinApplied(&err, lease.Release, "release LSP registration lease", false)
		}
	}()
	unlock, err := r.Lock()
	if err != nil {
		return "", nil, nil, nil, err
	}
	defer func() {
		if !handedOff {
			ReleaseAndJoin(&err, unlock, "release registry lock")
		}
	}()
	if err := r.Load(); err != nil {
		return "", nil, nil, nil, err
	}
	if selection != nil {
		if err := selection.validate(r, keys); err != nil {
			return "", nil, nil, nil, err
		}
	}
	activeWSKey, targets, checkErr := r.unregisterLSPTargets(wsKey, legacyWSKey, languages)
	if checkErr != nil || activeWSKey != initialKey {
		return "", nil, nil, nil, ErrLSPRegistrationBusy
	}
	if !sameLSPRegistrationTargets(initialTargets, targets) {
		return "", nil, nil, nil, ErrLSPRegistrationBusy
	}
	handedOff = true
	return activeWSKey, targets, unlock, lease.Release, nil
}
