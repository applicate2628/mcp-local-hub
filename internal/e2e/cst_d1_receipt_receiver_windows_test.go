//go:build windows && cst_vptr_probe

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCSTD1ReceiptReceiverRejectsIncompleteOrStaleProducerWire(t *testing.T) {
	samplePath := filepath.Join("..", "process", "testdata", "cst_d1_receipt_sample.json")
	sample, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatal(err)
	}
	expected := cstD1ExpectedReceipt{RunNonce: "synthetic-test-only", SourceManifestSHA256: strings.Repeat("a", 64), PreVendorCopySHA256: strings.Repeat("b", 64)}
	receipt, err := cstD1ReceiveReceipt(samplePath, expected)
	if err != nil || receipt.Status != "PASS:structural_target_localized" || len(receipt.Frames) != 2 {
		t.Fatalf("producer sample rejected: status=%s frames=%d err=%v", receipt.Status, len(receipt.Frames), err)
	}
	mutants := map[string]string{
		"missing_root":     strings.Replace(string(sample), `"runNonce":"synthetic-test-only",`, "", 1),
		"duplicate_root":   strings.Replace(string(sample), `"runNonce":`, `"runNonce":"stale","runNonce":`, 1),
		"unknown_nested":   strings.Replace(string(sample), `"reaped":true`, `"reaped":true,"fieldValue":12`, 1),
		"duplicate_nested": strings.Replace(string(sample), `"field":"E"`, `"field":"E","field":"E"`, 1),
		"wrong_frame":      strings.Replace(string(sample), `"field":"E"`, `"field":"H"`, 1),
		"missing_exit":     strings.Replace(string(sample), `,"strictExit":{"exitCode":0,"timedOut":false}`, "", 1),
		"forged_value":     strings.Replace(string(sample), `"targetRva":"0x1000"`, `"targetRva":"0x1000","value":42`, 1),
		"oversized":        strings.Repeat(" ", 8193),
	}
	for name, content := range mutants {
		t.Run(name, func(t *testing.T) {
			if name != "oversized" && content == string(sample) {
				t.Fatal("mutation did not change producer sample")
			}
			path := filepath.Join(t.TempDir(), "receipt.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := cstD1ReceiveReceipt(path, expected); err == nil {
				t.Fatal("invalid receipt was accepted")
			}
		})
	}
	for name, bindings := range map[string]cstD1ExpectedReceipt{
		"stale_nonce":  {RunNonce: "other-run", SourceManifestSHA256: expected.SourceManifestSHA256, PreVendorCopySHA256: expected.PreVendorCopySHA256},
		"source_drift": {RunNonce: expected.RunNonce, SourceManifestSHA256: strings.Repeat("e", 64), PreVendorCopySHA256: expected.PreVendorCopySHA256},
		"copy_drift":   {RunNonce: expected.RunNonce, SourceManifestSHA256: expected.SourceManifestSHA256, PreVendorCopySHA256: strings.Repeat("f", 64)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := cstD1ReceiveReceipt(samplePath, bindings); err == nil {
				t.Fatal("stale producer receipt was accepted")
			}
		})
	}
}
