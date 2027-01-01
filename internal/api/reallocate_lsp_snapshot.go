package api

import (
	"context"
	"strings"
)

// HoldLSPReallocationSnapshot transfers any acquired lease to the caller,
// even if the snapshot read fails. The caller must release it after delivery.
func HoldLSPReallocationSnapshot(registryPath, intentPath string, original SupervisorDaemon) (*SupervisorIntentFile, *LSPRegistrationLease, error) {
	key := canonicalIntentTaskKey(original.TaskName)
	path := lspDescriptorArgValue(original.Args, "--workspace")
	language := lspDescriptorArgValue(original.Args, "--language")
	if !IsWorkspaceLSPProxyDescriptor(original) || key == "" || strings.TrimSpace(path) == "" ||
		language == "" || language != strings.TrimSpace(language) {
		return nil, nil, ErrLSPReallocationStale
	}

	canonical, err := CanonicalWorkspacePathForCleanup(path)
	if err != nil || canonical == "" {
		return nil, nil, ErrLSPReallocationStale
	}
	legacy, err := CanonicalWorkspacePathLegacyCompat(path)
	if err != nil || legacy == "" {
		return nil, nil, ErrLSPReallocationStale
	}
	workspace, alias := WorkspaceKey(canonical), WorkspaceKey(legacy)
	if key != canonicalIntentTaskKey(LSPIntentTaskNameForWorkspaceLanguage(workspace, language)) &&
		key != canonicalIntentTaskKey(LSPIntentTaskNameForWorkspaceLanguage(alias, language)) {
		return nil, nil, ErrLSPReallocationStale
	}

	r := NewRegistry(registryPath)
	lease, err := r.claimLSPRegistration(context.Background(), workspace, alias, []string{language})
	if err != nil {
		return nil, nil, err
	}
	f, err := readLSPReallocationSnapshot(r, intentPath, key, workspace, alias, language)
	if err != nil {
		return nil, lease, err
	}
	return f, lease, nil
}

func readLSPReallocationSnapshot(r *Registry, intentPath, key, workspace, alias, language string) (_ *SupervisorIntentFile, err error) {
	unlock, locked, err := r.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrLSPRegistrationBusy
	}
	defer ReleaseAndJoin(&err, unlock, "read LSP reallocation snapshot")

	if err := r.Load(); err != nil {
		return nil, err
	}
	f, err := ReadSupervisorIntent(intentPath)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, ErrLSPReallocationStale
	}

	match := -1
	for i, d := range f.Daemons {
		if canonicalIntentTaskKey(d.TaskName) != key {
			continue
		}
		if match >= 0 {
			return nil, ErrLSPReallocationStale
		}
		match = i
	}

	covered := func(row WorkspaceEntry) bool {
		return row.Language == language && (row.WorkspaceKey == workspace || row.WorkspaceKey == alias)
	}
	if match < 0 {
		for _, row := range r.Workspaces {
			if canonicalIntentTaskKey(row.TaskName) == key || covered(row) {
				return nil, ErrLSPReallocationStale
			}
		}
		return f, nil
	}

	d := f.Daemons[match]
	id := d.LSPRegistrationID
	port, ok := EffectiveDaemonPort(d)
	if !IsWorkspaceLSPProxyDescriptor(d) || id != strings.TrimSpace(id) ||
		lspDescriptorArgValue(d.Args, "--language") != language || !ok || port < 1 || port > 65535 {
		return nil, ErrLSPReallocationStale
	}
	i, err := findDynamicPoolPortRow(r.Workspaces, key, d.TaskName, true)
	if err != nil || i < 0 || i >= len(r.Workspaces) {
		return nil, ErrLSPReallocationStale
	}
	row := r.Workspaces[i]
	if !covered(row) || canonicalIntentTaskKey(row.TaskName) != key ||
		row.LSPRegistrationID != id || row.Port != port {
		return nil, ErrLSPReallocationStale
	}
	return f, nil
}

// SameLSPReallocationDescriptor compares the full dispatch identity, including
// registration generation, while allowing the existing task-name spellings.
func SameLSPReallocationDescriptor(a, b SupervisorDaemon) bool {
	if !IsWorkspaceLSPProxyDescriptor(a) || !IsWorkspaceLSPProxyDescriptor(b) {
		return false
	}
	a.TaskName = canonicalIntentTaskKey(a.TaskName)
	b.TaskName = canonicalIntentTaskKey(b.TaskName)
	return supervisorIntentTargetFingerprint(&a) == supervisorIntentTargetFingerprint(&b)
}

// MovedLSPReallocationDescriptor uses the existing port/argv rewrite on a copy.
func MovedLSPReallocationDescriptor(d SupervisorDaemon, port int) (SupervisorDaemon, bool) {
	if !IsWorkspaceLSPProxyDescriptor(d) {
		return SupervisorDaemon{}, false
	}
	f, ok := CloneIntentWithReallocatedPort(&SupervisorIntentFile{Daemons: []SupervisorDaemon{d}}, d.TaskName, port)
	if !ok {
		return SupervisorDaemon{}, false
	}
	return f.Daemons[0], true
}
