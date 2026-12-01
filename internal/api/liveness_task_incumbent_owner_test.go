package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

func TestEnsureLivenessTaskRetainsAdmittedInstalledProduct(t *testing.T) {
	const sid, account = "S-1-5-21-101-202-303-404", "account-canary"
	const installed = livenessFixtureWorkingDir + "\x5cmcphub-product\x5cmcphub.exe"
	const temporary = "C:\x5cfixture\x5cnpm\x5cmcphub.exe"
	proofFailure := errors.New("installed identity unavailable")
	for _, tc := range []struct {
		name, exe, dir  string
		rewrite         func(string) string
		accepted, prove bool
		proofErr        error
	}{
		{"current-launcher", livenessFixtureExe, livenessFixtureWorkingDir, nil, true, true, nil},
		{"installed-product", installed, livenessFixtureWorkingDir, nil, true, true, nil},
		{"no-proof", installed, livenessFixtureWorkingDir, nil, false, false, nil},
		{"changed-or-unreadable-proof", installed, livenessFixtureWorkingDir, nil, false, true, proofFailure},
		{"wrong-dir", installed, livenessWorkingDir(installed), nil, false, true, nil},
		{"temporary-exe", temporary, livenessFixtureWorkingDir, nil, false, true, nil},
		{"wrong-principal", installed, livenessFixtureWorkingDir, func(x string) string { return strings.Replace(x, sid, sid+"-0", 1) }, false, true, nil},
		{"wrong-action", installed, livenessFixtureWorkingDir, func(x string) string { return strings.Replace(x, "--ensure-alive", "--wrong-action", 1) }, false, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLivenessTaskScheduler()
			xml := scheduler.BuildLivenessXML(tc.exe, tc.dir, sid, account)
			if tc.rewrite != nil {
				xml = tc.rewrite(xml)
			}
			prior := scheduler.EncodeXMLUTF16LEBOM(xml)
			if err := f.CreateXMLIfAbsent(LivenessTaskName, prior); err != nil {
				t.Fatal(err)
			}
			var incumbent livenessIncumbent
			if tc.prove {
				incumbent = func(launcher string, matches func(string) (bool, error)) (bool, error) {
					if launcher != livenessFixtureExe {
						t.Fatalf("admitting wrong launcher %q", launcher)
					}
					if tc.name == "current-launcher" {
						t.Fatal("matching launcher must not need incumbent proof")
					}
					matched, err := matches(installed)
					return matched, errors.Join(err, tc.proofErr)
				}
			}
			receipt, err := ensureLivenessTaskResolvedWithIncumbent(livenessFixtureExe, livenessFixtureWorkingDir, sid, account, f, incumbent)
			if tc.proofErr != nil && !errors.Is(err, tc.proofErr) {
				t.Fatalf("lost installed proof error: %v", err)
			}
			if tc.accepted && (err != nil || receipt.Result != LivenessTaskUnchanged) {
				t.Fatalf("wanted unchanged, got %v, %v", receipt.Result, err)
			}
			if !tc.accepted && err == nil {
				t.Fatal("unexpected acceptance of differing task")
			}
			after, err := f.ExportXML(LivenessTaskName)
			if err != nil || !bytes.Equal(after, prior) || len(f.createCalls()) != 1 || len(f.calls()) != 0 {
				t.Fatal("existing task was changed")
			}
		})
	}
}

func TestEnsureLivenessTaskWithIncumbentStillCreatesLauncher(t *testing.T) {
	const sid, account = "S-1-5-21-101-202-303-404", "account-canary"
	f := newLivenessTaskScheduler()
	incumbent := func(string, func(string) (bool, error)) (bool, error) {
		t.Fatal("must not admit a Product for creation")
		return false, nil
	}
	receipt, err := ensureLivenessTaskResolvedWithIncumbent(livenessFixtureExe, livenessFixtureWorkingDir, sid, account, f, incumbent)
	if err != nil || receipt.Result != LivenessTaskCreated {
		t.Fatalf("wanted creation, got %v, %v", receipt.Result, err)
	}
	xml, err := f.ExportXML(LivenessTaskName)
	if err != nil {
		t.Fatal(err)
	}
	if diff := livenessTaskDifference(xml, livenessFixtureExe, livenessFixtureWorkingDir, sid, account); diff != nil {
		t.Fatal(diff)
	}
}

func TestEnsureLivenessTaskRejectsChangedIncumbentDuringProof(t *testing.T) {
	const sid, account = "S-1-5-21-101-202-303-404", "account-canary"
	const product = livenessFixtureWorkingDir + "\x5cmcphub-product\x5cmcphub.exe"
	f := newLivenessTaskScheduler()
	before := scheduler.EncodeXMLUTF16LEBOM(scheduler.BuildLivenessXML(product, livenessFixtureWorkingDir, sid, account))
	after := scheduler.EncodeXMLUTF16LEBOM(scheduler.BuildLivenessXML(product, livenessWorkingDir(product), sid, account))
	f.tasks[LivenessTaskName] = before
	proof := func(_ string, matches func(string) (bool, error)) (bool, error) {
		f.tasks[LivenessTaskName] = after
		return matches(product)
	}
	receipt, err := ensureLivenessTaskResolvedWithIncumbent(livenessFixtureExe, livenessFixtureWorkingDir, sid, account, f, proof)
	if err == nil || receipt.Result == LivenessTaskUnchanged {
		t.Fatalf("accepted stale readback: %v, %v", receipt, err)
	}
	if !bytes.Equal(f.tasks[LivenessTaskName], after) || len(f.creates)+len(f.imports)+len(f.deletes) != 0 {
		t.Fatal("changed observed incumbent")
	}
}
