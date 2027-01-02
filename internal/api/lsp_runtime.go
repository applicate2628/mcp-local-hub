package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrLSPColdStartSlotsBusy identifies a retryable cold-start capacity refusal.
var ErrLSPColdStartSlotsBusy = errors.New("cold-start slots busy")

// ErrLSPRuntimeStale identifies a replacement registration, attempt or epoch.
var ErrLSPRuntimeStale = errors.New("stale LSP runtime registration or epoch")

type lspColdStartSlotsBusyError struct{ warming int }

func (e lspColdStartSlotsBusyError) Error() string {
	return fmt.Sprintf("LSP cold-start slots busy (%d backends warming); retry in ~30s", e.warming)
}

func (e lspColdStartSlotsBusyError) Unwrap() error { return ErrLSPColdStartSlotsBusy }

type lspRuntimeState struct {
	Epoch              string                `yaml:"epoch,omitempty"`
	UnsettledCharge    string                `yaml:"unsettled_charge,omitempty"`
	Lifecycle          string                `yaml:"lifecycle,omitempty"`
	LastMaterializedAt time.Time             `yaml:"last_materialized_at,omitempty"`
	LastToolsCallAt    time.Time             `yaml:"last_tools_call_at,omitempty"`
	LastError          string                `yaml:"last_error,omitempty"`
	ProxyOwner         *LSPRuntimeProxyOwner `yaml:"proxy_owner,omitempty"`
}

func lspRuntimeStateFromEntry(e WorkspaceEntry) lspRuntimeState {
	return lspRuntimeState{
		Epoch: e.LSPRuntimeEpoch, UnsettledCharge: e.LSPUnsettledCharge, Lifecycle: e.Lifecycle,
		LastMaterializedAt: e.LastMaterializedAt, LastToolsCallAt: e.LastToolsCallAt, LastError: e.LastError,
		ProxyOwner: e.LSPRuntimeProxyOwner,
	}
}

func (s lspRuntimeState) putEntry(e *WorkspaceEntry) {
	e.LSPRuntimeEpoch, e.LSPUnsettledCharge = s.Epoch, s.UnsettledCharge
	e.Lifecycle, e.LastError = s.Lifecycle, s.LastError
	e.LastMaterializedAt, e.LastToolsCallAt = s.LastMaterializedAt, s.LastToolsCallAt
	e.LSPRuntimeProxyOwner = s.ProxyOwner
}

func (s *lspRuntimeState) clearCharge() {
	s.Epoch, s.UnsettledCharge, s.ProxyOwner = "", "", nil
}

func (s *lspRuntimeState) putLifecycle(state, lastError string, materializedAt, toolsCallAt time.Time) {
	s.Lifecycle = state
	if len(lastError) > MaxLastErrorBytes {
		lastError = lastError[:MaxLastErrorBytes]
	}
	s.LastError = lastError
	if !materializedAt.IsZero() {
		s.LastMaterializedAt = materializedAt.UTC()
	}
	if !toolsCallAt.IsZero() {
		s.LastToolsCallAt = toolsCallAt.UTC()
	}
}

func (s lspRuntimeState) charge() string {
	if s.UnsettledCharge != "" {
		return s.UnsettledCharge
	}
	if s.Lifecycle == LifecycleStarting || s.Lifecycle == LifecycleActive {
		return s.Lifecycle
	}
	return ""
}

func (s lspRuntimeState) valid(allowLegacy bool) bool {
	if s.Epoch != strings.TrimSpace(s.Epoch) {
		return false
	}
	if s.ProxyOwner != nil && (!allowLegacy || s.Epoch == "" || !s.ProxyOwner.valid()) {
		return false
	}
	if s.UnsettledCharge != "" {
		return s.Epoch != "" && s.Lifecycle == LifecycleFailed &&
			(s.UnsettledCharge == LifecycleStarting || s.UnsettledCharge == LifecycleActive)
	}
	if s.charge() != "" {
		return s.Epoch != "" || allowLegacy
	}
	return s.Epoch == ""
}

