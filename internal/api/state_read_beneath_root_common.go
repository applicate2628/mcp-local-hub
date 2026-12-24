package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// StateFileReadErrorCategory is a stable machine-readable outcome from the
// retained-handle state reader. Callers must branch on this category rather
// than on error prose, which may change without changing the safety result.
type StateFileReadErrorCategory string

const (
	StateFileReadErrorInvalidInput     StateFileReadErrorCategory = "invalid-input"
	StateFileReadErrorCanceled         StateFileReadErrorCategory = "canceled"
	StateFileReadErrorTooLarge         StateFileReadErrorCategory = "too-large"
	StateFileReadErrorChecksumMismatch StateFileReadErrorCategory = "checksum-mismatch"
	StateFileReadErrorUnsafeObjectOrIO StateFileReadErrorCategory = "unsafe-object-or-io"
)

// StateFileReadError carries the reader's safety decision and retains the
// underlying operating-system failure for errors.Is/errors.As diagnostics.
type StateFileReadError struct {
	Category  StateFileReadErrorCategory
	Operation string
	Component string
	Cause     error
}

func (e *StateFileReadError) Error() string {
	var message string
	if e.Component != "" {
		message = fmt.Sprintf("state file read %s during %s for component %q", e.Category, e.Operation, e.Component)
	} else {
		message = fmt.Sprintf("state file read %s during %s", e.Category, e.Operation)
	}
	if cleanup, ok := e.Cause.(*stateReadCleanupCause); ok {
		message += "; " + cleanup.Error()
	}
	return message
}

func (e *StateFileReadError) Unwrap() error {
	return e.Cause
}

// Only original native open-missing outcomes gain an absence projection.
// Other causes keep their ordinary errors.Is traversal through Unwrap.
func (e *StateFileReadError) Is(target error) bool {
	if e == nil || target != os.ErrNotExist || e.Category != StateFileReadErrorUnsafeObjectOrIO {
		return false
	}
	switch e.Operation {
	case "open-root", "open-component", "open-final":
		return stateReadOpenCauseIsNotExist(e.Cause)
	default:
		return false
	}
}

func newStateFileReadError(category StateFileReadErrorCategory, operation, component string, cause error) *StateFileReadError {
	return &StateFileReadError{Category: category, Operation: operation, Component: component, Cause: cause}
}

// stateReadBeneathRootAbsent accepts only the original, lone open-missing
// outcome returned directly by this reader. errors.Is remains useful for
// diagnostics across joined causes; it cannot qualify absence after a failed
// close. Call this before any caller wrapping, without traversing error graphs.
func stateReadBeneathRootAbsent(err error) bool {
	readErr, direct := err.(*StateFileReadError)
	if !direct || readErr == nil || readErr.Category != StateFileReadErrorUnsafeObjectOrIO {
		return false
	}
	switch readErr.Operation {
	case "open-root", "open-component", "open-final":
		return stateReadOpenCauseIsNotExist(readErr.Cause)
	default:
		return false
	}
}

// completeStateReadClose retains the primary category and all native causes,
// but never releases bytes when an owned close is unconfirmed.
func completeStateReadClose(result []byte, primary error, operation, component string, closeErr error) ([]byte, error) {
	if closeErr == nil {
		return result, primary
	}
	zeroStateSecretBytes(result)
	failure := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, operation, component, closeErr)
	if primary == nil {
		return nil, failure
	}
	return nil, errors.Join(primary, failure)
}

// A mixed read/cleanup outcome is never proof of absence. Forward diagnostic
// Is/As explicitly, without an Unwrap path that could restore that permission.
// Native resource custody belongs to the Reader's receiver, not to this error.
type stateReadCleanupCause struct {
	primary error
	closes  []*StateFileReadError
}

func (e *stateReadCleanupCause) Error() string {
	return "native close unconfirmed"
}

func (e *stateReadCleanupCause) Is(target error) bool {
	if target == os.ErrNotExist {
		return false
	}
	if errors.Is(e.primary, target) {
		return true
	}
	for _, closeErr := range e.closes {
		if errors.Is(closeErr, target) {
			return true
		}
	}
	return false
}

