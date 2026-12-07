package api

import (
	"context"
	"errors"
	"testing"

	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

// IntegrationPublisherImageObservation retains the actual native self
// observation and the separately issued compiled integration source. It is
// not an ordinary PublisherImageObservation and grants no namespace by itself.
type IntegrationPublisherImageObservation struct {
	native        *process.PublisherNativeObservation
	qualification *publisherImageQualification
}

// IntegrationPublisherImageSnapshotV1 is DATA, never an admission capability.
type IntegrationPublisherImageSnapshotV1 struct {
	Schema  string                               `json:"schema"`
	Purpose buildinfo.PublisherPurpose           `json:"purpose"`
	Image   PublisherImageSnapshotV1             `json:"image"`
	Native  process.PublisherNativeIncarnationV1 `json:"native"`
}

// These immutable projections are DATA. Namespace admission must also retain
// this original observation and validate it against its retained image handle on every borrow.
func (o *IntegrationPublisherImageObservation) SourceEpoch() string {
	if o == nil || o.qualification == nil {
		return ""
	}
	return o.qualification.view.SourceEpoch
}

func (o *IntegrationPublisherImageObservation) SourceCommit() string {
	if o == nil || o.qualification == nil {
		return ""
	}
	return o.qualification.view.Commit
}

func (o *IntegrationPublisherImageObservation) Purpose() buildinfo.PublisherPurpose {
	if o == nil || o.qualification == nil || o.qualification.source == nil {
		return ""
	}
	return o.qualification.source.Purpose()
}

func NewCurrentIntegrationPublisherImageObservation(ctx context.Context, native *process.PublisherNativeObservation) (*IntegrationPublisherImageObservation, error) {
	if !testing.Testing() || ctx == nil || native == nil {
		return nil, errors.New("SERENA_INTEGRATION_PUBLISHER_UNAVAILABLE")
	}
	if err := native.Validate(ctx); err != nil {
		return nil, err
	}
	qualified, err := qualifyPublisherImageForPurpose(ctx, native.NativeImagePathForQualification(), native.NativeSnapshot(), "", buildinfo.PublisherPurposeIntegration)
	if err != nil {
		return nil, err
	}
	return &IntegrationPublisherImageObservation{native: native, qualification: qualified}, nil
}

func (o *IntegrationPublisherImageObservation) Snapshot() IntegrationPublisherImageSnapshotV1 {
	if o == nil || o.native == nil || o.qualification == nil {
		return IntegrationPublisherImageSnapshotV1{}
	}
	return IntegrationPublisherImageSnapshotV1{
		Schema:  "serena-integration-publisher-image-v1",
		Purpose: buildinfo.PublisherPurposeIntegration,
		Image:   o.qualification.view,
		Native:  o.native.NativeSnapshot(),
	}
}

func (o *IntegrationPublisherImageObservation) Validate(ctx context.Context) error {
	if err := o.validateSource(ctx); err != nil {
		return err
	}
	return revalidatePreparedSerenaFile(ctx, o.qualification.file)
}

func (o *IntegrationPublisherImageObservation) validateSource(ctx context.Context) error {
	if !testing.Testing() || ctx == nil || o == nil || o.native == nil || o.qualification == nil ||
		o.qualification.source == nil || o.qualification.source.Purpose() != buildinfo.PublisherPurposeIntegration {
		return errors.New("SERENA_INTEGRATION_PUBLISHER_UNAVAILABLE")
	}
	if err := o.native.Validate(ctx); err != nil {
		return err
	}
	q := o.qualification
	return validatePublisherImageBinding(ctx, q.source, q.file, q.view, q.finishedInBound,
		o.native.NativeImagePathForQualification(), q.view.SourceEpoch)
}
