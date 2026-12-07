package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
)

// IntegrationStateNamespaceRequest declares one new child of an existing
// private fixture parent. A path or snapshot never constructs the observation.
type IntegrationStateNamespaceRequest struct {
	ParentDirectory string
	LeafName        string
	OperationID     string
}

type IntegrationStateNamespaceSnapshotV1 struct {
	Schema             string                     `json:"schema"`
	Origin             string                     `json:"origin"`
	Purpose            buildinfo.PublisherPurpose `json:"purpose"`
	OperationID        string                     `json:"operation_id"`
	SourceEpoch        string                     `json:"source_epoch"`
	SourceCommit       string                     `json:"source_commit"`
	RootPathSHA256     string                     `json:"root_path_sha256"`
	PrincipalSIDSHA256 string                     `json:"principal_sid_sha256"`
	NamespaceSHA256    string                     `json:"namespace_sha256"`
	Parent             SerenaTreeObject           `json:"parent"`
	Root               SerenaTreeObject           `json:"root"`
	Acquired           bool                       `json:"acquired"`
	OwnHandlesClosed   bool                       `json:"own_handles_closed"`
}

type integrationStateNamespacePlatform interface {
	validate(context.Context) error
	identities() (SerenaTreeObject, SerenaTreeObject)
	principalSHA256() string
	close() error
}

// IntegrationStateNamespaceObservation owns its original namespace directories
// and qualified publisher image. It is distinct from the canonical Known Folder issuer.
type IntegrationStateNamespaceObservation struct {
	mu                      sync.Mutex
	publisher               *IntegrationPublisherImageObservation
	request                 IntegrationStateNamespaceRequest
	root                    string
	deadline                time.Time
	platform                integrationStateNamespacePlatform
	namespaceSHA            string
	acquired                bool
	api                     *API
	borrows                 int
	closeRequested          bool
	closeProof              *IntegrationStateNamespaceCloseObservation
	preparationInputs       []*integrationPreparationInputsCustody
	preparationOwners       []*integrationPreparationOwnerCustody
	consumers               []*PreparedSerenaConsumerInvocation
	unsettledPublishedReads []*SerenaPublishedGenerationObservation
}

// These retain the actual issuers even when preparation returns before the API
// can bind a completed runtime. Their observations grant no new execution or
// cleanup authority; uncertain originals remain held by this namespace.
type integrationPreparationInputsCustody struct {
	operationID string
	inputs      SerenaPreparationInputs
	returned    bool
}

type integrationPreparationOwnerCustody struct {
	owner               *PreparedSerenaRuntimeOwner
	constructorReturned bool
	constructorFailed   bool
}

func (o *IntegrationStateNamespaceObservation) retainPreparationInputs(id string) *integrationPreparationInputsCustody {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := &integrationPreparationInputsCustody{operationID: id}
	o.preparationInputs = append(o.preparationInputs, entry)
	return entry
}

func (o *IntegrationStateNamespaceObservation) receivePreparationInputs(entry *integrationPreparationInputsCustody, inputs SerenaPreparationInputs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry.inputs, entry.returned = inputs, true
}

func (o *IntegrationStateNamespaceObservation) retainPreparationOwner(owner *PreparedSerenaRuntimeOwner) *integrationPreparationOwnerCustody {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := &integrationPreparationOwnerCustody{owner: owner}
	o.preparationOwners = append(o.preparationOwners, entry)
	return entry
}

func (o *IntegrationStateNamespaceObservation) receivePreparationConstructor(entry *integrationPreparationOwnerCustody, failed bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry.constructorReturned, entry.constructorFailed = true, failed
}

