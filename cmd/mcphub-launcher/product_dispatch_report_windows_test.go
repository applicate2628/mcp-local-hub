//go:build windows

package main

import (
	"errors"
	"reflect"
	"testing"

	"mcp-local-hub/internal/process"
)

type launcherReportTestSet struct {
	launcherTestSet
	verifyErr    error
	unchangedErr error
}

func (s *launcherReportTestSet) VerifyUnchanged() error {
	*s.order = append(*s.order, "unchanged")
	return s.unchangedErr
}

func (s *launcherReportTestSet) VerifyOriginalProductProcessHandle(uintptr) error {
	*s.order = append(*s.order, "verify")
	return s.verifyErr
}

func TestLauncherDispatchReportsOnlyAnAdmittedProduct(t *testing.T) {
	for _, mode := range []string{"verified", "image refusal", "changed", "close refusal", "fence refusal", "missing identity", "ordinary launch"} {
		t.Run(mode, func(t *testing.T) {
			var order []string
			set := &launcherReportTestSet{launcherTestSet: launcherTestSet{order: &order}}
			fence := &launcherTestFence{order: &order}
			refusal := errors.New("synthetic admission refusal")
			switch mode {
			case "image refusal":
				set.verifyErr = refusal
			case "changed":
				set.unchangedErr = refusal
			case "close refusal":
				set.closeError = refusal
			case "fence refusal":
				fence.err = refusal
			}
			var reported []process.ContainedRootIdentity
			a := &dispatchAdmission{set: set, fence: fence, reportProduct: func(identity process.ContainedRootIdentity) {
				order = append(order, "report")
				reported = append(reported, identity)
			}}
			if mode == "ordinary launch" {
				a.reportProduct = nil
			}
			borrow := func(check func(uintptr) error) error { return check(1) }
			observe := func() (process.ContainedRootIdentity, error) {
				order = append(order, "observe")
				if mode == "missing identity" {
					return process.ContainedRootIdentity{}, errors.New("synthetic unavailable identity")
				}
				return process.ContainedRootIdentity{Known: true, PID: 42, NativeBirthFILETIME: 84}, nil
			}
			err := a.admitProductBeforeResume(borrow, observe)
			if mode == "verified" {
				want := []string{"verify", "unchanged", "observe", "set-close", "fence-release", "report"}
				if err != nil || len(reported) != 1 || reported[0].PID != 42 ||
					reported[0].NativeBirthFILETIME != 84 || !reflect.DeepEqual(order, want) {
					t.Fatalf("admitted receipt out of order: %v / %+v / %v", order, reported, err)
				}
				return
			}
			if len(reported) != 0 {
				t.Fatalf("reported without complete proof: %+v", reported)
			}
			if mode == "missing identity" || mode == "ordinary launch" {
				if err != nil {
					t.Fatalf("optional evidence disrupted launch: %v", err)
				}
				if mode == "ordinary launch" && !reflect.DeepEqual(order, []string{"verify", "unchanged", "set-close", "fence-release"}) {
					t.Fatalf("ordinary launch tried reading optional proof: %v", order)
				}
			} else if !errors.Is(err, refusal) {
				t.Fatalf("admission refusal was lost: %v", err)
			}
		})
	}
}
