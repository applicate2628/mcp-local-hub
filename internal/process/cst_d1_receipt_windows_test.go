//go:build windows && cst_vptr_probe

package process

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCSTD1ReceiptSampleMatchesProducerWire(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "cst_d1_receipt_sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(cstD1SyntheticReceipt())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(want), got) {
		t.Fatalf("sample is not the producer's actual JSON: sampleBytes=%d producerBytes=%d", len(want), len(got))
	}
}

func cstD1SyntheticReceipt() cstD1Receipt {
	return cstD1Receipt{
		Version: "D1StrictObserverReceiptV1", RunNonce: "synthetic-test-only",
		SourceManifestSHA256: strings.Repeat("a", 64), PreVendorCopySHA256: strings.Repeat("b", 64),
		Frames: []cstD1ReceiptFrame{
			{Field: "E", CallsiteRVA: "0xe1714c", TargetModuleSHA256: strings.Repeat("c", 64), TargetRVA: "0x1000"},
			{Field: "H", CallsiteRVA: "0xe179f2", TargetModuleSHA256: strings.Repeat("d", 64), TargetRVA: "0x2000"},
		},
		Debugger:   cstD1ReceiptDebugger{Disposition: "detached", Reaped: true},
		StrictExit: &cstD1ReceiptExit{ExitCode: 0, TimedOut: false},
		Postflight: cstD1ReceiptPostflight{SourcePreserved: true, ForeignPreserved: true, CopyAudited: true},
		Status:     "PASS:structural_target_localized",
	}
}

func TestCSTD1ReceiptWriterRequiresSettlementAndUniqueFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt.json")
	receipt := cstD1SyntheticReceipt()
	receipt.StrictExit = nil
	if err := cstD1WriteReceipt(path, receipt); err == nil {
		t.Fatal("unsettled receipt was written")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unsettled receipt created a file: %v", err)
	}
	receipt.StrictExit = &cstD1ReceiptExit{ExitCode: 0}
	if err := cstD1WriteReceipt(path, receipt); err != nil {
		t.Fatal(err)
	}
	if err := cstD1WriteReceipt(path, receipt); err == nil {
		t.Fatal("second receipt write overwrote the first run")
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"runNonce":"synthetic-test-only"`) {
		t.Fatalf("written receipt missing run binding: %v", err)
	}
}
