package api

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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
	// Captured at acquisition from the operation's existing cleanup window.
	AbsoluteCleanupDeadline time.Time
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
}

func (t *SerenaOwnedTree) WorkingDirectory(ctx context.Context) (string, error) {
	if t == nil || t.platform == nil {
		return "", errors.New("SERENA_TREE_CAPABILITY_MISSING")
	}
	return t.platform.workingDirectory(ctx)
}

// There is no public constructor from pathname/serialized identity/handle.
type SerenaOwnedTree struct {
	request  SerenaOwnedTreeRequest
	platform serenaTreePlatform
}

// Disposable attempts keep a compact locator beneath the same namespace.
// Both identities are hashed in full and retained in the original request and
// operation record; the full digest is only a locator, not ownership authority.
// The fixed domain and NUL separators are unambiguous for validated inputs.
func serenaOwnedTreeLocation(r SerenaOwnedTreeRequest) (parent, leaf string) {
	switch r.Kind {
	case "attempt":
		leaf = preparedSerenaHash([]byte("serena-owned-attempt-v1\x00" + r.PackageIdentitySHA256 + "\x00" + r.OperationID))
		return filepath.Join(r.Namespace, "a"), leaf
	case "qualification":
		return filepath.Join(r.Namespace, r.PackageIdentitySHA256, "qualifications"), r.QualificationID
	default:
		return filepath.Join(r.Namespace, r.PackageIdentitySHA256, "generations"), r.GenerationID
	}
}

func AcquireSerenaOwnedTree(ctx context.Context, r SerenaOwnedTreeRequest) (*SerenaOwnedTree, error) {
	if ctx == nil || !preparedSerenaDigest(r.PackageIdentitySHA256) || !preparedSerenaID(r.OperationID) || !preparedSerenaID(r.GenerationID) || !r.Limits.valid() || (r.Kind != "generation" && r.Kind != "attempt" && r.Kind != "qualification") || (r.Kind == "qualification" && !preparedSerenaID(r.QualificationID)) || (r.Kind != "qualification" && r.QualificationID != "") {
		return nil, errors.New("SERENA_TREE_REQUEST_INVALID")
	}
	if err := validateSerenaTreeCleanupContext(ctx, r.AbsoluteCleanupDeadline); err != nil {
		return nil, err
	}
	return acquireSerenaTreePlatform(ctx, r)
}
func validateSerenaTreeCleanupContext(ctx context.Context, bound time.Time) error {
	_, err := serenaTreeCleanupDeadline(ctx, bound)
	return err
}

func serenaTreeCleanupDeadline(ctx context.Context, bound time.Time) (time.Time, error) {
	if ctx == nil || bound.IsZero() {
		return time.Time{}, errors.New("SERENA_TREE_CLEANUP_DEADLINE_REQUIRED")
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	deadline, finite := ctx.Deadline()
	if !finite || deadline.After(bound) {
		return time.Time{}, errors.New("SERENA_TREE_CLEANUP_DEADLINE_RENEWED")
	}
	return deadline, nil
}

func validateSerenaTreeCleanupWindow(ctx context.Context, bound time.Time, now func() time.Time) error {
	deadline, err := serenaTreeCleanupDeadline(ctx, bound)
	if err == nil && !now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return err
}

// finishCleanup checks the original window once after the last close, then
// samples the clock. Later cancellation does not change this saved outcome.
func (r *SerenaTreeCleanupReceipt) finishCleanup(ctx context.Context, bound time.Time, now func() time.Time, err error) error {
	if err == nil {
		err = validateSerenaTreeCleanupWindow(ctx, bound, now)
	}
	r.Error = err
	return err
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
