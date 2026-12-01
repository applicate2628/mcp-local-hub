//go:build windows && amd64 && cgo && identity_faults

package caller

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Each run uses a separately built, recorded producer mutation. These synthetic
// foreign responses test mapping/rejection, not spontaneous Windows failures.
func TestIdentityForeignFault(t *testing.T) {
	mode := os.Getenv("MCPHUB_IDENTITY_FAULT")
	if mode == "" {
		t.Fatal("explicit identity fault scenario required")
	}
	lib, child, dir := setup(t)
	marker := filepath.Join(dir, "identity-fault-effect")
	owner, _, err := lib.New(child, dir, []string{"exit", marker, "0", "identity-effect"})
	if owner != nil {
		own(t, owner)
	}
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err = owner.AdmitIdentity(func(IdentityObservation) error { calls++; return nil })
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
		if calls != 0 {
			t.Fatal("failed token observation reached policy")
		}
		absent(t, marker)
	case "invalid-close-presence":
		if !errors.Is(err, ErrAdmissionObservation) || calls != 0 {
			t.Fatal("unknown close-presence bit was accepted or reached policy")
		}
		requireStatus(t, err, invalidState)
		absent(t, marker)
	case "late-report":
		if !errors.Is(err, ErrAdmissionObservation) || calls != 1 {
			t.Fatal("malformed identity report was accepted or callback was lost")
		}
		// A malformed result is not evidence of no effect. This producer already
		// resumed the real child; retain the same owner and observe its outcome.
		out, finishErr := owner.Finish(3000)
		if finishErr != nil || out.State != complete || out.RootExit != 0 {
			t.Fatalf("late report lost actual outcome: %+v %v", out, finishErr)
		}
		data, readErr := os.ReadFile(marker)
		if readErr != nil || string(data) != "identity-effect" {
			t.Fatal("late report incorrectly treated actual execution as no effect")
		}
		return
	case "invalid-observation":
		if !errors.Is(err, ErrAdmissionObservation) || calls != 0 {
			t.Fatal("malformed identity observation reached policy")
		}
		requireStatus(t, err, denied)
		absent(t, marker)
	default:
		t.Fatal("unknown identity fault scenario")
	}
	_, err = owner.Admit(true)
	requireStatus(t, err, invalidState)
	if _, err := owner.Stop(86); err != nil {
		t.Fatal(err)
	}
	out, err := owner.Finish(3000)
	if err != nil || out.State != complete || out.RootExit != 86 {
		t.Fatalf("identity failure lost original owner: %+v %v", out, err)
	}
	absent(t, marker)
}
