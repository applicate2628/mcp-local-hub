package api

import (
	"context"
	"errors"

	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

// IntegrationPublisherCaptureObservation binds one real operation capture to
// the retained integration self and private namespace. It cannot be consumed
// by BindPublisherIncarnation or converted into PublisherImageObservation.
type IntegrationPublisherCaptureObservation struct {
	capture       *process.PublisherIncarnation
	publisher     *IntegrationPublisherImageObservation
	namespace     *IntegrationStateNamespaceObservation
	qualification *publisherImageQualification
}

func CaptureIntegrationPublisherImageObserved(ctx context.Context, capture *process.PublisherIncarnation, publisher *IntegrationPublisherImageObservation, namespace *IntegrationStateNamespaceObservation) (*IntegrationPublisherCaptureObservation, error) {
	if ctx == nil || capture == nil || publisher == nil || namespace == nil {
		return nil, errors.New("SERENA_INTEGRATION_PUBLISHER_CAPTURE_INPUT_INVALID")
	}
	if err := namespace.ValidatePublisher(ctx, publisher); err != nil {
		return nil, err
	}
	// Both owners observed the same current native incarnation. No path, PID,
	// snapshot or parent observation is accepted as a replacement issuer.
	if capture.NativeSnapshot() != publisher.native.NativeSnapshot() ||
		capture.NativeImagePathForQualification() != publisher.native.NativeImagePathForQualification() {
		return nil, errors.New("SERENA_INTEGRATION_PUBLISHER_CAPTURE_DRIFT")
	}
	qualified, err := qualifyPublisherImageForPurpose(ctx, capture.NativeImagePathForQualification(), capture.NativeSnapshot(), publisher.SourceEpoch(), buildinfo.PublisherPurposeIntegration)
	if err != nil {
		return nil, err
	}
	if qualified.file != publisher.qualification.file || qualified.view != publisher.qualification.view {
		return nil, errors.New("SERENA_INTEGRATION_PUBLISHER_IMAGE_DRIFT")
	}
	return &IntegrationPublisherCaptureObservation{capture: capture, publisher: publisher, namespace: namespace, qualification: qualified}, nil
}

func (o *IntegrationPublisherCaptureObservation) Snapshot() PublisherImageSnapshotV1 {
	if o == nil || o.qualification == nil {
		return PublisherImageSnapshotV1{}
	}
	return o.qualification.view
}

func (o *IntegrationPublisherCaptureObservation) Validate(ctx context.Context, capture *process.PublisherIncarnation, expectedSourceEpoch string) error {
	if ctx == nil || o == nil || capture == nil || capture != o.capture || o.publisher == nil || o.namespace == nil ||
		o.qualification == nil || o.qualification.source == nil || o.qualification.source.Purpose() != buildinfo.PublisherPurposeIntegration {
		return errors.New("SERENA_INTEGRATION_PUBLISHER_CAPTURE_UNAVAILABLE")
	}
	if err := o.namespace.ValidatePublisher(ctx, o.publisher); err != nil {
		return err
	}
	if expectedSourceEpoch != o.publisher.SourceEpoch() || capture.NativeSnapshot() != o.publisher.native.NativeSnapshot() ||
		capture.NativeImagePathForQualification() != o.publisher.native.NativeImagePathForQualification() ||
		o.qualification.file != o.publisher.qualification.file || o.qualification.view != o.publisher.qualification.view {
		return errors.New("SERENA_INTEGRATION_PUBLISHER_CAPTURE_DRIFT")
	}
	q := o.qualification
	return validatePublisherImageQualification(ctx, q.source, q.file, q.view, q.finishedInBound,
		capture.NativeImagePathForQualification(), expectedSourceEpoch)
}

func BindIntegrationPublisherIncarnation(ctx context.Context, binding process.PublisherIncarnationBinding, capture *process.PublisherIncarnation, image *IntegrationPublisherCaptureObservation, packageNamespace *SerenaRecordNamespaceObservation, integrationNamespace *IntegrationStateNamespaceObservation) (process.PublisherIncarnationRecordV1, error) {
	if ctx == nil || image == nil || integrationNamespace == nil || image.namespace != integrationNamespace || packageNamespace == nil ||
		packageNamespace.io.operationID != binding.OperationID || packageNamespace.io.sourceSHA256 != binding.SourceEpoch {
		return process.PublisherIncarnationRecordV1{}, errors.New("SERENA_INTEGRATION_PUBLISHER_NAMESPACE_UNQUALIFIED")
	}
	if err := integrationNamespace.ValidatePackageNamespace(ctx, packageNamespace); err != nil {
		return process.PublisherIncarnationRecordV1{}, err
	}
	// The persisted incarnation retains the existing PACKAGE namespace digest.
	// The outer private namespace is a separate original authority, not a new
	// digest substituted into that identity algorithm.
	common, err := packageNamespace.NamespaceSHA256(ctx)
	if err != nil || common != binding.NamespaceSHA256 {
		return process.PublisherIncarnationRecordV1{}, errors.Join(err, errors.New("SERENA_INTEGRATION_PUBLISHER_NAMESPACE_DRIFT"))
	}
	if err := capture.ValidateCapture(ctx, binding); err != nil {
		return process.PublisherIncarnationRecordV1{}, err
	}
	if err := image.Validate(ctx, capture, binding.SourceEpoch); err != nil {
		return process.PublisherIncarnationRecordV1{}, err
	}
	n := capture.NativeSnapshot()
	i := image.Snapshot()
	return process.PublisherIncarnationRecordV1{Schema: process.PublisherIncarnationSchema, Version: 1, OwnerInstanceID: binding.OwnerInstanceID, PID: n.PID, NativeBirthFILETIME: n.NativeBirthFILETIME, NativeImagePathSHA256: n.NativeImagePathSHA256, ImageIdentitySHA256: i.ImageIdentitySHA256, ImageSHA256: i.ImageSHA256, PrincipalSIDSHA256: n.PrincipalSIDSHA256, SourceEpoch: i.SourceEpoch, OperationID: binding.OperationID, NamespaceSHA256: binding.NamespaceSHA256, ResourceScope: binding.ResourceScope, NativeCaptureSHA256: n.NativeCaptureSHA256}, nil
}
