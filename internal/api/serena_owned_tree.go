package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

type SerenaTreeLimits struct {
	Entries          int   `json:"entries"`
	Depth            int   `json:"depth"`
	RecordBytes      int64 `json:"record_bytes"`
	EncodedPathBytes int64 `json:"encoded_path_bytes"`
	LogicalBytes     int64 `json:"logical_bytes"`
	OpenHandles      int   `json:"open_handles"`
}

// One package-owned finite policy. Actual cold-package fit remains unverified.
func DefaultSerenaTreeLimits() SerenaTreeLimits {
	return SerenaTreeLimits{Entries: 131072, Depth: 64, RecordBytes: 64 << 20, EncodedPathBytes: 64 << 20, LogicalBytes: 32 << 30, OpenHandles: 256}
}
func (l SerenaTreeLimits) valid() bool {
	return l.Entries > 0 && l.Depth > 0 && l.RecordBytes > 0 && l.EncodedPathBytes > 0 && l.LogicalBytes > 0 && l.OpenHandles > 0
}

type SerenaOwnedTreeRequest struct {
	Namespace                       string
	PackageIdentitySHA256           string
	OperationID, GenerationID, Kind string
	QualificationID                 string
	Limits                          SerenaTreeLimits
	// Only same-attempt opaque generation capabilities qualify surviving links.
	survivors []*SerenaOwnedTree
}
type SerenaTreeObject struct {
	Relative       []string `json:"relative"`
	Device, FileID string
	Directory      bool
	Bytes          int64
	Links          uint32
	Modified       uint64
	ContentSHA256  string             `json:"content_sha256,omitempty"`
	Streams        []SerenaTreeStream `json:"streams"`
}

type SerenaTreeStream struct {
	Name                  string `json:"name"`
	Bytes, AllocatedBytes int64
}
type SerenaTreeInventory struct {
	Version      int                `json:"version"`
	OperationID  string             `json:"operation_id"`
	RootIdentity SerenaTreeObject   `json:"root_identity"`
	Objects      []SerenaTreeObject `json:"objects"`
	SHA256       string             `json:"-"`
}
type SerenaTreeClose struct {
	Attempted, Closed bool
	Error             error
}
type SerenaTreeCleanupReceipt struct {
	Before          SerenaTreeInventory
	Removed, Absent bool
	DeleteAttempts  int
	Closes          []SerenaTreeClose
	Pending         []string
	Error           error
}

func (r SerenaTreeCleanupReceipt) Complete() bool {
	if r.Error != nil || !r.Removed || !r.Absent || len(r.Pending) != 0 {
		return false
	}
	for _, c := range r.Closes {
		if !c.Attempted || !c.Closed || c.Error != nil {
			return false
		}
	}
	return len(r.Closes) > 0
}

type serenaTreePlatform interface {
	inventory(context.Context) (SerenaTreeInventory, error)
	remove(context.Context, PreparedSerenaExecutionClosure) (SerenaTreeCleanupReceipt, error)
	close() (SerenaTreeClose, error)
	workingDirectory(context.Context) (string, error)
	qualifyFile(context.Context, string, int64) (PreparedSerenaFile, []byte, error)
}

func (t *SerenaOwnedTree) WorkingDirectory(ctx context.Context) (string, error) {
	if t == nil || t.platform == nil {
		return "", errors.New("SERENA_TREE_CAPABILITY_MISSING")
	}
	return t.platform.workingDirectory(ctx)
}

// qualifyFile borrows the original generation capability; a pathname never
// reconstructs that authority. The platform reader owns only its temporary
// duplicate and no-follow descendants, leaving this tree retained by its owner.
func (t *SerenaOwnedTree) qualifyFile(ctx context.Context, path string, capBytes int64) (PreparedSerenaFile, []byte, error) {
	if t == nil || t.platform == nil || t.request.Kind != "generation" {
		return PreparedSerenaFile{}, nil, errors.New("SERENA_PREPARED_GENERATION_UNAVAILABLE")
	}
	return t.platform.qualifyFile(ctx, path, capBytes)
}

