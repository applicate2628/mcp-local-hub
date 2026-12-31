package process

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

const pidIdentityStartTolerance = 2 * time.Second

func parseExpectedStartedAt(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("%w: missing started_at", ErrProcessIdentityMismatch)
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: parse started_at %q: %v", ErrProcessIdentityMismatch, s, err)
	}
	return t.UTC(), nil
}

func startTimesMatch(recorded, observed time.Time) bool {
	return startTimesMatchWithin(recorded, observed, pidIdentityStartTolerance)
}

func startTimesMatchWithin(recorded, observed time.Time, tolerance time.Duration) bool {
	delta := recorded.Sub(observed)
	if delta < 0 {
		delta = -delta
	}
	return delta <= tolerance
}

func pidIdentityStartToleranceFor(proof PIDIdentityProof) time.Duration {
	if proof.StartTolerance > 0 {
		return proof.StartTolerance
	}
	return pidIdentityStartTolerance
}

func normalizeExpectedExecutablePath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%w: missing executable path", ErrProcessIdentityMismatch)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path), nil
}

// PIDTerminationReceipt records only outcomes acquired by one termination call.
// It carries no process-control capability and must not be used to retry Close.
type PIDTerminationReceipt struct {
	TerminationAttempted bool
	TerminationAcquired  bool
	ExitConfirmed        bool
	PrimaryStage         string
	PrimaryErr           error
	CloseAttempted       bool
	CloseErr             error
}

// PIDTerminationError retains the primary and handle-settlement failures.
// The stored receipt is immutable; Receipt returns an independent value.
type PIDTerminationError struct{ receipt PIDTerminationReceipt }

func NewPIDTerminationError(receipt PIDTerminationReceipt) *PIDTerminationError {
	return &PIDTerminationError{receipt: receipt}
}

func (e *PIDTerminationError) Receipt() PIDTerminationReceipt { return e.receipt }

func (e *PIDTerminationError) Error() string {
	if err := errors.Join(e.receipt.PrimaryErr, e.receipt.CloseErr); err != nil {
		return fmt.Sprintf("process: termination %s: %v", e.receipt.PrimaryStage, err)
	}
	return "process: termination outcome unconfirmed"
}

func (e *PIDTerminationError) Unwrap() []error {
	var causes []error
	if e.receipt.PrimaryErr != nil {
		causes = append(causes, e.receipt.PrimaryErr)
	}
	if e.receipt.CloseErr != nil {
		causes = append(causes, e.receipt.CloseErr)
	}
	return causes
}