// LSPRuntimeWriter binds updates to the original registration and, after
// reservation, to one materialized backend epoch.
type LSPRuntimeWriter struct {
	path    string
	owner   LSPRuntimeRegistration
	project *ProjectProxyBootstrapV1
	proxy   *LSPRuntimeProxyOwner
	epoch   string
}

func NewLSPRuntimeWriter(path string, owner LSPRuntimeRegistration) LSPRuntimeWriter {
	return LSPRuntimeWriter{path: path, owner: owner}
}

func NewProjectProxyRuntimeWriter(b ProjectProxyBootstrapV1) LSPRuntimeWriter {
	return LSPRuntimeWriter{path: b.RegistryPath, project: &b}
}

// HasMaterializedEpoch reports whether the writer names an exact reservation.
// It does not establish that the reservation reached durable storage.
func (w LSPRuntimeWriter) HasMaterializedEpoch() bool { return w.epoch != "" }

// ReconcileUnstartedReservation settles a possible reservation after the
// caller refused native creation. A different epoch is left untouched.
func (w LSPRuntimeWriter) ReconcileUnstartedReservation(ctx context.Context) error {
	if !w.HasMaterializedEpoch() {
		return ErrLSPRuntimeStale
	}
	_, err := w.accessRuntime(ctx, lspRuntimeAccess{}, func(_ *Registry, _ *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if current.Epoch != w.epoch {
			return false, nil
		}
		if current.Lifecycle != LifecycleStarting || current.UnsettledCharge != "" {
			return false, errors.New("cannot release an LSP reservation with backend activity")
		}
		current.clearCharge()
		current.putLifecycle(LifecycleConfigured, "", time.Time{}, time.Time{})
		return true, nil
	})
	return err
}

func (w LSPRuntimeWriter) PutLifecycle(state, lastError string) error {
	return w.PutLifecycleWithTimestamps(state, lastError, time.Time{}, time.Time{})
}

func (w LSPRuntimeWriter) PutLifecycleWithTimestamps(state, lastError string, materializedAt, toolsCallAt time.Time) error {
	if w.project == nil && w.epoch == "" {
		return NewRegistry(w.path).putLifecycle(w.owner.WorkspaceKey, w.owner.Language, &w.owner, state, lastError, materializedAt, toolsCallAt)
	}
	return w.updateEpoch(func(current *lspRuntimeState) error {
		switch state {
		case LifecycleConfigured, LifecycleFailed, LifecycleMissing:
			current.clearCharge()
		case LifecycleStarting, LifecycleActive:
			if current.UnsettledCharge != "" {
				return ErrLSPRuntimeStale
			}
		default:
			return fmt.Errorf("unsupported LSP runtime lifecycle %q", state)
		}
		current.putLifecycle(state, lastError, materializedAt, toolsCallAt)
		return nil
	})
}

func (w LSPRuntimeWriter) PutLastToolsCallAt(toolsCallAt time.Time) error {
	if toolsCallAt.IsZero() {
		return nil
	}
	if w.project == nil && w.epoch == "" {
		return NewRegistry(w.path).putLastToolsCallAt(w.owner.WorkspaceKey, w.owner.Language, &w.owner, toolsCallAt)
	}
	return w.updateEpoch(func(current *lspRuntimeState) error {
		current.LastToolsCallAt = toolsCallAt.UTC()
		return nil
	})
}

// PutUnsettled marks failure while retaining the original capacity charge.
func (w LSPRuntimeWriter) PutUnsettled(lastError string) error {
	return w.updateEpoch(func(current *lspRuntimeState) error {
		charge := current.charge()
		if charge == "" {
			return ErrLSPRuntimeStale
		}
		current.UnsettledCharge = charge
		current.putLifecycle(LifecycleFailed, lastError, time.Time{}, time.Time{})
		return nil
	})
}

