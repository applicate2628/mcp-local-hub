//go:build windows && cst_vptr_probe

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type cstD1ExpectedReceipt struct {
	RunNonce             string
	SourceManifestSHA256 string
	PreVendorCopySHA256  string
}

type cstD1ReceivedFrame struct {
	Field              string `json:"field"`
	CallsiteRVA        string `json:"callsiteRva"`
	TargetModuleSHA256 string `json:"targetModuleSha256"`
	TargetRVA          string `json:"targetRva"`
}

type cstD1ReceivedReceipt struct {
	Version              string               `json:"version"`
	RunNonce             string               `json:"runNonce"`
	SourceManifestSHA256 string               `json:"sourceManifestSha256"`
	PreVendorCopySHA256  string               `json:"preVendorCopySha256"`
	Frames               []cstD1ReceivedFrame `json:"frames"`
	Debugger             struct {
		Disposition string `json:"disposition"`
		Reaped      bool   `json:"reaped"`
	} `json:"debugger"`
	StrictExit struct {
		ExitCode int  `json:"exitCode"`
		TimedOut bool `json:"timedOut"`
	} `json:"strictExit"`
	Postflight struct {
		SourcePreserved  bool `json:"sourcePreserved"`
		ForeignPreserved bool `json:"foreignPreserved"`
		CopyAudited      bool `json:"copyAudited"`
	} `json:"postflight"`
	Status string `json:"status"`
}

var cstD1ReceivedHash = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func cstD1ExactObject(raw []byte, names ...string) (map[string]json.RawMessage, error) {
	fields, err := cstBindingExactDiagnosticObject(raw, names...)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if bytes.Equal(bytes.TrimSpace(fields[name]), []byte("null")) {
			return nil, fmt.Errorf("null D1 receipt field %s", name)
		}
	}
	return fields, nil
}

func cstD1ReceivedRVA(value string) bool {
	if !strings.HasPrefix(value, "0x") {
		return false
	}
	n, err := strconv.ParseUint(value[2:], 16, 64)
	return err == nil && n != 0
}

// cstD1ReceiveReceipt is a read-only gate. The process-package producer owns
// the complete run and one settled write; this receiver never launches or
// cleans a child, debugger, Job, or copy.
func cstD1ReceiveReceipt(path string, expected cstD1ExpectedReceipt) (cstD1ReceivedReceipt, error) {
	var receipt cstD1ReceivedReceipt
	if expected.RunNonce == "" || !cstD1ReceivedHash.MatchString(expected.SourceManifestSHA256) ||
		!cstD1ReceivedHash.MatchString(expected.PreVendorCopySHA256) {
		return receipt, errors.New("invalid D1 receipt expectation")
	}
	data, err := cstASCIIBoundedFile(path, 8192)
	if err != nil {
		return receipt, err
	}
	if len(data) == 0 || !utf8.Valid(data) || !json.Valid(data) {
		return receipt, errors.New("invalid D1 receipt UTF-8 or JSON")
	}
	fields, err := cstD1ExactObject(data, "version", "runNonce", "sourceManifestSha256", "preVendorCopySha256", "frames", "debugger", "strictExit", "postflight", "status")
	if err != nil {
		return receipt, err
	}
	if _, err := cstD1ExactObject(fields["debugger"], "disposition", "reaped"); err != nil {
		return receipt, err
	}
	if _, err := cstD1ExactObject(fields["strictExit"], "exitCode", "timedOut"); err != nil {
		return receipt, err
	}
	if _, err := cstD1ExactObject(fields["postflight"], "sourcePreserved", "foreignPreserved", "copyAudited"); err != nil {
		return receipt, err
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(fields["frames"], &frames); err != nil || len(frames) != 2 {
		return receipt, errors.New("D1 receipt needs exactly E and H frame objects")
	}
	for _, frame := range frames {
		if _, err := cstD1ExactObject(frame, "field", "callsiteRva", "targetModuleSha256", "targetRva"); err != nil {
			return receipt, err
		}
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		return receipt, err
	}
	if receipt.Version != "D1StrictObserverReceiptV1" || receipt.RunNonce != expected.RunNonce ||
		receipt.SourceManifestSHA256 != expected.SourceManifestSHA256 || receipt.PreVendorCopySHA256 != expected.PreVendorCopySHA256 {
		return receipt, errors.New("D1 receipt version/nonce/source/copy drift")
	}
	if receipt.Status != "PASS:structural_target_localized" || receipt.Debugger.Disposition != "detached" || !receipt.Debugger.Reaped ||
		receipt.StrictExit.ExitCode != 0 || receipt.StrictExit.TimedOut || !receipt.Postflight.SourcePreserved ||
		!receipt.Postflight.ForeignPreserved || !receipt.Postflight.CopyAudited {
		return receipt, errors.New("D1 receipt terminal gates incomplete")
	}
	for i, frame := range receipt.Frames {
		if frame.Field != []string{"E", "H"}[i] ||
			(frame.CallsiteRVA != "0xe1714c" && frame.CallsiteRVA != "0xe179f2") ||
			!cstD1ReceivedHash.MatchString(frame.TargetModuleSHA256) || !cstD1ReceivedRVA(frame.TargetRVA) {
			return receipt, fmt.Errorf("D1 receipt frame %d unbound", i)
		}
	}
	return receipt, nil
}