// Called only with o.mu held after all API/consumer borrows have returned.
// Inspect the original cached receipts. Never retry closes, reopen a path,
// resample a deadline, or turn an UNKNOWN receipt into a closed observation.
func (o *IntegrationStateNamespaceObservation) preparationCustodyClosedLocked() bool {
	for _, read := range o.unsettledPublishedReads {
		if read == nil || read.integration != o {
			return false
		}
		read.mu.Lock()
		proof := read.closed
		read.mu.Unlock()
		if proof.Validate(read) != nil {
			return false
		}
	}
	for _, entry := range o.preparationInputs {
		if entry == nil || !entry.returned {
			return false
		}
		inputs := entry.inputs
		for _, probe := range []*preparedSerenaCommandResult{inputs.uvVersionProbe, inputs.pythonFindProbe, inputs.interpreterProbe} {
			if probe != nil && !probe.Closure.complete(entry.operationID) {
				return false
			}
		}
		if inputs.probeTree != nil && (!inputs.probeTreeClose.Attempted || !inputs.probeTreeClose.Closed || inputs.probeTreeClose.Error != nil || inputs.probeTreeCloseError != nil) {
			return false
		}
	}
	for _, entry := range o.preparationOwners {
		if entry == nil || entry.owner == nil || !entry.constructorReturned {
			return false
		}
		effects, concrete := entry.owner.effects.(*preparedSerenaRuntimeEffects)
		if !concrete || effects == nil || effects.integrationNamespace != o {
			return false
		}
		request := effects.acquisition.inputs.Request
		if entry.constructorFailed {
			// No Prepare/native factory was entered on this constructor path.
			if effects.acquisition.started || effects.qualificationAttempted || !effects.localClosedInBound || effects.localCloseErr != nil {
				return false
			}
			continue
		}
		closed := effects.finishObservation
		if closed == nil || closed.owner != effects || closed.request != request || closed.err != nil || !closed.view.InOriginalBound {
			return false
		}
		for _, state := range []string{closed.view.Package, closed.view.ReadyNamespace, closed.view.OperationNamespace, closed.view.Generation, closed.view.Attempt, closed.view.PublishedRead, closed.view.PriorReadyNamespace, closed.view.PriorOperationNamespace} {
			if state != "closed" && state != "not_attempted" {
				return false
			}
		}
		if effects.acquisition.started && !effects.installation.Closure.complete(request.OperationID) {
			return false
		}
		if effects.qualificationAttempted {
			qualification := effects.qualification
			observation := qualification.observation
			if !qualification.Closure.complete(request.OperationID) || observation == nil || observation.request.Request != request || observation.resourceClose == nil {
				return false
			}
			resources := observation.resourceClose
			if resources.owner == nil || !resources.closed || !resources.inBound || resources.err != nil {
				return false
			}
			resources.owner.mu.Lock()
			original := resources.owner.cleanup == resources && resources.owner.request == request
			resources.owner.mu.Unlock()
			if !original {
				return false
			}
		}
	}
	return true
}

// This proves closure of this source's own handles, not native child custody,
// package cleanup, pathname deletion authority, or a completed installation.
type IntegrationStateNamespaceCloseObservation struct {
	source *IntegrationStateNamespaceObservation
	closed bool
	err    error
}

func AcquireIntegrationStateNamespaceObserved(ctx context.Context, publisher *IntegrationPublisherImageObservation, request IntegrationStateNamespaceRequest) (*IntegrationStateNamespaceObservation, error) {
	if !testing.Testing() || ctx == nil || publisher == nil || !preparedSerenaID(request.OperationID) || !preparedSerenaID(request.LeafName) || !filepath.IsAbs(request.ParentDirectory) || filepath.Clean(request.ParentDirectory) != request.ParentDirectory {
		return nil, errors.New("INTEGRATION_STATE_NAMESPACE_REQUEST_INVALID")
	}
	deadline, finite := ctx.Deadline()
	if !finite {
		return nil, errors.New("INTEGRATION_STATE_NAMESPACE_DEADLINE_REQUIRED")
	}
	if err := publisher.validateSource(ctx); err != nil {
		return nil, err
	}
	if publisher.Purpose() != buildinfo.PublisherPurposeIntegration {
		return nil, errors.New("INTEGRATION_STATE_NAMESPACE_PURPOSE_INVALID")
	}
	o := &IntegrationStateNamespaceObservation{publisher: publisher, request: request, root: filepath.Join(request.ParentDirectory, request.LeafName), deadline: deadline}
	var err error
	o.platform, err = acquireIntegrationStateNamespacePlatform(ctx, o)
	if err == nil && o.platform == nil {
		err = errors.New("INTEGRATION_STATE_NATIVE_SOURCE_UNAVAILABLE")
	}
	if err == nil {
		parent, root := o.platform.identities()
		raw, marshalErr := json.Marshal(struct {
			Schema, Purpose, SourceEpoch, SourceCommit, OperationID string
			PrincipalSHA256, RootPathSHA256                         string
			ParentVolume, ParentID, RootVolume, RootID              string
		}{"integration-state-namespace-v1", string(publisher.Purpose()), publisher.SourceEpoch(), publisher.SourceCommit(), request.OperationID, o.platform.principalSHA256(), preparedSerenaHash([]byte(o.root)), parent.Device, parent.FileID, root.Device, root.FileID})
		err = marshalErr
		if err == nil {
			o.namespaceSHA = preparedSerenaHash(raw)
			o.acquired = true
			err = o.Validate(ctx)
		}
	}
	if err != nil {
		_, closeErr := o.CloseObserved()
		return o, errors.Join(err, closeErr)
	}
	return o, nil
}

