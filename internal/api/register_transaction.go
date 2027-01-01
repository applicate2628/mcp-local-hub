package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
)

type registrationTransactionState string

const (
	registrationTransactionOpen       registrationTransactionState = "open"
	registrationTransactionCommitted  registrationTransactionState = "committed"
	registrationTransactionRolledBack registrationTransactionState = "rolled-back"
)

type compensation func() error
type finalizer func() error
type afterCommitObserver func() error

type namedCompensation struct {
	label  string
	undo   compensation
	active bool
}

type namedFinalizer struct {
	label  string
	close  finalizer
	active bool
}

type namedAfterCommitObserver struct {
	label   string
	observe afterCommitObserver
}

type transactionMark struct {
	steps     int
	resources int
	observers int
}

type compensationToken int
type finalizerToken int

type registrationTransactionOutcome struct {
	State       registrationTransactionState
	Err         error
	ObserverErr error
}

func (o registrationTransactionOutcome) Committed() bool {
	return o.State == registrationTransactionCommitted && o.Err == nil
}

type registrationTransaction struct {
	lspOwner  *lspMutationOwner
	state     registrationTransactionState
	steps     []namedCompensation
	resources []namedFinalizer
	observers []namedAfterCommitObserver
}

func newRegistrationTransaction() *registrationTransaction {
	return &registrationTransaction{state: registrationTransactionOpen}
}

func (t *registrationTransaction) Mark() transactionMark {
	if t == nil {
		return transactionMark{}
	}
	return transactionMark{
		steps:     len(t.steps),
		resources: len(t.resources),
		observers: len(t.observers),
	}
}

func (t *registrationTransaction) AddCompensation(label string, undo compensation) {
	t.AddTrackedCompensation(label, undo)
}

func (t *registrationTransaction) AddTrackedCompensation(label string, undo compensation) compensationToken {
	if t == nil || t.state != registrationTransactionOpen || undo == nil {
		return compensationToken(-1)
	}
	t.steps = append(t.steps, namedCompensation{label: label, undo: undo, active: true})
	return compensationToken(len(t.steps) - 1)
}

func (t *registrationTransaction) DisarmCompensation(token compensationToken) error {
	if t == nil {
		return errors.New("registration transaction is nil")
	}
	index := int(token)
	if index < 0 || index >= len(t.steps) {
		return fmt.Errorf("registration transaction: invalid compensation token %d", index)
	}
	t.steps[index].active = false
	return nil
}

func (t *registrationTransaction) AddFinalizer(label string, close finalizer) finalizerToken {
	if t == nil || t.state != registrationTransactionOpen || close == nil {
		return finalizerToken(-1)
	}
	t.resources = append(t.resources, namedFinalizer{label: label, close: close, active: true})
	return finalizerToken(len(t.resources) - 1)
}

func (t *registrationTransaction) AddAfterCommit(label string, observe afterCommitObserver) {
	if t == nil || t.state != registrationTransactionOpen || observe == nil {
		return
	}
	t.observers = append(t.observers, namedAfterCommitObserver{label: label, observe: observe})
}

func (t *registrationTransaction) AddSuccessOutput(label string, w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	capturedArgs := append([]any(nil), args...)
	t.AddAfterCommit(label, func() error {
		_, err := fmt.Fprintf(w, format, capturedArgs...)
		return err
	})
}

func (t *registrationTransaction) Release(token finalizerToken) error {
	if t == nil {
		return nil
	}
	index := int(token)
	if index < 0 || index >= len(t.resources) {
		return fmt.Errorf("registration transaction: invalid finalizer token %d", index)
	}
	resource := &t.resources[index]
	if !resource.active {
		return nil
	}
	resource.active = false
	return labeledTransactionError("finalizer", resource.label, resource.close())
}

func (t *registrationTransaction) ReleaseSince(mark transactionMark) error {
	if t == nil {
		return nil
	}
	if mark.resources < 0 || mark.resources > len(t.resources) {
		return fmt.Errorf("registration transaction: invalid resource mark %d", mark.resources)
	}
	var joined error
	for i := len(t.resources) - 1; i >= mark.resources; i-- {
		resource := &t.resources[i]
		if !resource.active {
			continue
		}
		resource.active = false
		joined = errors.Join(joined, labeledTransactionError("finalizer", resource.label, resource.close()))
	}
	t.resources = t.resources[:mark.resources]
	return joined
}

