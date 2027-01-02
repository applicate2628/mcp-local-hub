package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcp-local-hub/internal/process"
)

// ErrLSPRuntimeAdmissionBlocked means an earlier ordinary backend still owns
// the row or its live listener cannot be ruled out.
var ErrLSPRuntimeAdmissionBlocked = errors.New("prior LSP runtime has not settled")

// LSPRuntimeProxyOwner identifies the retained ordinary proxy process. Only
// the Supervisor's original creator receipt can settle its epoch remotely.
type LSPRuntimeProxyOwner struct {
	PID       int    `yaml:"pid"`
	StartedAt string `yaml:"started_at"`
	Selector  string `yaml:"selector"`
}

func (owner LSPRuntimeProxyOwner) valid() bool {
	started, err := time.Parse(time.RFC3339Nano, owner.StartedAt)
	return owner.PID > 0 && err == nil && !started.IsZero() &&
		started.UTC().Format(time.RFC3339Nano) == owner.StartedAt && validProjectBindingSelector(owner.Selector)
}

func sameLSPRuntimeProxyOwner(a, b *LSPRuntimeProxyOwner) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// NewOwnedLSPRuntimeWriter binds a writer to the retained Windows proxy
// identity. Passing an identity supplies no creator closure proof.
func NewOwnedLSPRuntimeWriter(path string, registration LSPRuntimeRegistration, owner LSPRuntimeProxyOwner) LSPRuntimeWriter {
	return LSPRuntimeWriter{path: path, owner: registration, proxy: &owner}
}

func (r *Registry) ordinaryLSPRuntimeIndex(owner LSPRuntimeRegistration) (int, error) {
	if r == nil {
		return -1, ErrLSPRuntimeStale
	}
	index := -1
	for i, row := range r.Workspaces {
		if row.WorkspaceKey == owner.WorkspaceKey && row.Language == owner.Language {
			if index >= 0 || !owner.Matches(row) {
				return -1, ErrLSPRuntimeStale
			}
			index = i
		}
	}
	if index < 0 {
		return -1, ErrLSPRuntimeStale
	}
	return index, nil
}

func checkOrdinaryLSPRuntimeAdmission(entry WorkspaceEntry) error {
	state := lspRuntimeStateFromEntry(entry)
	if !state.valid(true) || state.ProxyOwner != nil || state.UnsettledCharge != "" {
		return ErrLSPRuntimeAdmissionBlocked
	}
	if state.charge() != "" && (entry.Port < 1 || portAvailable == nil || !portAvailable(entry.Port)) {
		return fmt.Errorf("%w: prior LSP proxy listener is not proven vacant", ErrLSPRuntimeAdmissionBlocked)
	}
	return nil
}

func (r *Registry) checkLSPProxyStartupLocked(entry WorkspaceEntry) (int, error) {
	owner := LSPRuntimeRegistration{WorkspaceKey: entry.WorkspaceKey, Language: entry.Language, RegistrationID: entry.LSPRegistrationID, Port: entry.Port}
	index, err := r.ordinaryLSPRuntimeIndex(owner)
	if err != nil {
		return -1, err
	}
	current := r.Workspaces[index]
	if !registrationRegistryRowsMatch(current, entry) {
		return -1, ErrLSPRuntimeStale
	}
	return index, checkOrdinaryLSPRuntimeAdmission(current)
}

// CheckLSPProxyStartupLocked checks an ordinary startup without writing.
// The caller holds the registry lock and has loaded it under that lock.
func (r *Registry) CheckLSPProxyStartupLocked(entry WorkspaceEntry) error {
	_, err := r.checkLSPProxyStartupLocked(entry)
	return err
}

// AdmitLSPProxyStartupLocked checks and configures the same ordinary row.
// The caller holds the registry lock and has loaded it under that lock.
func (r *Registry) AdmitLSPProxyStartupLocked(entry WorkspaceEntry) (WorkspaceEntry, error) {
	index, err := r.checkLSPProxyStartupLocked(entry)
	if err != nil {
		return WorkspaceEntry{}, err
	}
	current := &r.Workspaces[index]
	state := lspRuntimeStateFromEntry(*current)
	state.clearCharge()
	state.putLifecycle(LifecycleConfigured, "", time.Time{}, time.Time{})
	state.putEntry(current)
	_, err = r.saveRegistryRows("ordinary LSP proxy startup")
	return *current, err
}

// SettleOrdinaryCreator clears the ordinary epoch still owned by this exact
// closed proxy. A base writer selects the current epoch after matching the
// original creator; an epoch-bound writer requires its own epoch.
func (w LSPRuntimeWriter) SettleOrdinaryCreator(ctx context.Context, proof *process.CreatorSettlement) error {
	if w.project != nil || w.proxy == nil || !w.proxy.valid() {
		return ErrLSPRuntimeStale
	}
	closed := proof.Snapshot()
	if closed.OriginalPID != w.proxy.PID || closed.OriginalStartedAt != w.proxy.StartedAt ||
		!closed.DirectWaitComplete || !closed.CurrentMembersExited || !closed.HandlesClosed ||
		!closed.OriginalExitCodeKnown || closed.EvidenceSHA256 == "" {
		return ErrLSPRuntimeStale
	}
	_, err := w.accessRuntime(ctx, lspRuntimeAccess{}, func(_ *Registry, _ *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if current.Epoch == "" {
			return false, nil
		}
		if w.epoch != "" && current.Epoch != w.epoch {
			return false, ErrLSPRuntimeStale
		}
		// accessRuntime matched the retained proxy identity under this lock.
		current.clearCharge()
		if current.Lifecycle == LifecycleStarting || current.Lifecycle == LifecycleActive {
			current.putLifecycle(LifecycleConfigured, "", time.Time{}, time.Time{})
		}
		return true, nil
	})
	return err
}