func (o *IntegrationStateNamespaceObservation) validateLocked(ctx context.Context) error {
	if !testing.Testing() || o == nil || ctx == nil || o.publisher == nil || o.platform == nil || !o.acquired || o.closeRequested || o.closeProof != nil || !preparedSerenaDigest(o.namespaceSHA) {
		return errors.New("INTEGRATION_STATE_NAMESPACE_UNAVAILABLE")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, finite := ctx.Deadline()
	if !finite || deadline.After(o.deadline) || !time.Now().Before(o.deadline) {
		return errors.New("INTEGRATION_STATE_NAMESPACE_DEADLINE_RENEWED")
	}
	if err := o.publisher.validateSource(ctx); err != nil {
		return err
	}
	if o.publisher.Purpose() != buildinfo.PublisherPurposeIntegration || o.publisher.Snapshot().Native.PrincipalSIDSHA256 != o.platform.principalSHA256() {
		return errors.New("INTEGRATION_STATE_NAMESPACE_PUBLISHER_DRIFT")
	}
	return o.platform.validate(ctx)
}

func (o *IntegrationStateNamespaceObservation) Validate(ctx context.Context) error {
	if o == nil {
		return errors.New("INTEGRATION_STATE_NAMESPACE_UNAVAILABLE")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.validateLocked(ctx)
}

func (o *IntegrationStateNamespaceObservation) ValidatePublisher(ctx context.Context, publisher *IntegrationPublisherImageObservation) error {
	if o == nil || publisher == nil || o.publisher != publisher {
		return errors.New("INTEGRATION_STATE_NAMESPACE_PUBLISHER_MISMATCH")
	}
	return o.Validate(ctx)
}

func (o *IntegrationStateNamespaceObservation) ValidatePackageNamespace(ctx context.Context, namespace *SerenaRecordNamespaceObservation) error {
	if err := o.Validate(ctx); err != nil {
		return err
	}
	if namespace == nil || namespace.platform == nil || namespace.io.Root != o.root || namespace.io.sourceSHA256 != o.publisher.SourceEpoch() {
		return errors.New("INTEGRATION_STATE_PACKAGE_NAMESPACE_MISMATCH")
	}
	identity, err := namespace.platform.packageIdentity(ctx)
	if err != nil {
		return err
	}
	_, root := o.platform.identities()
	if !sameSerenaNamespaceID(identity.runtimeRoot, root) {
		return errors.New("INTEGRATION_STATE_PACKAGE_ROOT_DRIFT")
	}
	return nil
}

func (o *IntegrationStateNamespaceObservation) StateDir(ctx context.Context) (string, error) {
	if err := o.Validate(ctx); err != nil {
		return "", err
	}
	return o.root, nil
}

func (o *IntegrationStateNamespaceObservation) NamespaceSHA256() string {
	if o == nil {
		return ""
	}
	return o.namespaceSHA
}

func (o *IntegrationStateNamespaceObservation) Snapshot() IntegrationStateNamespaceSnapshotV1 {
	if o == nil {
		return IntegrationStateNamespaceSnapshotV1{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	v := IntegrationStateNamespaceSnapshotV1{Schema: "integration-state-namespace-v1", Origin: "private-integration", OperationID: o.request.OperationID, RootPathSHA256: preparedSerenaHash([]byte(o.root)), NamespaceSHA256: o.namespaceSHA, Acquired: o.acquired}
	if o.publisher != nil {
		v.Purpose, v.SourceEpoch, v.SourceCommit = o.publisher.Purpose(), o.publisher.SourceEpoch(), o.publisher.SourceCommit()
	}
	if o.platform != nil {
		v.Parent, v.Root = o.platform.identities()
		v.PrincipalSIDSHA256 = o.platform.principalSHA256()
	}
	v.OwnHandlesClosed = o.closeProof != nil && o.closeProof.closed && o.closeProof.err == nil
	return v
}

func (o *IntegrationStateNamespaceObservation) closeLocked() (*IntegrationStateNamespaceCloseObservation, error) {
	if !o.preparationCustodyClosedLocked() {
		return nil, errors.New("INTEGRATION_STATE_PREPARATION_CUSTODY_PENDING")
	}
	if o.closeProof == nil {
		proof := &IntegrationStateNamespaceCloseObservation{source: o}
		if o.platform != nil {
			proof.err = o.platform.close()
		}
		proof.closed = proof.err == nil
		o.closeProof = proof
	}
	return o.closeProof, o.closeProof.err
}

func (o *IntegrationStateNamespaceObservation) CloseObserved() (*IntegrationStateNamespaceCloseObservation, error) {
	if o == nil {
		return nil, errors.New("INTEGRATION_STATE_NAMESPACE_UNAVAILABLE")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closeRequested = true
	if o.borrows != 0 {
		return nil, errors.New("INTEGRATION_STATE_NAMESPACE_BORROW_ACTIVE")
	}
	return o.closeLocked()
}

func (p *IntegrationStateNamespaceCloseObservation) Validate(source *IntegrationStateNamespaceObservation) error {
	if p == nil || source == nil || p.source != source || !p.closed || p.err != nil {
		return errors.New("INTEGRATION_STATE_NAMESPACE_CLOSE_UNQUALIFIED")
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	if source.closeProof != p || !source.closeRequested || source.borrows != 0 {
		return errors.New("INTEGRATION_STATE_NAMESPACE_CLOSE_UNQUALIFIED")
	}
	return nil
}

type integrationStateOperationKey struct{}
type integrationStateOperation struct {
	api       *API
	namespace *IntegrationStateNamespaceObservation
	ctx       context.Context
	active    atomic.Bool
}

// The explicit API is the only issuer of this private context value. It is
// preserved by the existing bounded child/cleanup contexts, never by globals.
func (a *API) integrationStateOperation(ctx context.Context) (context.Context, func() error, error) {
	if a == nil || a.integrationStateNamespace == nil {
		if err := rejectIntegrationStateContext(ctx); err != nil {
			return nil, nil, err
		}
		return ctx, func() error { return nil }, nil
	}
	o := a.integrationStateNamespace
	o.mu.Lock()
	if o.api != a {
		o.mu.Unlock()
		return nil, nil, errors.New("INTEGRATION_STATE_API_OWNER_MISMATCH")
	}
	if err := o.validateLocked(ctx); err != nil {
		o.mu.Unlock()
		return nil, nil, err
	}
	if prior, ok := ctx.Value(integrationStateOperationKey{}).(*integrationStateOperation); ok && (prior.api != a || prior.namespace != o) {
		o.mu.Unlock()
		return nil, nil, errors.New("INTEGRATION_STATE_OPERATION_REBOUND")
	}
	o.borrows++
	o.mu.Unlock()
	operation := &integrationStateOperation{api: a, namespace: o, ctx: ctx}
	operation.active.Store(true)
	var once sync.Once
	var closeErr error
	release := func() error {
		once.Do(func() {
			operation.active.Store(false)
			o.mu.Lock()
			defer o.mu.Unlock()
			o.borrows--
			if o.closeRequested && o.borrows == 0 {
				_, closeErr = o.closeLocked()
			}
		})
		return closeErr
	}
	return context.WithValue(ctx, integrationStateOperationKey{}, operation), release, nil
}

func integrationStateNamespaceFromContext(ctx context.Context) (*IntegrationStateNamespaceObservation, error) {
	if ctx == nil || ctx.Value(integrationStateOperationKey{}) == nil {
		return nil, nil
	}
	op, ok := ctx.Value(integrationStateOperationKey{}).(*integrationStateOperation)
	if !ok || op == nil || !op.active.Load() || op.api == nil || op.namespace == nil || op.api.integrationStateNamespace != op.namespace || op.namespace.api != op.api {
		return nil, errors.New("INTEGRATION_STATE_OPERATION_UNQUALIFIED")
	}
	if err := op.namespace.Validate(ctx); err != nil {
		return nil, err
	}
	return op.namespace, nil
}

func NewAPIWithIntegrationSerenaPreparation(ctx context.Context, namespace *IntegrationStateNamespaceObservation, product *binaryadmission.WindowsCanonicalEntrySetV1, assembly SerenaPreparationAssembly) (*API, error) {
	if assembly == nil || namespace == nil || product == nil {
		return nil, errors.New("INTEGRATION_STATE_API_INPUT_INVALID")
	}
	if _, err := integrationRuntimeProductPath(ctx, namespace.publisher, product); err != nil {
		return nil, err
	}
	namespace.mu.Lock()
	defer namespace.mu.Unlock()
	if err := namespace.validateLocked(ctx); err != nil {
		return nil, err
	}
	if namespace.api != nil {
		return nil, errors.New("INTEGRATION_STATE_API_ALREADY_BOUND")
	}
	a := NewAPIWithSerenaPreparation(assembly)
	a.integrationStateNamespace = namespace
	a.integrationRuntimeProduct = product
	namespace.api = a
	return a, nil
}

func integrationStatePathOverlaps(a, b string) bool {
	a, b = strings.ToLower(filepath.Clean(a)), strings.ToLower(filepath.Clean(b))
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator))
}