func (w LSPRuntimeWriter) updateEpoch(update func(*lspRuntimeState) error) error {
	if w.epoch == "" {
		return ErrLSPRuntimeStale
	}
	_, err := w.accessRuntime(context.Background(), lspRuntimeAccess{}, func(_ *Registry, _ *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if current.Epoch != w.epoch {
			return false, ErrLSPRuntimeStale
		}
		err := update(current)
		return err == nil, err
	})
	return err
}

// ReserveMaterializedSlot serializes admission across both runtime stores.
// The callbacks must be bounded and must not reenter the registry owner.
// On a save or readback error, bound may identify the attempted epoch even
// when applied is false. The attempted epoch alone grants no backend creation.
func (w LSPRuntimeWriter) ReserveMaterializedSlot(ctx context.Context, hardCap, coldLimit int, joiningOwnFlight func() bool, ordinaryPortLive func(int) bool) (bound LSPRuntimeWriter, applied bool, err error) {
	limited := hardCap > 0 || coldLimit > 0
	access := lspRuntimeAccess{admitProject: true, readDemand: limited}
	applied, err = w.accessRuntime(ctx, access, func(reg *Registry, file *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if w.epoch != "" && w.epoch != current.Epoch {
			return false, ErrLSPRuntimeStale
		}
		if current.UnsettledCharge != "" {
			return false, errors.New("LSP backend settlement remains unconfirmed")
		}
		if current.Epoch != "" {
			if joiningOwnFlight == nil || !joiningOwnFlight() {
				return false, errors.New("LSP backend already has a materialized slot")
			}
			bound = w
			bound.epoch = current.Epoch
			return false, nil
		}
		if limited {
			total, cold, err := w.countSlots(reg, file, ordinaryPortLive)
			if err != nil {
				return false, err
			}
			if hardCap > 0 && total >= hardCap {
				return false, fmt.Errorf("materialized LSP backend cap reached: %d active/starting backends, cap %d", total, hardCap)
			}
			if coldLimit > 0 && cold >= coldLimit {
				return false, lspColdStartSlotsBusyError{warming: cold}
			}
		}
		bound = w
		bound.epoch = rand.Text()
		current.Epoch = bound.epoch
		current.ProxyOwner = w.proxy
		current.putLifecycle(LifecycleStarting, "", time.Time{}, time.Time{})
		return true, nil
	})
	return bound, applied, err
}

func (w LSPRuntimeWriter) countSlots(reg *Registry, file *projectDemandRegistryFile, ordinaryPortLive func(int) bool) (total, cold int, err error) {
	count := func(current lspRuntimeState, live func() bool) {
		charge := current.charge()
		if charge == "" || (current.UnsettledCharge == "" && current.ProxyOwner == nil && !live()) {
			return
		}
		total++
		if charge == LifecycleStarting {
			cold++
		}
	}
	for _, row := range reg.LSPEntries() {
		if w.project == nil && row.WorkspaceKey == w.owner.WorkspaceKey && row.Language == w.owner.Language {
			continue
		}
		state := lspRuntimeStateFromEntry(row)
		if !state.valid(true) {
			return 0, 0, errProjectDemandRegistryInvalid
		}
		count(state, func() bool { return row.Port > 0 && (ordinaryPortLive == nil || ordinaryPortLive(row.Port)) })
	}
	for _, row := range file.Projects {
		if row.Runtime == nil || (w.project != nil && row.Attempt != nil && row.Attempt.AttemptID == w.project.AttemptID) {
			continue
		}
		count(*row.Runtime, func() bool { return true })
	}
	return total, cold, nil
}

// IsStarting reports the current Starting state of this owner.
func (w LSPRuntimeWriter) IsStarting(ctx context.Context) (starting bool, err error) {
	_, err = w.accessRuntime(ctx, lspRuntimeAccess{}, func(_ *Registry, _ *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if w.epoch != "" && current.Epoch != w.epoch {
			return false, ErrLSPRuntimeStale
		}
		starting = current.Lifecycle == LifecycleStarting
		return false, nil
	})
	if errors.Is(err, ErrLSPRuntimeStale) && w.project == nil && w.epoch == "" {
		return false, nil
	}
	return starting, err
}