func (t *SerenaOwnedTree) revalidateFile(ctx context.Context, expected PreparedSerenaFile) error {
	actual, _, err := t.qualifyFile(ctx, expected.Path, 64<<20)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("SERENA_PREPARED_FILE_IDENTITY_DRIFT")
	}
	return nil
}

// There is no public constructor from pathname/serialized identity/handle.
type SerenaOwnedTree struct {
	request  SerenaOwnedTreeRequest
	platform serenaTreePlatform
}

func AcquireSerenaOwnedTree(ctx context.Context, r SerenaOwnedTreeRequest) (*SerenaOwnedTree, error) {
	if ctx == nil || !preparedSerenaDigest(r.PackageIdentitySHA256) || !preparedSerenaID(r.OperationID) || !preparedSerenaID(r.GenerationID) || !r.Limits.valid() || (r.Kind != "generation" && r.Kind != "attempt" && r.Kind != "qualification") || (r.Kind == "qualification" && !preparedSerenaID(r.QualificationID)) || (r.Kind != "qualification" && r.QualificationID != "") {
		return nil, errors.New("SERENA_TREE_REQUEST_INVALID")
	}
	return acquireSerenaTreePlatform(ctx, r)
}

// acquireSerenaPreparationTree fixes the observation lifetime before acquisition.
// The original work cancellation remains linked until acquisition returns; only
// later receiving and cleanup may use the already declared cleanup deadline.
func acquireSerenaPreparationTree(work context.Context, cleanupDeadline time.Time, r SerenaOwnedTreeRequest) (*SerenaOwnedTree, error) {
	if work == nil {
		return nil, errors.New("SERENA_TREE_WORK_CONTEXT_REQUIRED")
	}
	if err := work.Err(); err != nil {
		return nil, err
	}
	workDeadline, finite := work.Deadline()
	if !finite || cleanupDeadline.IsZero() || cleanupDeadline.Before(workDeadline) {
		return nil, errors.New("SERENA_TREE_LIFETIME_DEADLINE_INVALID")
	}
	if !time.Now().Before(workDeadline) {
		return nil, context.DeadlineExceeded
	}
	resources, cancel := context.WithDeadline(context.WithoutCancel(work), cleanupDeadline)
	stop := context.AfterFunc(work, cancel)
	defer func() {
		stop()
		cancel()
	}()
	tree, err := AcquireSerenaOwnedTree(resources, r)
	// Even if acquisition just completed, work cancellation cannot issue a
	// successful capability. Return the original tree for the caller's close
	// path and retain any acquisition error alongside the original work cause.
	if workErr := work.Err(); workErr != nil {
		return tree, errors.Join(err, workErr)
	}
	if !time.Now().Before(workDeadline) {
		return tree, errors.Join(err, context.DeadlineExceeded)
	}
	return tree, err
}

func (t *SerenaOwnedTree) Inventory(ctx context.Context) (SerenaTreeInventory, error) {
	if t == nil || t.platform == nil {
		return SerenaTreeInventory{}, errors.New("SERENA_TREE_CAPABILITY_MISSING")
	}
	return t.platform.inventory(ctx)
}
func (t *SerenaOwnedTree) RemoveOwned(ctx context.Context, apply bool, closure PreparedSerenaExecutionClosure) (SerenaTreeCleanupReceipt, error) {
	if t == nil || t.platform == nil || !apply || !closure.complete(t.request.OperationID) {
		return SerenaTreeCleanupReceipt{}, errors.New("SERENA_TREE_DELETE_ADMISSION_REFUSED")
	}
	return t.platform.remove(ctx, closure)
}
func (t *SerenaOwnedTree) Close() (SerenaTreeClose, error) {
	if t == nil || t.platform == nil {
		return SerenaTreeClose{}, errors.New("SERENA_TREE_CAPABILITY_MISSING")
	}
	return t.platform.close()
}
func serenaTreeInventoryHash(v SerenaTreeInventory) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return preparedSerenaHash(raw), nil
}