func (t *registrationTransaction) RollbackTo(mark transactionMark) error {
	if t == nil {
		return nil
	}
	if t.state != registrationTransactionOpen {
		return fmt.Errorf("registration transaction: rollback-to after %s settlement", t.state)
	}
	if mark.steps < 0 || mark.steps > len(t.steps) ||
		mark.resources < 0 || mark.resources > len(t.resources) ||
		mark.observers < 0 || mark.observers > len(t.observers) {
		return fmt.Errorf(
			"registration transaction: invalid rollback mark steps=%d resources=%d observers=%d",
			mark.steps, mark.resources, mark.observers,
		)
	}
	var joined error
	for i := len(t.steps) - 1; i >= mark.steps; i-- {
		step := &t.steps[i]
		if !step.active {
			continue
		}
		step.active = false
		if err := t.checkLSPMutation(); err != nil {
			joined = errors.Join(joined, labeledTransactionError("compensation withheld", step.label, err))
			continue
		}
		joined = errors.Join(joined, labeledTransactionError("compensation", step.label, step.undo()))
	}
	t.steps = t.steps[:mark.steps]
	joined = errors.Join(joined, t.ReleaseSince(mark))
	t.observers = t.observers[:mark.observers]
	return joined
}

func (t *registrationTransaction) Fail(cause error) registrationTransactionOutcome {
	if t == nil {
		return registrationTransactionOutcome{State: registrationTransactionRolledBack, Err: cause}
	}
	if t.state != registrationTransactionOpen {
		return registrationTransactionOutcome{
			State: t.state,
			Err:   errors.Join(cause, fmt.Errorf("registration transaction already settled as %s", t.state)),
		}
	}
	rollbackErr := t.RollbackTo(transactionMark{})
	t.state = registrationTransactionRolledBack
	return registrationTransactionOutcome{State: t.state, Err: errors.Join(cause, rollbackErr)}
}

func (t *registrationTransaction) Commit() registrationTransactionOutcome {
	if t == nil {
		return registrationTransactionOutcome{
			State: registrationTransactionRolledBack,
			Err:   errors.New("registration transaction is nil"),
		}
	}
	if t.state != registrationTransactionOpen {
		return registrationTransactionOutcome{
			State: t.state,
			Err:   fmt.Errorf("registration transaction already settled as %s", t.state),
		}
	}
	finalizerErr := t.ReleaseSince(transactionMark{})
	if finalizerErr != nil {
		rollbackErr := t.RollbackTo(transactionMark{})
		t.state = registrationTransactionRolledBack
		return registrationTransactionOutcome{State: t.state, Err: errors.Join(finalizerErr, rollbackErr)}
	}
	return t.finishCommit(nil)
}

// CommitForward settles a transaction whose externally-owned target already
// applied and therefore cannot be rolled back safely. Finalizers and observers
// still run, but a finalizer failure is retained instead of activating stale
// compensations for independent owners.
func (t *registrationTransaction) CommitForward() registrationTransactionOutcome {
	if t == nil {
		return registrationTransactionOutcome{
			State: registrationTransactionRolledBack,
			Err:   errors.New("registration transaction is nil"),
		}
	}
	if t.state != registrationTransactionOpen {
		return registrationTransactionOutcome{
			State: t.state,
			Err:   fmt.Errorf("registration transaction already settled as %s", t.state),
		}
	}
	return t.finishCommit(t.ReleaseSince(transactionMark{}))
}

func (t *registrationTransaction) finishCommit(finalizerErr error) registrationTransactionOutcome {
	observers := append([]namedAfterCommitObserver(nil), t.observers...)
	for i := range t.steps {
		t.steps[i].active = false
	}
	t.steps = nil
	t.resources = nil
	t.observers = nil
	t.state = registrationTransactionCommitted
	var observerErr error
	for _, observer := range observers {
		observerErr = errors.Join(
			observerErr,
			labeledTransactionError("after-commit observer", observer.label, observer.observe()),
		)
	}
	return registrationTransactionOutcome{State: t.state, Err: finalizerErr, ObserverErr: observerErr}
}

func labeledTransactionError(kind, label string, err error) error {
	if err == nil {
		return nil
	}
	if label == "" {
		label = "unnamed"
	}
	return fmt.Errorf("%s %s: %w", kind, label, err)
}

var errRegistrationRegistryRowChanged = errors.New("registration registry row changed")

// registrationRegistryRowChange tracks one registration's writes to one LSP row.
// The registry lock is held during all forward writes, but must be released
// before starting or reconciling the proxy. The row ID distinguishes another
// registration even if it later writes the same configuration to the same key.
type registrationRegistryRowChange struct {
	prior     WorkspaceEntry
	hadPrior  bool
	confirmed WorkspaceEntry
	attempted WorkspaceEntry
}

func beginRegistrationRegistryRowChange(entry *WorkspaceEntry, prior WorkspaceEntry, hadPrior bool) registrationRegistryRowChange {
	entry.LSPRegistrationID = rand.Text()
	return registrationRegistryRowChange{prior: cloneRegistryRow(prior), hadPrior: hadPrior}
}