func (e *stateReadCleanupCause) As(target any) bool {
	if errors.As(e.primary, target) {
		return true
	}
	for _, closeErr := range e.closes {
		if errors.As(closeErr, target) {
			return true
		}
	}
	return false
}

func stateReadWithCleanupError(primary error, closes []*StateFileReadError) error {
	if len(closes) == 0 {
		return primary
	}
	if primary == nil {
		primary = closes[0]
	}
	var original *StateFileReadError
	if !errors.As(primary, &original) {
		original = newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "cleanup", "", primary)
	}
	combined := *original
	combined.Cause = &stateReadCleanupCause{primary: original.Cause, closes: closes}
	return &combined
}

type stateReadBeneathRootPolicy struct {
	maxBytes                 int
	expectedSHA256           string
	allowEmptyExpectedSHA256 bool
}

func validateStateReadBeneathRootInput(root string, relativeComponents []string, expectedSHA256 string) *StateFileReadError {
	return validateStateReadBeneathRootInputWithPolicy(root, relativeComponents, stateReadBeneathRootPolicy{
		maxBytes: maxStateFileBytes, expectedSHA256: expectedSHA256,
	})
}

func validateStateReadBeneathRootInputWithPolicy(root string, relativeComponents []string, policy stateReadBeneathRootPolicy) *StateFileReadError {
	if !filepath.IsAbs(root) {
		return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", "", fmt.Errorf("state root must be absolute"))
	}
	if len(relativeComponents) == 0 {
		return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", "", fmt.Errorf("state path has no relative components"))
	}
	if policy.maxBytes <= 0 {
		return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", "", fmt.Errorf("state file byte cap must be positive"))
	}
	if policy.expectedSHA256 != "" || !policy.allowEmptyExpectedSHA256 {
		if len(policy.expectedSHA256) != sha256.Size*2 {
			return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", "", fmt.Errorf("state file checksum is not a SHA-256 digest"))
		}
		if _, err := hex.DecodeString(policy.expectedSHA256); err != nil {
			return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", "", err)
		}
	}
	for _, component := range relativeComponents {
		if component == "" || component == "." || component == ".." || filepath.IsAbs(component) ||
			filepath.Base(component) != component || strings.ContainsAny(component, `/\\`) {
			return newStateFileReadError(StateFileReadErrorInvalidInput, "validate", component, nil)
		}
	}
	return nil
}

func minStateReadCapacity(size int64, maxBytes int) int {
	if size <= 0 {
		return 0
	}
	if size > int64(maxBytes) {
		return maxBytes
	}
	return int(size)
}

func stateReadChecksumMatches(bytes []byte, expectedSHA256 string) bool {
	sum := sha256.Sum256(bytes)
	return strings.EqualFold(hex.EncodeToString(sum[:]), expectedSHA256)
}

const stateReadChunkSize = 4096

// stateReadRequestLimit asks for one byte beyond the remaining safe capacity.
// That sentinel byte proves a file that grows after the initial stat exceeds
// the cap before append can allocate beyond the bounded buffer.
func stateReadRequestLimit(bufferLength, chunkLength int) int {
	return stateReadRequestLimitWithCap(bufferLength, chunkLength, maxStateFileBytes)
}

func stateReadRequestLimitWithCap(bufferLength, chunkLength, maxBytes int) int {
	remaining := maxBytes - bufferLength
	if remaining < 0 || chunkLength <= 0 {
		return 0
	}
	limit := remaining + 1
	if limit < chunkLength {
		return limit
	}
	return chunkLength
}

type stateReadBeneathRootStepEvent string

const (
	stateReadBeneathRootBeforeComponentOpen stateReadBeneathRootStepEvent = "before-component-open"
	stateReadBeneathRootBeforeRead          stateReadBeneathRootStepEvent = "before-read"
)

type stateReadBeneathRootStep struct {
	Event          stateReadBeneathRootStepEvent
	ComponentIndex int
	Component      string
	Requested      int
}

type stateReadBeneathRootStepFunc func(stateReadBeneathRootStep) error

func invokeStateReadBeneathRootStep(step stateReadBeneathRootStepFunc, event stateReadBeneathRootStep) error {
	if step == nil {
		return nil
	}
	if err := step(event); err != nil {
		return newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, string(event.Event), event.Component, err)
	}
	return nil
}