// WithBackendCreate fences native acquisition in the command's actual
// working directory. The caller retains any acquired owner and handles
// handshake after return.
func (w LSPRuntimeWriter) WithBackendCreate(ctx context.Context, directory string, create func() error) error {
	if w.project == nil || w.epoch == "" || create == nil {
		return ErrLSPRuntimeStale
	}
	createInProject := func() error {
		if err := verifyProjectBindingRoot(directory, w.project.Selector); err != nil {
			return fmt.Errorf("automatic backend working directory does not match its project: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return create()
	}
	_, err := w.accessRuntime(ctx, lspRuntimeAccess{admitProject: true, create: createInProject}, func(_ *Registry, _ *projectDemandRegistryFile, current *lspRuntimeState) (bool, error) {
		if current.Epoch != w.epoch || current.Lifecycle != LifecycleStarting || current.UnsettledCharge != "" {
			return false, ErrLSPRuntimeStale
		}
		return false, nil
	})
	return err
}

type lspRuntimeAccess struct {
	admitProject bool
	readDemand   bool
	create       func() error
}

func (w LSPRuntimeWriter) accessRuntime(ctx context.Context, access lspRuntimeAccess, update func(*Registry, *projectDemandRegistryFile, *lspRuntimeState) (bool, error)) (applied bool, err error) {
	if ctx == nil || w.path == "" {
		return false, ErrLSPRuntimeStale
	}
	reg := NewRegistry(w.path)
	if w.project != nil {
		projectAccess := projectDemandRegistryAccess{requireTrust: access.admitProject, fenceStop: access.admitProject, bind: access.create}
		applied, err := reg.accessProjectProxyReservation(ctx, *w.project, projectDemandConfirmed, projectAccess, func(reg *Registry, file *projectDemandRegistryFile, index int) (bool, error) {
			var current lspRuntimeState
			if file.Projects[index].Runtime != nil {
				current = *file.Projects[index].Runtime
			}
			changed, err := update(reg, file, &current)
			if changed && err == nil {
				file.Projects[index].Runtime = &current
			}
			return changed, err
		})
		if errors.Is(err, errProjectDemandRegistryChanged) {
			err = errors.Join(ErrLSPRuntimeStale, err)
		}
		return applied, err
	}

	ctx, cancel := context.WithTimeout(ctx, DefaultReconcileTimeout)
	defer cancel()
	unlock, err := lockLSPRegistrationRegistry(ctx, reg)
	if err != nil {
		return false, err
	}
	defer func() { releaseAndJoinApplied(&err, unlock, "release LSP runtime registry lock", applied) }()
	if err := reg.Load(); err != nil {
		return false, err
	}
	index, err := reg.ordinaryLSPRuntimeIndex(w.owner)
	if err != nil {
		return false, err
	}
	entry := &reg.Workspaces[index]
	current := lspRuntimeStateFromEntry(*entry)
	if !current.valid(true) {
		return false, errProjectDemandRegistryInvalid
	}
	if current.Epoch != "" && !sameLSPRuntimeProxyOwner(current.ProxyOwner, w.proxy) {
		return false, ErrLSPRuntimeStale
	}
	if w.proxy != nil {
		if !w.proxy.valid() {
			return false, ErrLSPRuntimeStale
		}
		if err := verifyProjectBindingRoot(entry.WorkspacePath, w.proxy.Selector); err != nil {
			return false, errors.Join(ErrLSPRuntimeStale, err)
		}
	}
	var demand projectDemandRegistryFile
	if access.readDemand {
		demand, _, err = reg.readProjectDemandRegistry()
		if err != nil {
			return false, err
		}
	}
	changed, err := update(reg, &demand, &current)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil || !changed {
		return false, err
	}
	current.putEntry(entry)
	applied, err = reg.saveRegistryRows("LSP runtime save")
	if err == nil {
		err = ctx.Err()
	}
	return applied, err
}
