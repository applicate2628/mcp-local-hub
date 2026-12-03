//go:build windows && amd64 && cgo && identity_query_faults

package caller

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// The runner changes only the query producer in a separate source tree.
// These synthetic responses test transport validation, not real Windows faults.
func TestIdentityQueryForeignFaultPreservesAdmission(t *testing.T) {
	mode := os.Getenv("MCPHUB_IDENTITY_QUERY_FAULT")
	if mode == "" {
		t.Fatal("explicit query fault scenario required")
	}
	lib, child, dir := setup(t)
	marker := filepath.Join(dir, "query-fault-effect")
	owner, _, err := lib.New(child, dir, []string{"exit", marker, "0", "explicit-after-query"})
	if owner != nil {
		own(t, owner)
	}
	if err != nil {
		t.Fatal(err)
	}
	got, err := owner.QueryIdentity()
	if !reflect.DeepEqual(got, IdentityObservation{}) {
		t.Fatal("failed query exposed an observation")
	}
	switch mode {
	case "query-close", "close-only", "query-zero", "close-zero", "query-close-zero", "both-zero":
		expected := map[string]struct {
			kind         IdentityErrorKind
			query, close int32
			closeFailed  bool
		}{
			"query-close":      {IdentityNativeError, 5, 6, true},
			"close-only":       {IdentityNoError, 0, 6, true},
			"query-zero":       {IdentityNativeError, 0, 0, false},
			"close-zero":       {IdentityNoError, 0, 0, true},
			"query-close-zero": {IdentityNativeError, 5, 0, true},
			"both-zero":        {IdentityNativeError, 0, 0, true},
		}[mode]
		var receipt *IdentityError
		if !errors.As(err, &receipt) || errors.Is(err, ErrAdmissionObservation) ||
			receipt.Stage != IdentityStageToken || receipt.Kind != expected.kind ||
			receipt.NativeError != expected.query || receipt.TokenCloseError != expected.close ||
			receipt.TokenCloseFailed != expected.closeFailed {
			t.Fatalf("identity failure presence or raw codes changed: %v", err)
		}
		causes := 0
		if expected.kind == IdentityNativeError {
			causes++
			if !errors.Is(err, syscall.Errno(uint32(expected.query))) {
				t.Fatal("native query cause missing, including raw zero")
			}
		}
		if expected.closeFailed {
			causes++
			if !errors.Is(err, syscall.Errno(uint32(expected.close))) ||
				!strings.Contains(receipt.Error(), "token_close_failed=true") {
				t.Fatal("token-close cause or explicit presence missing, including raw zero")
			}
		} else if !strings.Contains(receipt.Error(), "token_close_failed=false") {
			t.Fatal("absent token-close failure was not explicit")
		}
		if len(receipt.Unwrap()) != causes {
			t.Fatal("independent failure causes collapsed or were invented")
		}
		requireStatus(t, err, invalidState)
	case "invalid-close-presence", "late-report", "missing-receiver", "repeated-receiver", "invalid-observation",
		"known-root-not-signaled", "pid-mismatch", "settlement", "active-observation":
		if !errors.Is(err, ErrAdmissionObservation) {
			t.Fatalf("malformed query response was accepted: %v", err)
		}
	default:
		t.Fatal("unknown query fault scenario")
	}
	absent(t, marker)
	// Even late validation failure must leave the same original admission intact.
	if _, err := owner.AdmitIdentity(func(IdentityObservation) error { return nil }); err != nil {
		t.Fatalf("failed query consumed admission: %v", err)
	}
	out, err := owner.Finish(3000)
	if err != nil || out.State != complete || out.RootExit != 0 {
		t.Fatalf("same owner did not settle after explicit admission: %+v %v", out, err)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "explicit-after-query" {
		t.Fatal("explicit admission did not run the original query child")
	}
}