// save runs after PutLSP while the caller holds the registry lock. Keep the
// attempted postimage until Save confirms it: the atomic writer can report an
// error after publishing, in which case rollback must recognize either image.
func (change *registrationRegistryRowChange) save(reg registryRollbackStore, entry WorkspaceEntry) error {
	if change == nil {
		return reg.Save()
	}
	change.attempted = cloneRegistryRow(entry)
	if err := reg.Save(); err != nil {
		return err
	}
	change.confirmed = change.attempted
	change.attempted = WorkspaceEntry{}
	return nil
}

type registryRollbackStore interface {
	TryLock() (func() error, bool, error)
	Load() error
	Get(string, string) (WorkspaceEntry, bool)
	PutLSP(WorkspaceEntry) error
	Remove(string, string)
	Save() error
}

func (change *registrationRegistryRowChange) rollback(reg registryRollbackStore) (err error) {
	return change.rollbackUsing(reg, func() (func() error, error) {
		release, locked, err := reg.TryLock()
		if err != nil {
			return nil, fmt.Errorf("try-lock registry for rollback: %w", err)
		}
		if !locked {
			return nil, fmt.Errorf("try-lock registry for rollback: lock is busy")
		}
		return release, nil
	}, nil)
}

func (change *registrationRegistryRowChange) rollbackProjectEnrollment(ctx context.Context, reg *Registry) error {
	return change.rollbackUsing(reg, func() (func() error, error) {
		release, err := lockLSPRegistrationRegistry(ctx, reg)
		if err != nil {
			return nil, fmt.Errorf("lock registry for project enrollment rollback: %w", err)
		}
		return release, nil
	}, func(key, language string) error {
		seen := false
		for _, row := range reg.Workspaces {
			if row.WorkspaceKey == key && row.Language == language {
				if seen {
					return errRegistrationRegistryRowChanged
				}
				seen = true
			}
		}
		return ctx.Err()
	})
}

func (change *registrationRegistryRowChange) rollbackUsing(reg registryRollbackStore, lock func() (func() error, error), validate func(string, string) error) (err error) {
	written := change.confirmed
	if change.attempted.LSPRegistrationID != "" {
		written = change.attempted
	}
	if written.LSPRegistrationID == "" {
		return nil
	}
	key, language := written.WorkspaceKey, written.Language
	release, err := lock()
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, labeledTransactionError("finalizer", "release rollback registry lock", release()))
	}()
	if err := reg.Load(); err != nil {
		return fmt.Errorf("load registry for rollback: %w", err)
	}
	if validate != nil {
		if err := validate(key, language); err != nil {
			return fmt.Errorf("verify registry row %s/%s for rollback: %w", key, language, err)
		}
	}
	current, present := reg.Get(key, language)
	if present == change.hadPrior && (!present || registrationRegistryRowsMatch(current, change.prior)) {
		return nil
	}
	if !present || (!registrationRegistryRowsMatch(current, written) &&
		(change.confirmed.LSPRegistrationID == "" || !registrationRegistryRowsMatch(current, change.confirmed))) {
		return fmt.Errorf("restore registry row %s/%s: %w", key, language, errRegistrationRegistryRowChanged)
	}
	if change.hadPrior {
		if err := reg.PutLSP(change.prior); err != nil {
			return fmt.Errorf("restore prior registry row: %w", err)
		}
	} else {
		reg.Remove(key, language)
	}
	if err := reg.Save(); err != nil {
		return fmt.Errorf("save registry rollback: %w", err)
	}
	return nil
}

// registrationRegistryRow reads the locked, freshly loaded registry before a
// continuation can publish receipts or bind the row after proxy readiness.
func (r *Registry) registrationRegistryRow(expected WorkspaceEntry) (WorkspaceEntry, error) {
	current, present := r.Get(expected.WorkspaceKey, expected.Language)
	if !present || !registrationRegistryRowsMatch(current, expected) {
		return WorkspaceEntry{}, fmt.Errorf("continue registry row %s/%s: %w", expected.WorkspaceKey, expected.Language, errRegistrationRegistryRowChanged)
	}
	return current, nil
}

func (r *Registry) checkRegistrationRegistryContinuation(expected WorkspaceEntry) error {
	if err := r.checkLSPRegistrationContinuation(expected); err != nil {
		return err
	}
	_, err := r.registrationRegistryRow(expected)
	return err
}

func registrationRegistryRowsMatch(current, expected WorkspaceEntry) bool {
	if !maps.Equal(current.ClientEntries, expected.ClientEntries) {
		return false
	}
	current.ClientEntries, expected.ClientEntries = nil, nil
	// The proxy may write these fields while the registration lock is released.
	current.Lifecycle = expected.Lifecycle
	current.LastError = expected.LastError
	current.LastMaterializedAt = expected.LastMaterializedAt
	current.LastToolsCallAt = expected.LastToolsCallAt
	return reflect.DeepEqual(current, expected)
}
