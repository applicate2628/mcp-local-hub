package api

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

var ErrWorkspacePruneSelectionChanged = errors.New("workspace changed since preview")

// WorkspacePruneCandidate binds a preview to the complete workspace row set
// and the orphan classification that justified selecting it.
type WorkspacePruneCandidate struct {
	workspace    string
	reason       WorkspaceOrphanReason
	lspRows      int
	hasSerena    bool
	registryPath string
	keys         [2]string
	rows         []WorkspaceEntry
	classify     ClassifyOpts
}

func (s WorkspacePruneCandidate) Workspace() string             { return s.workspace }
func (s WorkspacePruneCandidate) Reason() WorkspaceOrphanReason { return s.reason }
func (s WorkspacePruneCandidate) LSPRows() int                  { return s.lspRows }
func (s WorkspacePruneCandidate) HasSerena() bool               { return s.hasSerena }

// PlanWorkspacePrune releases the registry lock before filesystem inspection
// and confirmation. Each mutation phase must revalidate its own admission.
func (a *API) PlanWorkspacePrune(pruneDeadWorktrees bool, idle time.Duration) ([]WorkspacePruneCandidate, error) {
	registryPath, err := registryPathForRegister()
	if err != nil {
		return nil, err
	}
	rows, err := listAllWorkspaceRows(registryPath)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string][]WorkspaceEntry)
	paths := make(map[string]struct{})
	for _, row := range rows {
		byKey[row.WorkspaceKey] = append(byKey[row.WorkspaceKey], *row)
		if row.WorkspacePath != "" {
			paths[row.WorkspacePath] = struct{}{}
		}
	}
	now := time.Now()
	var candidates []WorkspacePruneCandidate
	for path := range paths {
		_, keys, err := workspacePruneKeys(path)
		if err != nil {
			return nil, err
		}
		var snapshot []WorkspaceEntry
		for _, key := range dedupeWorkspaceKeys(keys[0], keys[1]) {
			snapshot = append(snapshot, byKey[key]...)
		}
		if len(snapshot) == 0 {
			continue
		}
		candidate := WorkspacePruneCandidate{
			workspace: path, registryPath: registryPath, keys: keys, rows: orderedPruneRows(snapshot),
			classify: ClassifyOpts{PruneDeadWorktrees: pruneDeadWorktrees, IdleThreshold: idle, Now: now},
		}
		for _, row := range snapshot {
			if row.LastToolsCallAt.After(candidate.classify.LastToolsCallAt) {
				candidate.classify.LastToolsCallAt = row.LastToolsCallAt
			}
			if row.Language == SerenaLanguageSentinel {
				candidate.hasSerena = true
			} else {
				candidate.lspRows++
			}
		}
		if reason, orphan := ClassifyWorkspaceOrphan(path, candidate.classify); orphan {
			candidate.reason = reason
			candidates = append(candidates, candidate)
		}
	}
	slices.SortFunc(candidates, func(a, b WorkspacePruneCandidate) int { return strings.Compare(a.workspace, b.workspace) })
	return candidates, nil
}

func workspacePruneKeys(path string) (string, [2]string, error) {
	canonical, err := CanonicalWorkspacePathForCleanup(path)
	if err != nil {
		return "", [2]string{}, err
	}
	legacy, err := CanonicalWorkspacePathLegacyCompat(path)
	if err != nil {
		return "", [2]string{}, err
	}
	return canonical, [2]string{WorkspaceKey(canonical), WorkspaceKey(legacy)}, nil
}

func orderedPruneRows(rows []WorkspaceEntry) []WorkspaceEntry {
	slices.SortStableFunc(rows, func(a, b WorkspaceEntry) int {
		return cmp.Or(strings.Compare(a.WorkspaceKey, b.WorkspaceKey), strings.Compare(a.Language, b.Language))
	})
	return rows
}

func (s *WorkspacePruneCandidate) currentRows(reg *Registry) []WorkspaceEntry {
	var rows []WorkspaceEntry
	for _, key := range dedupeWorkspaceKeys(s.keys[0], s.keys[1]) {
		rows = append(rows, reg.ListByWorkspace(key)...)
	}
	return orderedPruneRows(rows)
}

func (s *WorkspacePruneCandidate) validate(reg *Registry, keys [2]string) error {
	_, currentKeys, err := workspacePruneKeys(s.workspace)
	if err != nil {
		return errors.Join(ErrWorkspacePruneSelectionChanged, err)
	}
	if reg.path != s.registryPath || keys != s.keys || currentKeys != s.keys {
		return fmt.Errorf("%w: workspace identity changed", ErrWorkspacePruneSelectionChanged)
	}
	if !reflect.DeepEqual(s.currentRows(reg), s.rows) {
		return fmt.Errorf("%w: registry rows or activity changed", ErrWorkspacePruneSelectionChanged)
	}
	opts := s.classify
	opts.Now = time.Now()
	if reason, orphan := ClassifyWorkspaceOrphan(s.workspace, opts); !orphan || reason != s.reason {
		return fmt.Errorf("%w: orphan classification changed", ErrWorkspacePruneSelectionChanged)
	}
	return nil
}
