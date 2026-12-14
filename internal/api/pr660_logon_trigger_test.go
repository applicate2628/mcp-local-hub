package api

import (
	"bytes"
	"mcp-local-hub/internal/scheduler"
	"strings"
	"testing"
)

func TestEnsureLivenessTaskRejectsLogonSchedulingDrift(t *testing.T) {
	const sid, user = "S-1-5-21-101-202-303-404", "account-canary"
	incumbent := scheduler.BuildLivenessXML(livenessFixtureExe, livenessFixtureWorkingDir, sid, user)
	for _, input := range []struct {
		name, part, insert string
		accept             bool
	}{
		{"healthy", "", "", true},
		{"future-start", "<LogonTrigger>", "<StartBoundary>2099-06-10T00:00:00</StartBoundary>", false},
		{"zero-delay", "</LogonTrigger>", "<Delay>PT0S</Delay>", true},
		{"schema-default-delay", "</LogonTrigger>", "<Delay>PT0M</Delay>", true},
		{"positive-delay", "</LogonTrigger>", "<Delay>PT5M</Delay>", false},
	} {
		t.Run(input.name, func(t *testing.T) {
			xml := incumbent
			if input.part != "" {
				if strings.Count(xml, input.part) != 1 {
					t.Fatalf("missing unique fixture anchor %s", input.part)
				}
				if input.part == "<LogonTrigger>" {
					xml = strings.Replace(xml, input.part, input.part+input.insert, 1)
				} else {
					xml = strings.Replace(xml, input.part, input.insert+input.part, 1)
				}
			}
			before := scheduler.EncodeXMLUTF16LEBOM(xml)
			f := newLivenessTaskScheduler()
			f.tasks[LivenessTaskName] = bytes.Clone(before)
			receipt, err := ensureLivenessTaskResolved(livenessFixtureExe, livenessFixtureWorkingDir, sid, user, f)
			if input.accept && (err != nil || receipt.Result != LivenessTaskUnchanged) {
				t.Fatalf("healthy definition not retained: %v %v", receipt, err)
			}
			if !input.accept && err == nil {
				t.Errorf("scheduler timing drift accepted as unchanged: %v", receipt)
			}
			if !bytes.Equal(before, f.tasks[LivenessTaskName]) || len(f.creates)+len(f.imports)+len(f.deletes) != 0 {
				t.Fatal("incumbent modified")
			}
		})
	}
}
